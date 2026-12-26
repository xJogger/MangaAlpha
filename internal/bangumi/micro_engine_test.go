package bangumi

import (
	"encoding/binary"
	"hash/crc32"
	"math"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

func float32ToFloat16(f float32) uint16 {
	bits := math.Float32bits(f)
	sign := uint16((bits >> 16) & 0x8000)
	exp := int((bits >> 23) & 0xFF)
	frac := bits & 0x7FFFFF

	if exp == 0xFF {
		if frac == 0 {
			return sign | 0x7C00
		}
		return sign | 0x7E00 | uint16(frac>>13)
	}
	unbiased := exp - 127
	if unbiased < -24 {
		return sign
	}
	if unbiased < -14 {
		mant := frac | 0x800000
		shift := uint(-14 - unbiased + 13)
		roundBit := uint32(1) << (shift - 1)
		rem := mant & ((uint32(1) << shift) - 1)
		sub := mant >> shift
		if rem > roundBit || (rem == roundBit && (sub&1) != 0) {
			sub++
		}
		return sign | uint16(sub)
	}
	if unbiased > 15 {
		return sign | 0x7C00
	}
	hExp := uint16(unbiased + 15)
	hFrac := frac >> 13
	rem := frac & 0x1FFF
	if rem > 0x1000 || (rem == 0x1000 && (hFrac&1) != 0) {
		hFrac++
		if hFrac == 0x400 {
			hFrac = 0
			hExp++
			if hExp >= 0x1F {
				return sign | 0x7C00
			}
		}
	}
	return sign | (hExp << 10) | uint16(hFrac)
}

type testMASMConfig struct {
	channels    uint32
	numBlocks   uint32
	kernelSize  uint32
	windowMax   uint32
	windowHead  uint32
	windowTail  uint32
	vocabSize   uint32
	hashBuckets uint32
	dChar       uint32
	dHash       uint32
	dStruct     uint32
	numTags     uint32
	headBDim    uint32
	temperature float32
	dilations   []uint32
	vocab       []uint32

	eChar    []float32
	eUni     []float32
	eBi      []float32
	stemW    []float32
	stemB    []float32
	blocks   []microTCNBlock
	clsW     []float32
	clsB     []float32
	crfStart []float32
	crfEnd   []float32
	crfTrans []float32

	hbL1W []float32
	hbL1B []float32
	hbL2W []float32
	hbL2B []float32
	hbL3W []float32
	hbL3B []float32
}

func defaultTestMASMConfig(channels int) testMASMConfig {
	c := uint32(channels)
	const (
		nb    = 5
		ks    = 5
		vsize = 512
		hb    = 1024
		dc    = 16
		dh    = 16
		ds    = 16
		nt    = 10
		hbd   = 32
	)
	dIn := dc + dh + ds
	blocks := make([]microTCNBlock, nb)
	for i := range blocks {
		blocks[i] = microTCNBlock{
			dwW: make([]float32, int(c)*ks),
			dwB: make([]float32, int(c)),
			pwW: make([]float32, int(c*c)),
			pwB: make([]float32, int(c)),
		}
	}
	return testMASMConfig{
		channels:    c,
		numBlocks:   nb,
		kernelSize:  ks,
		windowMax:   192,
		windowHead:  128,
		windowTail:  64,
		vocabSize:   vsize,
		hashBuckets: hb,
		dChar:       dc,
		dHash:       dh,
		dStruct:     ds,
		numTags:     nt,
		headBDim:    hbd,
		temperature: 1.0,
		dilations:   []uint32{1, 2, 4, 8, 1},
		vocab:       make([]uint32, vsize),
		eChar:       make([]float32, vsize*dc),
		eUni:        make([]float32, hb*dh),
		eBi:         make([]float32, hb*dh),
		stemW:       make([]float32, int(c)*dIn),
		stemB:       make([]float32, int(c)),
		blocks:      blocks,
		clsW:        make([]float32, nt*int(c)),
		clsB:        make([]float32, nt),
		crfStart:    make([]float32, nt),
		crfEnd:      make([]float32, nt),
		crfTrans:    make([]float32, nt*nt),
		hbL1W:       make([]float32, masmHeadBH1*hbd),
		hbL1B:       make([]float32, masmHeadBH1),
		hbL2W:       make([]float32, masmHeadBH2*masmHeadBH1),
		hbL2B:       make([]float32, masmHeadBH2),
		hbL3W:       make([]float32, masmHeadBH2),
		hbL3B:       make([]float32, 1),
	}
}

func serializeTestMASM(cfg testMASMConfig) []byte {
	var buf []byte
	appendU32 := func(v uint32) {
		var tmp [4]byte
		binary.LittleEndian.PutUint32(tmp[:], v)
		buf = append(buf, tmp[:]...)
	}
	appendF32 := func(vals []float32) {
		var tmp [4]byte
		for _, v := range vals {
			binary.LittleEndian.PutUint32(tmp[:], math.Float32bits(v))
			buf = append(buf, tmp[:]...)
		}
	}
	appendF16 := func(vals []float32) {
		var tmp [2]byte
		for _, v := range vals {
			binary.LittleEndian.PutUint16(tmp[:], float32ToFloat16(v))
			buf = append(buf, tmp[:]...)
		}
	}

	// 64-byte header
	buf = append(buf, []byte(masmMagic)...)
	appendU32(masmVersion)
	appendU32(cfg.channels)
	appendU32(cfg.numBlocks)
	appendU32(cfg.kernelSize)
	appendU32(cfg.windowMax)
	appendU32(cfg.windowHead)
	appendU32(cfg.windowTail)
	appendU32(cfg.vocabSize)
	appendU32(cfg.hashBuckets)
	appendU32(cfg.dChar)
	appendU32(cfg.dHash)
	appendU32(cfg.dStruct)
	appendU32(cfg.numTags)
	appendU32(cfg.headBDim)
	appendU32(math.Float32bits(cfg.temperature))

	for _, d := range cfg.dilations {
		appendU32(d)
	}
	for _, cp := range cfg.vocab {
		appendU32(cp)
	}

	appendF16(cfg.eChar)
	appendF16(cfg.eUni)
	appendF16(cfg.eBi)
	appendF16(cfg.stemW)
	appendF32(cfg.stemB)
	for _, blk := range cfg.blocks {
		appendF16(blk.dwW)
		appendF32(blk.dwB)
		appendF16(blk.pwW)
		appendF32(blk.pwB)
	}
	appendF16(cfg.clsW)
	appendF32(cfg.clsB)
	appendF32(cfg.crfStart)
	appendF32(cfg.crfEnd)
	appendF32(cfg.crfTrans)

	appendF32(cfg.hbL1W)
	appendF32(cfg.hbL1B)
	appendF32(cfg.hbL2W)
	appendF32(cfg.hbL2B)
	appendF32(cfg.hbL3W)
	appendF32(cfg.hbL3B)

	crc := crc32.ChecksumIEEE(buf)
	appendU32(crc)
	return buf
}

// buildDeterministicTaggingMASM builds a genuine MASM v1 binary whose embedding,
// stem, 5-block residual TCN, classifier, and CRF transition matrix route each
// rune in runeTags to its target entity type (applying BIO B_*/I_* via CRF).
func buildDeterministicTaggingMASM(t *testing.T, channels int, runeTags map[rune]int) *MicroEngine {
	t.Helper()
	cfg := defaultTestMASMConfig(channels)
	c := int(cfg.channels)
	dIn := int(cfg.dChar + cfg.dHash + cfg.dStruct)

	// Slot 0 = UNK, Slot 1 = SEP
	cfg.vocab[0] = 0
	cfg.vocab[1] = uint32(masmSepRune)
	slot := 2
	// Sort runes for deterministic vocab layout across runs.
	runes := make([]rune, 0, len(runeTags))
	for r := range runeTags {
		runes = append(runes, r)
	}
	slices.Sort(runes)

	for _, r := range runes {
		tag := runeTags[r]
		cfg.vocab[slot] = uint32(r)
		base := slot * int(cfg.dChar)
		switch tag {
		case MicroTagBTitle, MicroTagITitle:
			cfg.eChar[base+MicroTagBTitle] = 8.0
			cfg.eChar[base+MicroTagITitle] = 8.0
		case MicroTagBAlt, MicroTagIAlt:
			cfg.eChar[base+MicroTagBAlt] = 8.0
			cfg.eChar[base+MicroTagIAlt] = 8.0
		case MicroTagBAuthor, MicroTagIAuthor:
			cfg.eChar[base+MicroTagBAuthor] = 8.0
			cfg.eChar[base+MicroTagIAuthor] = 8.0
		default:
			cfg.eChar[base+tag] = 8.0
		}
		slot++
	}

	// Stem copies dims 0..9 of eChar into channels 0..9.
	for tag := 0; tag < MicroNumTags; tag++ {
		cfg.stemW[tag*dIn+tag] = 1.0
		cfg.clsW[tag*c+tag] = 2.0
	}
	// Default bias makes UNK / punctuation decisively prefer O even against BIO transitions.
	cfg.clsB[MicroTagO] = 6.0

	// CRF transitions enforce BIO B_* -> I_* inside spans and disallow starting with I_*.
	bioPairs := [][2]int{
		{MicroTagBTitle, MicroTagITitle},
		{MicroTagBAlt, MicroTagIAlt},
		{MicroTagBAuthor, MicroTagIAuthor},
	}
	for _, pair := range bioPairs {
		bTag, iTag := pair[0], pair[1]
		cfg.crfStart[iTag] = -6.0
		for prev := 0; prev < MicroNumTags; prev++ {
			if prev == bTag || prev == iTag {
				cfg.crfTrans[prev*MicroNumTags+iTag] = 2.0
				cfg.crfTrans[prev*MicroNumTags+bTag] = -4.0
			} else {
				cfg.crfTrans[prev*MicroNumTags+bTag] = 1.0
				cfg.crfTrans[prev*MicroNumTags+iTag] = -6.0
			}
		}
	}

	blob := serializeTestMASM(cfg)
	eng, err := LoadMicroEngine(blob)
	if err != nil {
		t.Fatalf("LoadMicroEngine(C=%d): %v", channels, err)
	}
	return eng
}

func TestFNV1a32GoldenVectors(t *testing.T) {
	t.Parallel()
	vectors := []struct {
		input string
		want  uint32
	}{
		{"", 0x811c9dc5},
		{"a", 0xe40c292c},
		{"[", 0xde0c1fba},
		{"完", 0x9110c4b2},
		{"灌篮高手", 0x5c70b81f},
		{"a\x00b", 0x10f3abd2},
		{"灌\x00篮", 0x00ac2edb},
		{"\x01\x00[", 0xe6ca0a2d},
	}
	for _, tc := range vectors {
		if got := FNV1a32([]byte(tc.input)); got != tc.want {
			t.Errorf("FNV1a32(%q) = 0x%08x, want 0x%08x", tc.input, got, tc.want)
		}
	}
	// Verify zero-alloc pair helper matches concatenated FNV1a32.
	if got := fnv1a32Pair([]byte("灌"), []byte("篮")); got != 0x00ac2edb {
		t.Errorf("fnv1a32Pair(灌, 篮) = 0x%08x, want 0x00ac2edb", got)
	}
	if got := fnv1a32Pair(microBOSBytes, []byte("[")); got != 0xe6ca0a2d {
		t.Errorf("fnv1a32Pair(BOS, [) = 0x%08x, want 0xe6ca0a2d", got)
	}
}

func TestFloat16ToFloat32(t *testing.T) {
	t.Parallel()

	// Positive & negative zero (preserve sign bit)
	pZero := float16ToFloat32(0x0000)
	if pZero != 0 || math.Signbit(float64(pZero)) {
		t.Fatalf("float16(0x0000) = %v (sign=%v), want +0.0", pZero, math.Signbit(float64(pZero)))
	}
	nZero := float16ToFloat32(0x8000)
	if nZero != 0 || !math.Signbit(float64(nZero)) {
		t.Fatalf("float16(0x8000) = %v (sign=%v), want -0.0", nZero, math.Signbit(float64(nZero)))
	}

	// Subnormals, normals, boundary finite values
	exactCases := []struct {
		name string
		bits uint16
		want float32
	}{
		{"smallest pos subnormal", 0x0001, float32(math.Ldexp(1, -24))},
		{"smallest neg subnormal", 0x8001, -float32(math.Ldexp(1, -24))},
		{"mid subnormal", 0x0200, float32(math.Ldexp(512, -24))},
		{"largest pos subnormal", 0x03FF, float32(math.Ldexp(1023, -24))},
		{"largest neg subnormal", 0x83FF, -float32(math.Ldexp(1023, -24))},
		{"smallest pos normal", 0x0400, float32(math.Ldexp(1, -14))},
		{"one", 0x3C00, 1.0},
		{"minus one", 0xBC00, -1.0},
		{"one point five", 0x3E00, 1.5},
		{"minus two", 0xC000, -2.0},
		{"one third approx", 0x3555, float32(0.333251953125)},
		{"max finite", 0x7BFF, 65504.0},
		{"min finite", 0xFBFF, -65504.0},
	}
	for _, tc := range exactCases {
		got := float16ToFloat32(tc.bits)
		if math.Float32bits(got) != math.Float32bits(tc.want) {
			t.Errorf("%s (0x%04x): got %.10g (0x%08x), want %.10g (0x%08x)",
				tc.name, tc.bits, got, math.Float32bits(got), tc.want, math.Float32bits(tc.want))
		}
	}

	// Infinities and NaNs
	if got := float16ToFloat32(0x7C00); !math.IsInf(float64(got), 1) {
		t.Errorf("0x7C00 = %v, want +Inf", got)
	}
	if got := float16ToFloat32(0xFC00); !math.IsInf(float64(got), -1) {
		t.Errorf("0xFC00 = %v, want -Inf", got)
	}
	for _, nanBits := range []uint16{0x7C01, 0x7E00, 0x7FFF, 0xFE00} {
		if got := float16ToFloat32(nanBits); !math.IsNaN(float64(got)) {
			t.Errorf("0x%04x = %v, want NaN", nanBits, got)
		}
	}
}

func TestFloat16ToFloat32FullBitspace(t *testing.T) {
	t.Parallel()
	for raw := 0; raw <= 0xFFFF; raw++ {
		bits := uint16(raw)
		got := float16ToFloat32(bits)
		sign := bits >> 15
		exp := int((bits >> 10) & 0x1F)
		frac := int(bits & 0x3FF)

		switch {
		case exp == 0 && frac == 0:
			wantBits := uint32(sign) << 31
			if math.Float32bits(got) != wantBits {
				t.Fatalf("0x%04x: got bits %#08x want %#08x", bits, math.Float32bits(got), wantBits)
			}
		case exp == 0:
			val := float32(math.Ldexp(float64(frac), -24))
			if sign == 1 {
				val = -val
			}
			if math.Float32bits(got) != math.Float32bits(val) {
				t.Fatalf("subnormal 0x%04x: got %v (%#08x) want %v (%#08x)", bits, got, math.Float32bits(got), val, math.Float32bits(val))
			}
		case exp == 0x1F && frac == 0:
			wantSign := 1
			if sign == 1 {
				wantSign = -1
			}
			if !math.IsInf(float64(got), wantSign) {
				t.Fatalf("inf 0x%04x: got %v want Inf(%d)", bits, got, wantSign)
			}
		case exp == 0x1F:
			if !math.IsNaN(float64(got)) {
				t.Fatalf("nan 0x%04x: got %v want NaN", bits, got)
			}
		default:
			val := float32(math.Ldexp(float64(1024+frac), exp-25))
			if sign == 1 {
				val = -val
			}
			if math.Float32bits(got) != math.Float32bits(val) {
				t.Fatalf("normal 0x%04x: got %v (%#08x) want %v (%#08x)", bits, got, math.Float32bits(got), val, math.Float32bits(val))
			}
		}
	}
}

func TestLoadMicroEngineValidCorruptAndFallback(t *testing.T) {
	// Default embedded model is the calibrated v4.5.0 C=96 MASM v1 binary.
	origDefault := DefaultMicroEngine()
	if origDefault == nil {
		t.Fatalf("DefaultMicroEngine() = nil, want embedded MASM v1 model")
	} else if origDefault.Channels() != 96 {
		t.Fatalf("DefaultMicroEngine().Channels() = %d, want 96", origDefault.Channels())
	}

	// Both C=64 and C=96 load cleanly.
	for _, ch := range []int{64, 96} {
		blob := serializeTestMASM(defaultTestMASMConfig(ch))
		eng, err := LoadMicroEngine(blob)
		if err != nil {
			t.Fatalf("LoadMicroEngine(C=%d) error: %v", ch, err)
		}
		if eng.Channels() != ch {
			t.Fatalf("Channels() = %d, want %d", eng.Channels(), ch)
		}

		// Flip any single byte -> must fail CRC32 check.
		for _, pos := range []int{0, 12, len(blob) / 2, len(blob) - 5, len(blob) - 1} {
			bad := slices.Clone(blob)
			bad[pos] ^= 0x01
			if _, err := LoadMicroEngine(bad); err == nil {
				t.Errorf("C=%d: flipping byte %d unexpectedly succeeded", ch, pos)
			}
		}
	}

	// Empty, truncated, bad magic, bad version, bad temperature, bad header bounds (OOM guard).
	badInputs := []struct {
		name string
		data []byte
	}{
		{"nil", nil},
		{"empty", []byte{}},
		{"too short", []byte("MASM\x01")},
		{"bad magic with valid crc", func() []byte {
			b := serializeTestMASM(defaultTestMASMConfig(64))
			copy(b[:4], "NOPE")
			binary.LittleEndian.PutUint32(b[len(b)-4:], crc32.ChecksumIEEE(b[:len(b)-4]))
			return b
		}()},
		{"bad version with valid crc", func() []byte {
			b := serializeTestMASM(defaultTestMASMConfig(64))
			binary.LittleEndian.PutUint32(b[4:8], 2)
			binary.LittleEndian.PutUint32(b[len(b)-4:], crc32.ChecksumIEEE(b[:len(b)-4]))
			return b
		}()},
		{"zero temperature", func() []byte {
			cfg := defaultTestMASMConfig(64)
			cfg.temperature = 0
			return serializeTestMASM(cfg)
		}()},
		{"negative temperature", func() []byte {
			cfg := defaultTestMASMConfig(64)
			cfg.temperature = -0.5
			return serializeTestMASM(cfg)
		}()},
		{"oversized channels OOM guard", func() []byte {
			b := make([]byte, masmHeaderSize+4)
			copy(b[:4], masmMagic)
			binary.LittleEndian.PutUint32(b[4:8], masmVersion)
			binary.LittleEndian.PutUint32(b[8:12], 1_000_000)
			binary.LittleEndian.PutUint32(b[len(b)-4:], crc32.ChecksumIEEE(b[:len(b)-4]))
			return b
		}()},
		{"non power-of-2 hash buckets", func() []byte {
			b := serializeTestMASM(defaultTestMASMConfig(64))
			binary.LittleEndian.PutUint32(b[36:40], 1000)
			binary.LittleEndian.PutUint32(b[len(b)-4:], crc32.ChecksumIEEE(b[:len(b)-4]))
			return b
		}()},
	}
	for _, tc := range badInputs {
		if _, err := LoadMicroEngine(tc.data); err == nil {
			t.Errorf("LoadMicroEngine(%s) unexpectedly succeeded", tc.name)
		}
	}

	// Verify SetDefaultMicroEngineForTest override & cleanup + concurrent safety under -race.
	eng, err := LoadMicroEngine(serializeTestMASM(defaultTestMASMConfig(64)))
	if err != nil {
		t.Fatal(err)
	}
	restore := SetDefaultMicroEngineForTest(eng)
	if DefaultMicroEngine() != eng {
		restore()
		t.Fatal("SetDefaultMicroEngineForTest did not install engine")
	}
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				e := DefaultMicroEngine()
				_ = e.ParseFilename("[灌篮高手][井上雄彦][东立][01-31完]")
				var feat [32]float32
				feat[0] = 0.9
				_, _ = e.ScoreHeadB(feat)
			}
		}()
	}
	wg.Wait()
	restore()
	if DefaultMicroEngine() != origDefault {
		t.Fatal("restore() did not restore default embedded micro engine")
	}
}

