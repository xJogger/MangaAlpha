package bangumi

import (
	_ "embed"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"log/slog"
	"math"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/xJogger/fake-komga-115/internal/cjk"
)

//go:embed assets/scrape_micro_v3.masm
var embeddedScrapeMicroModel []byte

// BIO / span tag indices for Head A (FilenameMicroTCN + linear-chain CRF).
// Must match tools/colab_train_scrape_micro.py byte-for-byte.
const (
	MicroTagO               = 0
	MicroTagBTitle          = 1
	MicroTagITitle          = 2
	MicroTagBAlt            = 3
	MicroTagIAlt            = 4
	MicroTagBAuthor         = 5
	MicroTagIAuthor         = 6
	MicroTagPubCircle       = 7
	MicroTagParodyIssue     = 8
	MicroTagEditionVolMedia = 9
	MicroNumTags            = 10
)

const (
	masmMagic      = "MASM"
	masmVersion    = 1
	masmHeaderSize = 64

	masmWindowMax  = 192
	masmWindowHead = 128
	masmWindowTail = 64
	masmSepRune    = '\u241E' // Record separator inserted when len(runes) > masmWindowMax

	masmDStruct  = 16
	masmHeadBDim = 32
	masmHeadBH1  = 64
	masmHeadBH2  = 32

	// Defensive header upper bounds to prevent OOM on malformed/untrusted .masm inputs.
	masmMaxChannels    = 512
	masmMaxBlocks      = 32
	masmMaxKernelSize  = 31
	masmMaxWindow      = 4096
	masmMaxVocabSize   = 65536
	masmMaxHashBuckets = 65536
	masmMaxEmbDim      = 256
	masmMaxDilation    = 4096

	fnvOffset32 uint32 = 2166136261
	fnvPrime32  uint32 = 16777619
)

// MicroParseResult holds the Head A sequence tagging output and extracted spans
// for a single filename or series folder name.
type MicroParseResult struct {
	WindowRunes []rune
	Tags        []int
	Titles      []string
	AltTitles   []string
	Authors     []string
	Publishers  []string
	Parodies    []string
	Editions    []string
}

type microTCNBlock struct {
	dwW  []float32 // [channels * kernelSize]
	dwWT []float32 // [kernelSize * channels] contiguous transpose for SIMD/cache-friendly depthwise conv
	dwB  []float32 // [channels]
	pwW  []float32 // [channels * channels]
	pwB  []float32 // [channels]
}

// MicroEngine is the pure-Go, read-only, concurrency-safe inference engine for
// the MASM v1/v2/v3 dual-head ScrapeMicroEngine (Head A: FilenameMicroTCN + CRF,
// optional v3 Micro-GateScan, Head B: calibrated pairwise MLP, optional MASM-CE,
// Matryoshka 64d Bi-Encoder, and Mondrian 12-bucket conformal risk control).
type MicroEngine struct {
	version     int
	crc32       uint32
	channels    int
	numBlocks   int
	kernelSize  int
	windowMax   int
	windowHead  int
	windowTail  int
	vocabSize   int
	hashBuckets int
	biBuckets   int
	dChar       int
	dHash       int
	dStruct     int
	dIn         int
	numTags     int
	headBDim    int
	headBTemp   float32
	ceTemp      float32
	ceOODBias   float32
	ceTailScale float32

	dilations []int
	vocabMap  map[rune]int

	// Head A v1 weights (float16 decoded to float32 at load time)
	eChar    []float32 // [vocabSize * dChar]
	eUni     []float32 // [hashBuckets * dHash]
	eBi      []float32 // [hashBuckets * dHash]
	stemW    []float32 // [channels * dIn]
	stemB    []float32 // [channels]
	blocks   []microTCNBlock
	clsW     []float32 // [numTags * channels]
	clsB     []float32 // [numTags]
	crfStart []float32 // [numTags]
	crfEnd   []float32 // [numTags]
	crfTrans []float32 // [numTags * numTags], row-major [prev*numTags + next]

	// Head A v2 INT8 weights + Global Context + MASM-CE v2 (populated when version == 2)
	v2ECharQ       []int8
	v2ECharS       []float32
	v2EUniQ        []int8
	v2EUniS        []float32
	v2EBiQ         []int8
	v2EBiS         []float32
	v2StemWQ       []int8
	v2StemWS       []float32
	v2StemStride   int
	v2CStride      int
	v2Blocks       []microV2TCNBlock
	v2HasGlobalCtx bool
	v2GCtxWQ       []int8
	v2GCtxWS       []float32
	v2GCtxB        []float32
	v2GCtxStride   int
	v2CE           *microV2CrossEncoder

	// Head A v3 Micro-GateScan + Bi-Encoder + Mondrian Conformal (populated when version == 3)
	v3GateScan *microV3GateScan
	v3BiEnc    *microV3BiEncoder
	v3Conf     *microV3Conformal

	// Head B weights (float32: 32->64->32->1 for v1; 40->64->32->2 for v2/v3)
	hbL1W []float32
	hbL1B []float32
	hbL2W []float32
	hbL2B []float32
	hbL3W []float32
	hbL3B []float32

	scratchPool sync.Pool
}

type microScratch struct {
	utf8Buf []byte
	utf8Off []int
	utf8Len []int
	charIDs []int
	uniIDs  []int
	biLIDs  []int
	biRIDs  []int
	structF []float32
	xIn     []float32
	bufA    []float32
	bufB    []float32
	bufH    []float32
	qRow    []int8
	pwOut   []float32
	gPool   []float32
	gProj   []float32
	gsBi    []float32
	gsState []float32
	gsMerge []float32
	dp      []float32
	nextDP  []float32
	back    []int
}

