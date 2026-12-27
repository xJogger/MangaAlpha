package bangumi

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"strings"
	"unicode/utf8"
)

const (
	masmVersionV2    = 2
	masmV2HeaderSize = 96

	masmV2StructDim    = 40
	masmV2CEInteractD  = 24 // 16 Stream-1 lexical stats + 8 Stream-2 phonetic stats
	masmV2CEFuseH1     = 48
	masmV2CEFuseH2     = 24
	masmV2CEPhonEmbDim = 24
	masmV2CEMaxQLen    = 48
	masmV2CEMaxCLen    = 64
	masmV2CEMaxPhonLen = 64

	masmV2FlagGlobalCtx    uint32 = 1 << 0
	masmV2FlagCrossEncoder uint32 = 1 << 1

	masmMaxBiBuckets = 131072
)

type microV2TCNBlock struct {
	dwWT []float32 // [k * C]
	dwB  []float32 // [C]
	pwWQ []int8    // [2*C * cStride]
	pwWS []float32 // [2*C]
	pwB  []float32 // [2*C]
}

type microV2CrossEncoder struct {
	charC     int // e.g. 64
	phonC     int // e.g. 48
	phonVocab int // 48

	// Stream 1: 2-layer k=3 1D Conv over shared eChar/eUni (d_char=24 -> charC -> charC)
	s1L1Stride int
	s1L1WQ     []int8    // [charC * s1L1Stride]
	s1L1WS     []float32 // [charC]
	s1L1B      []float32 // [charC]
	s1L2Stride int
	s1L2WQ     []int8    // [charC * s1L2Stride]
	s1L2WS     []float32 // [charC]
	s1L2B      []float32 // [charC]

	// Stream 2: Phonetic embedding + 2-layer k=3 1D Conv (24 -> phonC -> phonC)
	phonEmb    []float32 // [phonVocab * 24]
	s2L1Stride int
	s2L1WQ     []int8    // [phonC * s2L1Stride]
	s2L1WS     []float32 // [phonC]
	s2L1B      []float32 // [phonC]
	s2L2Stride int
	s2L2WQ     []int8    // [phonC * s2L2Stride]
	s2L2WS     []float32 // [phonC]
	s2L2B      []float32 // [phonC]

	// Fusion MLP: 24 -> 48 SiLU -> 24 SiLU -> 3 (crossDelta, unalignedTailRaw, oodPriorRaw)
	fuseL1W []float32 // [48 * 24]
	fuseL1B []float32 // [48]
	fuseL2W []float32 // [24 * 48]
	fuseL2B []float32 // [24]
	fuseL3W []float32 // [3 * 24]
	fuseL3B []float32 // [3]
}

type cePhonStream struct {
	emb    []float32
	mean   []float32
	seqLen int
}

// CrossEncoderQueryCache holds the pre-encoded Stream 1 & Stream 2 representations
// of a query title so evaluating Top-16 candidates computes the query encoder ONCE.
type CrossEncoderQueryCache struct {
	charEmb   []float32 // [qCharLen * charC] (L2-normalized rows)
	charEmbQ  []int8    // [qCharLen * charC] (quantized for fast SSSE3/AVX2 dot)
	charScale []float32 // [qCharLen]
	charMean  []float32 // [charC] (L2-normalized)
	charMax   []float32 // [charC] (L2-normalized)
	qCharLen  int

	phonEmbMand   []float32 // [qPhonLenM * phonC]
	phonEmbCant   []float32 // [qPhonLenC * phonC] (nil if identical to Mand)
	phonMeanMand  []float32
	phonMeanCant  []float32
	qPhonLenMand  int
	qPhonLenCant  int
	hasCantDiffer bool
	phonExtra     []cePhonStream // additional distinct reading streams (JP-On / JP-Kun under PHON v3)
}

// CrossEncoderScore holds the orthogonal outputs of MASM-CE v2 on one (Query, Candidate) pair.
type CrossEncoderScore struct {
	CrossLexPhonDelta float64
	UnalignedTailPen  float64 // >= 0
	OODPriorPen       float64 // >= 0
	FusedLogit        float64
	Prob              float64
	InteractStats     [masmV2CEInteractD]float32
}

func roundUp16(n int) int {
	return (n + 15) &^ 15
}

func sigmoid32(v float32) float32 {
	if v < -40.0 {
		return 0
	}
	if v > 40.0 {
		return 1
	}
	return float32(1.0 / (1.0 + math.Exp(-float64(v))))
}

func softplus64(v float64) float64 {
	if v > 30.0 {
		return v
	}
	if v < -30.0 {
		return math.Exp(v)
	}
	return math.Log1p(math.Exp(v))
}

// Version returns the loaded MASM binary version (1, 2, or 3).
func (e *MicroEngine) Version() int {
	if e == nil {
		return 0
	}
	return e.version
}

// HasCrossEncoder reports whether the loaded engine includes MASM-CE (v2/v3).
func (e *MicroEngine) HasCrossEncoder() bool {
	return e != nil && e.version >= masmVersionV2 && e.v2CE != nil
}

// CETemperature returns the calibrated MASM-CE fusion temperature (0 for v1).
func (e *MicroEngine) CETemperature() float32 {
	if e == nil || e.version < masmVersionV2 {
		return 0
	}
	return e.ceTemp
}

func loadMicroEngineV2(data []byte, actualCRC uint32) (*MicroEngine, error) {
	if len(data) < masmV2HeaderSize+4 {
		return nil, fmt.Errorf("masm v2: payload too short (%d bytes)", len(data))
	}
	eng, off, err := loadMicroEngineV2Core(data, masmVersionV2, masmV2HeaderSize, 0, false, actualCRC)
	if err != nil {
		return nil, err
	}
	if off != len(data)-4 {
		return nil, errors.New("masm v2: internal parser offset mismatch")
	}
	return eng, nil
}