func TestApplyHeadTailWindow(t *testing.T) {
	t.Parallel()

	// Empty string
	if w, idx := ApplyHeadTailWindow(""); len(w) != 0 || len(idx) != 0 {
		t.Fatalf("empty input: got len=%d/%d, want 0", len(w), len(idx))
	}

	// Short string <= 192 preserved verbatim
	short := "[灌篮高手][井上雄彦][东立][01-31完]"
	wShort, idxShort := ApplyHeadTailWindow(short)
	if string(wShort) != short {
		t.Fatalf("short string altered: got %q want %q", string(wShort), short)
	}
	for i, orig := range idxShort {
		if orig != i {
			t.Fatalf("short idx[%d] = %d, want %d", i, orig, i)
		}
	}

	// Exactly 192 runes preserved verbatim (no separator inserted)
	exact192 := strings.Repeat("测", 192)
	w192, idx192 := ApplyHeadTailWindow(exact192)
	if len(w192) != 192 || len(idx192) != 192 || slices.Contains(w192, masmSepRune) {
		t.Fatalf("exact 192 runes unexpectedly windowed: len=%d", len(w192))
	}

	// > 192 runes -> head(128) + '\u241E' + tail(64), keeping trailing tags intact
	longText := "[AAA][BBB] " + strings.Repeat("超长同人志副标题测试文字", 16) + " (Original) [中国翻訳][DL版][01-14完]"
	longRunes := []rune(longText)
	if len(longRunes) <= 192 {
		t.Fatalf("test fixture too short: %d", len(longRunes))
	}
	win, origIdx := ApplyHeadTailWindow(longText)
	if len(win) != 193 || len(origIdx) != 193 {
		t.Fatalf("window len = %d/%d, want 193", len(win), len(origIdx))
	}
	if win[128] != masmSepRune || origIdx[128] != -1 {
		t.Fatalf("separator mismatch at 128: rune=%U idx=%d", win[128], origIdx[128])
	}
	if string(win[:128]) != string(longRunes[:128]) {
		t.Fatalf("head(128) mismatch")
	}
	if string(win[129:]) != string(longRunes[len(longRunes)-64:]) {
		t.Fatalf("tail(64) mismatch")
	}
	if origIdx[127] != 127 || origIdx[129] != len(longRunes)-64 || origIdx[192] != len(longRunes)-1 {
		t.Fatalf("origIdx boundary mismatch: [127]=%d [129]=%d [192]=%d (N=%d)",
			origIdx[127], origIdx[129], origIdx[192], len(longRunes))
	}
	if !strings.HasSuffix(string(win), "[中国翻訳][DL版][01-14完]") {
		t.Fatalf("trailing tags were truncated: %q", string(win[129:]))
	}
}