// CRC32 returns the verified IEEE CRC32 of the loaded MASM payload (0 when nil).
func (e *MicroEngine) CRC32() uint32 {
	if e == nil {
		return 0
	}
	return e.crc32
}

// Channels returns the hidden channel width (e.g. 64 or 96) of Head A.
func (e *MicroEngine) Channels() int {
	if e == nil {
		return 0
	}
	return e.channels
}

// Temperature returns the Platt scaling temperature T > 0 of Head B.
func (e *MicroEngine) Temperature() float32 {
	if e == nil {
		return 0
	}
	return e.headBTemp
}

var (
	defaultMicroOnce   sync.Once
	defaultMicroLoaded *MicroEngine

	defaultMicroOverrideMu  sync.RWMutex
	defaultMicroHasOverride bool
	defaultMicroOverride    *MicroEngine
)

// DefaultMicroEngine lazily loads the embedded MASM v1 model once and returns
// a read-only engine instance. If the embedded blob is empty (placeholder) or
// fails validation/CRC32, it degrades gracefully and returns nil without panic.
func DefaultMicroEngine() *MicroEngine {
	defaultMicroOverrideMu.RLock()
	if defaultMicroHasOverride {
		e := defaultMicroOverride
		defaultMicroOverrideMu.RUnlock()
		return e
	}
	defaultMicroOverrideMu.RUnlock()

	defaultMicroOnce.Do(func() {
		if len(embeddedScrapeMicroModel) == 0 {
			return
		}
		eng, err := LoadMicroEngine(embeddedScrapeMicroModel)
		if err != nil {
			slog.Warn("scrape micro engine disabled: failed to load embedded MASM model", "err", err)
			return
		}
		defaultMicroLoaded = eng
	})
	return defaultMicroLoaded
}

// SetDefaultMicroEngineForTest replaces the engine returned by DefaultMicroEngine
// for unit/integration tests and returns a cleanup callback that restores the
// previous state.
func SetDefaultMicroEngineForTest(e *MicroEngine) func() {
	defaultMicroOverrideMu.Lock()
	prevHas := defaultMicroHasOverride
	prevVal := defaultMicroOverride
	defaultMicroHasOverride = true
	defaultMicroOverride = e
	defaultMicroOverrideMu.Unlock()
	return func() {
		defaultMicroOverrideMu.Lock()
		defaultMicroHasOverride = prevHas
		defaultMicroOverride = prevVal
		defaultMicroOverrideMu.Unlock()
	}
}

