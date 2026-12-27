package bangumi

import (
	"archive/zip"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"math"
	"math/rand"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xJogger/fake-komga-115/internal/database"
)

func TestV2DotInt8BitExactParity(t *testing.T) {
	rng := rand.New(rand.NewSource(450))
	lengths := []int{0, 1, 7, 15, 16, 17, 31, 32, 33, 48, 56, 64, 96, 127, 128, 192, 255}
	for _, n := range lengths {
		for trial := 0; trial < 30; trial++ {
			a := make([]int8, n)
			b := make([]int8, n)
			for i := 0; i < n; i++ {
				switch trial {
				case 0:
					a[i] = 127
					b[i] = 127
				case 1:
					a[i] = -127
					b[i] = 127
				case 2:
					a[i] = -127
					b[i] = -127
				default:
					a[i] = int8(rng.Intn(255) - 127)
					b[i] = int8(rng.Intn(255) - 127)
				}
			}
			got := DotInt8(a, b)
			want := DotInt8Scalar(a, b)
			if got != want {
				t.Fatalf("len=%d trial=%d: DotInt8=%d != DotInt8Scalar=%d", n, trial, got, want)
			}
		}
	}

	src := []float32{-3.5, 0.0, 1.25, 3.5, -0.5, 2.0, -1.75, 0.75}
	q := make([]int8, 16)
	scale := QuantizeRowInt8(src, q)
	if scale <= 0 {
		t.Fatalf("expected positive scale, got %v", scale)
	}
	for i, v := range q {
		if v < -127 {
			t.Fatalf("quantized[%d]=%d out of [-127,127]", i, v)
		}
		if i >= len(src) && v != 0 {
			t.Fatalf("expected zero padding at %d, got %d", i, v)
		}
	}
}

func TestV2WikiMultiPublisherAndMultiCN(t *testing.T) {
	raw := `{{Infobox animanga/Manga
|中文名= 星穹秘境
|台湾译名= 星穹奇谭
|香港译名= 星界冒险录
|出版社= 集英社
|其他出版社= {
[东立出版社]
[港版|天下出版]
}
|连载杂志= 周刊少年JUMP
|作者= 虚构作者甲
}}`
	info := ParseRawInfobox(raw)
	if info.TitleCN != "星穹秘境" {
		t.Fatalf("TitleCN=%q, want 星穹秘境", info.TitleCN)
	}
	if !strings.Contains(info.Publisher, "集英社") || !strings.Contains(info.Publisher, "东立出版社") || !strings.Contains(info.Publisher, "天下出版") {
		t.Fatalf("Publisher=%q missing multi-publishers", info.Publisher)
	}
	if len(info.Publishers) != 3 {
		t.Fatalf("Publishers=%v, want 3 entries", info.Publishers)
	}
	if info.Magazine != "周刊少年JUMP" {
		t.Fatalf("Magazine=%q, want 周刊少年JUMP", info.Magazine)
	}
	if matchMultiPublisher("东立", info.Publisher) < 1.0 {
		t.Fatalf("matchMultiPublisher failed for 东立 against %q", info.Publisher)
	}
	var aliasTitles []string
	for _, a := range info.Aliases {
		aliasTitles = append(aliasTitles, a.Title)
	}
	joined := strings.Join(aliasTitles, "|")
	if !strings.Contains(joined, "星穹奇谭") || !strings.Contains(joined, "星界冒险录") {
		t.Fatalf("Aliases=%v missing TW/HK multi-CN names", aliasTitles)
	}
}

func TestV2PhoneticAndUnicodeConfusables(t *testing.T) {
	folded := foldUnicodeConfusables("．hack‛／‛／Link")
	if folded != ".hack//Link" {
		t.Fatalf("foldUnicodeConfusables=%q, want .hack//Link", folded)
	}
	if k := NormalizeMatchKey(folded); k != "hacklink" {
		t.Fatalf("NormalizeMatchKey=%q, want hacklink", k)
	}

	skCN := PhoneticSkeletonTokens("吉他吉他", true)
	skJP := PhoneticSkeletonTokens("キタキタ", false)
	if strings.Join(skCN, " ") != "ki ta ki ta" || strings.Join(skJP, " ") != "ki ta ki ta" {
		t.Fatalf("phonetic mismatch: cn=%v jp=%v", skCN, skJP)
	}
	if f1 := PhoneticSkeletonF1("吉他吉他", "キタキタ"); f1 < 0.99 {
		t.Fatalf("expected PhoneticSkeletonF1 >= 0.99, got %v", f1)
	}
	if strs := BuildPhoneticFTSIndexStrings("高达"); len(strs) != 0 {
		t.Fatalf("expected 0 phonetic FTS strings for 2-syllable title, got %v", strs)
	}
	if strs := BuildPhoneticFTSIndexStrings("キタキタ"); len(strs) == 0 {
		t.Fatalf("expected phonetic FTS bigrams for 4-syllable title")
	}
}

func TestV2FuseOrthogonalLogitsAndDoujinOOD(t *testing.T) {
	lZero, _ := FuseOrthogonalLogits(0.2, 0.0, 4.0, 0.0, 0.0, 0.0, 1.0, 1.0)
	if math.Abs(lZero-0.2) > 1e-9 {
		t.Fatalf("compatGate=0 failed to block positive cross delta: got %v want 0.2", lZero)
	}
	lNeg, _ := FuseOrthogonalLogits(0.2, 0.0, -1.5, 0.8, 0.5, 0.1, 1.0, 1.0)
	wantNeg := 0.2 - 1.5 - 0.8 - 0.5 - 0.1
	if math.Abs(lNeg-wantNeg) > 1e-9 {
		t.Fatalf("negative/tail/ood penalties not retained: got %v want %v", lNeg, wantNeg)
	}

	if !HasExplicitDoujinOODMarker("(C103) [同人社团A] 虚构作品本") {
		t.Fatalf("expected C103 to trigger doujin OOD marker")
	}
	if !HasExplicitDoujinOODMarker("[Fanbox] 虚构画师合集") {
		t.Fatalf("expected Fanbox to trigger doujin OOD marker")
	}
	if !HasExplicitDoujinOODMarker("[虚构漫画]同人【虚构制作组】") {
		t.Fatalf("expected bracket-delimited standalone 同人 to trigger doujin OOD marker")
	}
	if HasExplicitDoujinOODMarker("[虚构作者][同人女的日常][1-3完]") {
		t.Fatalf("unexpected doujin OOD trigger on commercial title containing 同人女")
	}
	if HasExplicitDoujinOODMarker("[虚构作者][虚构漫画][1-12完]") {
		t.Fatalf("unexpected doujin OOD trigger on ordinary commercial comic")
	}

	pref, suff := commonBookPrefixSuffix([]string{
		"[虚构作者] 虚构漫画 Vol.01.cbz",
		"[虚构作者] 虚构漫画 Vol.02.cbz",
		"[虚构作者] 虚构漫画 Vol.03.cbz",
	})
	if !strings.HasPrefix(pref, "[虚构作者] 虚构漫画 Vol.0") || suff != "" {
		t.Fatalf("unexpected commonBookPrefixSuffix: pref=%q suff=%q", pref, suff)
	}
}