func loadMicroEngineV2Core(
	data []byte,
	version int,
	headerSize int,
	extraTailBytes int64,
	rejectMinus128 bool,
	actualCRC uint32,
) (*MicroEngine, int, error) {
	if len(data) < headerSize+4 {
		return nil, 0, fmt.Errorf("masm v%d: payload too short (%d bytes)", version, len(data))
	}
	readU32At := func(off int) uint32 {
		return binary.LittleEndian.Uint32(data[off : off+4])
	}
	channels := readU32At(8)
	numBlocks := readU32At(12)
	kernelSize := readU32At(16)
	windowMax := readU32At(20)
	windowHead := readU32At(24)
	windowTail := readU32At(28)
	vocabSize := readU32At(32)
	uniBuckets := readU32At(36)
	biBuckets := readU32At(40)
	dChar := readU32At(44)
	dBi := readU32At(48)
	dStruct := readU32At(52)
	numTags := readU32At(56)
	structDim := readU32At(60)
	ceCharC := readU32At(64)
	cePhonC := readU32At(68)
	cePhonVocab := readU32At(72)
	headBTemp := math.Float32frombits(readU32At(76))
	ceTemp := math.Float32frombits(readU32At(80))
	ceOODBias := math.Float32frombits(readU32At(84))
	ceTailScale := math.Float32frombits(readU32At(88))
	flags := readU32At(92)

	if channels == 0 || channels > masmMaxChannels {
		return nil, 0, fmt.Errorf("masm v%d: invalid channels %d", version, channels)
	}
	if numBlocks == 0 || numBlocks > masmMaxBlocks {
		return nil, 0, fmt.Errorf("masm v%d: invalid num_blocks %d", version, numBlocks)
	}
	if kernelSize == 0 || kernelSize > masmMaxKernelSize || kernelSize%2 == 0 {
		return nil, 0, fmt.Errorf("masm v%d: invalid kernel_size %d", version, kernelSize)
	}
	if windowMax == 0 || windowMax > masmMaxWindow || windowHead == 0 || windowTail == 0 || windowHead+windowTail > windowMax {
		return nil, 0, fmt.Errorf("masm v%d: invalid window max=%d head=%d tail=%d", version, windowMax, windowHead, windowTail)
	}
	if vocabSize == 0 || vocabSize > masmMaxVocabSize {
		return nil, 0, fmt.Errorf("masm v%d: invalid vocab_size %d", version, vocabSize)
	}
	if uniBuckets == 0 || uniBuckets > masmMaxHashBuckets || (uniBuckets&(uniBuckets-1)) != 0 {
		return nil, 0, fmt.Errorf("masm v%d: invalid uni_buckets %d", version, uniBuckets)
	}
	if biBuckets == 0 || biBuckets > masmMaxBiBuckets || (biBuckets&(biBuckets-1)) != 0 {
		return nil, 0, fmt.Errorf("masm v%d: invalid bi_buckets %d", version, biBuckets)
	}
	if dChar == 0 || dChar > masmMaxEmbDim || dBi == 0 || dBi > masmMaxEmbDim {
		return nil, 0, fmt.Errorf("masm v%d: invalid dims d_char=%d d_bi=%d", version, dChar, dBi)
	}
	if dStruct != masmDStruct || numTags != MicroNumTags || structDim != masmV2StructDim {
		return nil, 0, fmt.Errorf("masm v%d: unsupported d_struct=%d num_tags=%d struct_dim=%d", version, dStruct, numTags, structDim)
	}
	if math.IsNaN(float64(headBTemp)) || math.IsInf(float64(headBTemp), 0) || headBTemp <= 0 {
		return nil, 0, fmt.Errorf("masm v%d: invalid head_b_temp %v", version, headBTemp)
	}
	hasGlobalCtx := (flags & masmV2FlagGlobalCtx) != 0
	hasCE := (flags & masmV2FlagCrossEncoder) != 0
	if hasCE {
		if ceCharC == 0 || ceCharC > masmMaxChannels || cePhonC == 0 || cePhonC > masmMaxChannels || cePhonVocab != PhonVocabSize {
			return nil, 0, fmt.Errorf("masm v%d: invalid CE dims charC=%d phonC=%d phonVocab=%d", version, ceCharC, cePhonC, cePhonVocab)
		}
		if math.IsNaN(float64(ceTemp)) || math.IsInf(float64(ceTemp), 0) || ceTemp <= 0 {
			return nil, 0, fmt.Errorf("masm v%d: invalid ce_temp %v", version, ceTemp)
		}
		if math.IsNaN(float64(ceOODBias)) || math.IsInf(float64(ceOODBias), 0) ||
			math.IsNaN(float64(ceTailScale)) || math.IsInf(float64(ceTailScale), 0) || ceTailScale < 0 {
			return nil, 0, fmt.Errorf("masm v%d: invalid ce_ood_bias=%v ce_tail_scale=%v", version, ceOODBias, ceTailScale)
		}
	}

	c64 := int64(channels)
	b64 := int64(numBlocks)
	k64 := int64(kernelSize)
	v64 := int64(vocabSize)
	u64 := int64(uniBuckets)
	bi64 := int64(biBuckets)
	dc64 := int64(dChar)
	db64 := int64(dBi)
	ds64 := int64(dStruct)
	dIn64 := dc64 + db64 + ds64
	t64 := int64(numTags)
	sd64 := int64(structDim)

	expected := int64(headerSize) +
		b64*4 + // dilations
		v64*4 + // vocab
		v64*dc64 + v64*2 + // eCharQ + eCharS(f16)
		u64*dc64 + u64*2 + // eUniQ + eUniS(f16)
		bi64*db64 + bi64*2 + // eBiQ + eBiS(f16)
		c64*dIn64 + c64*4 + c64*4 + // stemWQ + stemWS + stemB
		b64*(c64*k64*2+c64*4+2*c64*c64+2*c64*4+2*c64*4) + // gated TCN blocks
		t64*c64*2 + t64*4 + // clsW(f16) + clsB(f32)
		t64*4 + t64*4 + t64*t64*4 + // CRF
		masmHeadBH1*sd64*4 + masmHeadBH1*4 + // hbL1
		masmHeadBH2*masmHeadBH1*4 + masmHeadBH2*4 + // hbL2
		2*masmHeadBH2*4 + 2*4 + // hbL3 (2 outputs: structLogit, compatRaw)
		extraTailBytes +
		4 // CRC32
	if hasGlobalCtx {
		expected += c64*(2*c64) + c64*4 + c64*4
	}
	if hasCE {
		c1 := int64(ceCharC)
		c2 := int64(cePhonC)
		pv := int64(cePhonVocab)
		pe := int64(masmV2CEPhonEmbDim)
		expected += c1*(3*dc64) + c1*4 + c1*4 + // s1L1
			c1*(3*c1) + c1*4 + c1*4 + // s1L2
			pv*pe*2 + // phonEmb(f16)
			c2*(3*pe) + c2*4 + c2*4 + // s2L1
			c2*(3*c2) + c2*4 + c2*4 + // s2L2
			masmV2CEFuseH1*masmV2CEInteractD*4 + masmV2CEFuseH1*4 +
			masmV2CEFuseH2*masmV2CEFuseH1*4 + masmV2CEFuseH2*4 +
			3*masmV2CEFuseH2*4 + 3*4
	}
	if int64(len(data)) != expected {
		return nil, 0, fmt.Errorf("masm v%d: size mismatch got=%d want=%d", version, len(data), expected)
	}

	off := headerSize
	var tensorErr error
	readU32Slice := func(n int) []uint32 {
		out := make([]uint32, n)
		for i := 0; i < n; i++ {
			out[i] = binary.LittleEndian.Uint32(data[off : off+4])
			off += 4
		}
		return out
	}
	readI8Slice := func(name string, n int) []int8 {
		if tensorErr != nil {
			return nil
		}
		out := make([]int8, n)
		for i := 0; i < n; i++ {
			v := int8(data[off])
			if v == -128 {
				if rejectMinus128 {
					tensorErr = fmt.Errorf("masm v%d: forbidden int8(-128) weight in %s[%d]", version, name, i)
					return nil
				}
				v = -127
			}
			out[i] = v
			off++
		}
		return out
	}
	readI8PaddedMatrix := func(name string, rows, cols int) ([]int8, int) {
		if tensorErr != nil {
			return nil, 0
		}
		stride := roundUp16(cols)
		out := make([]int8, rows*stride)
		for r := 0; r < rows; r++ {
			dst := out[r*stride : r*stride+cols]
			for c := 0; c < cols; c++ {
				v := int8(data[off])
				if v == -128 {
					if rejectMinus128 {
						tensorErr = fmt.Errorf("masm v%d: forbidden int8(-128) weight in %s[%d,%d]", version, name, r, c)
						return nil, 0
					}
					v = -127
				}
				dst[c] = v
				off++
			}
		}
		return out, stride
	}
	readF16AsF32 := func(name string, n int, nonNegative bool) []float32 {
		if tensorErr != nil {
			return nil
		}
		out := make([]float32, n)
		for i := 0; i < n; i++ {
			v := float16ToFloat32(binary.LittleEndian.Uint16(data[off : off+2]))
			if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
				tensorErr = fmt.Errorf("masm v%d: non-finite f16 value in %s[%d]", version, name, i)
				return nil
			}
			if nonNegative && v < 0 {
				tensorErr = fmt.Errorf("masm v%d: negative scale in %s[%d]: %v", version, name, i, v)
				return nil
			}
			out[i] = v
			off += 2
		}
		return out
	}
	readF32Slice := func(name string, n int, nonNegative bool) []float32 {
		if tensorErr != nil {
			return nil
		}
		out := make([]float32, n)
		for i := 0; i < n; i++ {
			v := math.Float32frombits(binary.LittleEndian.Uint32(data[off : off+4]))
			if math.IsNaN(float64(v)) || math.IsInf(float64(v), 0) {
				tensorErr = fmt.Errorf("masm v%d: non-finite f32 value in %s[%d]", version, name, i)
				return nil
			}
			if nonNegative && v < 0 {
				tensorErr = fmt.Errorf("masm v%d: negative scale in %s[%d]: %v", version, name, i, v)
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
			return nil, 0, fmt.Errorf("masm v%d: invalid dilation[%d]=%d", version, i, d)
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
		version:     version,
		crc32:       actualCRC,
		channels:    c,
		numBlocks:   nb,
		kernelSize:  ks,
		windowMax:   int(windowMax),
		windowHead:  int(windowHead),
		windowTail:  int(windowTail),
		vocabSize:   int(vocabSize),
		hashBuckets: int(uniBuckets),
		biBuckets:   int(biBuckets),
		dChar:       int(dChar),
		dHash:       int(dBi),
		dStruct:     int(dStruct),
		dIn:         dIn,
		numTags:     nt,
		headBDim:    int(structDim),
		headBTemp:   headBTemp,
		ceTemp:      ceTemp,
		ceOODBias:   ceOODBias,
		ceTailScale: ceTailScale,
		dilations:   dilations,
		vocabMap:    vocabMap,
	}

	eng.v2ECharQ = readI8Slice("v2ECharQ", int(vocabSize)*int(dChar))
	eng.v2ECharS = readF16AsF32("v2ECharS", int(vocabSize), true)
	eng.v2EUniQ = readI8Slice("v2EUniQ", int(uniBuckets)*int(dChar))
	eng.v2EUniS = readF16AsF32("v2EUniS", int(uniBuckets), true)
	eng.v2EBiQ = readI8Slice("v2EBiQ", int(biBuckets)*int(dBi))
	eng.v2EBiS = readF16AsF32("v2EBiS", int(biBuckets), true)

	eng.v2StemWQ, eng.v2StemStride = readI8PaddedMatrix("v2StemWQ", c, dIn)
	eng.v2StemWS = readF32Slice("v2StemWS", c, true)
	eng.stemB = readF32Slice("stemB", c, false)

	eng.v2CStride = roundUp16(c)
	eng.v2Blocks = make([]microV2TCNBlock, nb)
	for i := 0; i < nb; i++ {
		dwW := readF16AsF32("v2Block.dwW", c*ks, false)
		if tensorErr != nil {
			return nil, 0, tensorErr
		}
		dwWT := make([]float32, ks*c)
		for ch := 0; ch < c; ch++ {
			for k := 0; k < ks; k++ {
				dwWT[k*c+ch] = dwW[ch*ks+k]
			}
		}
		dwB := readF32Slice("v2Block.dwB", c, false)
		pwWQ, _ := readI8PaddedMatrix("v2Block.pwWQ", 2*c, c)
		pwWS := readF32Slice("v2Block.pwWS", 2*c, true)
		pwB := readF32Slice("v2Block.pwB", 2*c, false)
		eng.v2Blocks[i] = microV2TCNBlock{
			dwWT: dwWT,
			dwB:  dwB,
			pwWQ: pwWQ,
			pwWS: pwWS,
			pwB:  pwB,
		}
	}
	if hasGlobalCtx {
		eng.v2HasGlobalCtx = true
		eng.v2GCtxWQ, eng.v2GCtxStride = readI8PaddedMatrix("v2GCtxWQ", c, 2*c)
		eng.v2GCtxWS = readF32Slice("v2GCtxWS", c, true)
		eng.v2GCtxB = readF32Slice("v2GCtxB", c, false)
	}

	eng.clsW = readF16AsF32("clsW", nt*c, false)
	eng.clsB = readF32Slice("clsB", nt, false)
	eng.crfStart = readF32Slice("crfStart", nt, false)
	eng.crfEnd = readF32Slice("crfEnd", nt, false)
	eng.crfTrans = readF32Slice("crfTrans", nt*nt, false)

	eng.hbL1W = readF32Slice("hbL1W", masmHeadBH1*int(structDim), false)
	eng.hbL1B = readF32Slice("hbL1B", masmHeadBH1, false)
	eng.hbL2W = readF32Slice("hbL2W", masmHeadBH2*masmHeadBH1, false)
	eng.hbL2B = readF32Slice("hbL2B", masmHeadBH2, false)
	eng.hbL3W = readF32Slice("hbL3W", 2*masmHeadBH2, false)
	eng.hbL3B = readF32Slice("hbL3B", 2, false)

	if hasCE {
		c1 := int(ceCharC)
		c2 := int(cePhonC)
		pv := int(cePhonVocab)
		ce := &microV2CrossEncoder{
			charC:     c1,
			phonC:     c2,
			phonVocab: pv,
		}
		ce.s1L1WQ, ce.s1L1Stride = readI8PaddedMatrix("ce.s1L1WQ", c1, 3*int(dChar))
		ce.s1L1WS = readF32Slice("ce.s1L1WS", c1, true)
		ce.s1L1B = readF32Slice("ce.s1L1B", c1, false)
		ce.s1L2WQ, ce.s1L2Stride = readI8PaddedMatrix("ce.s1L2WQ", c1, 3*c1)
		ce.s1L2WS = readF32Slice("ce.s1L2WS", c1, true)
		ce.s1L2B = readF32Slice("ce.s1L2B", c1, false)

		ce.phonEmb = readF16AsF32("ce.phonEmb", pv*masmV2CEPhonEmbDim, false)
		ce.s2L1WQ, ce.s2L1Stride = readI8PaddedMatrix("ce.s2L1WQ", c2, 3*masmV2CEPhonEmbDim)
		ce.s2L1WS = readF32Slice("ce.s2L1WS", c2, true)
		ce.s2L1B = readF32Slice("ce.s2L1B", c2, false)
		ce.s2L2WQ, ce.s2L2Stride = readI8PaddedMatrix("ce.s2L2WQ", c2, 3*c2)
		ce.s2L2WS = readF32Slice("ce.s2L2WS", c2, true)
		ce.s2L2B = readF32Slice("ce.s2L2B", c2, false)

		ce.fuseL1W = readF32Slice("ce.fuseL1W", masmV2CEFuseH1*masmV2CEInteractD, false)
		ce.fuseL1B = readF32Slice("ce.fuseL1B", masmV2CEFuseH1, false)
		ce.fuseL2W = readF32Slice("ce.fuseL2W", masmV2CEFuseH2*masmV2CEFuseH1, false)
		ce.fuseL2B = readF32Slice("ce.fuseL2B", masmV2CEFuseH2, false)
		ce.fuseL3W = readF32Slice("ce.fuseL3W", 3*masmV2CEFuseH2, false)
		ce.fuseL3B = readF32Slice("ce.fuseL3B", 3, false)
		eng.v2CE = ce
	}

	if tensorErr != nil {
		return nil, 0, tensorErr
	}
	return eng, off, nil
}

func (e *MicroEngine) lookupV2CharEmb(ch rune, dst []float32) {
	dc := e.dChar
	if cid := e.vocabMap[ch]; cid > 0 {
		s := e.v2ECharS[cid]
		row := e.v2ECharQ[cid*dc : (cid+1)*dc]
		for i := 0; i < dc; i++ {
			dst[i] = float32(row[i]) * s
		}
		return
	}
	var buf [utf8.UTFMax]byte
	n := utf8.EncodeRune(buf[:], ch)
	uid := int(FNV1a32(buf[:n]) & uint32(e.hashBuckets-1))
	s := e.v2EUniS[uid]
	row := e.v2EUniQ[uid*dc : (uid+1)*dc]
	for i := 0; i < dc; i++ {
		dst[i] = float32(row[i]) * s
	}
}

func (e *MicroEngine) inferHeadAV2Window(win []rune) ([]float32, []int) {
	sc := e.acquireScratch()
	defer e.scratchPool.Put(sc)

	L := e.extractHeadAFeaturesInto(win, sc)
	c := e.channels
	dIn := e.dIn
	dChar := e.dChar
	dBi := e.dHash
	dStruct := e.dStruct
	kSize := e.kernelSize
	half := kSize / 2
	nt := e.numTags

	sc.xIn = ensureFloat32Slice(sc.xIn, L*dIn)
	sc.bufA = ensureFloat32Slice(sc.bufA, L*c)
	sc.bufB = ensureFloat32Slice(sc.bufB, L*c)
	sc.bufH = ensureFloat32Slice(sc.bufH, L*c)
	qMax := max(e.v2StemStride, max(e.v2CStride, e.v2GCtxStride))
	if e.v3GateScan != nil && e.v3GateScan.mergeStride > qMax {
		qMax = e.v3GateScan.mergeStride
	}
	sc.qRow = ensureInt8Slice(sc.qRow, qMax)
	sc.pwOut = ensureFloat32Slice(sc.pwOut, 2*c)

	// 1. Dequantize sparse char (exact 16K + 2K fallback) + 64K bigram + 16-dim struct features
	for t := 0; t < L; t++ {
		dst := sc.xIn[t*dIn : (t+1)*dIn]
		cid := sc.charIDs[t]
		if cid > 0 {
			s := e.v2ECharS[cid]
			row := e.v2ECharQ[cid*dChar : (cid+1)*dChar]
			for i := 0; i < dChar; i++ {
				dst[i] = float32(row[i]) * s
			}
		} else {
			uid := sc.uniIDs[t]
			s := e.v2EUniS[uid]
			row := e.v2EUniQ[uid*dChar : (uid+1)*dChar]
			for i := 0; i < dChar; i++ {
				dst[i] = float32(row[i]) * s
			}
		}

		bl := sc.biLIDs[t]
		br := sc.biRIDs[t]
		sL := e.v2EBiS[bl] * 0.5
		sR := e.v2EBiS[br] * 0.5
		rowL := e.v2EBiQ[bl*dBi : (bl+1)*dBi]
		rowR := e.v2EBiQ[br*dBi : (br+1)*dBi]
		hDst := dst[dChar : dChar+dBi]
		for i := 0; i < dBi; i++ {
			hDst[i] = float32(rowL[i])*sL + float32(rowR[i])*sR
		}
		sOff := t * dStruct
		copy(dst[dChar+dBi:], sc.structF[sOff:sOff+dStruct])
	}

	// 2. Stem INT8 1x1 conv + SiLU: [L, C]
	xCur := sc.bufA
	xNext := sc.bufB
	qStem := sc.qRow[:e.v2StemStride]
	for t := 0; t < L; t++ {
		xScale := QuantizeRowInt8(sc.xIn[t*dIn:(t+1)*dIn], qStem)
		outRow := xCur[t*c : (t+1)*c]
		LinearInt8Row(qStem, xScale, e.v2StemWQ, e.v2StemWS, e.stemB, outRow, c, e.v2StemStride)
		for ch := 0; ch < c; ch++ {
			outRow[ch] = silu32(outRow[ch])
		}
	}

	// 3. 5 Gated Dilated Depthwise-Separable 1D TCN Blocks (GLU: x + V * sigmoid(G))
	hBuf := sc.bufH
	qC := sc.qRow[:e.v2CStride]
	pwOut := sc.pwOut[:2*c]
	for bIdx := range e.v2Blocks {
		blk := &e.v2Blocks[bIdx]
		dil := e.dilations[bIdx]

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

		for t := 0; t < L; t++ {
			hScale := QuantizeRowInt8(hBuf[t*c:(t+1)*c], qC)
			LinearInt8Row(qC, hScale, blk.pwWQ, blk.pwWS, blk.pwB, pwOut, 2*c, e.v2CStride)
			xRow := xCur[t*c : (t+1)*c]
			outRow := xNext[t*c : (t+1)*c]
			_ = outRow[c-1]
			_ = xRow[c-1]
			for ch := 0; ch < c; ch++ {
				outRow[ch] = xRow[ch] + pwOut[ch]*sigmoid32(pwOut[c+ch])
			}
		}
		xCur, xNext = xNext, xCur
	}

	// 3b. Optional v3 bidirectional diagonal Micro-GateScan between GLU-TCN and CRF emissions.
	if e.v3GateScan != nil {
		e.applyGateScanV3(xCur, L, sc)
	}

	// 4. Optional Global Mean+Max Pool Residual (1 matvec per filename!)
	if e.v2HasGlobalCtx {
		sc.gPool = ensureFloat32Slice(sc.gPool, 2*c)
		sc.gProj = ensureFloat32Slice(sc.gProj, c)
		gMean := sc.gPool[:c]
		gMax := sc.gPool[c : 2*c]
		copy(gMean, xCur[:c])
		copy(gMax, xCur[:c])
		for t := 1; t < L; t++ {
			row := xCur[t*c : (t+1)*c]
			for ch := 0; ch < c; ch++ {
				v := row[ch]
				gMean[ch] += v
				if v > gMax[ch] {
					gMax[ch] = v
				}
			}
		}
		invL := float32(1.0) / float32(L)
		for ch := 0; ch < c; ch++ {
			gMean[ch] *= invL
		}
		qG := sc.qRow[:e.v2GCtxStride]
		gScale := QuantizeRowInt8(sc.gPool, qG)
		LinearInt8Row(qG, gScale, e.v2GCtxWQ, e.v2GCtxWS, e.v2GCtxB, sc.gProj, c, e.v2GCtxStride)
		for ch := 0; ch < c; ch++ {
			sc.gProj[ch] = silu32(sc.gProj[ch])
		}
		for t := 0; t < L; t++ {
			row := xCur[t*c : (t+1)*c]
			for ch := 0; ch < c; ch++ {
				row[ch] += sc.gProj[ch]
			}
		}
	}

	// 5. Classifier linear projection + exact Viterbi CRF decoding
	emissions := make([]float32, L*nt)
	for t := 0; t < L; t++ {
		xRow := xCur[t*c : (t+1)*c]
		eRow := emissions[t*nt : (t+1)*nt]
		for tag := 0; tag < nt; tag++ {
			wRow := e.clsW[tag*c : (tag+1)*c]
			eRow[tag] = e.clsB[tag] + dot32(xRow, wRow)
		}
	}
	tags := e.viterbiDecode(emissions, L, sc)
	return emissions, tags
}

// ScoreHeadBV2 runs the 40-dim Fast Path structural MLP (40 -> 64 SiLU -> 32 SiLU -> 2)
// and returns (structLogit, fastProb, compatGate in (0, 1)).
// On a v1 engine, gracefully falls back to the first 32 features with compatGate=1.0.
func (e *MicroEngine) ScoreHeadBV2(features [masmV2StructDim]float32) (structLogit float32, fastProb float64, compatGate float64) {
	if e == nil {
		return 0, 0.5, 1.0
	}
	if e.version < masmVersionV2 {
		var f32 [32]float32
		copy(f32[:], features[:32])
		l, p := e.ScoreHeadB(f32)
		return l, p, 1.0
	}
	var h1 [masmHeadBH1]float32
	for o := 0; o < masmHeadBH1; o++ {
		wRow := e.hbL1W[o*masmV2StructDim : (o+1)*masmV2StructDim]
		sum := e.hbL1B[o]
		for i := 0; i < masmV2StructDim; i++ {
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
	sumLogit := e.hbL3B[0]
	sumGate := e.hbL3B[1]
	w0 := e.hbL3W[:masmHeadBH2]
	w1 := e.hbL3W[masmHeadBH2 : 2*masmHeadBH2]
	for i := 0; i < masmHeadBH2; i++ {
		sumLogit += h2[i] * w0[i]
		sumGate += h2[i] * w1[i]
	}
	structLogit = sumLogit
	scaled := clampFloat64(float64(structLogit)/float64(e.headBTemp), -40.0, 40.0)
	fastProb = 1.0 / (1.0 + math.Exp(-scaled))
	gScaled := clampFloat64(float64(sumGate), -40.0, 40.0)
	compatGate = 1.0 / (1.0 + math.Exp(-gScaled))
	return structLogit, fastProb, compatGate
}

func (e *MicroEngine) encodeCECharSeq(raw string, maxLen int) (emb []float32, qEmb []int8, qScales []float32, meanPool []float32, maxPool []float32, seqLen int) {
	ce := e.v2CE
	s := strings.ToLower(ToSimplified(foldUnicodeConfusables(strings.TrimSpace(raw))))
	runes := []rune(s)
	if len(runes) > maxLen {
		runes = runes[:maxLen]
	}
	L := len(runes)
	c1 := ce.charC
	if L == 0 {
		return nil, nil, nil, make([]float32, c1), make([]float32, c1), 0
	}
	dc := e.dChar
	inEmb := make([]float32, L*dc)
	for t, r := range runes {
		e.lookupV2CharEmb(r, inEmb[t*dc:(t+1)*dc])
	}
	h1 := runCEConv1DK3(inEmb, L, dc, c1, ce.s1L1WQ, ce.s1L1WS, ce.s1L1B, ce.s1L1Stride, false)
	h2 := runCEConv1DK3(h1, L, c1, c1, ce.s1L2WQ, ce.s1L2WS, ce.s1L2B, ce.s1L2Stride, true)

	// Row-wise L2 normalize + compute pooled mean/max + quantized copies for fast interaction matrix
	qStride := roundUp16(c1)
	qEmb = make([]int8, L*qStride)
	qScales = make([]float32, L)
	meanPool = make([]float32, c1)
	maxPool = make([]float32, c1)
	for t := 0; t < L; t++ {
		row := h2[t*c1 : (t+1)*c1]
		l2NormalizeInPlace(row)
		qScales[t] = QuantizeRowInt8(row, qEmb[t*qStride:(t+1)*qStride])
		if t == 0 {
			copy(meanPool, row)
			copy(maxPool, row)
		} else {
			for ch := 0; ch < c1; ch++ {
				v := row[ch]
				meanPool[ch] += v
				if v > maxPool[ch] {
					maxPool[ch] = v
				}
			}
		}
	}
	l2NormalizeInPlace(meanPool)
	l2NormalizeInPlace(maxPool)
	return h2, qEmb, qScales, meanPool, maxPool, L
}

func (e *MicroEngine) encodeCEPhonSeq(toks []uint8) (emb []float32, meanPool []float32, seqLen int) {
	ce := e.v2CE
	c2 := ce.phonC
	L := len(toks)
	if L > masmV2CEMaxPhonLen {
		toks = toks[:masmV2CEMaxPhonLen]
		L = masmV2CEMaxPhonLen
	}
	if L == 0 {
		return nil, make([]float32, c2), 0
	}
	pe := masmV2CEPhonEmbDim
	inEmb := make([]float32, L*pe)
	for t, id := range toks {
		idx := int(id)
		if idx >= ce.phonVocab {
			idx = PhonUNK
		}
		copy(inEmb[t*pe:(t+1)*pe], ce.phonEmb[idx*pe:(idx+1)*pe])
	}
	h1 := runCEConv1DK3(inEmb, L, pe, c2, ce.s2L1WQ, ce.s2L1WS, ce.s2L1B, ce.s2L1Stride, false)
	h2 := runCEConv1DK3(h1, L, c2, c2, ce.s2L2WQ, ce.s2L2WS, ce.s2L2B, ce.s2L2Stride, true)

	meanPool = make([]float32, c2)
	for t := 0; t < L; t++ {
		row := h2[t*c2 : (t+1)*c2]
		l2NormalizeInPlace(row)
		for ch := 0; ch < c2; ch++ {
			meanPool[ch] += row[ch]
		}
	}
	l2NormalizeInPlace(meanPool)
	return h2, meanPool, L
}

func runCEConv1DK3(in []float32, L, inC, outC int, wQ []int8, wS, bias []float32, stride int, residual bool) []float32 {
	out := make([]float32, L*outC)
	var winStack [256]float32
	var win []float32
	if 3*inC <= len(winStack) {
		win = winStack[:3*inC]
	} else {
		win = make([]float32, 3*inC)
	}
	var qStack [256]int8
	var qBuf []int8
	if stride <= len(qStack) {
		qBuf = qStack[:stride]
	} else {
		qBuf = make([]int8, stride)
	}
	for t := 0; t < L; t++ {
		if t > 0 {
			copy(win[:inC], in[(t-1)*inC:t*inC])
		} else {
			clear(win[:inC])
		}
		copy(win[inC:2*inC], in[t*inC:(t+1)*inC])
		if t+1 < L {
			copy(win[2*inC:3*inC], in[(t+1)*inC:(t+2)*inC])
		} else {
			clear(win[2*inC : 3*inC])
		}
		scale := QuantizeRowInt8(win, qBuf)
		dst := out[t*outC : (t+1)*outC]
		LinearInt8Row(qBuf, scale, wQ, wS, bias, dst, outC, stride)
		if residual && inC == outC {
			inRow := in[t*inC : (t+1)*inC]
			for ch := 0; ch < outC; ch++ {
				dst[ch] = silu32(inRow[ch] + dst[ch])
			}
		} else {
			for ch := 0; ch < outC; ch++ {
				dst[ch] = silu32(dst[ch])
			}
		}
	}
	return out
}

func l2NormalizeInPlace(v []float32) {
	var sum float32
	for _, x := range v {
		sum += x * x
	}
	if sum < 1e-12 {
		return
	}
	inv := float32(1.0 / math.Sqrt(float64(sum)))
	for i := range v {
		v[i] *= inv
	}
}

// PrepareCrossEncoderQuery pre-encodes a query title once for reuse across Top-16 candidates.
func (e *MicroEngine) PrepareCrossEncoderQuery(queryTitle string) *CrossEncoderQueryCache {
	if !e.HasCrossEncoder() {
		return nil
	}
	emb, qEmb, qSc, mPool, mxPool, qLen := e.encodeCECharSeq(queryTitle, masmV2CEMaxQLen)
	mandToks := EncodePhoneticTokens(queryTitle, masmV2CEMaxPhonLen, false)
	cantToks := EncodePhoneticTokens(queryTitle, masmV2CEMaxPhonLen, true)
	pMand, pMeanM, pLenM := e.encodeCEPhonSeq(mandToks)
	cache := &CrossEncoderQueryCache{
		charEmb:      emb,
		charEmbQ:     qEmb,
		charScale:    qSc,
		charMean:     mPool,
		charMax:      mxPool,
		qCharLen:     qLen,
		phonEmbMand:  pMand,
		phonMeanMand: pMeanM,
		qPhonLenMand: pLenM,
	}
	if len(cantToks) > 0 && !equalUint8Slices(mandToks, cantToks) {
		pCant, pMeanC, pLenC := e.encodeCEPhonSeq(cantToks)
		cache.phonEmbCant = pCant
		cache.phonMeanCant = pMeanC
		cache.qPhonLenCant = pLenC
		cache.hasCantDiffer = true
	}
	if hasCJKPhoneticV3() && hasHanRune(queryTitle) {
		seen := [][]uint8{mandToks}
		if cache.hasCantDiffer {
			seen = append(seen, cantToks)
		}
		for _, preferKun := range []bool{false, true} {
			jpToks := EncodePhoneticTokensJP(queryTitle, masmV2CEMaxPhonLen, preferKun)
			if len(jpToks) == 0 {
				continue
			}
			dup := false
			for _, prev := range seen {
				if equalUint8Slices(prev, jpToks) {
					dup = true
					break
				}
			}
			if dup {
				continue
			}
			seen = append(seen, jpToks)
			pEmb, pMean, pLen := e.encodeCEPhonSeq(jpToks)
			if pLen > 0 {
				cache.phonExtra = append(cache.phonExtra, cePhonStream{
					emb:    pEmb,
					mean:   pMean,
					seqLen: pLen,
				})
			}
		}
	}
	return cache
}

// ScoreCrossEncoderV2 runs the Slow Path three-stream MASM-CE v2/v3 on one candidate title
// paired with a pre-encoded query cache and fuses with Stream 3 via FuseOrthogonalLogits.
func (e *MicroEngine) ScoreCrossEncoderV2(
	qCache *CrossEncoderQueryCache,
	candTitle string,
	structLogit float64,
	compatGate float64,
) CrossEncoderScore {
	if !e.HasCrossEncoder() || qCache == nil {
		scaled := clampFloat64(structLogit/max(0.05, float64(e.headBTemp)), -40.0, 40.0)
		return CrossEncoderScore{
			FusedLogit: structLogit,
			Prob:       1.0 / (1.0 + math.Exp(-scaled)),
		}
	}
	ce := e.v2CE
	var stats [masmV2CEInteractD]float32

	// Stream 1: Lexical character-level interaction matrix + unaligned tail detector (16 stats)
	cEmb, cEmbQ, cSc, cMean, cMax, cLen := e.encodeCECharSeq(candTitle, masmV2CEMaxCLen)
	if qCache.qCharLen > 0 && cLen > 0 {
		computeStream1Stats(
			qCache.charEmbQ, qCache.charScale, qCache.charMean, qCache.charMax, qCache.qCharLen,
			cEmbQ, cSc, cMean, cMax, cLen, roundUp16(ce.charC),
			stats[:16],
		)
	}
	_ = cEmb

	// Stream 2: Cross-lingual phonetic alignment stats (8 stats, max over Mandarin/Cantonese/JP-On/JP-Kun)
	var qStreams [4]cePhonStream
	nq := 0
	if qCache.qPhonLenMand > 0 {
		qStreams[nq] = cePhonStream{emb: qCache.phonEmbMand, mean: qCache.phonMeanMand, seqLen: qCache.qPhonLenMand}
		nq++
	}
	if qCache.hasCantDiffer && qCache.qPhonLenCant > 0 && nq < len(qStreams) {
		qStreams[nq] = cePhonStream{emb: qCache.phonEmbCant, mean: qCache.phonMeanCant, seqLen: qCache.qPhonLenCant}
		nq++
	}
	for _, ex := range qCache.phonExtra {
		if ex.seqLen > 0 && nq < len(qStreams) {
			qStreams[nq] = ex
			nq++
		}
	}

	cPhonToks := EncodePhoneticTokens(candTitle, masmV2CEMaxPhonLen, false)
	cPEmb, cPMean, cPLen := e.encodeCEPhonSeq(cPhonToks)
	var cStreams [3]cePhonStream
	nc := 0
	if cPLen > 0 {
		cStreams[nc] = cePhonStream{emb: cPEmb, mean: cPMean, seqLen: cPLen}
		nc++
	}
	if hasCJKPhoneticV3() && hasHanRune(candTitle) {
		seenC := [][]uint8{cPhonToks}
		for _, preferKun := range []bool{false, true} {
			if nc >= len(cStreams) {
				break
			}
			jpToks := EncodePhoneticTokensJP(candTitle, masmV2CEMaxPhonLen, preferKun)
			if len(jpToks) == 0 {
				continue
			}
			dup := false
			for _, prev := range seenC {
				if equalUint8Slices(prev, jpToks) {
					dup = true
					break
				}
			}
			if dup {
				continue
			}
			seenC = append(seenC, jpToks)
			emb, mean, seqLen := e.encodeCEPhonSeq(jpToks)
			if seqLen > 0 {
				cStreams[nc] = cePhonStream{emb: emb, mean: mean, seqLen: seqLen}
				nc++
			}
		}
	}

	if nq > 0 && nc > 0 {
		hasBest := false
		var bestS [8]float32
		for qi := 0; qi < nq; qi++ {
			for ci := 0; ci < nc; ci++ {
				var cur [8]float32
				computeStream2PhonStats(
					qStreams[qi].emb, qStreams[qi].mean, qStreams[qi].seqLen,
					cStreams[ci].emb, cStreams[ci].mean, cStreams[ci].seqLen,
					ce.phonC, cur[:],
				)
				if !hasBest || cur[0]+cur[1] > bestS[0]+bestS[1] {
					bestS = cur
					hasBest = true
				}
			}
		}
		if hasBest {
			copy(stats[16:24], bestS[:])
		}
	}

	// Fusion MLP: 24 -> 48 SiLU -> 24 SiLU -> 3
	var h1 [masmV2CEFuseH1]float32
	for o := 0; o < masmV2CEFuseH1; o++ {
		wRow := ce.fuseL1W[o*masmV2CEInteractD : (o+1)*masmV2CEInteractD]
		sum := ce.fuseL1B[o]
		for i := 0; i < masmV2CEInteractD; i++ {
			sum += stats[i] * wRow[i]
		}
		h1[o] = silu32(sum)
	}
	var h2 [masmV2CEFuseH2]float32
	for o := 0; o < masmV2CEFuseH2; o++ {
		wRow := ce.fuseL2W[o*masmV2CEFuseH1 : (o+1)*masmV2CEFuseH1]
		sum := ce.fuseL2B[o]
		for i := 0; i < masmV2CEFuseH1; i++ {
			sum += h1[i] * wRow[i]
		}
		h2[o] = silu32(sum)
	}
	var out [3]float32
	for o := 0; o < 3; o++ {
		wRow := ce.fuseL3W[o*masmV2CEFuseH2 : (o+1)*masmV2CEFuseH2]
		sum := ce.fuseL3B[o]
		for i := 0; i < masmV2CEFuseH2; i++ {
			sum += h2[i] * wRow[i]
		}
		out[o] = sum
	}
	crossDelta := float64(out[0])
	tailPen := softplus64(float64(out[1]))
	oodPen := softplus64(float64(out[2]))

	fusedLogit, prob := FuseOrthogonalLogits(
		structLogit, compatGate, crossDelta, tailPen, oodPen,
		float64(e.ceOODBias), float64(e.ceTailScale), float64(e.ceTemp),
	)
	return CrossEncoderScore{
		CrossLexPhonDelta: crossDelta,
		UnalignedTailPen:  tailPen,
		OODPriorPen:       oodPen,
		FusedLogit:        fusedLogit,
		Prob:              prob,
		InteractStats:     stats,
	}
}

func computeStream1Stats(
	qEmbQ []int8, qSc, qMean, qMax []float32, Lq int,
	cEmbQ []int8, cSc, cMean, cMax []float32, Lc int,
	qStride int,
	out []float32, // len == 16
) {
	rowMax := make([]float32, Lq)
	rowArg := make([]int, Lq)
	colMax := make([]float32, Lc)
	for j := 0; j < Lc; j++ {
		colMax[j] = -1.0
	}
	for i := 0; i < Lq; i++ {
		qRow := qEmbQ[i*qStride : (i+1)*qStride]
		qs := qSc[i]
		bestS := float32(-1.0)
		bestJ := 0
		for j := 0; j < Lc; j++ {
			cRow := cEmbQ[j*qStride : (j+1)*qStride]
			sim := float32(dotInt8Kernel(qRow, cRow)) * (qs * cSc[j])
			if sim > bestS {
				bestS = sim
				bestJ = j
			}
			if sim > colMax[j] {
				colMax[j] = sim
			}
		}
		rowMax[i] = bestS
		rowArg[i] = bestJ
	}

	var qSum, qMin, qAligned, qHeadUn, qTailUn float32
	qMin = 1.0
	headEnd := max(1, (Lq*35+99)/100)
	tailStart := max(0, Lq-headEnd)
	curRun, maxRunQ := 0, 0
	monoHits := 0
	for i := 0; i < Lq; i++ {
		v := rowMax[i]
		qSum += v
		if v < qMin {
			qMin = v
		}
		if v > 0.55 {
			qAligned++
		}
		if v < 0.45 {
			curRun++
			if curRun > maxRunQ {
				maxRunQ = curRun
			}
		} else {
			curRun = 0
		}
		un := max(float32(0), 0.50-v)
		if i < headEnd {
			qHeadUn += un
		}
		if i >= tailStart {
			qTailUn += un
		}
		if i > 0 && rowArg[i] >= rowArg[i-1] {
			monoHits++
		}
	}

	var cSum, cMin, cAligned, cTailUn float32
	cMin = 1.0
	cTailLen := max(1, (Lc*35+99)/100)
	cTailStart := max(0, Lc-cTailLen)
	curRun, maxRunC := 0, 0
	for j := 0; j < Lc; j++ {
		v := colMax[j]
		cSum += v
		if v < cMin {
			cMin = v
		}
		if v > 0.55 {
			cAligned++
		}
		if v < 0.45 {
			curRun++
			if curRun > maxRunC {
				maxRunC = curRun
			}
		} else {
			curRun = 0
		}
		if j >= cTailStart {
			cTailUn += max(float32(0), 0.50-v)
		}
	}

	monoScore := float32(1.0)
	if Lq > 1 {
		monoScore = float32(monoHits) / float32(Lq-1)
	}
	fLq := float32(Lq)
	fLc := float32(Lc)
	out[0] = qSum / fLq
	out[1] = qMin
	out[2] = qAligned / fLq
	out[3] = cSum / fLc
	out[4] = cMin
	out[5] = cAligned / fLc
	out[6] = qHeadUn / float32(headEnd)
	out[7] = qTailUn / float32(Lq-tailStart)
	out[8] = cTailUn / float32(Lc-cTailStart)
	out[9] = float32(maxRunQ) / fLq
	out[10] = float32(maxRunC) / fLc
	out[11] = monoScore
	out[12] = float32(min(Lq, Lc)) / float32(max(Lq, Lc))
	out[13] = dot32(qMean, cMean)
	out[14] = dot32(qMax, cMax)
	// Explicit unaligned modifier flag (1 if query has >=3 contiguous unaligned runes or strong tail mismatch)
	if maxRunQ >= 3 || out[7] > 0.25 || out[6] > 0.25 {
		out[15] = 1.0
	} else {
		out[15] = 0.0
	}
}

func computeStream2PhonStats(
	qEmb, qMean []float32, Lq int,
	cEmb, cMean []float32, Lc int,
	dim int,
	out []float32, // len == 8
) {
	rowMax := make([]float32, Lq)
	rowArg := make([]int, Lq)
	colMax := make([]float32, Lc)
	for j := 0; j < Lc; j++ {
		colMax[j] = -1.0
	}
	for i := 0; i < Lq; i++ {
		qRow := qEmb[i*dim : (i+1)*dim]
		bestS := float32(-1.0)
		bestJ := 0
		for j := 0; j < Lc; j++ {
			sim := dot32(qRow, cEmb[j*dim:(j+1)*dim])
			if sim > bestS {
				bestS = sim
				bestJ = j
			}
			if sim > colMax[j] {
				colMax[j] = sim
			}
		}
		rowMax[i] = bestS
		rowArg[i] = bestJ
	}
	var qSum, qAligned, qTailUn, cSum, cTailUn float32
	tailLenQ := max(1, (Lq*35+99)/100)
	tailStartQ := max(0, Lq-tailLenQ)
	monoHits := 0
	for i := 0; i < Lq; i++ {
		v := rowMax[i]
		qSum += v
		if v > 0.55 {
			qAligned++
		}
		if i >= tailStartQ {
			qTailUn += max(float32(0), 0.50-v)
		}
		if i > 0 && rowArg[i] >= rowArg[i-1] {
			monoHits++
		}
	}
	tailLenC := max(1, (Lc*35+99)/100)
	tailStartC := max(0, Lc-tailLenC)
	for j := 0; j < Lc; j++ {
		v := colMax[j]
		cSum += v
		if j >= tailStartC {
			cTailUn += max(float32(0), 0.50-v)
		}
	}
	monoScore := float32(1.0)
	if Lq > 1 {
		monoScore = float32(monoHits) / float32(Lq-1)
	}
	out[0] = qSum / float32(Lq)
	out[1] = cSum / float32(Lc)
	out[2] = qAligned / float32(Lq)
	out[3] = qTailUn / float32(Lq-tailStartQ)
	out[4] = cTailUn / float32(Lc-tailStartC)
	out[5] = monoScore
	out[6] = float32(min(Lq, Lc)) / float32(max(Lq, Lc))
	out[7] = dot32(qMean, cMean)
}

func ensureInt8Slice(s []int8, n int) []int8 {
	if cap(s) < n {
		return make([]int8, n)
	}
	return s[:n]
}

func equalUint8Slices(a, b []uint8) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