// LoadMicroEngine parses, validates, and loads a MASM v1 binary weight blob
// produced by tools/colab_train_scrape_micro.py.
func LoadMicroEngine(data []byte) (*MicroEngine, error) {
	if len(data) < masmHeaderSize+4 {
		return nil, fmt.Errorf("masm: payload too short (%d bytes)", len(data))
	}
	if string(data[:4]) != masmMagic {
		return nil, fmt.Errorf("masm: invalid magic %q", string(data[:4]))
	}

	// Verify trailing IEEE CRC32 before trusting any header dimensions or allocating memory.
	payloadLen := len(data) - 4
	expectedCRC := binary.LittleEndian.Uint32(data[payloadLen:])
	actualCRC := crc32.ChecksumIEEE(data[:payloadLen])
	if actualCRC != expectedCRC {
		return nil, fmt.Errorf("masm: crc32 mismatch: got 0x%08x want 0x%08x", actualCRC, expectedCRC)
	}

	readU32At := func(off int) uint32 {
		return binary.LittleEndian.Uint32(data[off : off+4])
	}
	version := readU32At(4)
	if version == masmVersionV2 {
		return loadMicroEngineV2(data, actualCRC)
	}
	if version == masmVersionV3 {
		return loadMicroEngineV3(data, actualCRC)
	}
	if version != masmVersion {
		return nil, fmt.Errorf("masm: unsupported version %d (want %d, %d, or %d)", version, masmVersion, masmVersionV2, masmVersionV3)
	}
	channels := readU32At(8)
	numBlocks := readU32At(12)
	kernelSize := readU32At(16)
	windowMax := readU32At(20)
	windowHead := readU32At(24)
	windowTail := readU32At(28)
	vocabSize := readU32At(32)
	hashBuckets := readU32At(36)
	dChar := readU32At(40)
	dHash := readU32At(44)
	dStruct := readU32At(48)
	numTags := readU32At(52)
	headBDim := readU32At(56)
	headBTemp := math.Float32frombits(readU32At(60))

	if channels == 0 || channels > masmMaxChannels {
		return nil, fmt.Errorf("masm: invalid channels %d", channels)
	}
	if numBlocks == 0 || numBlocks > masmMaxBlocks {
		return nil, fmt.Errorf("masm: invalid num_blocks %d", numBlocks)
	}
	if kernelSize == 0 || kernelSize > masmMaxKernelSize || kernelSize%2 == 0 {
		return nil, fmt.Errorf("masm: invalid kernel_size %d", kernelSize)
	}
	if windowMax == 0 || windowMax > masmMaxWindow || windowHead == 0 || windowTail == 0 || windowHead+windowTail > windowMax {
		return nil, fmt.Errorf("masm: invalid window config max=%d head=%d tail=%d", windowMax, windowHead, windowTail)
	}
	if vocabSize == 0 || vocabSize > masmMaxVocabSize {
		return nil, fmt.Errorf("masm: invalid vocab_size %d", vocabSize)
	}
	if hashBuckets == 0 || hashBuckets > masmMaxHashBuckets || (hashBuckets&(hashBuckets-1)) != 0 {
		return nil, fmt.Errorf("masm: invalid hash_buckets %d (must be power of 2)", hashBuckets)
	}
	if dChar == 0 || dChar > masmMaxEmbDim || dHash == 0 || dHash > masmMaxEmbDim {
		return nil, fmt.Errorf("masm: invalid embedding dims d_char=%d d_hash=%d", dChar, dHash)
	}
	if dStruct != masmDStruct {
		return nil, fmt.Errorf("masm: unsupported d_struct %d (want %d)", dStruct, masmDStruct)
	}
	if numTags != MicroNumTags {
		return nil, fmt.Errorf("masm: unsupported num_tags %d (want %d)", numTags, MicroNumTags)
	}
	if headBDim != masmHeadBDim {
		return nil, fmt.Errorf("masm: unsupported head_b_dim %d (want %d)", headBDim, masmHeadBDim)
	}
	if math.IsNaN(float64(headBTemp)) || math.IsInf(float64(headBTemp), 0) || headBTemp <= 0 {
		return nil, fmt.Errorf("masm: invalid head_b_temperature %v", headBTemp)
	}

	c64 := int64(channels)
	b64 := int64(numBlocks)
	k64 := int64(kernelSize)
	v64 := int64(vocabSize)
	h64 := int64(hashBuckets)
	dc64 := int64(dChar)
	dh64 := int64(dHash)
	ds64 := int64(dStruct)
	dIn64 := dc64 + dh64 + ds64
	t64 := int64(numTags)
	hb64 := int64(headBDim)

	expectedBytes := int64(masmHeaderSize) +
		b64*4 + // dilations
		v64*4 + // vocab
		v64*dc64*2 + // EChar (f16)
		h64*dh64*2 + // EUni (f16)
		h64*dh64*2 + // EBi (f16)
		c64*dIn64*2 + // StemW (f16)
		c64*4 + // StemB (f32)
		b64*(c64*k64*2+c64*4+c64*c64*2+c64*4) + // TCN blocks
		t64*c64*2 + // ClsW (f16)
		t64*4 + // ClsB (f32)
		t64*4 + // CRFStart (f32)
		t64*4 + // CRFEnd (f32)
		t64*t64*4 + // CRFTrans (f32)
		masmHeadBH1*hb64*4 + // HBL1W (f32)
		masmHeadBH1*4 + // HBL1B (f32)
		masmHeadBH2*masmHeadBH1*4 + // HBL2W (f32)
		masmHeadBH2*4 + // HBL2B (f32)
		1*masmHeadBH2*4 + // HBL3W (f32)
		1*4 + // HBL3B (f32)
		4 // CRC32 trailer

	if int64(len(data)) != expectedBytes {
		return nil, fmt.Errorf("masm: size mismatch: got %d bytes want %d bytes", len(data), expectedBytes)
	}

	off := masmHeaderSize
	readU32Slice := func(n int) []uint32 {
		out := make([]uint32, n)
		for i := 0; i < n; i++ {
			out[i] = binary.LittleEndian.Uint32(data[off : off+4])
			off += 4
		}
		return out
	}
	var tensorErr error
	readF16AsF32 := func(name string, n int) []float32 {
		if tensorErr != nil {
			return nil
		}
		out := make([]float32, n)
		for i := 0; i < n; i++ {
			bits := binary.LittleEndian.Uint16(data[off : off+2])
			v := float16ToFloat32(bits)
			if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
				tensorErr = fmt.Errorf("masm: non-finite f16 value in %s[%d]", name, i)
				return nil
			}
			out[i] = v
			off += 2
		}
		return out
	}
	readF32Slice := func(name string, n int) []float32 {
		if tensorErr != nil {
			return nil
		}
		out := make([]float32, n)
		for i := 0; i < n; i++ {
			bits := binary.LittleEndian.Uint32(data[off : off+4])
			v := math.Float32frombits(bits)
			if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
				tensorErr = fmt.Errorf("masm: non-finite f32 value in %s[%d]", name, i)
				return nil
			}
			out[i] = v
			off += 4
		}
		return out
	}

	rawDilations := readU32Slice(int(numBlocks))
	dilations := make([]int, int(numBlocks))
	for i, d := range rawDilations {
		if d == 0 || d > masmMaxDilation {
			return nil, fmt.Errorf("masm: invalid dilation[%d] = %d", i, d)
		}
		dilations[i] = int(d)
	}

	rawVocab := readU32Slice(int(vocabSize))
	vocabMap := make(map[rune]int, int(vocabSize))
	for i, cp := range rawVocab {
		if cp != 0 {
			vocabMap[rune(cp)] = i
		}
	}

	c := int(channels)
	nb := int(numBlocks)
	ks := int(kernelSize)
	dIn := int(dIn64)
	nt := int(numTags)

	eng := &MicroEngine{
		version:     int(version),
		crc32:       actualCRC,
		channels:    c,
		numBlocks:   nb,
		kernelSize:  ks,
		windowMax:   int(windowMax),
		windowHead:  int(windowHead),
		windowTail:  int(windowTail),
		vocabSize:   int(vocabSize),
		hashBuckets: int(hashBuckets),
		dChar:       int(dChar),
		dHash:       int(dHash),
		dStruct:     int(dStruct),
		dIn:         dIn,
		numTags:     nt,
		headBDim:    int(headBDim),
		headBTemp:   headBTemp,
		dilations:   dilations,
		vocabMap:    vocabMap,
		eChar:       readF16AsF32("eChar", int(vocabSize)*int(dChar)),
		eUni:        readF16AsF32("eUni", int(hashBuckets)*int(dHash)),
		eBi:         readF16AsF32("eBi", int(hashBuckets)*int(dHash)),
		stemW:       readF16AsF32("stemW", c*dIn),
		stemB:       readF32Slice("stemB", c),
		blocks:      make([]microTCNBlock, nb),
	}

	for i := 0; i < nb; i++ {
		dwW := readF16AsF32("block.dwW", c*ks)
		if tensorErr != nil {
			return nil, tensorErr
		}
		dwWT := make([]float32, ks*c)
		for ch := 0; ch < c; ch++ {
			for k := 0; k < ks; k++ {
				dwWT[k*c+ch] = dwW[ch*ks+k]
			}
		}
		eng.blocks[i] = microTCNBlock{
			dwW:  dwW,
			dwWT: dwWT,
			dwB:  readF32Slice("block.dwB", c),
			pwW:  readF16AsF32("block.pwW", c*c),
			pwB:  readF32Slice("block.pwB", c),
		}
	}

	eng.clsW = readF16AsF32("clsW", nt*c)
	eng.clsB = readF32Slice("clsB", nt)
	eng.crfStart = readF32Slice("crfStart", nt)
	eng.crfEnd = readF32Slice("crfEnd", nt)
	eng.crfTrans = readF32Slice("crfTrans", nt*nt)

	eng.hbL1W = readF32Slice("hbL1W", masmHeadBH1*int(headBDim))
	eng.hbL1B = readF32Slice("hbL1B", masmHeadBH1)
	eng.hbL2W = readF32Slice("hbL2W", masmHeadBH2*masmHeadBH1)
	eng.hbL2B = readF32Slice("hbL2B", masmHeadBH2)
	eng.hbL3W = readF32Slice("hbL3W", 1*masmHeadBH2)
	eng.hbL3B = readF32Slice("hbL3B", 1)

	if tensorErr != nil {
		return nil, tensorErr
	}
	if off != payloadLen {
		return nil, errors.New("masm: internal parser offset mismatch")
	}

	return eng, nil
}