func buildTestBGMDV2(t *testing.T, entries map[int64]CrossLingualEntry) []byte {
	t.Helper()
	var pool []string
	strIdx := map[string]uint64{}
	intern := func(s string) uint64 {
		if id, ok := strIdx[s]; ok {
			return id
		}
		id := uint64(len(pool))
		pool = append(pool, s)
		strIdx[s] = id
		return id
	}
	var ids []int64
	for id, e := range entries {
		ids = append(ids, id)
		for _, a := range e.Aliases {
			intern(a)
		}
		for _, p := range e.Publishers {
			intern(p)
		}
	}
	// Sort ascending
	for i := 0; i < len(ids); i++ {
		for j := i + 1; j < len(ids); j++ {
			if ids[j] < ids[i] {
				ids[i], ids[j] = ids[j], ids[i]
			}
		}
	}
	var raw bytes.Buffer
	raw.WriteString(bgmdMagic)
	_ = binary.Write(&raw, binary.LittleEndian, uint32(bgmdVersion))
	_ = binary.Write(&raw, binary.LittleEndian, uint32(len(pool)))
	_ = binary.Write(&raw, binary.LittleEndian, uint32(len(ids)))
	_ = binary.Write(&raw, binary.LittleEndian, uint32(0))
	var uv [10]byte
	writeUV := func(v uint64) {
		n := binary.PutUvarint(uv[:], v)
		raw.Write(uv[:n])
	}
	for _, s := range pool {
		writeUV(uint64(len(s)))
		raw.WriteString(s)
	}
	var prev int64
	for _, id := range ids {
		e := entries[id]
		writeUV(uint64(id - prev))
		prev = id
		writeUV(uint64(len(e.Aliases)))
		for _, a := range e.Aliases {
			writeUV(intern(a))
		}
		writeUV(uint64(len(e.Publishers)))
		for _, p := range e.Publishers {
			writeUV(intern(p))
		}
	}
	crc := crc32.ChecksumIEEE(raw.Bytes())
	_ = binary.Write(&raw, binary.LittleEndian, crc)
	var gz bytes.Buffer
	gw := gzip.NewWriter(&gz)
	_, _ = gw.Write(raw.Bytes())
	_ = gw.Close()
	return gz.Bytes()
}