func TestHeadAEndToEndViterbiAndParseFilename(t *testing.T) {
	t.Parallel()

	// Map disjoint character sets to each entity type to test full end-to-end
	// Embedding -> Stem -> 5x TCN -> Cls -> CRF Viterbi -> span extraction.
	runeTags := map[rune]int{}
	assign := func(s string, tag int) {
		for _, r := range s {
			runeTags[r] = tag
		}
	}
	assign("死亡笔记", MicroTagBTitle)
	assign("Shinigami", MicroTagBAlt)
	assign("大场鸫×小畑健原作:ONE作画村田雄介、", MicroTagBAuthor)
	assign("东立社", MicroTagPubCircle)
	assign("Dororo", MicroTagParodyIssue)
	assign("完全版01-12完", MicroTagEditionVolMedia)

	for _, ch := range []int{64, 96} {
		eng := buildDeterministicTaggingMASM(t, ch, runeTags)

		input := "[死亡笔记|Shinigami][大场鸫×小畑健][东立社](Dororo)[完全版][01-12完]"
		emissions, tags := eng.InferHeadARaw(input)
		runes := []rune(input)
		if len(emissions) != len(runes)*MicroNumTags {
			t.Fatalf("C=%d: emissions len = %d, want %d", ch, len(emissions), len(runes)*MicroNumTags)
		}
		if len(tags) != len(runes) {
			t.Fatalf("C=%d: tags len = %d, want %d", ch, len(tags), len(runes))
		}
		// Verify BIO transition: '死' must be B_TITLE and '亡','笔','记' must be I_TITLE!
		if tags[0] != MicroTagO || tags[1] != MicroTagBTitle || tags[2] != MicroTagITitle || tags[3] != MicroTagITitle || tags[4] != MicroTagITitle {
			t.Fatalf("C=%d: unexpected BIO tags for title: %v", ch, tags[:6])
		}

		res := eng.ParseFilename(input)
		if !slices.Equal(res.Titles, []string{"死亡笔记"}) {
			t.Errorf("C=%d: Titles = %v, want [死亡笔记]", ch, res.Titles)
		}
		if !slices.Equal(res.AltTitles, []string{"Shinigami"}) {
			t.Errorf("C=%d: AltTitles = %v, want [Shinigami]", ch, res.AltTitles)
		}
		if !slices.Equal(res.Authors, []string{"大场鸫", "小畑健"}) {
			t.Errorf("C=%d: Authors = %v, want [大场鸫 小畑健]", ch, res.Authors)
		}
		if !slices.Equal(res.Publishers, []string{"东立社"}) {
			t.Errorf("C=%d: Publishers = %v, want [东立社]", ch, res.Publishers)
		}
		if !slices.Equal(res.Parodies, []string{"Dororo"}) {
			t.Errorf("C=%d: Parodies = %v, want [Dororo]", ch, res.Parodies)
		}
		if !slices.Equal(res.Editions, []string{"完全版", "01-12完"}) {
			t.Errorf("C=%d: Editions = %v, want [完全版 01-12完]", ch, res.Editions)
		}

		// Co-author role prefix splitting: "原作:ONE、作画:村田雄介"
		coRes := eng.ParseFilename("[死亡笔记][原作:ONE、作画:村田雄介]")
		if !slices.Equal(coRes.Authors, []string{"ONE", "村田雄介"}) {
			t.Errorf("C=%d: role-prefixed Authors = %v, want [ONE 村田雄介]", ch, coRes.Authors)
		}
	}

	// Verify span breaks cleanly across SEP_CHAR ('\u241E') for >192-rune strings.
	longTags := map[rune]int{'甲': MicroTagBTitle, '乙': MicroTagBTitle, '完': MicroTagEditionVolMedia, '全': MicroTagEditionVolMedia, '版': MicroTagEditionVolMedia}
	eng := buildDeterministicTaggingMASM(t, 64, longTags)
	longStr := strings.Repeat("甲", 140) + strings.Repeat("乙", 60) + " [完全版]"
	res := eng.ParseFilename(longStr)
	for _, title := range res.Titles {
		if strings.ContainsRune(title, masmSepRune) {
			t.Fatalf("SEP_CHAR leaked into extracted title: %q", title)
		}
	}
	if len(res.Titles) != 2 {
		t.Fatalf("expected 2 separate title spans split across SEP_CHAR, got %v", res.Titles)
	}
	if !slices.Equal(res.Editions, []string{"完全版"}) {
		t.Fatalf("expected trailing edition preserved across window, got %v", res.Editions)
	}

	// Empty and nil safety
	if em, tags := eng.InferHeadARaw(""); len(em) != MicroNumTags || len(tags) != 1 {
		t.Fatalf("InferHeadARaw('') = (%d, %d), want (10, 1)", len(em), len(tags))
	}
	if emptyRes := eng.ParseFilename(""); len(emptyRes.WindowRunes) != 0 || len(emptyRes.Titles) != 0 {
		t.Fatalf("ParseFilename('') = %+v, want zero value", emptyRes)
	}
	var nilEng *MicroEngine
	if em, tags := nilEng.InferHeadARaw("abc"); em != nil || tags != nil {
		t.Fatalf("nil engine InferHeadARaw returned non-nil")
	}
	if res := nilEng.ParseFilename("abc"); len(res.Titles) != 0 {
		t.Fatalf("nil engine ParseFilename returned non-empty")
	}
	if logit, prob := nilEng.ScoreHeadB([32]float32{}); logit != 0 || prob != 0.5 {
		t.Fatalf("nil engine ScoreHeadB = (%v, %v), want (0, 0.5)", logit, prob)
	}
}