// float16ToFloat32 converts an IEEE-754 binary16 bit pattern to float32,
// matching numpy.float16 -> float32 bit-for-bit for signed zeros, subnormals,
// normals, infinities, and quiet NaNs.
func float16ToFloat32(bits uint16) float32 {
	sign := uint32(bits>>15) << 31
	exp := uint32((bits >> 10) & 0x1F)
	frac := uint32(bits & 0x03FF)

	switch exp {
	case 0:
		if frac == 0 {
			return math.Float32frombits(sign)
		}
		// Subnormal binary16: value = (-1)^sign * 2^-14 * (frac / 2^10)
		e := int32(-14)
		for (frac & 0x0400) == 0 {
			frac <<= 1
			e--
		}
		frac &= 0x03FF // drop implicit leading 1
		f32Exp := uint32(e + 127)
		return math.Float32frombits(sign | (f32Exp << 23) | (frac << 13))
	case 0x1F:
		if frac == 0 {
			return math.Float32frombits(sign | 0x7F800000)
		}
		return math.Float32frombits(sign | 0x7FC00000 | (frac << 13))
	default:
		f32Exp := exp + (127 - 15)
		return math.Float32frombits(sign | (f32Exp << 23) | (frac << 13))
	}
}

// FNV1a32 computes the 32-bit FNV-1a hash matching tools/colab_train_scrape_micro.py.
func FNV1a32(data []byte) uint32 {
	h := fnvOffset32
	for _, b := range data {
		h ^= uint32(b)
		h *= fnvPrime32
	}
	return h
}

func fnv1a32Pair(left, right []byte) uint32 {
	h := fnvOffset32
	for _, b := range left {
		h ^= uint32(b)
		h *= fnvPrime32
	}
	h ^= 0x00
	h *= fnvPrime32
	for _, b := range right {
		h ^= uint32(b)
		h *= fnvPrime32
	}
	return h
}

// ApplyHeadTailWindow keeps strings of <= 192 runes intact and truncates longer
// strings to head(128) + '\u241E' + tail(64), returning the windowed runes and
// their original rune index map (with -1 for the inserted separator).
func ApplyHeadTailWindow(text string) (win []rune, origIdx []int) {
	return applyHeadTailWindowWithLimits(text, masmWindowMax, masmWindowHead, masmWindowTail)
}

func applyHeadTailWindowWithLimits(text string, winMax, winHead, winTail int) (win []rune, origIdx []int) {
	runes := []rune(text)
	n := len(runes)
	if n == 0 {
		return nil, nil
	}
	if n <= winMax {
		origIdx = make([]int, n)
		for i := 0; i < n; i++ {
			origIdx[i] = i
		}
		return runes, origIdx
	}
	outLen := winHead + 1 + winTail
	win = make([]rune, outLen)
	origIdx = make([]int, outLen)
	copy(win[:winHead], runes[:winHead])
	for i := 0; i < winHead; i++ {
		origIdx[i] = i
	}
	win[winHead] = masmSepRune
	origIdx[winHead] = -1
	tailStart := n - winTail
	copy(win[winHead+1:], runes[tailStart:])
	for i := 0; i < winTail; i++ {
		origIdx[winHead+1+i] = tailStart + i
	}
	return win, origIdx
}