func TestV2CrossLingualDictAnimeBackflowAndPhoneticFTS(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()

	// Build a minimal Bangumi Archive ZIP containing:
	//  - Book #101: キタキタ (Japanese Kana only -> tests Tier 2E bgm_phonetic_fts recall for "吉他吉他")
	//  - Book #102: 星穹の旅人 (tests Type-2 Anime #202 safe regional alias backflow + 1B BGMD v2 dict)
	//  - Anime #202: 星穹の旅人 THE ANIMATION (NameCN: 苍穹行者, Aliases: 星界旅人 / 星穹剧场版)
	zipPath := filepath.Join(tmpDir, "dump.zip")
	zf, err := os.Create(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(zf)
	writeEntry := func(name, content string) {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write([]byte(content))
	}
	writeEntry("subject.jsonlines", strings.Join([]string{
		`{"id":101,"type":1,"platform":1001,"series":true,"name":"キタキタ","name_cn":"","infobox":"{{Infobox animanga/Manga\n|作者=虚构作者甲\n|出版社=集英社\n}}","rank":500,"score":8.0}`,
		`{"id":102,"type":1,"platform":1001,"series":true,"name":"星穹の旅人","name_cn":"星穹旅人","infobox":"{{Infobox animanga/Manga\n|作者=虚构作者乙\n|出版社=讲谈社\n}}","rank":300,"score":8.5}`,
		`{"id":202,"type":2,"platform":1,"series":false,"name":"星穹の旅人 THE ANIMATION","name_cn":"苍穹行者","infobox":"{{Infobox animanga/Anime\n|别名={\n[港译|星界旅人]\n[星穹旅人 剧场版]\n}\n}}"}`,
	}, "\n")+"\n")
	writeEntry("subject-relations.jsonlines", `{"subject_id":102,"relation_type":1004,"related_subject_id":202,"order":0}`+"\n")
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	_ = zf.Close()

	// Mount synthetic 1B BGMD v2 dict adding TW alias + TW publisher for #102
	bgmdBytes := buildTestBGMDV2(t, map[int64]CrossLingualEntry{
		102: {
			Aliases:    []string{"星海漂流记", "虚构作者乙"}, // author collision must be filtered!
			Publishers: []string{"东立出版社"},
		},
	})
	dict, err := LoadCrossLingualDict(bgmdBytes)
	if err != nil {
		t.Fatalf("LoadCrossLingualDict: %v", err)
	}
	restoreDict := SetDefaultCrossLingualDictForTest(dict)
	defer restoreDict()

	idx, err := NewArchiveIndex(filepath.Join(tmpDir, "idx"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer idx.Close()

	if err := idx.ImportFromZipFileWithDigest(ctx, zipPath, "test-dump.zip", "2026-12-14", "sha256:test"); err != nil {
		t.Fatalf("ImportFromZipFileWithDigest: %v", err)
	}
	if err := idx.WaitFTSReady(ctx); err != nil {
		t.Fatalf("WaitFTSReady: %v", err)
	}

	// 1. Verify Type-2 Anime -> Type-1 Book safe backflow ("苍穹行者", "星界旅人") while filtering "剧场版"
	cand102, ok, err := idx.SubjectByID(ctx, 102)
	if err != nil || !ok {
		t.Fatalf("SubjectByID(102) err=%v ok=%v", err, ok)
	}
	if !strings.Contains(cand102.Publisher, "东立出版社") {
		t.Fatalf("expected 1B dict publisher 东立出版社 merged into %q", cand102.Publisher)
	}
	var alts102 []string
	for _, a := range cand102.AlternateTitles {
		alts102 = append(alts102, a.Title)
	}
	joined102 := strings.Join(alts102, "|")
	if !strings.Contains(joined102, "苍穹行者") || !strings.Contains(joined102, "星界旅人") || !strings.Contains(joined102, "星海漂流记") {
		t.Fatalf("missing backflow/dict aliases in %v", alts102)
	}
	if strings.Contains(joined102, "剧场版") || strings.Contains(joined102, "虚构作者乙") {
		t.Fatalf("dirty/author alias leaked into %v", alts102)
	}

	// 2. Verify 1B dict alias exact Tier-2A recall
	hitsDict, err := idx.SearchDetailed(ctx, ParseSeriesName("[虚构作者乙][星海漂流记]"), false, 10)
	if err != nil || len(hitsDict) == 0 || hitsDict[0].Candidate.ID != 102 {
		t.Fatalf("expected #102 via 1B dict alias, got %+v err=%v", hitsDict, err)
	}

	// 3. Verify Tier 2E coarse phonetic FTS recall ("吉他吉他" -> #101 "キタキタ")
	hitsPhon, err := idx.SearchDetailed(ctx, ParseSeriesName("[虚构作者甲][吉他吉他]"), false, 10)
	if err != nil || len(hitsPhon) == 0 {
		t.Fatalf("expected phonetic hit for 吉他吉他 -> キタキタ, got %+v err=%v", hitsPhon, err)
	}
	found101 := false
	for _, h := range hitsPhon {
		if h.Candidate.ID == 101 {
			found101 = true
			if h.Candidate.Confidence >= AutoMatchMinConfidence {
				t.Fatalf("Tier 2E raw recall must stay < AutoMatchMinConfidence, got %v", h.Candidate.Confidence)
			}
		}
	}
	if !found101 {
		t.Fatalf("expected #101 キタキタ in phonetic recall hits, got %+v", hitsPhon)
	}
}

func TestV2AsymmetricOmittedSubtitleAndDoujinOODGate(t *testing.T) {
	// 1. Asymmetric omitted-subtitle + co-author + Unicode confusable punctuation -> rescues!
	rawFancy := "[Cyber Connect 2×喜久屋めがね][．hack‛／‛／Link][1-2未]"
	qFancy := ParseSeriesName(rawFancy)
	candHack := SubjectCandidate{
		ID:       28793,
		Platform: PlatformComic,
		IsSeries: true,
		Name:     ".hack//Link 黄昏の騎士団",
		NameCN:   ".hack//Link 黄昏骑士团",
		Authors: []database.Author{
			{Name: "CyberConnect2", Role: "writer"},
			{Name: "喜久屋めがね", Role: "penciller"},
		},
		Status: "ENDED",
	}
	v3 := 3
	candHack.TotalVolumes = &v3
	outHack := EvaluateOfflineMatch(rawFancy, qFancy, []SearchHit{{Candidate: candHack, RecallTier: RecallTierPrefix}}, false, SeriesVolumeProbe{NetVolumeCount: 2, HasIncompleteMarker: true}, nil, nil)
	if outHack.Decision != MatchDecisionMatched || len(outHack.TopCandidates) == 0 || outHack.TopCandidates[0].ID != 28793 {
		t.Fatalf("expected .hack//Link rescue -> #28793 matched, got decision=%s top=%+v conf=%.3f", outHack.Decision, outHack.TopCandidates, outHack.BestConfidence)
	}

	// 2. Explicit Doujin event marker against commercial manga -> MUST stay unmatched (0 OOD misbind!)
	rawDoujin := "(C103) [同人社团A] 星穹秘境 [中国翻訳]"
	qDoujin := ParseSeriesName(rawDoujin)
	candComm := SubjectCandidate{
		ID:       50001,
		Platform: PlatformComic,
		IsSeries: true,
		Name:     "星穹秘境",
		NameCN:   "星穹秘境",
		Authors:  []database.Author{{Name: "商业漫画家", Role: "writer"}},
	}
	outDoujin := EvaluateOfflineMatch(rawDoujin, qDoujin, []SearchHit{{Candidate: candComm, RecallTier: RecallTierExact}}, false, SeriesVolumeProbe{NetVolumeCount: 1}, nil, nil)
	if outDoujin.Decision != MatchDecisionUnmatched {
		t.Fatalf("expected explicit C103 doujin OOD to be unmatched, got decision=%s conf=%.3f", outDoujin.Decision, outDoujin.BestConfidence)
	}
}

type goldenV2Fixture struct {
	Version int `json:"version"`
	HeadA   []struct {
		Text          string    `json:"text"`
		Tags          []int     `json:"tags"`
		EmissionsHead []float32 `json:"emissions_head"`
	} `json:"head_a"`
	CrossEncoder []struct {
		Query         string    `json:"query"`
		Cand          string    `json:"cand"`
		Feats40       []float32 `json:"feats40"`
		StructLogit   float64   `json:"struct_logit"`
		FastProb      float64   `json:"fast_prob"`
		CompatGate    float64   `json:"compat_gate"`
		CrossDelta    float64   `json:"cross_delta"`
		TailPen       float64   `json:"tail_pen"`
		OODPen        float64   `json:"ood_pen"`
		FusedLogit    float64   `json:"fused_logit"`
		FusedProb     float64   `json:"fused_prob"`
		InteractStats []float32 `json:"interact_stats"`
	} `json:"cross_encoder"`
	BiEncoder []struct {
		Title    string `json:"title"`
		Sig64Hex string `json:"sig64_hex"`
		Vec64    []int8 `json:"vec64"`
	} `json:"bi_encoder"`
}

func verifyMASMV2GoldenParity(t *testing.T, masmPath, goldenPath string) {
	t.Helper()
	masmBytes, err := os.ReadFile(masmPath)
	if err != nil {
		t.Fatalf("read masm %s: %v", masmPath, err)
	}
	eng, err := LoadMicroEngine(masmBytes)
	if err != nil {
		t.Fatalf("LoadMicroEngine: %v", err)
	}
	if eng.Version() < masmVersionV2 || !eng.HasCrossEncoder() {
		t.Fatalf("expected version>=2 with CE, got ver=%d hasCE=%v", eng.Version(), eng.HasCrossEncoder())
	}

	gBytes, err := os.ReadFile(goldenPath)
	if err != nil {
		t.Fatalf("read golden %s: %v", goldenPath, err)
	}
	var fix goldenV2Fixture
	if err := json.Unmarshal(gBytes, &fix); err != nil {
		t.Fatalf("parse golden: %v", err)
	}

	maxHeadADiff := 0.0
	for i, tc := range fix.HeadA {
		em, tags := eng.InferHeadARaw(tc.Text)
		if len(tags) != len(tc.Tags) {
			t.Fatalf("head_a[%d] tag len=%d want=%d", i, len(tags), len(tc.Tags))
		}
		for j := range tags {
			if tags[j] != tc.Tags[j] {
				t.Fatalf("head_a[%d] tag[%d]=%d want=%d text=%q", i, j, tags[j], tc.Tags[j], tc.Text)
			}
		}
		for j, want := range tc.EmissionsHead {
			diff := math.Abs(float64(em[j] - want))
			if diff > maxHeadADiff {
				maxHeadADiff = diff
			}
			if diff > 1e-5 {
				t.Fatalf("head_a[%d] emission[%d] got=%v want=%v diff=%v", i, j, em[j], want, diff)
			}
		}
	}

	maxCEDiff := 0.0
	for i, tc := range fix.CrossEncoder {
		var f40 [masmV2StructDim]float32
		copy(f40[:], tc.Feats40)
		sLogit, fastProb, cGate := eng.ScoreHeadBV2(f40)
		qCache := eng.PrepareCrossEncoderQuery(tc.Query)
		res := eng.ScoreCrossEncoderV2(qCache, tc.Cand, float64(sLogit), cGate)

		checks := [][3]float64{
			{float64(sLogit), tc.StructLogit, 1e-5},
			{fastProb, tc.FastProb, 1e-5},
			{cGate, tc.CompatGate, 1e-5},
			{res.CrossLexPhonDelta, tc.CrossDelta, 1e-5},
			{res.UnalignedTailPen, tc.TailPen, 1e-5},
			{res.OODPriorPen, tc.OODPen, 1e-5},
			{res.FusedLogit, tc.FusedLogit, 1e-5},
			{res.Prob, tc.FusedProb, 1e-5},
		}
		for ci, chk := range checks {
			d := math.Abs(chk[0] - chk[1])
			if d > maxCEDiff {
				maxCEDiff = d
			}
			if d > chk[2] {
				t.Fatalf("ce[%d] metric[%d] got=%v want=%v diff=%v (tol=%v)", i, ci, chk[0], chk[1], d, chk[2])
			}
		}
		for si, want := range tc.InteractStats {
			d := math.Abs(float64(res.InteractStats[si] - want))
			if d > 1e-5 {
				t.Fatalf("ce[%d] interact_stat[%d] got=%v want=%v diff=%v", i, si, res.InteractStats[si], want, d)
			}
		}
	}
	for i, tc := range fix.BiEncoder {
		sig, vec, ok := eng.EncodeBiEncoderTitle(tc.Title)
		if !ok {
			t.Fatalf("bi_encoder[%d] EncodeBiEncoderTitle(%q) returned ok=false", i, tc.Title)
		}
		gotHex := fmt.Sprintf("%016x", sig)
		if gotHex != tc.Sig64Hex {
			t.Fatalf("bi_encoder[%d] (%q) sig64=%s want=%s", i, tc.Title, gotHex, tc.Sig64Hex)
		}
		if len(tc.Vec64) != masmV3BiEncDim {
			t.Fatalf("bi_encoder[%d] vec64 len=%d want=%d", i, len(tc.Vec64), masmV3BiEncDim)
		}
		for d := range masmV3BiEncDim {
			diff := int(vec[d]) - int(tc.Vec64[d])
			if diff < 0 {
				diff = -diff
			}
			if diff > 1 {
				t.Fatalf("bi_encoder[%d] (%q) vec64[%d]=%d want=%d (diff=%d)", i, tc.Title, d, vec[d], tc.Vec64[d], diff)
			}
		}
	}
	t.Logf("MASM v%d Golden Parity PASS: maxHeadADiff=%.2e maxCEDiff=%.2e biEnc=%d", eng.Version(), maxHeadADiff, maxCEDiff, len(fix.BiEncoder))
}

func TestV2SmokeOrEmbeddedGoldenParity(t *testing.T) {
	if mp, gp := os.Getenv("MASM_V2_GOLDEN_MASM"), os.Getenv("MASM_V2_GOLDEN_JSON"); mp != "" && gp != "" {
		verifyMASMV2GoldenParity(t, mp, gp)
		return
	}
	if smokeDir := os.Getenv("MASM_V2_SMOKE_DIR"); smokeDir != "" {
		verifyMASMV2GoldenParity(t, filepath.Join(smokeDir, "smoke_v2.masm"), filepath.Join(smokeDir, "smoke_golden_v2.json"))
		return
	}
	masmPath := filepath.Join("assets", "scrape_micro_v3.masm")
	goldenPath := filepath.Join("testdata", "micro_v3_golden.json")
	if _, err := os.Stat(masmPath); err == nil {
		if _, err2 := os.Stat(goldenPath); err2 == nil {
			verifyMASMV2GoldenParity(t, masmPath, goldenPath)
			return
		}
	}
	t.Fatalf("missing embedded MASM v3 golden artifacts: %s / %s", masmPath, goldenPath)
}

func TestV2PrimaryTitleImmunityAndR2AntiMisbindGuards(t *testing.T) {
	// 1. Primary-title collision immunity: neither 1B cross-lingual aliases nor Type-2
	//    Anime -> Book backflow aliases matching another subject's exact primary title
	//    may ever enter bgm_extra_terms OR query-time AlternateTitles.
	dir := t.TempDir()
	zipPath := filepath.Join(dir, "dump_r2.zip")
	subjects := []string{
		`{"id":301,"type":1,"platform":1001,"series":true,"name":"星穹勇士","name_cn":"星穹勇士","infobox":"{{Infobox animanga/Manga\n|中文名= 星穹勇士\n|出版社= 虚构社A\n}}"}`,
		`{"id":302,"type":1,"platform":1001,"series":true,"name":"星穹勇士 原作版","name_cn":"星穹勇士 原作版","infobox":"{{Infobox animanga/Manga\n|中文名= 星穹勇士 原作版\n|出版社= 虚构社B\n}}"}`,
		`{"id":303,"type":1,"platform":1001,"series":true,"name":"勇者さま、湯加減はいかがですか？","name_cn":"勇者大人，水温这样行吗？","infobox":"{{Infobox animanga/Manga\n|中文名= 勇者大人，水温这样行吗？\n|别名={ [非官方|勇者大人、水温测试？] }\n}}"}`,
		`{"id":305,"type":1,"platform":1001,"series":true,"name":"星界戦記","name_cn":"星界战记","infobox":"{{Infobox animanga/Manga\n|中文名= 星界战记\n}}"}`,
		`{"id":306,"type":2,"platform":1,"series":false,"name":"星界戦記 THE ANIMATION","name_cn":"星穹勇士","infobox":"{{Infobox animanga/Anime\n|中文名= 星穹勇士\n|别名={ [港译|星界安全译名] }\n}}"}`,
	}
	relations := []string{
		`{"subject_id":305,"relation_type":1004,"related_subject_id":306}`,
	}
	zf, err := os.Create(zipPath)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(zf)
	w, err := zw.Create("subject.jsonlines")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = w.Write([]byte(strings.Join(subjects, "\n") + "\n"))
	rw, err := zw.Create("subject-relations.jsonlines")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = rw.Write([]byte(strings.Join(relations, "\n") + "\n"))
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	_ = zf.Close()

	dictGZ := buildTestBGMDV2(t, map[int64]CrossLingualEntry{
		302: {Aliases: []string{"星穹勇士", "星穹勇士初版"}}, // "星穹勇士" collides with #301's primary title!
	})
	dict, err := LoadCrossLingualDict(dictGZ)
	if err != nil {
		t.Fatalf("LoadCrossLingualDict: %v", err)
	}
	restoreDict := SetDefaultCrossLingualDictForTest(dict)
	defer restoreDict()

	idx, err := NewArchiveIndex(filepath.Join(dir, "idx"), nil)
	if err != nil {
		t.Fatalf("NewArchiveIndex: %v", err)
	}
	defer idx.Close()
	ctx := context.Background()
	if err := idx.ImportFromZipFileWithDigest(ctx, zipPath, "r2.zip", "2026-12-14", "sha256:r2"); err != nil {
		t.Fatalf("import: %v", err)
	}
	if err := idx.WaitFTSReady(ctx); err != nil {
		t.Fatalf("WaitFTSReady: %v", err)
	}
	hits, err := idx.SearchDetailed(ctx, ParseSeriesName("星穹勇士"), false, 10)
	if err != nil {
		t.Fatalf("SearchDetailed: %v", err)
	}
	for _, h := range hits {
		if (h.Candidate.ID == 302 || h.Candidate.ID == 305) && h.RecallTier == RecallTierExact {
			t.Fatalf("subject #%d must NOT hijack #301's exact primary title via 1B dict or anime backflow", h.Candidate.ID)
		}
	}
	// Verify query-time scanSubjectCandidateRowWithOwners also strips colliding 1B alias
	// while keeping non-colliding 1B alias.
	c302, ok, err := idx.SubjectByID(ctx, 302)
	if err != nil || !ok {
		t.Fatalf("SubjectByID(302): ok=%v err=%v", ok, err)
	}
	foundSafe302 := false
	for _, alt := range c302.AlternateTitles {
		if alt.Title == "星穹勇士" {
			t.Fatalf("query-time SubjectByID(302) leaked colliding primary title '星穹勇士': %+v", c302.AlternateTitles)
		}
		if alt.Title == "星穹勇士初版" {
			foundSafe302 = true
		}
	}
	if !foundSafe302 {
		t.Fatalf("expected safe 1B alias '星穹勇士初版' preserved on #302, got %+v", c302.AlternateTitles)
	}
	// Verify anime backflow onto #305 dropped colliding "星穹勇士" but kept safe "星界安全译名".
	c305, ok, err := idx.SubjectByID(ctx, 305)
	if err != nil || !ok {
		t.Fatalf("SubjectByID(305): ok=%v err=%v", ok, err)
	}
	foundSafe305 := false
	for _, alt := range c305.AlternateTitles {
		if alt.Title == "星穹勇士" {
			t.Fatalf("anime backflow leaked colliding primary title '星穹勇士' onto #305: %+v", c305.AlternateTitles)
		}
		if alt.Title == "星界安全译名" {
			foundSafe305 = true
		}
	}
	if !foundSafe305 {
		t.Fatalf("expected safe anime backflow alias '星界安全译名' on #305, got %+v", c305.AlternateTitles)
	}

	// 2. Intact "、" sentence-alias preservation end-to-end (alias-only, NOT in Name/NameCN):
	//    must survive bgm_terms, bgm_extra_terms, SubjectByID, SearchDetailed (RecallTierExact),
	//    AND EvaluateOfflineMatch (MatchDecisionMatched).
	c303, ok, err := idx.SubjectByID(ctx, 303)
	if err != nil || !ok {
		t.Fatalf("SubjectByID(303): ok=%v err=%v", ok, err)
	}
	foundIntact := false
	for _, alt := range c303.AlternateTitles {
		if alt.Title == "勇者大人、水温测试？" {
			foundIntact = true
			break
		}
	}
	if !foundIntact {
		t.Fatalf("expected intact '、' sentence alias preserved in AlternateTitles, got %+v", c303.AlternateTitles)
	}
	q303 := ParseSeriesName("勇者大人、水温测试？")
	hits303, err := idx.SearchDetailed(ctx, q303, false, 10)
	if err != nil {
		t.Fatalf("SearchDetailed(303): %v", err)
	}
	foundExact303 := false
	for _, h := range hits303 {
		if h.Candidate.ID == 303 && h.RecallTier == RecallTierExact {
			foundExact303 = true
			break
		}
	}
	if !foundExact303 {
		t.Fatalf("expected #303 recalled at RecallTierExact for intact '、' alias, got %+v", hits303)
	}
	eng := DefaultMicroEngine()
	out303 := EvaluateOfflineMatch("勇者大人、水温测试？", q303, hits303, false, SeriesVolumeProbe{}, nil, eng)
	if out303.Decision != MatchDecisionMatched || out303.Metadata.SubjectID != 303 {
		t.Fatalf("expected intact '、' alias to match #303, got decision=%s id=%d conf=%.3f", out303.Decision, out303.Metadata.SubjectID, out303.BestConfidence)
	}

	// 3. 2A Homonym brake co-author tiebreaker (A×B beats A-only).
	qCoAuth := ParseSeriesName("[作者甲×作者乙][同名虚构作]")
	cFull := SubjectCandidate{
		ID: 401, Platform: PlatformComic, IsSeries: true, Name: "同名虚构作", NameCN: "同名虚构作",
		Authors: []database.Author{{Name: "作者甲"}, {Name: "作者乙"}}, Confidence: 0.96,
		Breakdown: &ScoreBreakdown{ExactTitle: true, TitleScore: 0.88, AuthorDelta: 0.14, Final: 0.96},
	}
	cHalf := SubjectCandidate{
		ID: 402, Platform: PlatformComic, IsSeries: true, Name: "同名虚构作原版", NameCN: "同名虚构作原版",
		AlternateTitles: []database.AlternateTitle{{Label: "别名", Title: "同名虚构作"}},
		Authors:         []database.Author{{Name: "作者甲"}}, Confidence: 0.94,
		Breakdown: &ScoreBreakdown{ExactTitle: true, TitleScore: 0.83, AuthorDelta: 0.14, Final: 0.94},
	}
	outCo := EvaluateOfflineMatch("[作者甲×作者乙][同名虚构作]", qCoAuth, []SearchHit{
		{Candidate: cFull, RecallTier: RecallTierExact},
		{Candidate: cHalf, RecallTier: RecallTierExact},
	}, false, SeriesVolumeProbe{}, nil, eng)
	if outCo.Decision != MatchDecisionMatched || outCo.Metadata.SubjectID != 401 {
		t.Fatalf("expected co-author + primary tiebreaker to pick #401, got decision=%s id=%d", outCo.Decision, outCo.Metadata.SubjectID)
	}

	// 4. Authorless short FTS5 OOD guard: "自杀虚构" without author must NOT blind-bind "异世界自杀虚构".
	qShortOOD := ParseSeriesName("【测试汉化组】自杀虚构")
	cIsekai := SubjectCandidate{
		ID: 501, Platform: PlatformComic, IsSeries: true, Name: "异世界自杀虚构", NameCN: "异世界自杀虚构",
		Confidence: 0.68, Breakdown: &ScoreBreakdown{TitleScore: 0.56, Final: 0.68},
	}
	outOOD := EvaluateOfflineMatch("【测试汉化组】自杀虚构", qShortOOD, []SearchHit{
		{Candidate: cIsekai, RecallTier: RecallTierFTS},
	}, false, SeriesVolumeProbe{}, nil, eng)
	if outOOD.Decision == MatchDecisionMatched {
		t.Fatalf("authorless short FTS5 substring must NOT blind-bind, got matched conf=%.3f", outOOD.BestConfidence)
	}

	// 5. Trailing single-ASCII-letter ("星穹战士W") & space-separated single-Han ("虚构传奇 灼") sequel guards.
	qSeqW := ParseSeriesName("[虚构作者丙][星穹战士W][Vol.01]")
	cParentW := SubjectCandidate{
		ID: 601, Platform: PlatformComic, IsSeries: true, Name: "星穹战士", NameCN: "星穹战士",
		Authors: []database.Author{{Name: "虚构作者丙"}}, Confidence: 0.78,
		Breakdown: &ScoreBreakdown{TitleScore: 0.74, AuthorDelta: 0.14, Final: 0.78},
	}
	outSeqW := EvaluateOfflineMatch("[虚构作者丙][星穹战士W][Vol.01]", qSeqW, []SearchHit{
		{Candidate: cParentW, RecallTier: RecallTierPrefix},
	}, false, SeriesVolumeProbe{NetVolumeCount: 1}, nil, eng)
	if outSeqW.Decision == MatchDecisionMatched {
		t.Fatalf("sequel '星穹战士W' must NOT bind bare parent '星穹战士', got matched conf=%.3f", outSeqW.BestConfidence)
	}

	qSeqHan := ParseSeriesName("虚构传奇 灼")
	cParentHan := SubjectCandidate{
		ID: 602, Platform: PlatformComic, IsSeries: true, Name: "虚构传奇", NameCN: "虚构传奇",
		Confidence: 0.76, Breakdown: &ScoreBreakdown{TitleScore: 0.74, Final: 0.76},
	}
	outSeqHan := EvaluateOfflineMatch("虚构传奇 灼", qSeqHan, []SearchHit{
		{Candidate: cParentHan, RecallTier: RecallTierPrefix},
	}, false, SeriesVolumeProbe{}, nil, eng)
	if outSeqHan.Decision == MatchDecisionMatched {
		t.Fatalf("sequel '虚构传奇 灼' must NOT bind bare parent '虚构传奇', got matched conf=%.3f", outSeqHan.BestConfidence)
	}
}

func TestV2ReviewSafetyGuards2ABrakeNoiseAuthorAndBinaryValidation(t *testing.T) {
	eng := DefaultMicroEngine()

	// 1. matchMultiPublisher must reject generic publisher nouns.
	for _, generic := range []string{"出版社", "出版", "文库", "书店", "集团", "社"} {
		if score := matchMultiPublisher(generic, "集英社 / 东立出版社 / 角川书店"); score != 0.0 {
			t.Fatalf("matchMultiPublisher(%q) = %v, want 0.0", generic, score)
		}
	}
	if score := matchMultiPublisher("东立", "集英社 / 东立出版社"); score != 1.0 {
		t.Fatalf("matchMultiPublisher(东立) = %v, want 1.0", score)
	}

	// 2. uniquePublisher must NOT fire when a viable competitor lacks Publisher metadata
	//    (missing data != contradiction), nor when top1 has authorMismatch.
	qPub := ParseSeriesName("[同名异作][东立]")
	cPubHit := SubjectCandidate{
		ID: 701, Platform: PlatformComic, IsSeries: true, Name: "同名异作", NameCN: "同名异作",
		Publisher: "集英社 / 东立出版社", Confidence: 0.90,
		Breakdown: &ScoreBreakdown{ExactTitle: true, TitleScore: 0.88, Final: 0.90},
	}
	cPubMissing := SubjectCandidate{
		ID: 702, Platform: PlatformComic, IsSeries: true, Name: "同名异作", NameCN: "同名异作",
		Publisher: "", Confidence: 0.88,
		Breakdown: &ScoreBreakdown{ExactTitle: true, TitleScore: 0.88, Final: 0.88},
	}
	outMissingPub := EvaluateOfflineMatch("[同名异作][东立]", qPub, []SearchHit{
		{Candidate: cPubHit, RecallTier: RecallTierExact},
		{Candidate: cPubMissing, RecallTier: RecallTierExact},
	}, false, SeriesVolumeProbe{}, nil, eng)
	if outMissingPub.Decision != MatchDecisionAmbiguous {
		t.Fatalf("expected 2A Ambiguous when competitor Publisher is empty, got %s (id=%d)", outMissingPub.Decision, outMissingPub.Metadata.SubjectID)
	}
	// When ALL viable competitors have explicit non-empty distinct publishers and equal author status,
	// canonical known query publisher ("东立") cleanly disambiguates #701.
	cPubOther := cPubMissing
	cPubOther.Publisher = "讲谈社 / 尖端出版"
	outCleanPub := EvaluateOfflineMatch("[同名异作][东立]", qPub, []SearchHit{
		{Candidate: cPubHit, RecallTier: RecallTierExact},
		{Candidate: cPubOther, RecallTier: RecallTierExact},
	}, false, SeriesVolumeProbe{}, nil, eng)
	if outCleanPub.Decision != MatchDecisionMatched || outCleanPub.Metadata.SubjectID != 701 {
		t.Fatalf("expected canonical uniquePublisher to pick #701 when all competitors have publishers, got %s id=%d", outCleanPub.Decision, outCleanPub.Metadata.SubjectID)
	}
	// When top1 has authorMismatch, uniquePublisher must NEVER override author conflict.
	qPubAuthConflict := ParseSeriesName("[作者丙][同名异作][东立]")
	cPubHitConflict := cPubHit
	cPubHitConflict.Authors = []database.Author{{Name: "作者甲"}}
	cPubOtherConflict := cPubOther
	cPubOtherConflict.Authors = []database.Author{{Name: "作者乙"}}
	outConflictPub := EvaluateOfflineMatch("[作者丙][同名异作][东立]", qPubAuthConflict, []SearchHit{
		{Candidate: cPubHitConflict, RecallTier: RecallTierExact},
		{Candidate: cPubOtherConflict, RecallTier: RecallTierExact},
	}, false, SeriesVolumeProbe{}, nil, eng)
	if outConflictPub.Decision == MatchDecisionMatched {
		t.Fatalf("uniquePublisher must NOT fire when top1 has authorMismatch, got matched id=%d", outConflictPub.Metadata.SubjectID)
	}

	// 3. uniquePrimaryOverAlias: without matching author, an obscure primary title must NOT
	//    swallow a viable competitor whose intact official regional alias equals the query;
	//    conversely, a split-alias-only competitor yields to the exact primary title.
	qNoAuth := ParseSeriesName("区域同名作")
	cObscurePrimary := SubjectCandidate{
		ID: 711, Platform: PlatformComic, IsSeries: true, Name: "区域同名作", NameCN: "区域同名作",
		Confidence: 0.90,
		Breakdown:  &ScoreBreakdown{ExactTitle: true, TitleScore: 0.88, Final: 0.90},
	}
	cIntactOfficialAlias := SubjectCandidate{
		ID: 712, Platform: PlatformComic, IsSeries: true, Name: "別名本篇", NameCN: "别名本篇",
		AlternateTitles: []database.AlternateTitle{{Label: "台译", Title: "区域同名作"}},
		Confidence:      0.86,
		Breakdown:       &ScoreBreakdown{ExactTitle: true, TitleScore: 0.83, Final: 0.86},
	}
	outIntactAlias := EvaluateOfflineMatch("区域同名作", qNoAuth, []SearchHit{
		{Candidate: cObscurePrimary, RecallTier: RecallTierExact},
		{Candidate: cIntactOfficialAlias, RecallTier: RecallTierExact},
	}, false, SeriesVolumeProbe{}, nil, eng)
	if outIntactAlias.Decision != MatchDecisionAmbiguous {
		t.Fatalf("authorless primary must NOT swallow intact official regional alias competitor, got %s id=%d", outIntactAlias.Decision, outIntactAlias.Metadata.SubjectID)
	}
	cSplitOnlyAlias := SubjectCandidate{
		ID: 713, Platform: PlatformComic, IsSeries: true, Name: "无关主名", NameCN: "无关主名",
		AlternateTitles: []database.AlternateTitle{{Label: "别名", Title: "甲译 / 区域同名作"}},
		Confidence:      0.86,
		Breakdown:       &ScoreBreakdown{ExactTitle: true, TitleScore: 0.83, Final: 0.86},
	}
	outSplitAlias := EvaluateOfflineMatch("区域同名作", qNoAuth, []SearchHit{
		{Candidate: cObscurePrimary, RecallTier: RecallTierExact},
		{Candidate: cSplitOnlyAlias, RecallTier: RecallTierExact},
	}, false, SeriesVolumeProbe{}, nil, eng)
	if outSplitAlias.Decision != MatchDecisionMatched || outSplitAlias.Metadata.SubjectID != 711 {
		t.Fatalf("primary title should beat split-alias-only competitor, got %s id=%d", outSplitAlias.Decision, outSplitAlias.Metadata.SubjectID)
	}

	// 4. IsNoiseBracketFragment non-noise surface guard: real authors sharing a prefix
	//    with a scanlator/personal-translation bracket must be preserved, while true
	//    fragments sliced out of noise brackets (e.g. "[無修正]" -> "修正") remain blocked.
	if IsNoiseBracketFragment("[星月][星月吧汉化组][虚构书名]", "星月") {
		t.Fatalf("expected real author '星月' outside noise bracket to be preserved")
	}
	if IsNoiseBracketFragment("(C103) [星月作者] 虚构书名 [星月作者個人漢化]", "星月作者") {
		t.Fatalf("expected real author '星月作者' outside personal-translation noise bracket to be preserved")
	}
	if !IsNoiseBracketFragment("[無修正] 虚构书名", "修正") {
		t.Fatalf("expected noise-bracket slice '修正' from '[無修正]' to remain filtered")
	}

	// 5. LoadCrossLingualDict rejects zero delta, int64 overflow delta, and trailing bytes.
	buildRawBGMD := func(body []byte) []byte {
		var raw bytes.Buffer
		raw.Write(body)
		_ = binary.Write(&raw, binary.LittleEndian, crc32.ChecksumIEEE(body))
		var gz bytes.Buffer
		gw := gzip.NewWriter(&gz)
		_, _ = gw.Write(raw.Bytes())
		_ = gw.Close()
		return gz.Bytes()
	}
	makeHeader := func(numStrings, numSubjects uint32) *bytes.Buffer {
		var b bytes.Buffer
		b.WriteString(bgmdMagic)
		_ = binary.Write(&b, binary.LittleEndian, uint32(bgmdVersion))
		_ = binary.Write(&b, binary.LittleEndian, numStrings)
		_ = binary.Write(&b, binary.LittleEndian, numSubjects)
		_ = binary.Write(&b, binary.LittleEndian, uint32(0))
		return &b
	}
	// 5a: zero delta
	bZero := makeHeader(0, 1)
	bZero.Write([]byte{0, 0, 0}) // delta=0, nAliases=0, nPubs=0
	if _, err := LoadCrossLingualDict(buildRawBGMD(bZero.Bytes())); err == nil {
		t.Fatalf("expected LoadCrossLingualDict to reject delta==0")
	}
	// 5b: int64 overflow delta
	bOver := makeHeader(0, 1)
	var uv [10]byte
	n := binary.PutUvarint(uv[:], uint64(math.MaxInt64)+1)
	bOver.Write(uv[:n])
	bOver.Write([]byte{0, 0})
	if _, err := LoadCrossLingualDict(buildRawBGMD(bOver.Bytes())); err == nil {
		t.Fatalf("expected LoadCrossLingualDict to reject int64-overflow delta")
	}
	// 5c: trailing garbage bytes
	bTrail := makeHeader(0, 1)
	bTrail.Write([]byte{1, 0, 0, 0xAB}) // valid subject 1 + 1 trailing byte
	if _, err := LoadCrossLingualDict(buildRawBGMD(bTrail.Bytes())); err == nil {
		t.Fatalf("expected LoadCrossLingualDict to reject trailing bytes")
	}

	// 6. loadMicroEngineV3 strictly rejects any -128 (0x80) INT8 weight byte so SSSE3/AVX2
	//    PABSB/VPMADDUBSW arithmetic stays strictly within symmetric [-127, 127].
	masmRaw, err := os.ReadFile(filepath.Join("assets", "scrape_micro_v3.masm"))
	if err != nil {
		t.Fatalf("read embedded scrape_micro_v3.masm: %v", err)
	}
	mutated := append([]byte(nil), masmRaw...)
	hdrSize := masmV2HeaderSize
	if binary.LittleEndian.Uint32(mutated[4:8]) >= masmVersionV3 {
		hdrSize = masmV3HeaderSize
	}
	numBlocks := int(binary.LittleEndian.Uint32(mutated[12:16]))
	vocabSize := int(binary.LittleEndian.Uint32(mutated[32:36]))
	eCharQOff := hdrSize + numBlocks*4 + vocabSize*4
	mutated[eCharQOff] = 0x80 // int8(-128)
	newCRC := crc32.ChecksumIEEE(mutated[:len(mutated)-4])
	binary.LittleEndian.PutUint32(mutated[len(mutated)-4:], newCRC)
	if _, err := LoadMicroEngine(mutated); err == nil {
		t.Fatalf("expected LoadMicroEngine(v3 with -128 weight) to fail strict symmetric [-127,127] check")
	}
}

func TestEmbeddedMASMV2SymmetricInt8NoMinus128AndPhoneticNoBigramSeparator(t *testing.T) {
	t.Parallel()

	// Part 1: Walk raw embedded scrape_micro_v3.masm bytes directly and verify every single
	// INT8 quantized weight tensor (v2 core + v3 GateScan & BiEncoder tail) contains zero -128 (0x80).
	data := embeddedScrapeMicroModel
	if len(data) < masmV2HeaderSize+4 {
		t.Fatalf("embedded MASM payload too short: %d bytes", len(data))
	}
	if string(data[:4]) != masmMagic {
		t.Fatalf("embedded MASM magic = %q, want %q", string(data[:4]), masmMagic)
	}
	readU32 := func(off int) uint32 {
		return binary.LittleEndian.Uint32(data[off : off+4])
	}
	ver := readU32(4)
	if ver != masmVersionV2 && ver != masmVersionV3 {
		t.Fatalf("embedded MASM version = %d, want 2 or 3", ver)
	}

	channels := int(readU32(8))
	numBlocks := int(readU32(12))
	kernelSize := int(readU32(16))
	vocabSize := int(readU32(32))
	uniBuckets := int(readU32(36))
	biBuckets := int(readU32(40))
	dChar := int(readU32(44))
	dBi := int(readU32(48))
	dStruct := int(readU32(52))
	numTags := int(readU32(56))
	structDim := int(readU32(60))
	ceCharC := int(readU32(64))
	cePhonC := int(readU32(68))
	cePhonVocab := int(readU32(72))
	flags := readU32(92)
	hasGlobalCtx := (flags & masmV2FlagGlobalCtx) != 0
	hasCE := (flags & masmV2FlagCrossEncoder) != 0
	hasGateScan := ver >= masmVersionV3 && (flags&masmV3FlagGateScan) != 0
	hasBiEncoder := ver >= masmVersionV3 && (flags&masmV3FlagBiEncoder) != 0
	biEncDim := 0
	if ver >= masmVersionV3 {
		biEncDim = int(readU32(96))
	}
	dIn := dChar + dBi + dStruct

	off := masmV2HeaderSize
	if ver >= masmVersionV3 {
		off = masmV3HeaderSize
	}
	skip := func(n int) {
		if off+n > len(data)-4 {
			t.Fatalf("offset overflow skipping %d bytes at off=%d (payload=%d)", n, off, len(data)-4)
		}
		off += n
	}
	totalInt8Weights := 0
	checkRawI8 := func(tensorName string, count int) {
		t.Helper()
		if count <= 0 || off+count > len(data)-4 {
			t.Fatalf("invalid INT8 tensor %s slice [%d:%d] (payload=%d)", tensorName, off, off+count, len(data)-4)
		}
		for i := range count {
			if int8(data[off+i]) == -128 {
				t.Fatalf("embedded MASM v2 tensor %s[%d] contains forbidden int8(-128) (breaks symmetric [-127,127] PMADDUBSW contract)", tensorName, i)
			}
		}
		totalInt8Weights += count
		off += count
	}

	skip(numBlocks * 4) // dilations
	skip(vocabSize * 4) // vocab

	checkRawI8("v2ECharQ", vocabSize*dChar)
	skip(vocabSize * 2) // v2ECharS (f16)
	checkRawI8("v2EUniQ", uniBuckets*dChar)
	skip(uniBuckets * 2) // v2EUniS (f16)
	checkRawI8("v2EBiQ", biBuckets*dBi)
	skip(biBuckets * 2) // v2EBiS (f16)

	checkRawI8("v2StemWQ", channels*dIn)
	skip(channels*4 + channels*4) // v2StemWS + stemB

	for b := range numBlocks {
		skip(channels*kernelSize*2 + channels*4) // dwW (f16) + dwB (f32)
		checkRawI8(fmt.Sprintf("v2Block[%d].pwWQ", b), 2*channels*channels)
		skip(2*channels*4 + 2*channels*4) // pwWS + pwB
	}
	if hasGlobalCtx {
		checkRawI8("v2GCtxWQ", channels*(2*channels))
		skip(channels*4 + channels*4) // v2GCtxWS + v2GCtxB
	}

	skip(numTags*channels*2 + numTags*4)            // clsW (f16) + clsB (f32)
	skip(numTags*4 + numTags*4 + numTags*numTags*4) // CRF
	skip(masmHeadBH1*structDim*4 + masmHeadBH1*4)
	skip(masmHeadBH2*masmHeadBH1*4 + masmHeadBH2*4)
	skip(2*masmHeadBH2*4 + 2*4)

	if hasCE {
		checkRawI8("ce.s1L1WQ", ceCharC*(3*dChar))
		skip(ceCharC*4 + ceCharC*4)
		checkRawI8("ce.s1L2WQ", ceCharC*(3*ceCharC))
		skip(ceCharC*4 + ceCharC*4)
		skip(cePhonVocab * masmV2CEPhonEmbDim * 2) // phonEmb (f16)
		checkRawI8("ce.s2L1WQ", cePhonC*(3*masmV2CEPhonEmbDim))
		skip(cePhonC*4 + cePhonC*4)
		checkRawI8("ce.s2L2WQ", cePhonC*(3*cePhonC))
		skip(cePhonC*4 + cePhonC*4)
		skip(masmV2CEFuseH1*masmV2CEInteractD*4 + masmV2CEFuseH1*4)
		skip(masmV2CEFuseH2*masmV2CEFuseH1*4 + masmV2CEFuseH2*4)
		skip(3*masmV2CEFuseH2*4 + 3*4)
	}
	if hasGateScan {
		checkRawI8("gs.fwdProjWQ", (2*channels)*channels)
		skip(2*channels*4 + 2*channels*4)
		checkRawI8("gs.bwdProjWQ", (2*channels)*channels)
		skip(2*channels*4 + 2*channels*4)
		checkRawI8("gs.mergeWQ", channels*(2*channels))
		skip(channels*4 + channels*4)
	}
	if hasBiEncoder {
		biIn := ceCharC + cePhonC
		checkRawI8("bi.l1WQ", biEncDim*biIn)
		skip(biEncDim*4 + biEncDim*4)
		checkRawI8("bi.l2WQ", biEncDim*biEncDim)
		skip(biEncDim*4 + biEncDim*4)
	}

	if off != len(data)-4 {
		t.Fatalf("raw MASM v2 parser offset mismatch: off=%d want=%d (payloadLen)", off, len(data)-4)
	}
	if totalInt8Weights == 0 {
		t.Fatal("expected > 0 INT8 weights inspected in embedded MASM v2 model")
	}

	// Part 2: Verify phonTokenNames never contains the bigram separator 'q' (case-insensitive).
	if len(phonTokenNames) == 0 {
		t.Fatal("phonTokenNames must not be empty")
	}
	nonEmptyTokens := 0
	for idx, tok := range phonTokenNames {
		if tok != "" {
			nonEmptyTokens++
		}
		if strings.ContainsAny(tok, "qQ") {
			t.Fatalf("phonTokenNames[%d] = %q contains forbidden bigram separator 'q'", idx, tok)
		}
	}
	if nonEmptyTokens == 0 {
		t.Fatal("expected non-empty entries in phonTokenNames")
	}
}