// TestPythonReferenceParityNonZeroTCNAndHeadB compares Go's full forward pass
// (non-zero eChar/eUni/eBi, 16-dim structural features, Stem, all 5 dilated TCN
// blocks, classifier, CRF Viterbi, and Head B MLP) against golden values produced
// by the exact Python reference logic from tools/colab_train_scrape_micro.py.
func TestPythonReferenceParityNonZeroTCNAndHeadB(t *testing.T) {
	t.Parallel()

	var state uint32 = 4502026
	nextVal := func(scale float64) float32 {
		state = state*1664525 + 1013904223
		u := (float64(state)/4294967296.0)*2.0 - 1.0
		return float32(u * scale)
	}
	fill := func(dst []float32, scale float64) {
		for i := range dst {
			dst[i] = nextVal(scale)
		}
	}

	cfg := defaultTestMASMConfig(64)
	cfg.temperature = 1.25
	vocabChars := []rune("\u241e[]()灌篮高手井上雄彦东立01-31完")
	cfg.vocab[0] = 0
	for i, r := range vocabChars {
		cfg.vocab[i+1] = uint32(r)
	}
	fill(cfg.eChar, 0.2)
	fill(cfg.eUni, 0.2)
	fill(cfg.eBi, 0.2)
	fill(cfg.stemW, 0.15)
	fill(cfg.stemB, 0.05)
	for i := range cfg.blocks {
		fill(cfg.blocks[i].dwW, 0.2)
		fill(cfg.blocks[i].dwB, 0.05)
		fill(cfg.blocks[i].pwW, 0.1)
		fill(cfg.blocks[i].pwB, 0.05)
	}
	fill(cfg.clsW, 0.15)
	fill(cfg.clsB, 0.05)
	fill(cfg.crfStart, 0.2)
	fill(cfg.crfEnd, 0.2)
	fill(cfg.crfTrans, 0.2)
	fill(cfg.hbL1W, 0.15)
	fill(cfg.hbL1B, 0.05)
	fill(cfg.hbL2W, 0.15)
	fill(cfg.hbL2B, 0.05)
	fill(cfg.hbL3W, 0.15)
	fill(cfg.hbL3B, 0.05)

	eng, err := LoadMicroEngine(serializeTestMASM(cfg))
	if err != nil {
		t.Fatal(err)
	}

	text := "[灌篮高手][井上雄彦] (C103) 《测试》 01-31完"
	em, path := eng.InferHeadARaw(text)

	wantPath := make([]int, 31)
	for i := range wantPath {
		wantPath[i] = 4
	}
	if !slices.Equal(path, wantPath) {
		t.Fatalf("Viterbi path mismatch:\ngot:  %v\nwant: %v", path, wantPath)
	}

	wantLogits := map[int][]float64{
		0:  {0.045057, 0.065412, 0.003422, -0.022053, 0.049224, 0.021524, -0.001709, 0.045612, -0.03409, -0.051122},
		1:  {0.046152, 0.065326, 0.004452, -0.022278, 0.045931, 0.020091, -0.001563, 0.046061, -0.035605, -0.051656},
		15: {0.047814, 0.06493, 0.000454, -0.023563, 0.047251, 0.0225, -0.001425, 0.045741, -0.036317, -0.054172},
		30: {0.046703, 0.066246, 0.002852, -0.021971, 0.045237, 0.019518, -0.002498, 0.049335, -0.032854, -0.054047},
	}
	for pos, want := range wantLogits {
		for tag := 0; tag < MicroNumTags; tag++ {
			got := float64(em[pos*MicroNumTags+tag])
			if math.Abs(got-want[tag]) >= 1e-5 {
				t.Errorf("emission[%d][%d] = %.7f, want %.7f (diff %.2e >= 1e-5)",
					pos, tag, got, want[tag], math.Abs(got-want[tag]))
			}
		}
	}

	var feat [32]float32
	for i := range feat {
		feat[i] = float32((i%7)-2) * 0.15
	}
	logit, prob := eng.ScoreHeadB(feat)
	if math.Abs(float64(logit)-(-0.0053269)) >= 1e-5 {
		t.Errorf("Head B logit = %.7f, want -0.0053269", logit)
	}
	if math.Abs(prob-0.4989346) >= 1e-5 {
		t.Errorf("Head B prob = %.7f, want 0.4989346", prob)
	}
}