func isHan(r rune) bool {
	return (r >= 0x4E00 && r <= 0x9FFF) ||
		(r >= 0x3400 && r <= 0x4DBF) ||
		(r >= 0xF900 && r <= 0xFAFF) ||
		(r >= 0x20000 && r <= 0x2A6DF) ||
		r == 0x3005
}

func isHiragana(r rune) bool {
	return r >= 0x3040 && r <= 0x309F
}

func isKatakana(r rune) bool {
	return (r >= 0x30A0 && r <= 0x30FF) ||
		(r >= 0x31F0 && r <= 0x31FF) ||
		(r >= 0xFF65 && r <= 0xFF9F)
}

func isLatinLetter(r rune) bool {
	return (r >= 0x41 && r <= 0x5A) ||
		(r >= 0x61 && r <= 0x7A) ||
		(r >= 0xFF21 && r <= 0xFF3A) ||
		(r >= 0xFF41 && r <= 0xFF5A)
}

func isDigitChar(r rune) bool {
	return (r >= 0x30 && r <= 0x39) || (r >= 0xFF10 && r <= 0xFF19)
}

func isMicroOpenSq(r rune) bool {
	return r == '[' || r == '【' || r == '［'
}

func isMicroCloseSq(r rune) bool {
	return r == ']' || r == '】' || r == '］'
}

func isMicroOpenPar(r rune) bool {
	return r == '(' || r == '（'
}

func isMicroClosePar(r rune) bool {
	return r == ')' || r == '）'
}

func isMicroOpenAng(r rune) bool {
	return r == '《' || r == '<' || r == '「' || r == '『'
}

func isMicroCloseAng(r rune) bool {
	return r == '》' || r == '>' || r == '」' || r == '』'
}

func isMicroOpenAll(r rune) bool {
	return isMicroOpenSq(r) || isMicroOpenPar(r) || isMicroOpenAng(r) || r == '{'
}

func isMicroCloseAll(r rune) bool {
	return isMicroCloseSq(r) || isMicroClosePar(r) || isMicroCloseAng(r) || r == '}'
}

func isMicroSepChar(r rune) bool {
	switch r {
	case ' ', '\t', '\u3000', '_', '-', '–', '—', '─', '/', '／', '|', '｜',
		'·', '•', '・', '×', '✕', '、', ',', '，', ':', '：', '~', '～',
		'+', '&', ';', '；', '.':
		return true
	default:
		return false
	}
}

func boolFloat32(v bool) float32 {
	if v {
		return 1.0
	}
	return 0.0
}

func silu32(v float32) float32 {
	if v < -88.0 {
		return 0
	}
	return float32(float64(v) / (1.0 + math.Exp(-float64(v))))
}

func ensureIntSlice(s []int, n int) []int {
	if cap(s) < n {
		return make([]int, n)
	}
	return s[:n]
}

func ensureFloat32Slice(s []float32, n int) []float32 {
	if cap(s) < n {
		return make([]float32, n)
	}
	return s[:n]
}

var (
	microBOSBytes = []byte{0x01}
	microEOSBytes = []byte{0x02}
)

func (e *MicroEngine) acquireScratch() *microScratch {
	if v := e.scratchPool.Get(); v != nil {
		return v.(*microScratch)
	}
	return &microScratch{}
}

