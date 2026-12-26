package bangumi

import (
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"database/sql"
	"encoding/binary"
	"fmt"
	"hash/crc32"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/testsqlplan"
)

func packPhonV3Entry(mandInit, mandFin, cantInit, jpOnInit, jpOnFin, jpKunInit, jpKunFin uint8) uint32 {
	encodeJPFin := func(tok uint8) uint32 {
		if tok < PhonA || tok > PhonONG {
			return 0
		}
		return uint32(tok - PhonA + 1)
	}
	return uint32(mandFin&0x3F) |
		(uint32(mandInit&0x0F) << 6) |
		(uint32(cantInit&0x0F) << 10) |
		(uint32(jpOnInit&0x0F) << 14) |
		(encodeJPFin(jpOnFin) << 18) |
		(uint32(jpKunInit&0x0F) << 23) |
		(encodeJPFin(jpKunFin) << 27)
}

type syntheticPhonV3TrieItem struct {
	key    string
	tokens []uint8
}

func buildSyntheticPhonV3GZ(t *testing.T, runes map[rune]uint32, trie []syntheticPhonV3TrieItem) []byte {
	t.Helper()
	tbl := make([]uint32, phonRuneCount)
	// Preserve existing embedded v2 Mandarin/Cantonese entries so standard tests stay realistic.
	if base := loadCJKPhoneticTable(); base != nil && len(base.table) == phonRuneCount {
		copy(tbl, base.table)
	}
	for r, val := range runes {
		if r < phonBaseRune || r >= phonBaseRune+phonRuneCount {
			t.Fatalf("rune U+%04X out of BMP Han range", r)
		}
		tbl[r-phonBaseRune] = val
	}

	var raw bytes.Buffer
	raw.WriteString(phonMagic)
	_ = binary.Write(&raw, binary.LittleEndian, uint32(phonVersionV3))
	_ = binary.Write(&raw, binary.LittleEndian, uint32(phonBaseRune))
	_ = binary.Write(&raw, binary.LittleEndian, uint32(phonRuneCount))
	_ = binary.Write(&raw, binary.LittleEndian, uint32(len(trie)))
	for _, v := range tbl {
		_ = binary.Write(&raw, binary.LittleEndian, v)
	}
	for _, item := range trie {
		kb := []byte(item.key)
		raw.WriteByte(byte(len(kb)))
		raw.Write(kb)
		raw.WriteByte(byte(len(item.tokens)))
		raw.Write(item.tokens)
	}
	crc := crc32.ChecksumIEEE(raw.Bytes())
	_ = binary.Write(&raw, binary.LittleEndian, crc)

	var gz bytes.Buffer
	gw := gzip.NewWriter(&gz)
	if _, err := gw.Write(raw.Bytes()); err != nil {
		t.Fatalf("gzip write: %v", err)
	}
	if err := gw.Close(); err != nil {
		t.Fatalf("gzip close: %v", err)
	}
	return gz.Bytes()
}