func TestScoreHeadBExactHandCalcAndTemperatureMonotonicity(t *testing.T) {
	t.Parallel()

	buildHeadB := func(temp float32, sign float32) *MicroEngine {
		cfg := defaultTestMASMConfig(64)
		cfg.temperature = temp
		// Active neuron 0 in layer 1: w1[0,0] = 2.0, b1[0] = 0.5
		cfg.hbL1W[0] = 2.0
		cfg.hbL1B[0] = 0.5
		// Active neuron 0 in layer 2: w2[0,0] = 1.5, b2[0] = -0.25
		cfg.hbL2W[0] = 1.5
		cfg.hbL2B[0] = -0.25
		// Output layer: w3[0] = sign * 1.2, b3[0] = sign * 0.4
		cfg.hbL3W[0] = sign * 1.2
		cfg.hbL3B[0] = sign * 0.4

		eng, err := LoadMicroEngine(serializeTestMASM(cfg))
		if err != nil {
			t.Fatal(err)
		}
		return eng
	}

	var feat [32]float32
	feat[0] = 0.75

	// Hand calculation for sign = +1, T = 1.5:
	z1 := 2.0*0.75 + 0.5 // 2.0
	h1 := z1 / (1.0 + math.Exp(-z1))
	z2 := 1.5*h1 - 0.25
	h2 := z2 / (1.0 + math.Exp(-z2))
	wantLogit := 1.2*h2 + 0.4
	wantProb := 1.0 / (1.0 + math.Exp(-(wantLogit / 1.5)))

	eng := buildHeadB(1.5, 1.0)
	gotLogit, gotProb := eng.ScoreHeadB(feat)
	if math.Abs(float64(gotLogit)-wantLogit) > 1e-5 {
		t.Fatalf("logit = %.7f, want %.7f", gotLogit, wantLogit)
	}
	if math.Abs(gotProb-wantProb) > 1e-6 {
		t.Fatalf("prob = %.7f, want %.7f", gotProb, wantProb)
	}

	// Positive logit: increasing T strictly decreases prob toward 0.5.
	temps := []float32{0.5, 1.0, 2.0, 4.0}
	prevProb := 1.0
	for _, temp := range temps {
		_, p := buildHeadB(temp, 1.0).ScoreHeadB(feat)
		if !(p > 0.5 && p < prevProb) {
			t.Fatalf("positive logit temperature monotonicity violated at T=%v: p=%v prev=%v", temp, p, prevProb)
		}
		prevProb = p
	}

	// Negative logit: increasing T strictly increases prob toward 0.5.
	prevProb = 0.0
	for _, temp := range temps {
		_, p := buildHeadB(temp, -1.0).ScoreHeadB(feat)
		if !(p < 0.5 && p > prevProb) {
			t.Fatalf("negative logit temperature monotonicity violated at T=%v: p=%v prev=%v", temp, p, prevProb)
		}
		prevProb = p
	}

	// Clamping at ±40 must remain finite and well-behaved.
	extremeCfg := defaultTestMASMConfig(64)
	extremeCfg.temperature = 0.25
	extremeCfg.hbL3B[0] = 500.0
	engHi, err := LoadMicroEngine(serializeTestMASM(extremeCfg))
	if err != nil {
		t.Fatal(err)
	}
	_, pHi := engHi.ScoreHeadB(feat)
	if math.IsNaN(pHi) || pHi <= 0.999999 {
		t.Fatalf("clamped high prob = %v, want ~1.0", pHi)
	}
	extremeCfg.hbL3B[0] = -500.0
	engLo, err := LoadMicroEngine(serializeTestMASM(extremeCfg))
	if err != nil {
		t.Fatal(err)
	}
	_, pLo := engLo.ScoreHeadB(feat)
	if math.IsNaN(pLo) || pLo >= 1e-6 {
		t.Fatalf("clamped low prob = %v, want ~0.0", pLo)
	}
}