func (e *MicroEngine) extractHeadAFeaturesInto(win []rune, sc *microScratch) int {
	L := len(win)
	if L == 0 {
		// Match Python extract_head_a_features(text="") which emits a single zero token.
		sc.charIDs = ensureIntSlice(sc.charIDs, 1)
		sc.uniIDs = ensureIntSlice(sc.uniIDs, 1)
		sc.biLIDs = ensureIntSlice(sc.biLIDs, 1)
		sc.biRIDs = ensureIntSlice(sc.biRIDs, 1)
		sc.structF = ensureFloat32Slice(sc.structF, e.dStruct)
		sc.charIDs[0] = 0
		sc.uniIDs[0] = 0
		sc.biLIDs[0] = 0
		sc.biRIDs[0] = 0
		clear(sc.structF)
		return 1
	}

	sc.charIDs = ensureIntSlice(sc.charIDs, L)
	sc.uniIDs = ensureIntSlice(sc.uniIDs, L)
	sc.biLIDs = ensureIntSlice(sc.biLIDs, L)
	sc.biRIDs = ensureIntSlice(sc.biRIDs, L)
	sc.structF = ensureFloat32Slice(sc.structF, L*e.dStruct)
	sc.utf8Off = ensureIntSlice(sc.utf8Off, L)
	sc.utf8Len = ensureIntSlice(sc.utf8Len, L)

	needUTF8 := L * utf8.UTFMax
	if cap(sc.utf8Buf) < needUTF8 {
		sc.utf8Buf = make([]byte, needUTF8)
	} else {
		sc.utf8Buf = sc.utf8Buf[:needUTF8]
	}

	pos := 0
	for t, ch := range win {
		n := utf8.EncodeRune(sc.utf8Buf[pos:], ch)
		sc.utf8Off[t] = pos
		sc.utf8Len[t] = n
		pos += n
	}

	// Pass 1: determine whether any alphanumeric/CJK rune sits outside brackets.
	var hasOutside float32
	dSq, dPar := 0, 0
	for _, ch := range win {
		if isMicroOpenSq(ch) {
			dSq++
			continue
		}
		if isMicroCloseSq(ch) {
			if dSq > 0 {
				dSq--
			}
			continue
		}
		if isMicroOpenPar(ch) {
			dPar++
			continue
		}
		if isMicroClosePar(ch) {
			if dPar > 0 {
				dPar--
			}
			continue
		}
		if dSq == 0 && dPar == 0 && ch != masmSepRune {
			if isHan(ch) || isHiragana(ch) || isKatakana(ch) || isLatinLetter(ch) || isDigitChar(ch) {
				hasOutside = 1.0
				break
			}
		}
	}

	// Pass 2: build char IDs, unigram/bigram FNV-1a hash IDs, and 16-dim structural features.
	dSq = 0
	dPar = 0
	dAng := 0
	sqGroup := 0
	denom := float32(max(1, L-1))
	uniMask := uint32(e.hashBuckets - 1)
	biMask := uniMask
	if e.version >= masmVersionV2 && e.biBuckets > 0 {
		biMask = uint32(e.biBuckets - 1)
	}

	for t, ch := range win {
		sc.charIDs[t] = e.vocabMap[ch] // defaults to 0 (UNK) if absent

		bCur := sc.utf8Buf[sc.utf8Off[t] : sc.utf8Off[t]+sc.utf8Len[t]]
		var bPrev, bNext []byte
		if t > 0 {
			bPrev = sc.utf8Buf[sc.utf8Off[t-1] : sc.utf8Off[t-1]+sc.utf8Len[t-1]]
		} else {
			bPrev = microBOSBytes
		}
		if t+1 < L {
			bNext = sc.utf8Buf[sc.utf8Off[t+1] : sc.utf8Off[t+1]+sc.utf8Len[t+1]]
		} else {
			bNext = microEOSBytes
		}
		sc.uniIDs[t] = int(FNV1a32(bCur) & uniMask)
		sc.biLIDs[t] = int(fnv1a32Pair(bPrev, bCur) & biMask)
		sc.biRIDs[t] = int(fnv1a32Pair(bCur, bNext) & biMask)

		if isMicroOpenSq(ch) {
			if dSq == 0 {
				sqGroup++
			}
			dSq++
		} else if isMicroOpenPar(ch) {
			dPar++
		} else if isMicroOpenAng(ch) {
			dAng++
		}

		sf := sc.structF[t*masmDStruct : (t+1)*masmDStruct]
		sf[0] = float32(t) / denom
		sf[1] = float32(min(dSq, 3)) / 3.0
		sf[2] = float32(min(dPar, 3)) / 3.0
		sf[3] = float32(min(dAng, 2)) / 2.0
		if dSq > 0 {
			sf[4] = float32(min(sqGroup, 8)) / 8.0
		} else {
			sf[4] = 0
		}
		sf[5] = boolFloat32(isMicroOpenAll(ch))
		sf[6] = boolFloat32(isMicroCloseAll(ch))
		sf[7] = boolFloat32(isMicroSepChar(ch))
		sf[8] = boolFloat32(isHan(ch))
		sf[9] = boolFloat32(isHiragana(ch))
		sf[10] = boolFloat32(isKatakana(ch))
		sf[11] = boolFloat32(isLatinLetter(ch))
		sf[12] = boolFloat32(isDigitChar(ch))
		sf[13] = boolFloat32(dSq == 0 && dPar == 0)
		if e.version >= masmVersionV2 {
			sf[14] = boolFloat32(isFancyConfusablePunct(ch))
		} else {
			sf[14] = boolFloat32(dSq > 0 && dPar > 0)
		}
		sf[15] = hasOutside

		if isMicroCloseSq(ch) {
			if dSq > 0 {
				dSq--
			}
		} else if isMicroClosePar(ch) {
			if dPar > 0 {
				dPar--
			}
		} else if isMicroCloseAng(ch) {
			if dAng > 0 {
				dAng--
			}
		}
	}

	return L
}

// InferHeadARaw runs Head A (FilenameMicroTCN + Viterbi CRF decoding) on text
// and returns flat emission logits of shape [L * MicroNumTags] and the Viterbi
// tag path of length L.
func (e *MicroEngine) InferHeadARaw(text string) (emissions []float32, tags []int) {
	if e == nil {
		return nil, nil
	}
	win, _ := applyHeadTailWindowWithLimits(text, e.windowMax, e.windowHead, e.windowTail)
	return e.inferHeadAWindow(win)
}