func TestPhoneticV3OnKunAndTrieRomajiAlignment(t *testing.T) {
	runeMap := map[rune]uint32{
		// 鬼: Mand gui, JP On=ki, JP Kun=o
		'鬼': packPhonV3Entry(PhonK, PhonUI, PhonK, PhonK, PhonI, 0, PhonO),
		// 滅: Mand mie, JP On=me (multi-mora me+z via trie)
		'滅': packPhonV3Entry(PhonM, PhonIE, PhonM, PhonM, PhonE, 0, 0),
		// 推: Mand tui, JP On=sui (multi-mora oshi via trie)
		'推': packPhonV3Entry(PhonT, PhonUI, PhonT, PhonS, PhonUI, 0, 0),
		// 刃: Mand ren, JP On=ji, JP Kun=yai
		'刃': packPhonV3Entry(PhonR, PhonEN, PhonY, PhonJ, PhonI, PhonY, PhonAI),
		// 星: Mand xing, JP On=sei, JP Kun=ho
		'星': packPhonV3Entry(PhonS, PhonENG, PhonS, PhonS, PhonEI, PhonH, PhonO),
	}
	trie := []syntheticPhonV3TrieItem{
		{key: "薬屋", tokens: []uint8{PhonK, PhonU, PhonS, PhonU, PhonR, PhonI, PhonY, PhonA}},
		{key: "推しの子", tokens: []uint8{PhonO, PhonS, PhonI, PhonN, PhonO, PhonK, PhonO}},
		{key: "物語", tokens: []uint8{PhonM, PhonO, PhonN, PhonO, PhonK, PhonA, PhonT, PhonA, PhonR, PhonI}},
		{key: "推", tokens: []uint8{PhonO, PhonS, PhonI}},
		{key: "滅", tokens: []uint8{PhonM, PhonE, PhonZ}},
	}
	gzData := buildSyntheticPhonV3GZ(t, runeMap, trie)

	// 1. Valid PHON v3 loads cleanly.
	phonV3, err := loadCJKPhoneticFromBytes(gzData)
	if err != nil {
		t.Fatalf("loadCJKPhoneticFromBytes(v3): %v", err)
	}
	if phonV3.version != phonVersionV3 || len(phonV3.table) != phonRuneCount {
		t.Fatalf("unexpected v3 metadata: ver=%d len=%d", phonV3.version, len(phonV3.table))
	}

	// 2. Corrupted CRC32 must be rejected.
	gr, err := gzip.NewReader(bytes.NewReader(gzData))
	if err != nil {
		t.Fatal(err)
	}
	var rawBuf bytes.Buffer
	if _, err := rawBuf.ReadFrom(gr); err != nil {
		t.Fatal(err)
	}
	_ = gr.Close()
	badRaw := append([]byte(nil), rawBuf.Bytes()...)
	badRaw[len(badRaw)-1] ^= 0xFF
	var badGZ bytes.Buffer
	gw := gzip.NewWriter(&badGZ)
	_, _ = gw.Write(badRaw)
	_ = gw.Close()
	if _, err := loadCJKPhoneticFromBytes(badGZ.Bytes()); err == nil {
		t.Fatal("expected CRC32 mismatch error for corrupted PHON v3")
	}

	// 3. Out-of-range JP final code (>22) must be rejected.
	badFinRaw := append([]byte(nil), rawBuf.Bytes()...)
	offEntry := 20 + int('鬼'-phonBaseRune)*4
	badVal := binary.LittleEndian.Uint32(badFinRaw[offEntry:offEntry+4]) | (uint32(25) << 18)
	binary.LittleEndian.PutUint32(badFinRaw[offEntry:offEntry+4], badVal)
	binary.LittleEndian.PutUint32(badFinRaw[len(badFinRaw)-4:], crc32.ChecksumIEEE(badFinRaw[:len(badFinRaw)-4]))
	var badFinGZ bytes.Buffer
	gw2 := gzip.NewWriter(&badFinGZ)
	_, _ = gw2.Write(badFinRaw)
	_ = gw2.Close()
	if _, err := loadCJKPhoneticFromBytes(badFinGZ.Bytes()); err == nil {
		t.Fatal("expected invalid jpOnFinCode error")
	}

	// 4. Mount PHON v3 and test JP On/Kun/Trie encodings and Romaji alignment.
	restore := SetDefaultCJKPhoneticForTest(phonV3)
	defer restore()

	gotKusuriya := EncodePhoneticTokensJP("薬屋", 64, true)
	wantKusuriya := []uint8{PhonK, PhonU, PhonS, PhonU, PhonR, PhonI, PhonY, PhonA}
	if !slices.Equal(gotKusuriya, wantKusuriya) {
		t.Fatalf("EncodePhoneticTokensJP(薬屋) = %v, want %v", gotKusuriya, wantKusuriya)
	}

	// Greedy longest-match: 推しの子 must match 4-rune entry instead of 1-rune 推 + kana.
	gotOshiNoKo := EncodePhoneticTokensJP("推しの子", 64, true)
	wantOshiNoKo := []uint8{PhonO, PhonS, PhonI, PhonN, PhonO, PhonK, PhonO}
	if !slices.Equal(gotOshiNoKo, wantOshiNoKo) {
		t.Fatalf("EncodePhoneticTokensJP(推しの子) = %v, want %v", gotOshiNoKo, wantOshiNoKo)
	}
	gotOshi := EncodePhoneticTokensJP("推", 64, true)
	wantOshi := []uint8{PhonO, PhonS, PhonI}
	if !slices.Equal(gotOshi, wantOshi) {
		t.Fatalf("EncodePhoneticTokensJP(推) = %v, want %v", gotOshi, wantOshi)
	}

	// Per-rune JP On + trie multi-mora: 鬼滅 -> ki + me + z.
	gotKimetsu := EncodePhoneticTokensJP("鬼滅", 64, false)
	wantKimetsu := []uint8{PhonK, PhonI, PhonM, PhonE, PhonZ}
	if !slices.Equal(gotKimetsu, wantKimetsu) {
		t.Fatalf("EncodePhoneticTokensJP(鬼滅) = %v, want %v", gotKimetsu, wantKimetsu)
	}
	// Per-rune On vs Kun distinction on 星: On=sei vs Kun=ho.
	if skOn := PhoneticSkeletonTokensJP("星", false); !slices.Equal(skOn, []string{"se"}) {
		t.Fatalf("PhoneticSkeletonTokensJP(星, On) = %v, want [se]", skOn)
	}
	if skKun := PhoneticSkeletonTokensJP("星", true); !slices.Equal(skKun, []string{"ho"}) {
		t.Fatalf("PhoneticSkeletonTokensJP(星, Kun) = %v, want [ho]", skKun)
	}

	// Romaji <-> Kanji+Kana cross-lingual F1 >= 0.75.
	f1Kusuriya := PhoneticSkeletonF1("Kusuriya no Hitorigoto", "薬屋のひとりごと")
	if f1Kusuriya < 0.75 {
		t.Fatalf("PhoneticSkeletonF1(Kusuriya no Hitorigoto, 薬屋のひとりごと) = %.4f, want >= 0.75", f1Kusuriya)
	}
	f1Oshi := PhoneticSkeletonF1("Oshi no Ko", "推しの子")
	if f1Oshi < 0.99 {
		t.Fatalf("PhoneticSkeletonF1(Oshi no Ko, 推しの子) = %.4f, want >= 0.99", f1Oshi)
	}

	// 5. End-to-end Tier 2E bgm_phonetic_fts recall from unseen Romaji query -> Kanji+Kana title.
	ctx := context.Background()
	tmpDir := t.TempDir()
	zipPath := filepath.Join(tmpDir, "phon_v3_dump.zip")
	zf, err := os.Create(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(zf)
	w, err := zw.Create("subject.jsonlines")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write([]byte(`{"id":901,"type":1,"platform":1001,"series":true,"name":"薬屋のひとりごと","name_cn":"","infobox":"{{Infobox animanga/Manga\n|作者=虚构作者丙\n}}","rank":120,"score":8.6}` + "\n"))
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	_ = zf.Close()

	idx, err := NewArchiveIndex(filepath.Join(tmpDir, "idx"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer idx.Close()
	if err := idx.ImportFromZipFileWithDigest(ctx, zipPath, "phon-v3.zip", "2026-12-26", "sha256:phonv3test"); err != nil {
		t.Fatalf("ImportFromZipFileWithDigest: %v", err)
	}
	if err := idx.WaitFTSReady(ctx); err != nil {
		t.Fatalf("WaitFTSReady: %v", err)
	}
	hits, err := idx.SearchDetailed(ctx, ParseSeriesName("Kusuriya no Hitorigoto"), false, 10)
	if err != nil {
		t.Fatalf("SearchDetailed: %v", err)
	}
	found901 := false
	for _, h := range hits {
		if h.Candidate.ID == 901 && h.RecallTier == RecallTierPhonetic {
			found901 = true
		}
	}
	if !found901 {
		t.Fatalf("expected subject #901 via RecallTierPhonetic for Romaji query, got %+v", hits)
	}
}

type syntheticMasmV3Spec struct {
	channels   int
	numBlocks  int
	kernelSize int
	vocabRunes []rune
	uniBuckets int
	biBuckets  int
	dChar      int
	dBi        int
	ceCharC    int
	cePhonC    int
	flags      uint32
	confBeta   float32
	confMatchQ [ConformalNumBuckets]float32
	confAmbigQ [ConformalNumBuckets]float32
	seed       int64
}

type syntheticMasmV3Offsets struct {
	eCharQOff     int
	gateScanWQOff int
	biEncL1WQOff  int
}

func float32ToFloat16Bits(f float32) uint16 {
	bits := math.Float32bits(f)
	sign := uint16((bits >> 16) & 0x8000)
	exp := int((bits>>23)&0xFF) - 127 + 15
	frac := bits & 0x007FFFFF
	if exp <= 0 {
		return sign
	}
	if exp >= 31 {
		return sign | 0x7C00
	}
	return sign | uint16(exp<<10) | uint16(frac>>13)
}

func buildSyntheticMasmV3(t *testing.T, spec syntheticMasmV3Spec) ([]byte, syntheticMasmV3Offsets) {
	t.Helper()
	rng := rand.New(rand.NewSource(spec.seed))
	var offsets syntheticMasmV3Offsets
	var buf bytes.Buffer

	writeU32 := func(v uint32) { _ = binary.Write(&buf, binary.LittleEndian, v) }
	writeF32 := func(v float32) { _ = binary.Write(&buf, binary.LittleEndian, math.Float32bits(v)) }
	writeF16 := func(v float32) { _ = binary.Write(&buf, binary.LittleEndian, float32ToFloat16Bits(v)) }
	writeRandI8 := func(n int) {
		for i := 0; i < n; i++ {
			v := int8(rng.Intn(255) - 127) // strictly [-127, 127], never -128
			buf.WriteByte(byte(v))
		}
	}
	writeRandScaleF16 := func(n int) {
		for i := 0; i < n; i++ {
			writeF16(0.01 + rng.Float32()*0.04)
		}
	}
	writeRandScaleF32 := func(n int) {
		for i := 0; i < n; i++ {
			writeF32(0.005 + rng.Float32()*0.02)
		}
	}
	writeRandBiasF32 := func(n int) {
		for i := 0; i < n; i++ {
			writeF32((rng.Float32() - 0.5) * 0.2)
		}
	}
	writeRandF16 := func(n int) {
		for i := 0; i < n; i++ {
			writeF16((rng.Float32() - 0.5) * 0.3)
		}
	}

	c := spec.channels
	nb := spec.numBlocks
	ks := spec.kernelSize
	vSize := len(spec.vocabRunes)
	dIn := spec.dChar + spec.dBi + masmDStruct
	hasGlobalCtx := (spec.flags & masmV2FlagGlobalCtx) != 0
	hasCE := (spec.flags & masmV2FlagCrossEncoder) != 0
	hasGateScan := (spec.flags & masmV3FlagGateScan) != 0
	hasBiEncoder := (spec.flags & masmV3FlagBiEncoder) != 0

	// 208-byte v3 header
	buf.WriteString(masmMagic)
	writeU32(masmVersionV3)
	writeU32(uint32(c))
	writeU32(uint32(nb))
	writeU32(uint32(ks))
	writeU32(masmWindowMax)
	writeU32(masmWindowHead)
	writeU32(masmWindowTail)
	writeU32(uint32(vSize))
	writeU32(uint32(spec.uniBuckets))
	writeU32(uint32(spec.biBuckets))
	writeU32(uint32(spec.dChar))
	writeU32(uint32(spec.dBi))
	writeU32(masmDStruct)
	writeU32(MicroNumTags)
	writeU32(masmV2StructDim)
	writeU32(uint32(spec.ceCharC))
	writeU32(uint32(spec.cePhonC))
	writeU32(PhonVocabSize)
	writeF32(1.0) // headBTemp
	writeF32(1.0) // ceTemp
	writeF32(0.0) // ceOODBias
	writeF32(1.0) // ceTailScale
	writeU32(spec.flags)
	if hasBiEncoder {
		writeU32(masmV3BiEncDim)
	} else {
		writeU32(0)
	}
	writeF32(spec.confBeta)
	for i := 0; i < ConformalNumBuckets; i++ {
		writeF32(spec.confMatchQ[i])
	}
	for i := 0; i < ConformalNumBuckets; i++ {
		writeF32(spec.confAmbigQ[i])
	}
	writeU32(0) // reserved[0]
	writeU32(0) // reserved[1]
	if buf.Len() != masmV3HeaderSize {
		t.Fatalf("header size=%d want %d", buf.Len(), masmV3HeaderSize)
	}

	// Dilations + vocab
	for i := 0; i < nb; i++ {
		writeU32(uint32(1 << i))
	}
	for _, r := range spec.vocabRunes {
		writeU32(uint32(r))
	}

	// Embeddings
	offsets.eCharQOff = buf.Len()
	writeRandI8(vSize * spec.dChar)
	writeRandScaleF16(vSize)
	writeRandI8(spec.uniBuckets * spec.dChar)
	writeRandScaleF16(spec.uniBuckets)
	writeRandI8(spec.biBuckets * spec.dBi)
	writeRandScaleF16(spec.biBuckets)

	// Stem
	writeRandI8(c * dIn)
	writeRandScaleF32(c)
	writeRandBiasF32(c)

	// TCN blocks
	for i := 0; i < nb; i++ {
		writeRandF16(c * ks)
		writeRandBiasF32(c)
		writeRandI8(2 * c * c)
		writeRandScaleF32(2 * c)
		writeRandBiasF32(2 * c)
	}

	// Optional GlobalCtx
	if hasGlobalCtx {
		writeRandI8(c * 2 * c)
		writeRandScaleF32(c)
		writeRandBiasF32(c)
	}

	// Classifier + CRF
	writeRandF16(MicroNumTags * c)
	writeRandBiasF32(MicroNumTags)
	writeRandBiasF32(MicroNumTags)
	writeRandBiasF32(MicroNumTags)
	writeRandBiasF32(MicroNumTags * MicroNumTags)

	// Head B v2 (40 -> 64 -> 32 -> 2)
	writeRandBiasF32(masmHeadBH1 * masmV2StructDim)
	writeRandBiasF32(masmHeadBH1)
	writeRandBiasF32(masmHeadBH2 * masmHeadBH1)
	writeRandBiasF32(masmHeadBH2)
	writeRandBiasF32(2 * masmHeadBH2)
	writeRandBiasF32(2)

	// Optional MASM-CE
	if hasCE {
		c1 := spec.ceCharC
		c2 := spec.cePhonC
		writeRandI8(c1 * 3 * spec.dChar)
		writeRandScaleF32(c1)
		writeRandBiasF32(c1)
		writeRandI8(c1 * 3 * c1)
		writeRandScaleF32(c1)
		writeRandBiasF32(c1)

		writeRandF16(PhonVocabSize * masmV2CEPhonEmbDim)
		writeRandI8(c2 * 3 * masmV2CEPhonEmbDim)
		writeRandScaleF32(c2)
		writeRandBiasF32(c2)
		writeRandI8(c2 * 3 * c2)
		writeRandScaleF32(c2)
		writeRandBiasF32(c2)

		writeRandBiasF32(masmV2CEFuseH1 * masmV2CEInteractD)
		writeRandBiasF32(masmV2CEFuseH1)
		writeRandBiasF32(masmV2CEFuseH2 * masmV2CEFuseH1)
		writeRandBiasF32(masmV2CEFuseH2)
		writeRandBiasF32(3 * masmV2CEFuseH2)
		writeRandBiasF32(3)
	}

	// Optional v3 GateScan
	if hasGateScan {
		offsets.gateScanWQOff = buf.Len()
		writeRandI8(2 * c * c)
		writeRandScaleF32(2 * c)
		writeRandBiasF32(2 * c)
		writeRandI8(2 * c * c)
		writeRandScaleF32(2 * c)
		writeRandBiasF32(2 * c)
		writeRandI8(c * 2 * c)
		writeRandScaleF32(c)
		writeRandBiasF32(c)
	}

	// Optional v3 BiEncoder
	if hasBiEncoder {
		offsets.biEncL1WQOff = buf.Len()
		inDim := spec.ceCharC + spec.cePhonC
		writeRandI8(masmV3BiEncDim * inDim)
		writeRandScaleF32(masmV3BiEncDim)
		writeRandBiasF32(masmV3BiEncDim)
		writeRandI8(masmV3BiEncDim * masmV3BiEncDim)
		writeRandScaleF32(masmV3BiEncDim)
		writeRandBiasF32(masmV3BiEncDim)
	}

	crc := crc32.ChecksumIEEE(buf.Bytes())
	writeU32(crc)
	return buf.Bytes(), offsets
}

func defaultSyntheticV3Spec() syntheticMasmV3Spec {
	var matchQ [ConformalNumBuckets]float32
	var ambigQ [ConformalNumBuckets]float32
	for i := 0; i < ConformalNumBuckets; i++ {
		matchQ[i] = 0.22 - 0.005*float32(i)
		ambigQ[i] = 0.42 - 0.005*float32(i)
	}
	vocab := []rune{0, '[', ']', '(', ')', ' ', 'A', 'B', 'C', '星', '穹', '物', '语', '薬', '屋'}
	return syntheticMasmV3Spec{
		channels:   16,
		numBlocks:  2,
		kernelSize: 3,
		vocabRunes: vocab,
		uniBuckets: 32,
		biBuckets:  64,
		dChar:      16,
		dBi:        16,
		ceCharC:    16,
		cePhonC:    16,
		flags:      masmV2FlagCrossEncoder | masmV3FlagGateScan | masmV3FlagBiEncoder | masmV3FlagConformal,
		confBeta:   1.0,
		confMatchQ: matchQ,
		confAmbigQ: ambigQ,
		seed:       20261226,
	}
}

func referenceGateScan(eng *MicroEngine, x []float32, L int) []float32 {
	c := eng.channels
	gs := eng.v3GateScan
	hardSig := func(g float32) float32 {
		v := (g + 3.0) / 6.0
		if v < 0 {
			return 0
		}
		if v > 1 {
			return 1
		}
		return v
	}

	hFwd := make([]float32, L*c)
	hBwd := make([]float32, L*c)
	qC := make([]int8, eng.v2CStride)
	proj := make([]float32, 2*c)
	prev := make([]float32, c)
	for t := 0; t < L; t++ {
		s := QuantizeRowInt8(x[t*c:(t+1)*c], qC)
		LinearInt8Row(qC, s, gs.fwdProjWQ, gs.fwdProjWS, gs.fwdProjB, proj, 2*c, eng.v2CStride)
		for ch := 0; ch < c; ch++ {
			r := hardSig(proj[c+ch])
			v := r*prev[ch] + (1.0-r)*proj[ch]
			prev[ch] = v
			hFwd[t*c+ch] = v
		}
	}
	clear(prev)
	for t := L - 1; t >= 0; t-- {
		s := QuantizeRowInt8(x[t*c:(t+1)*c], qC)
		LinearInt8Row(qC, s, gs.bwdProjWQ, gs.bwdProjWS, gs.bwdProjB, proj, 2*c, eng.v2CStride)
		for ch := 0; ch < c; ch++ {
			r := hardSig(proj[c+ch])
			v := r*prev[ch] + (1.0-r)*proj[ch]
			prev[ch] = v
			hBwd[t*c+ch] = v
		}
	}

	out := append([]float32(nil), x...)
	cat := make([]float32, 2*c)
	q2C := make([]int8, gs.mergeStride)
	mOut := make([]float32, c)
	for t := 0; t < L; t++ {
		copy(cat[:c], hFwd[t*c:(t+1)*c])
		copy(cat[c:], hBwd[t*c:(t+1)*c])
		s := QuantizeRowInt8(cat, q2C)
		LinearInt8Row(q2C, s, gs.mergeWQ, gs.mergeWS, gs.mergeB, mOut, c, gs.mergeStride)
		for ch := 0; ch < c; ch++ {
			out[t*c+ch] += mOut[ch]
		}
	}
	return out
}

func TestMasmV3GateScanBiEncoderConformalParity(t *testing.T) {
	spec := defaultSyntheticV3Spec()
	blob, offsets := buildSyntheticMasmV3(t, spec)

	eng, err := LoadMicroEngine(blob)
	if err != nil {
		t.Fatalf("LoadMicroEngine(v3): %v", err)
	}
	if eng.Version() != masmVersionV3 || !eng.HasCrossEncoder() || !eng.HasGateScan() || !eng.HasBiEncoder() || !eng.HasConformal() {
		t.Fatalf("unexpected v3 flags: ver=%d ce=%v gs=%v bi=%v conf=%v",
			eng.Version(), eng.HasCrossEncoder(), eng.HasGateScan(), eng.HasBiEncoder(), eng.HasConformal())
	}
	if eng.CRC32() == 0 {
		t.Fatal("expected non-zero CRC32 on loaded v3 engine")
	}

	// 1. Strict symmetry gate: reject int8(-128) in v2 core, GateScan, and BiEncoder weight blocks.
	for _, tc := range []struct {
		name string
		off  int
	}{
		{"v2_core_eCharQ", offsets.eCharQOff},
		{"v3_gateScan_fwdProjWQ", offsets.gateScanWQOff},
		{"v3_biEncoder_l1WQ", offsets.biEncL1WQOff},
	} {
		mut := append([]byte(nil), blob...)
		mut[tc.off] = 0x80 // int8(-128)
		binary.LittleEndian.PutUint32(mut[len(mut)-4:], crc32.ChecksumIEEE(mut[:len(mut)-4]))
		if _, err := LoadMicroEngine(mut); err == nil {
			t.Fatalf("expected LoadMicroEngine(v3) to reject -128 in %s", tc.name)
		}
	}

	// 2. Micro-GateScan exact numerical parity against reference recurrence + latency budget.
	L := 28
	c := eng.Channels()
	rng := rand.New(rand.NewSource(99))
	xOrig := make([]float32, L*c)
	for i := range xOrig {
		xOrig[i] = (rng.Float32() - 0.5) * 4.0
	}
	wantX := referenceGateScan(eng, xOrig, L)

	gotX := append([]float32(nil), xOrig...)
	sc := eng.acquireScratch()
	sc.qRow = ensureInt8Slice(sc.qRow, max(eng.v2CStride, eng.v3GateScan.mergeStride))
	sc.pwOut = ensureFloat32Slice(sc.pwOut, 2*c)
	eng.applyGateScanV3(gotX, L, sc)
	eng.scratchPool.Put(sc)

	for i := range wantX {
		if diff := math.Abs(float64(gotX[i] - wantX[i])); diff > 1e-6 {
			t.Fatalf("applyGateScanV3 mismatch at [%d]: got=%v want=%v (diff=%v)", i, gotX[i], wantX[i], diff)
		}
	}

	// Full Head A invocation with GateScan active + latency check (< 0.1ms per title on typical C=16/64).
	sampleTitle := "[虚构作者甲] 星穹物语 Vol.01-12 完"
	emV3, tagsV3 := eng.InferHeadARaw(sampleTitle)
	if len(tagsV3) == 0 || len(emV3) != len(tagsV3)*MicroNumTags {
		t.Fatalf("InferHeadARaw returned unexpected shapes: tags=%d em=%d", len(tagsV3), len(emV3))
	}
	// Verify GateScan actually changed emissions compared to identical weights without GateScan.
	origGS := eng.v3GateScan
	eng.v3GateScan = nil
	emNoGS, _ := eng.InferHeadARaw(sampleTitle)
	eng.v3GateScan = origGS
	maxDelta := 0.0
	for i := range emV3 {
		if d := math.Abs(float64(emV3[i] - emNoGS[i])); d > maxDelta {
			maxDelta = d
		}
	}
	if maxDelta < 1e-4 {
		t.Fatalf("expected GateScan to affect Head A emissions, maxDelta=%v", maxDelta)
	}

	const gsIters = 500
	scBench := eng.acquireScratch()
	scBench.qRow = ensureInt8Slice(scBench.qRow, max(eng.v2CStride, eng.v3GateScan.mergeStride))
	scBench.pwOut = ensureFloat32Slice(scBench.pwOut, 2*c)
	work := make([]float32, L*c)
	startGS := time.Now()
	for i := 0; i < gsIters; i++ {
		copy(work, xOrig)
		eng.applyGateScanV3(work, L, scBench)
	}
	gsPerCall := time.Since(startGS) / gsIters
	eng.scratchPool.Put(scBench)
	gsBudget := 100 * time.Microsecond
	if v3RaceEnabled {
		gsBudget = 2 * time.Millisecond
	}
	t.Logf("Micro-GateScan (L=%d, C=%d) latency: %v/title (budget=%v, race=%v)", L, c, gsPerCall, gsBudget, v3RaceEnabled)
	if gsPerCall >= gsBudget {
		t.Fatalf("Micro-GateScan too slow: %v >= %v", gsPerCall, gsBudget)
	}

	// 3. BiEncoder 64-bit sign packing & 64d int8 cosine exactness.
	sig64, vec64, ok := eng.EncodeBiEncoderTitle("星穹物语")
	if !ok {
		t.Fatal("EncodeBiEncoderTitle returned ok=false")
	}
	// Independently recompute BiEncoder output from charMean + phonMean.
	_, _, _, refCharMean, _, _ := eng.encodeCECharSeq("星穹物语", masmV2CEMaxCLen)
	refPhonMean, _ := eng.encodeBiEncoderPhonMean("星穹物语")
	inVec := append(append([]float32(nil), refCharMean...), refPhonMean...)
	bi := eng.v3BiEnc
	q1 := make([]int8, bi.l1Stride)
	s1 := QuantizeRowInt8(inVec, q1)
	var h1 [masmV3BiEncDim]float32
	LinearInt8Row(q1, s1, bi.l1WQ, bi.l1WS, bi.l1B, h1[:], bi.dim, bi.l1Stride)
	for i := range h1 {
		h1[i] = silu32(h1[i])
	}
	var q2 [masmV3BiEncDim]int8
	s2 := QuantizeRowInt8(h1[:], q2[:])
	var refOut [masmV3BiEncDim]float32
	LinearInt8Row(q2[:], s2, bi.l2WQ, bi.l2WS, bi.l2B, refOut[:], bi.dim, bi.l2Stride)
	l2NormalizeInPlace(refOut[:])
	var wantSig uint64
	for i := 0; i < masmV3BiEncDim; i++ {
		if refOut[i] >= 0 {
			wantSig |= uint64(1) << uint(i)
		}
	}
	var wantVec [masmV3BiEncDim]int8
	QuantizeRowInt8(refOut[:], wantVec[:])
	if sig64 != wantSig {
		t.Fatalf("BiEncoder sig64 = 0x%016x, want 0x%016x", sig64, wantSig)
	}
	if vec64 != wantVec {
		t.Fatalf("BiEncoder vec64 mismatch:\n got=%v\nwant=%v", vec64, wantVec)
	}
	for i, v := range vec64 {
		if v == -128 {
			t.Fatalf("BiEncoder vec64[%d] = -128 violates symmetric [-127, 127] contract", i)
		}
	}
	selfDot := DotInt8(vec64[:], vec64[:])
	if selfDot <= 0 {
		t.Fatalf("expected positive self dot product, got %d", selfDot)
	}
	sigsMulti, okMulti := eng.EncodeBiEncoderMultiTitle([]string{"星穹物语", "星穹物语", "Star Chronicle", "星界冒险", "Fourth Ignored"})
	if !okMulti || len(sigsMulti) == 0 || len(sigsMulti) > 3 {
		t.Fatalf("EncodeBiEncoderMultiTitle unexpected result: ok=%v len=%d", okMulti, len(sigsMulti))
	}

	// 3b. MASM-CE v3 Stream 2 JP reading stream support under PHON v3.
	phonV3GZ := buildSyntheticPhonV3GZ(t, nil, []syntheticPhonV3TrieItem{
		{key: "薬屋", tokens: []uint8{PhonK, PhonU, PhonS, PhonU, PhonR, PhonI, PhonY, PhonA}},
	})
	phonV3, err := loadCJKPhoneticFromBytes(phonV3GZ)
	if err != nil {
		t.Fatalf("loadCJKPhoneticFromBytes: %v", err)
	}
	qCacheV2 := eng.PrepareCrossEncoderQuery("Kusuriya no Hitorigoto")
	ceV2 := eng.ScoreCrossEncoderV2(qCacheV2, "薬屋のひとりごと", 0, 1.0)
	restorePhon := SetDefaultCJKPhoneticForTest(phonV3)
	qCacheV3 := eng.PrepareCrossEncoderQuery("Kusuriya no Hitorigoto")
	ceV3 := eng.ScoreCrossEncoderV2(qCacheV3, "薬屋のひとりごと", 0, 1.0)
	qCacheJP := eng.PrepareCrossEncoderQuery("薬屋のひとりごと")
	restorePhon()
	if len(qCacheJP.phonExtra) == 0 {
		t.Fatal("expected PrepareCrossEncoderQuery to populate JP extra phonetic streams under PHON v3")
	}
	if ceV3.InteractStats[16]+ceV3.InteractStats[17] < ceV2.InteractStats[16]+ceV2.InteractStats[17]-1e-6 {
		t.Fatalf("MASM-CE v3 JP Stream 2 regressed phonetic alignment: v3=%v+%v < v2=%v+%v",
			ceV3.InteractStats[16], ceV3.InteractStats[17], ceV2.InteractStats[16], ceV2.InteractStats[17])
	}

	// 4. MondrianConformal 12-bucket routing & matched / ambiguous / unmatched transitions.
	seenBuckets := make(map[int]bool, ConformalNumBuckets)
	for a := 0; a <= 2; a++ {
		for l := 0; l <= 1; l++ {
			for r := 0; r <= 1; r++ {
				b := MondrianConformalBucket(a, l, r)
				if b < 0 || b >= ConformalNumBuckets || seenBuckets[b] {
					t.Fatalf("invalid or duplicate bucket %d for (%d,%d,%d)", b, a, l, r)
				}
				seenBuckets[b] = true
			}
		}
	}
	if len(seenBuckets) != ConformalNumBuckets {
		t.Fatalf("covered %d buckets, want %d", len(seenBuckets), ConformalNumBuckets)
	}

	// Bucket 0: matchQ=0.22, ambigQ=0.42, beta=1.0
	// Case A: p1=0.90, p2=0.50 -> margin=0.40 >= 0.15 -> s = 0.10 <= 0.22 -> matched
	decA, scA, usedA := eng.EvaluateMondrianConformal(0, 0.90, 0.50)
	if !usedA || decA != MatchDecisionMatched || math.Abs(scA-0.10) > 1e-9 {
		t.Fatalf("case A: dec=%s score=%v used=%v, want matched/0.10", decA, scA, usedA)
	}
	// Case B: p1=0.80, p2=0.75 -> margin=0.05 -> pen=0.10 -> s = 0.20 + 0.10 = 0.30 in (0.22, 0.42] -> ambiguous
	decB, scB, usedB := eng.EvaluateMondrianConformal(0, 0.80, 0.75)
	if !usedB || decB != MatchDecisionAmbiguous || math.Abs(scB-0.30) > 1e-9 {
		t.Fatalf("case B: dec=%s score=%v used=%v, want ambiguous/0.30", decB, scB, usedB)
	}
	// Case C: p1=0.60, p2=0.55 -> margin=0.05 -> pen=0.10 -> s = 0.40 + 0.10 = 0.50 > 0.42 -> unmatched
	decC, scC, usedC := eng.EvaluateMondrianConformal(0, 0.60, 0.55)
	if !usedC || decC != MatchDecisionUnmatched || math.Abs(scC-0.50) > 1e-9 {
		t.Fatalf("case C: dec=%s score=%v used=%v, want unmatched/0.50", decC, scC, usedC)
	}

	// End-to-end EvaluateOfflineMatch integration with conformal gate:
	// Verify conformal gate respects hard doujin OOD veto and brakes ambiguous low-margin pairs.
	rawDoujin := "(C103) [同人社团A] 星穹物语"
	candComm := SubjectCandidate{
		ID:       70001,
		Platform: PlatformComic,
		IsSeries: true,
		Name:     "星穹物语",
		NameCN:   "星穹物语",
		Authors:  []database.Author{{Name: "商业作者", Role: "writer"}},
	}
	outDoujin := EvaluateOfflineMatch(rawDoujin, ParseSeriesName(rawDoujin),
		[]SearchHit{{Candidate: candComm, RecallTier: RecallTierExact}}, false, SeriesVolumeProbe{NetVolumeCount: 1}, nil, eng)
	if outDoujin.Decision != MatchDecisionUnmatched {
		t.Fatalf("conformal v3 must never bypass doujin OOD veto, got %s", outDoujin.Decision)
	}

	// Strict bucket quantile brakes a weak non-verified exact match to ambiguous.
	strictSpec := spec
	for i := range strictSpec.confMatchQ {
		strictSpec.confMatchQ[i] = 0.05
		strictSpec.confAmbigQ[i] = 0.45
	}
	strictBlob, _ := buildSyntheticMasmV3(t, strictSpec)
	strictEng, err := LoadMicroEngine(strictBlob)
	if err != nil {
		t.Fatalf("LoadMicroEngine(strict conformal): %v", err)
	}
	rawClean := "星穹物语"
	outStrict := EvaluateOfflineMatch(rawClean, ParseSeriesName(rawClean),
		[]SearchHit{{Candidate: candComm, RecallTier: RecallTierExact}}, false, SeriesVolumeProbe{NetVolumeCount: 3}, nil, strictEng)
	if outStrict.Decision != MatchDecisionAmbiguous {
		t.Fatalf("expected strict conformal matchQ=0.05 to brake to ambiguous, got %s (conf=%.3f)", outStrict.Decision, outStrict.BestConfidence)
	}
}

func TestBiEncoderDynamicIndexPopcntSpeedAndStartupNonBlocking(t *testing.T) {
	// Part A: Benchmark QueryBiEncoderTopK over 150,000 synthetic uint64 + 64d int8 entries.
	const totalEntries = 150_000
	rng := rand.New(rand.NewSource(424242))
	sigs := make([]uint64, totalEntries)
	vecs := make([][masmV3BiEncDim]int8, totalEntries)
	sids := make([]int64, totalEntries)
	for i := 0; i < totalEntries; i++ {
		sigs[i] = rng.Uint64()
		for d := 0; d < masmV3BiEncDim; d++ {
			vecs[i][d] = int8(rng.Intn(255) - 127)
		}
		sids[i] = int64(10000 + i)
	}

	// Plant exact target at index 113579 plus a duplicate subject_id with slightly lower cosine
	// to verify deduplication keeps the highest-cosine entry.
	var qVec [masmV3BiEncDim]int8
	var qSig uint64
	for d := 0; d < masmV3BiEncDim; d++ {
		v := int8(rng.Intn(200) - 100)
		if v == 0 {
			v = 17
		}
		qVec[d] = v
		if v >= 0 {
			qSig |= uint64(1) << uint(d)
		}
	}
	const targetSubjectID int64 = 777_777
	sigs[113_579] = qSig
	vecs[113_579] = qVec
	sids[113_579] = targetSubjectID

	sigs[22_222] = qSig ^ 0x3 // Hamming distance 2
	vecs[22_222] = qVec
	vecs[22_222][0] = -vecs[22_222][0]
	vecs[22_222][1] = -vecs[22_222][1]
	sids[22_222] = targetSubjectID

	synthIdx := &biEncoderIndex{
		sigs:       sigs,
		vecs:       vecs,
		subjectIDs: sids,
	}

	// Warmup + accuracy verification
	hits := synthIdx.queryTopK(qSig, qVec, 8)
	if len(hits) != 8 {
		t.Fatalf("len(hits) = %d, want 8", len(hits))
	}
	if hits[0].SubjectID != targetSubjectID || hits[0].HammingDist != 0 || hits[0].CosineScore < 0.999 {
		t.Fatalf("unexpected top-1 hit: %+v, want subject=%d dist=0 cos>=0.999", hits[0], targetSubjectID)
	}
	seenIDs := make(map[int64]bool, len(hits))
	for _, h := range hits {
		if seenIDs[h.SubjectID] {
			t.Fatalf("duplicate subject_id %d in QueryBiEncoderTopK result: %+v", h.SubjectID, hits)
		}
		seenIDs[h.SubjectID] = true
	}

	// Measure POPCNT + 64d int8 re-rank over 150,000 entries.
	const runs = 25
	durations := make([]time.Duration, runs)
	for r := 0; r < runs; r++ {
		t0 := time.Now()
		res := synthIdx.queryTopK(qSig, qVec, 8)
		durations[r] = time.Since(t0)
		if len(res) == 0 || res[0].SubjectID != targetSubjectID {
			t.Fatalf("run %d missed target subject", r)
		}
	}
	slices.Sort(durations)
	medianDur := durations[runs/2]
	t.Logf("150,000-entry biEncoderIndex.queryTopK median=%v min=%v max=%v", medianDur, durations[0], durations[runs-1])
	if medianDur >= 2*time.Millisecond {
		t.Fatalf("150k POPCNT queryTopK too slow: median=%v >= 2.0ms", medianDur)
	}

	// Part B: Non-blocking NewArchiveIndex startup (<5ms) + dynamic background build +
	// Tier 2F SearchDetailed integration + clean Close() drain with zero goroutine leaks.
	spec := defaultSyntheticV3Spec()
	blob, _ := buildSyntheticMasmV3(t, spec)
	v3Eng, err := LoadMicroEngine(blob)
	if err != nil {
		t.Fatalf("LoadMicroEngine(v3): %v", err)
	}
	restoreEng := SetDefaultMicroEngineForTest(v3Eng)
	defer restoreEng()

	dir := t.TempDir()
	dbPath := filepath.Join(dir, "bangumi-archive.db")
	seedV3BiEncoderTestArchive(t, dbPath, 150)

	// Pre-build companion FTS so startup tests isolate the warm-start + dynamic bi-encoder path.
	ctx := context.Background()
	if err := BuildFTSCompanionStandalone(ctx, dbPath, filepath.Join(dir, ftsCompanionFilename)); err != nil {
		t.Fatalf("BuildFTSCompanionStandalone: %v", err)
	}

	// Warm SQLite driver once before measuring NewArchiveIndex startup latency.
	if warmDB, wErr := sql.Open("sqlite", database.SQLiteFileURI(dbPath, "mode=ro&_pragma=query_only(1)")); wErr == nil {
		var tmp int
		_ = warmDB.QueryRow(`SELECT count(*) FROM meta`).Scan(&tmp)
		_ = warmDB.Close()
	}

	runtime.GC()
	baseGoroutines := runtime.NumGoroutine()

	startOpen := time.Now()
	idx, err := NewArchiveIndex(dir, nil)
	openDur := time.Since(startOpen)
	if err != nil {
		t.Fatalf("NewArchiveIndex: %v", err)
	}
	openBudget := 5 * time.Millisecond
	if v3RaceEnabled {
		openBudget = 50 * time.Millisecond
	}
	t.Logf("NewArchiveIndex (150 subjects + v3 dynamic bi-encoder) startup=%v (budget=%v, race=%v)", openDur, openBudget, v3RaceEnabled)
	if openDur >= openBudget {
		t.Fatalf("NewArchiveIndex startup blocked: %v >= %v", openDur, openBudget)
	}
	if idx.HasPendingStartupUpgrade() {
		t.Fatal("dynamic bi-encoder background build must not mark HasPendingStartupUpgrade=true")
	}

	waitCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := idx.WaitBiEncoderReady(waitCtx); err != nil {
		t.Fatalf("WaitBiEncoderReady: %v", err)
	}
	if !idx.BiEncoderReady() {
		t.Fatal("expected BiEncoderReady() == true after WaitBiEncoderReady")
	}

	// Verify child tankobons (IDs 90000+) were excluded from the dynamic bi-encoder index.
	idx.biEncMu.RLock()
	builtCount := len(idx.biEnc.sigs)
	for _, sid := range idx.biEnc.subjectIDs {
		if sid >= 90000 {
			idx.biEncMu.RUnlock()
			t.Fatalf("child tankobon subject %d leaked into biEncoderIndex", sid)
		}
	}
	idx.biEncMu.RUnlock()
	if builtCount < 150 {
		t.Fatalf("expected >= 150 dynamic bi-encoder entries, got %d", builtCount)
	}

	// Query dynamically built index for subject #80005.
	biHits := idx.QueryBiEncoderTopK("星穹冒险物语 005", 8)
	if len(biHits) == 0 || biHits[0].SubjectID != 80005 || biHits[0].CosineScore < 0.99 {
		t.Fatalf("QueryBiEncoderTopK(星穹冒险物语 005) = %+v, want #80005 with cos>=0.99", biHits)
	}

	// Verify Tier 2F SearchDetailed recall when Tiers 2A-2E miss (e.g. direct bi-encoder alias hit).
	// Inject a synthetic bi-encoder entry matching a novel query directly to #80005.
	qSigNovel, qVecNovel, ok := v3Eng.EncodeBiEncoderTitle("UnseenBiEncQueryXYZ")
	if !ok {
		t.Fatal("EncodeBiEncoderTitle(UnseenBiEncQueryXYZ) failed")
	}
	idx.biEncMu.Lock()
	idx.biEnc.sigs = append(idx.biEnc.sigs, qSigNovel)
	idx.biEnc.vecs = append(idx.biEnc.vecs, qVecNovel)
	idx.biEnc.subjectIDs = append(idx.biEnc.subjectIDs, 80005)
	idx.biEncMu.Unlock()

	tier2FHits, err := idx.SearchDetailed(ctx, ParseSeriesName("UnseenBiEncQueryXYZ"), false, 10)
	if err != nil {
		t.Fatalf("SearchDetailed Tier 2F: %v", err)
	}
	foundTier2F := false
	for _, h := range tier2FHits {
		if h.Candidate.ID == 80005 && h.RecallTier == RecallTierBiEncoder {
			foundTier2F = true
			if h.Candidate.Confidence >= AutoMatchMinConfidence {
				t.Fatalf("Tier 2F raw recall must stay < AutoMatchMinConfidence, got %v", h.Candidate.Confidence)
			}
		}
	}
	if !foundTier2F {
		t.Fatalf("expected subject #80005 via RecallTierBiEncoder, got %+v", tier2FHits)
	}

	if err := idx.Close(); err != nil {
		t.Fatalf("idx.Close(): %v", err)
	}

	// Verify background bi-encoder SQLite scan triggers zero query-plan violations.
	restoreDriver := SetTestSQLiteDriver(testsqlplan.Register())
	planSession := testsqlplan.NewSession(t, bangumiPlanGateConfig(dir))
	planIdx, err := NewArchiveIndex(dir, nil)
	if err != nil {
		restoreDriver()
		t.Fatalf("NewArchiveIndex (plan gate): %v", err)
	}
	if err := planIdx.WaitBiEncoderReady(waitCtx); err != nil {
		_ = planIdx.Close()
		restoreDriver()
		t.Fatalf("WaitBiEncoderReady (plan gate): %v", err)
	}
	if err := planIdx.Close(); err != nil {
		restoreDriver()
		t.Fatalf("planIdx.Close(): %v", err)
	}
	restoreDriver()
	planSession.AssertNoViolations(t)

	// Rapid open+close cancellation stress under -race to verify clean upgradeWg drain and 0 leaks.
	for i := 0; i < 5; i++ {
		tmpIdx, err := NewArchiveIndex(dir, nil)
		if err != nil {
			t.Fatalf("rapid open %d: %v", i, err)
		}
		if err := tmpIdx.Close(); err != nil {
			t.Fatalf("rapid close %d: %v", i, err)
		}
	}

	// Wait briefly for scheduler to reap exited goroutines.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		runtime.GC()
		if runtime.NumGoroutine() <= baseGoroutines+2 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	afterGoroutines := runtime.NumGoroutine()
	if afterGoroutines > baseGoroutines+2 {
		t.Fatalf("potential goroutine leak: before=%d after=%d", baseGoroutines, afterGoroutines)
	}
}

func seedV3BiEncoderTestArchive(t *testing.T, dbPath string, numSeries int) {
	t.Helper()
	ctx := context.Background()
	db, err := sql.Open("sqlite", database.SQLiteFileURI(dbPath, ""))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	if _, err := db.ExecContext(ctx, `
CREATE TABLE meta (key TEXT PRIMARY KEY, value TEXT NOT NULL);
CREATE TABLE bgm_subjects (
  id INTEGER PRIMARY KEY,
  platform INTEGER NOT NULL,
  is_series INTEGER NOT NULL,
  is_nsfw INTEGER NOT NULL DEFAULT 0,
  name TEXT NOT NULL,
  name_cn TEXT NOT NULL,
  summary TEXT NOT NULL,
  publisher TEXT NOT NULL,
  status TEXT NOT NULL,
  release_date TEXT NOT NULL,
  total_volumes INTEGER,
  total_episodes INTEGER,
  score REAL,
  rank INTEGER NOT NULL,
  genres_json TEXT NOT NULL,
  tags_json TEXT NOT NULL,
  authors_json TEXT NOT NULL,
  aliases_json TEXT NOT NULL,
  isbn TEXT NOT NULL DEFAULT ''
);
CREATE TABLE bgm_terms (
  term_key TEXT NOT NULL,
  subject_id INTEGER NOT NULL,
  is_primary INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (term_key, subject_id)
);
CREATE INDEX idx_bgm_terms_key ON bgm_terms(term_key);
CREATE TABLE bgm_subject_relations (
  subject_id INTEGER NOT NULL,
  relation_type INTEGER NOT NULL,
  related_subject_id INTEGER NOT NULL,
  sort_order INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (subject_id, relation_type, related_subject_id)
);
CREATE INDEX idx_bgm_subject_relations_src
  ON bgm_subject_relations(subject_id, relation_type, sort_order);
CREATE INDEX idx_bgm_subject_relations_rel
  ON bgm_subject_relations(relation_type, related_subject_id, subject_id);
`); err != nil {
		t.Fatal(err)
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= numSeries; i++ {
		sid := int64(80000 + i)
		name := fmt.Sprintf("Star Chronicle %03d", i)
		nameCN := fmt.Sprintf("星穹冒险物语 %03d", i)
		if _, err := tx.ExecContext(ctx, `
INSERT INTO bgm_subjects(
  id, platform, is_series, is_nsfw, name, name_cn, summary, publisher, status,
  release_date, total_volumes, rank, genres_json, tags_json, authors_json, aliases_json, isbn
) VALUES(?, 1001, 1, 0, ?, ?, '', '集英社', 'ONGOING', '2025-01-01', 10, ?, '[]', '[]', '[{"name":"测试作者","role":"writer"}]', '[]', '')`,
			sid, name, nameCN, i); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO bgm_terms(term_key, subject_id, is_primary) VALUES(?, ?, 1)`,
			NormalizeMatchKey(nameCN), sid); err != nil {
			t.Fatal(err)
		}
		// Add one child tankobon for the first 10 series to verify exclusion.
		if i <= 10 {
			cid := int64(90000 + i)
			if _, err := tx.ExecContext(ctx, `
INSERT INTO bgm_subjects(
  id, platform, is_series, is_nsfw, name, name_cn, summary, publisher, status,
  release_date, rank, genres_json, tags_json, authors_json, aliases_json, isbn
) VALUES(?, 1001, 0, 0, ?, ?, '', '集英社', 'ENDED', '2025-02-01', 0, '[]', '[]', '[]', '[]', '')`,
				cid, fmt.Sprintf("%s (1)", name), fmt.Sprintf("%s (1)", nameCN)); err != nil {
				t.Fatal(err)
			}
			if _, err := tx.ExecContext(ctx, `
INSERT INTO bgm_subject_relations(subject_id, relation_type, related_subject_id, sort_order)
VALUES(?, 1003, ?, 1)`, sid, cid); err != nil {
				t.Fatal(err)
			}
		}
	}
	for k, v := range map[string]string{
		"terms_schema_version":  currentTermsSchemaVersion,
		"import_format_version": currentImportFormatVersion,
		"dump_name":             "v3-bienc-test.zip",
		"dump_digest":           "sha256:dddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddddd",
		"imported_at":           "2026-12-26T00:00:00Z",
		archiveSubjectCountKey:  fmt.Sprintf("%d", numSeries+10),
		archiveTankobonCountKey: "10",
	} {
		if _, err := tx.ExecContext(ctx, `INSERT INTO meta(key,value) VALUES(?,?)`, k, v); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func BenchmarkBiEncoderQueryTopK150k(b *testing.B) {
	const totalEntries = 150_000
	rng := rand.New(rand.NewSource(12345))
	sigs := make([]uint64, totalEntries)
	vecs := make([][masmV3BiEncDim]int8, totalEntries)
	sids := make([]int64, totalEntries)
	for i := 0; i < totalEntries; i++ {
		sigs[i] = rng.Uint64()
		for d := 0; d < masmV3BiEncDim; d++ {
			vecs[i][d] = int8(rng.Intn(255) - 127)
		}
		sids[i] = int64(i + 1)
	}
	idx := &biEncoderIndex{sigs: sigs, vecs: vecs, subjectIDs: sids}
	qSig := sigs[75_000]
	qVec := vecs[75_000]

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		hits := idx.queryTopK(qSig, qVec, 8)
		if len(hits) == 0 {
			b.Fatal("empty hits")
		}
	}
}