func TestExtractHeadAStructuralFeatures(t *testing.T) {
	t.Parallel()

	eng, err := LoadMicroEngine(serializeTestMASM(defaultTestMASMConfig(64)))
	if err != nil {
		t.Fatal(err)
	}

	// Case 1: bracket-only string -> has_outside == 0, open increments before, close decrements after.
	sc := &microScratch{}
	winOnly, _ := ApplyHeadTailWindow("[A(あ)]")
	L := eng.extractHeadAFeaturesInto(winOnly, sc)
	if L != 6 {
		t.Fatalf("L = %d, want 6", L)
	}
	featAt := func(pos, dim int) float32 {
		return sc.structF[pos*masmDStruct+dim]
	}
	// pos 0 '[': d_sq=1, sq_group=1, open_all=1, outside=0, has_outside=0
	if featAt(0, 1) != float32(1)/3.0 || featAt(0, 4) != float32(1)/8.0 || featAt(0, 5) != 1.0 || featAt(0, 13) != 0.0 || featAt(0, 15) != 0.0 {
		t.Errorf("pos 0 '[' unexpected struct features: %v", sc.structF[:masmDStruct])
	}
	// pos 3 'あ': d_sq=1, d_par=1, hiragana=1, nested(sf[14])=1
	if featAt(3, 1) != float32(1)/3.0 || featAt(3, 2) != float32(1)/3.0 || featAt(3, 9) != 1.0 || featAt(3, 14) != 1.0 {
		t.Errorf("pos 3 'あ' unexpected struct features: %v", sc.structF[3*masmDStruct:4*masmDStruct])
	}
	// pos 4 ')': close_all=1 while STILL observing d_par=1 before decrement!
	if featAt(4, 2) != float32(1)/3.0 || featAt(4, 6) != 1.0 || featAt(4, 14) != 1.0 {
		t.Errorf("pos 4 ')' unexpected struct features: %v", sc.structF[4*masmDStruct:5*masmDStruct])
	}
	// pos 5 ']': d_par already 0, d_sq still 1 before decrement, close_all=1
	if featAt(5, 1) != float32(1)/3.0 || featAt(5, 2) != 0.0 || featAt(5, 6) != 1.0 || featAt(5, 14) != 0.0 {
		t.Errorf("pos 5 ']' unexpected struct features: %v", sc.structF[5*masmDStruct:6*masmDStruct])
	}

	// Case 2: text outside brackets with katakana, digit, ang brackets, and separator -> has_outside == 1
	winOut, _ := ApplyHeadTailWindow("[社] 《カ9》-汉")
	L2 := eng.extractHeadAFeaturesInto(winOut, sc)
	if L2 != len(winOut) {
		t.Fatalf("L2 = %d, want %d", L2, len(winOut))
	}
	for pos := 0; pos < L2; pos++ {
		if featAt(pos, 15) != 1.0 {
			t.Fatalf("pos %d has_outside = %v, want 1.0", pos, featAt(pos, 15))
		}
	}
	// 'カ' at index 5: d_ang=1 (sf[3]=0.5), katakana=1 (sf[10]=1), outside=1 (sf[13]=1)
	if featAt(5, 3) != 0.5 || featAt(5, 10) != 1.0 || featAt(5, 13) != 1.0 {
		t.Errorf("pos 5 'カ' unexpected struct features: %v", sc.structF[5*masmDStruct:6*masmDStruct])
	}
	// '9' at index 6: digit=1 (sf[12]=1)
	if featAt(6, 12) != 1.0 {
		t.Errorf("pos 6 '9' digit flag = %v, want 1.0", featAt(6, 12))
	}
	// '-' at index 8: sep_char=1 (sf[7]=1)
	if featAt(8, 7) != 1.0 {
		t.Errorf("pos 8 '-' sep flag = %v, want 1.0", featAt(8, 7))
	}
	// '汉' at index 9: han=1 (sf[8]=1)
	if featAt(9, 8) != 1.0 {
		t.Errorf("pos 9 '汉' han flag = %v, want 1.0", featAt(9, 8))
	}
}