func (e *MicroEngine) inferHeadAWindow(win []rune) ([]float32, []int) {
	if e.version >= masmVersionV2 {
		return e.inferHeadAV2Window(win)
	}
	sc := e.acquireScratch()
	defer e.scratchPool.Put(sc)

	L := e.extractHeadAFeaturesInto(win, sc)
	c := e.channels
	dIn := e.dIn
	dChar := e.dChar
	dHash := e.dHash
	dStruct := e.dStruct
	kSize := e.kernelSize
	half := kSize / 2
	nt := e.numTags

	sc.xIn = ensureFloat32Slice(sc.xIn, L*dIn)
	sc.bufA = ensureFloat32Slice(sc.bufA, L*c)
	sc.bufB = ensureFloat32Slice(sc.bufB, L*c)
	sc.bufH = ensureFloat32Slice(sc.bufH, L*c)

	// 1. Input embeddings + structural features: [L, dIn]
	for t := 0; t < L; t++ {
		dst := sc.xIn[t*dIn : (t+1)*dIn]
		cOff := sc.charIDs[t] * dChar
		copy(dst[:dChar], e.eChar[cOff:cOff+dChar])

		uOff := sc.uniIDs[t] * dHash
		blOff := sc.biLIDs[t] * dHash
		brOff := sc.biRIDs[t] * dHash
		hDst := dst[dChar : dChar+dHash]
		for i := 0; i < dHash; i++ {
			hDst[i] = e.eUni[uOff+i] + 0.5*(e.eBi[blOff+i]+e.eBi[brOff+i])
		}
		sOff := t * dStruct
		copy(dst[dChar+dHash:], sc.structF[sOff:sOff+dStruct])
	}

	// 2. Stem 1x1 conv + SiLU: [L, C]
	xCur := sc.bufA
	xNext := sc.bufB
	for t := 0; t < L; t++ {
		inRow := sc.xIn[t*dIn : (t+1)*dIn]
		outRow := xCur[t*c : (t+1)*c]
		for ch := 0; ch < c; ch++ {
			wRow := e.stemW[ch*dIn : (ch+1)*dIn]
			outRow[ch] = silu32(e.stemB[ch] + dot32(inRow, wRow))
		}
	}

	// 3. Residual depthwise-separable dilated 1D TCN blocks
	hBuf := sc.bufH
	for bIdx := range e.blocks {
		blk := &e.blocks[bIdx]
		dil := e.dilations[bIdx]

		// Depthwise 1D conv + SiLU (contiguous [k][ch] layout)
		for t := 0; t < L; t++ {
			hRow := hBuf[t*c : (t+1)*c]
			copy(hRow, blk.dwB)
			for k := 0; k < kSize; k++ {
				srcT := t + (k-half)*dil
				if srcT < 0 || srcT >= L {
					continue
				}
				srcRow := xCur[srcT*c : (srcT+1)*c]
				kwRow := blk.dwWT[k*c : (k+1)*c]
				_ = hRow[c-1]
				_ = srcRow[c-1]
				_ = kwRow[c-1]
				for ch := 0; ch < c; ch++ {
					hRow[ch] += srcRow[ch] * kwRow[ch]
				}
			}
			for ch := 0; ch < c; ch++ {
				hRow[ch] = silu32(hRow[ch])
			}
		}

		// Pointwise 1x1 conv + residual + SiLU
		for t := 0; t < L; t++ {
			hRow := hBuf[t*c : (t+1)*c]
			xRow := xCur[t*c : (t+1)*c]
			outRow := xNext[t*c : (t+1)*c]
			for ch := 0; ch < c; ch++ {
				wRow := blk.pwW[ch*c : (ch+1)*c]
				outRow[ch] = silu32(xRow[ch] + blk.pwB[ch] + dot32(hRow, wRow))
			}
		}
		xCur, xNext = xNext, xCur
	}

	// 4. Classifier linear projection: [L, numTags]
	emissions := make([]float32, L*nt)
	for t := 0; t < L; t++ {
		xRow := xCur[t*c : (t+1)*c]
		eRow := emissions[t*nt : (t+1)*nt]
		for tag := 0; tag < nt; tag++ {
			wRow := e.clsW[tag*c : (tag+1)*c]
			eRow[tag] = e.clsB[tag] + dot32(xRow, wRow)
		}
	}

	// 5. Exact linear-chain CRF Viterbi decoding
	tags := e.viterbiDecode(emissions, L, sc)
	return emissions, tags
}

func (e *MicroEngine) viterbiDecode(emissions []float32, L int, sc *microScratch) []int {
	nt := e.numTags
	sc.dp = ensureFloat32Slice(sc.dp, nt)
	sc.nextDP = ensureFloat32Slice(sc.nextDP, nt)
	sc.back = ensureIntSlice(sc.back, L*nt)

	dp := sc.dp
	nextDP := sc.nextDP
	back := sc.back

	for j := 0; j < nt; j++ {
		dp[j] = e.crfStart[j] + emissions[j]
	}

	for t := 1; t < L; t++ {
		eRow := emissions[t*nt : (t+1)*nt]
		bRow := back[t*nt : (t+1)*nt]
		for curr := 0; curr < nt; curr++ {
			bestPrev := 0
			bestScore := dp[0] + e.crfTrans[0*nt+curr]
			for prev := 1; prev < nt; prev++ {
				score := dp[prev] + e.crfTrans[prev*nt+curr]
				if score > bestScore {
					bestScore = score
					bestPrev = prev
				}
			}
			nextDP[curr] = bestScore + eRow[curr]
			bRow[curr] = bestPrev
		}
		dp, nextDP = nextDP, dp
	}

	bestLast := 0
	bestTotal := dp[0] + e.crfEnd[0]
	for j := 1; j < nt; j++ {
		if total := dp[j] + e.crfEnd[j]; total > bestTotal {
			bestTotal = total
			bestLast = j
		}
	}

	path := make([]int, L)
	path[L-1] = bestLast
	for t := L - 1; t > 0; t-- {
		path[t-1] = back[t*nt+path[t]]
	}
	return path
}

type microSpanKind int

const (
	spanKindNone microSpanKind = iota
	spanKindTitle
	spanKindAlt
	spanKindAuthor
	spanKindPubCircle
	spanKindParodyIssue
	spanKindEdition
)