func TestMicroEngineEmbeddedGoldenParity(t *testing.T) {
	eng := DefaultMicroEngine()
	if eng == nil {
		t.Fatalf("DefaultMicroEngine() = nil, want embedded MASM v3 model")
	}
	if !eng.HasCrossEncoder() || !eng.HasGateScan() || !eng.HasBiEncoder() {
		t.Fatalf("DefaultMicroEngine() missing v3 capabilities: ce=%v gateScan=%v biEnc=%v",
			eng.HasCrossEncoder(), eng.HasGateScan(), eng.HasBiEncoder())
	}
	verifyMASMV2GoldenParity(t, filepath.Join("assets", "scrape_micro_v3.masm"), filepath.Join("testdata", "micro_v3_golden.json"))
}

func TestMicroEngineLongTitleHeadTailWindowRetainsTailTags(t *testing.T) {
	eng := DefaultMicroEngine()
	if eng == nil {
		t.Fatalf("DefaultMicroEngine() = nil")
	}
	longName := "[作者甲][示例长标题] " + strings.Repeat("超长副标题内容", 40) + " (Original) [中国翻訳][DL版][01-14完]"
	win, origIdx := ApplyHeadTailWindow(longName)
	wantLen := masmWindowHead + 1 + masmWindowTail
	if len(origIdx) != len(win) || len(win) != wantLen {
		t.Fatalf("window len=%d origIdx=%d want %d", len(win), len(origIdx), wantLen)
	}
	if !slices.Contains(win, masmSepRune) {
		t.Fatalf("expected separator rune U+241E in truncated head+tail window")
	}
	winStr := string(win)
	for _, tailTag := range []string{"[中国翻訳]", "[DL版]", "[01-14完]"} {
		if !strings.Contains(winStr, tailTag) {
			t.Fatalf("tail tag %q lost from 192-rune head+tail window: %q", tailTag, winStr)
		}
	}
	parsed := eng.ParseFilename(longName)
	if len(parsed.Titles) == 0 {
		t.Fatalf("expected embedded Head A to extract title from long windowed filename, got %+v", parsed)
	}
}

func TestLoadMicroEngineRejectsCorruptedNonFiniteAndNegativeScaleTensors(t *testing.T) {
	t.Parallel()

	reCRC := func(blob []byte) []byte {
		out := append([]byte(nil), blob...)
		sum := crc32.ChecksumIEEE(out[:len(out)-4])
		binary.LittleEndian.PutUint32(out[len(out)-4:], sum)
		return out
	}

	// 1. MASM v1: f16 NaN, f16 +Inf, f32 NaN, f32 -Inf must be rejected.
	for _, tc := range []struct {
		name   string
		mutate func(cfg *testMASMConfig)
	}{
		{"v1_f16_nan", func(cfg *testMASMConfig) { cfg.eChar[0] = float32(math.NaN()) }},
		{"v1_f16_pos_inf", func(cfg *testMASMConfig) { cfg.stemW[0] = float32(math.Inf(1)) }},
		{"v1_f32_nan", func(cfg *testMASMConfig) { cfg.hbL1W[0] = float32(math.NaN()) }},
		{"v1_f32_neg_inf", func(cfg *testMASMConfig) { cfg.crfStart[0] = float32(math.Inf(-1)) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := defaultTestMASMConfig(16)
			tc.mutate(&cfg)
			blob := serializeTestMASM(cfg)
			if _, err := LoadMicroEngine(blob); err == nil {
				t.Fatalf("LoadMicroEngine accepted corrupted %s tensor", tc.name)
			}
		})
	}

	// 2. MASM v2: mutate embedded v2 binary at known tensor offsets (f16 eCharS scale,
	// f32 stemWS scale, f32 stemB weight) with NaN, Inf, and negative scale.
	if len(embeddedScrapeMicroModel) < masmV2HeaderSize+4 {
		t.Fatal("embeddedScrapeMicroModel missing")
	}
	readU32 := func(off int) int {
		return int(binary.LittleEndian.Uint32(embeddedScrapeMicroModel[off : off+4]))
	}
	numBlocks := readU32(12)
	vocabSize := readU32(32)
	uniBuckets := readU32(36)
	biBuckets := readU32(40)
	dChar := readU32(44)
	dBi := readU32(48)
	dStruct := readU32(52)
	channels := readU32(8)
	dIn := dChar + dBi + dStruct

	hdrSize := masmV2HeaderSize
	if readU32(4) >= masmVersionV3 {
		hdrSize = masmV3HeaderSize
	}
	eCharSOff := hdrSize + numBlocks*4 + vocabSize*4 + vocabSize*dChar
	stemWSOff := eCharSOff + vocabSize*2 +
		uniBuckets*dChar + uniBuckets*2 +
		biBuckets*dBi + biBuckets*2 +
		channels*dIn
	stemBOff := stemWSOff + channels*4

	for _, tc := range []struct {
		name   string
		mutate func(b []byte)
	}{
		{
			name: "v2_f16_scale_nan",
			mutate: func(b []byte) {
				binary.LittleEndian.PutUint16(b[eCharSOff:eCharSOff+2], 0x7E00) // f16 qNaN
			},
		},
		{
			name: "v2_f16_scale_inf",
			mutate: func(b []byte) {
				binary.LittleEndian.PutUint16(b[eCharSOff:eCharSOff+2], 0x7C00) // f16 +Inf
			},
		},
		{
			name: "v2_f16_scale_negative",
			mutate: func(b []byte) {
				binary.LittleEndian.PutUint16(b[eCharSOff:eCharSOff+2], float32ToFloat16(-0.5))
			},
		},
		{
			name: "v2_f32_scale_negative",
			mutate: func(b []byte) {
				binary.LittleEndian.PutUint32(b[stemWSOff:stemWSOff+4], math.Float32bits(-1.0))
			},
		},
		{
			name: "v2_f32_weight_nan",
			mutate: func(b []byte) {
				binary.LittleEndian.PutUint32(b[stemBOff:stemBOff+4], math.Float32bits(float32(math.NaN())))
			},
		},
		{
			name: "v2_f32_weight_inf",
			mutate: func(b []byte) {
				binary.LittleEndian.PutUint32(b[stemBOff:stemBOff+4], math.Float32bits(float32(math.Inf(-1))))
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			blob := append([]byte(nil), embeddedScrapeMicroModel...)
			tc.mutate(blob)
			blob = reCRC(blob)
			if _, err := LoadMicroEngine(blob); err == nil {
				t.Fatalf("LoadMicroEngine accepted corrupted %s tensor", tc.name)
			}
		})
	}
}

func TestDotInt8MinInt8MatchesScalarBitExact(t *testing.T) {
	t.Parallel()

	for _, n := range []int{1, 7, 15, 16, 17, 31, 32, 33, 48, 64, 96} {
		a := make([]int8, n)
		b := make([]int8, n)
		for i := range n {
			a[i] = -128
			b[i] = -128
		}
		if got, want := DotInt8(a, b), DotInt8Scalar(a, b); got != want {
			t.Fatalf("DotInt8(-128,-128) len=%d: got=%d want=%d", n, got, want)
		}

		// Mix -128 at a single lane inside a longer vector (tail and SIMD body lanes).
		for _, pos := range []int{0, n / 2, n - 1} {
			for i := range n {
				a[i] = int8((i*17)%251 - 125)
				b[i] = int8((i*31)%251 - 125)
			}
			a[pos] = -128
			b[pos] = -128
			if got, want := DotInt8(a, b), DotInt8Scalar(a, b); got != want {
				t.Fatalf("DotInt8(single -128 at %d) len=%d: got=%d want=%d", pos, n, got, want)
			}
			a[pos] = 127
			b[pos] = -128
			if got, want := DotInt8(a, b), DotInt8Scalar(a, b); got != want {
				t.Fatalf("DotInt8(127,-128 at %d) len=%d: got=%d want=%d", pos, n, got, want)
			}
		}
	}
}

func TestQuantizeRowInt8NonFiniteAndShortDst(t *testing.T) {
	t.Parallel()

	// 1. Non-finite inputs (NaN / +Inf / -Inf) must safely clear dst and return 0.
	for _, tc := range []struct {
		name string
		src  []float32
	}{
		{"nan", []float32{1.0, float32(math.NaN()), -2.0}},
		{"pos_inf", []float32{float32(math.Inf(1)), 0.5, -0.5}},
		{"neg_inf", []float32{0.5, -0.5, float32(math.Inf(-1))}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dst := []int8{7, 8, 9, 10}
			scale := QuantizeRowInt8(tc.src, dst)
			if scale != 0 {
				t.Fatalf("QuantizeRowInt8(%s) scale = %v, want 0", tc.name, scale)
			}
			for i, v := range dst {
				if v != 0 {
					t.Fatalf("QuantizeRowInt8(%s) dst[%d] = %d, want 0", tc.name, i, v)
				}
			}
		})
	}

	// 2. Short dst must panic with a clear diagnostic message.
	t.Run("short_dst_panics", func(t *testing.T) {
		defer func() {
			r := recover()
			if r == nil {
				t.Fatal("expected panic when dst is shorter than src")
			}
			msg, ok := r.(string)
			if !ok || !strings.Contains(msg, "dst shorter than src") {
				t.Fatalf("unexpected panic value: %v", r)
			}
		}()
		QuantizeRowInt8([]float32{1, 2, 3, 4}, make([]int8, 2))
	})
}