// ParseFilename runs Head A on text (using head+tail windowing) and decodes the
// predicted BIO/span sequence into deduplicated clean fields.
func (e *MicroEngine) ParseFilename(text string) MicroParseResult {
	if e == nil {
		return MicroParseResult{}
	}
	text = cjk.CanonicalizeUnicode(text)
	win, _ := applyHeadTailWindowWithLimits(text, e.windowMax, e.windowHead, e.windowTail)
	if len(win) == 0 {
		return MicroParseResult{}
	}
	_, tags := e.inferHeadAWindow(win)
	res := MicroParseResult{
		WindowRunes: win,
		Tags:        tags,
	}

	activeKind := spanKindNone
	spanStart := 0

	flush := func(end int) {
		if activeKind == spanKindNone || end <= spanStart {
			activeKind = spanKindNone
			return
		}
		seg := strings.TrimSpace(string(win[spanStart:end]))
		kind := activeKind
		activeKind = spanKindNone
		if seg == "" {
			return
		}
		switch kind {
		case spanKindTitle:
			res.Titles = appendUniqueText(res.Titles, seg)
		case spanKindAlt:
			res.AltTitles = appendUniqueText(res.AltTitles, seg)
		case spanKindAuthor:
			if hasUnbalancedOrCrossingBrackets(seg) {
				return
			}
			for _, a := range splitMicroAuthorSpan(seg) {
				res.Authors = appendUniqueText(res.Authors, a)
			}
		case spanKindPubCircle:
			res.Publishers = appendUniqueText(res.Publishers, seg)
		case spanKindParodyIssue:
			res.Parodies = appendUniqueText(res.Parodies, seg)
		case spanKindEdition:
			res.Editions = appendUniqueText(res.Editions, seg)
		}
	}

	for i, ch := range win {
		// Always break any open span at the synthetic head+tail record separator.
		if ch == masmSepRune {
			flush(i)
			continue
		}
		tag := MicroTagO
		if i < len(tags) {
			tag = tags[i]
		}
		switch tag {
		case MicroTagBTitle:
			flush(i)
			activeKind = spanKindTitle
			spanStart = i
		case MicroTagITitle:
			if activeKind != spanKindTitle {
				flush(i)
				activeKind = spanKindTitle
				spanStart = i
			}
		case MicroTagBAlt:
			flush(i)
			activeKind = spanKindAlt
			spanStart = i
		case MicroTagIAlt:
			if activeKind != spanKindAlt {
				flush(i)
				activeKind = spanKindAlt
				spanStart = i
			}
		case MicroTagBAuthor:
			flush(i)
			activeKind = spanKindAuthor
			spanStart = i
		case MicroTagIAuthor:
			if activeKind != spanKindAuthor {
				flush(i)
				activeKind = spanKindAuthor
				spanStart = i
			}
		case MicroTagPubCircle:
			if activeKind != spanKindPubCircle {
				flush(i)
				activeKind = spanKindPubCircle
				spanStart = i
			}
		case MicroTagParodyIssue:
			if activeKind != spanKindParodyIssue {
				flush(i)
				activeKind = spanKindParodyIssue
				spanStart = i
			}
		case MicroTagEditionVolMedia:
			if activeKind != spanKindEdition {
				flush(i)
				activeKind = spanKindEdition
				spanStart = i
			}
		default:
			flush(i)
		}
	}
	flush(len(win))
	return res
}

func splitMicroAuthorSpan(span string) []string {
	s := strings.TrimSpace(span)
	if s == "" {
		return nil
	}
	for _, prefix := range []string{
		"原作:", "原作：", "作画:", "作画：", "作畫:", "作畫：",
		"作者:", "作者：", "漫画:", "漫画：", "漫畫:", "漫畫：",
		"脚本:", "脚本：", "腳本:", "腳本：", "著:", "著：",
		"故事:", "故事：", "绘:", "绘：", "繪:", "繪：",
	} {
		s = strings.ReplaceAll(s, prefix, " / ")
	}
	return splitAuthorsToken(s)
}

// ScoreHeadB runs the calibrated pairwise MLP (32 -> 64 SiLU -> 32 SiLU -> 1)
// and applies Platt temperature scaling with logit/T clamped to [-40, 40].
func (e *MicroEngine) ScoreHeadB(features [32]float32) (logit float32, prob float64) {
	if e == nil {
		return 0, 0.5
	}
	var h1 [masmHeadBH1]float32
	for o := 0; o < masmHeadBH1; o++ {
		wRow := e.hbL1W[o*masmHeadBDim : (o+1)*masmHeadBDim]
		sum := e.hbL1B[o]
		for i := 0; i < masmHeadBDim; i++ {
			sum += features[i] * wRow[i]
		}
		h1[o] = silu32(sum)
	}

	var h2 [masmHeadBH2]float32
	for o := 0; o < masmHeadBH2; o++ {
		wRow := e.hbL2W[o*masmHeadBH1 : (o+1)*masmHeadBH1]
		sum := e.hbL2B[o]
		for i := 0; i < masmHeadBH1; i++ {
			sum += h1[i] * wRow[i]
		}
		h2[o] = silu32(sum)
	}

	sum := e.hbL3B[0]
	for i := 0; i < masmHeadBH2; i++ {
		sum += h2[i] * e.hbL3W[i]
	}
	logit = sum

	scaled := float64(logit) / float64(e.headBTemp)
	if scaled < -40.0 {
		scaled = -40.0
	} else if scaled > 40.0 {
		scaled = 40.0
	}
	prob = 1.0 / (1.0 + math.Exp(-scaled))
	return logit, prob
}

func dot32(a, b []float32) float32 {
	n := len(a)
	if n == 0 {
		return 0
	}
	_ = a[n-1]
	_ = b[n-1]
	var s0, s1, s2, s3 float32
	i := 0
	for ; i+7 < n; i += 8 {
		s0 += a[i]*b[i] + a[i+4]*b[i+4]
		s1 += a[i+1]*b[i+1] + a[i+5]*b[i+5]
		s2 += a[i+2]*b[i+2] + a[i+6]*b[i+6]
		s3 += a[i+3]*b[i+3] + a[i+7]*b[i+7]
	}
	sum := (s0 + s1) + (s2 + s3)
	for ; i < n; i++ {
		sum += a[i] * b[i]
	}
	return sum
}
