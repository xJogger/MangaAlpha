package bangumi

import (
	"archive/zip"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/time/rate"

	"github.com/xJogger/fake-komga-115/internal/database"
)

func TestStripArchiveExtBoundaries(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"Book.kepub.epub", "Book"},
		{"Book.KEPUB.EPUB", "Book"},
		{"COMIC BAVEL 2020年7月号 [中国翻訳] [無修正] [DL版].zip", "COMIC BAVEL 2020年7月号 [中国翻訳] [無修正] [DL版]"},
		{"COMIC BAVEL 2020-07.cbz", "COMIC BAVEL 2020-07"},
		{"COMIC BAVEL 2020年7月号.epub", "COMIC BAVEL 2020年7月号"},
		{"Novel Title.kepub", "Novel Title"},
		{"Novel Title.azw3", "Novel Title"},
		{"Novel Title.MOBI", "Novel Title"},
		{"Archive.cbr", "Archive"},
		{"Archive.cb7", "Archive"},
		{"Archive.cbt", "Archive"},
		{"Archive.rar", "Archive"},
		{"Archive.7z", "Archive"},
		{"Archive.tar", "Archive"},
		{"Archive.pdf", "Archive"},
		{"Double.zip.cbz", "Double.zip"},
		{"dir/Sub Title.kepub.epub", "dir/Sub Title"},
		// Non-extension dots and special titles must stay untouched.
		{"Vol.01", "Vol.01"},
		{"D.Gray-man", "D.Gray-man"},
		{".hack", ".hack"},
		{".hack//SIGN", ".hack//SIGN"},
		{".hack//SIGN.zip", ".hack//SIGN"},
		{"2.5次元旅记", "2.5次元旅记"},
		{"Dr. Stone.cbz", "Dr. Stone"},
		{"Title.zip.bak", "Title.zip.bak"},
		{"foo.zip/bar", "foo.zip/bar"},
		// Non-length-preserving Unicode case-folding runes & invalid UTF-8 must never panic or split runes.
		{"\u0130.cbz", "\u0130"},
		{"\u023a.zip", "\u023a"},
		{"\u023e.CBR", "\u023e"},
		{"\u212a.KEPUB.EPUB", "\u212a"},
		{"\u0130stanbul \u212akelvin \u023a.cbz", "\u0130stanbul \u212akelvin \u023a"},
		{"foo.CBZ", "foo"},
		{"a.tar.gz", "a.tar.gz"},
		{"\xff\xfeTitle.cbz", "\xff\xfeTitle"},
	}
	for _, tc := range cases {
		if got := StripArchiveExt(tc.in); got != tc.want {
			t.Errorf("StripArchiveExt(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	// Verify database.StripArchiveExt equally handles non-length-preserving Unicode runes and ASCII case folding.
	dbCases := []struct {
		in   string
		want string
	}{
		{"\u0130.cbz", "\u0130"},
		{"\u023a.zip", "\u023a"},
		{"\u023e.RAR", "\u023e"},
		{"\u212a.KEPUB.EPUB", "\u212a"},
		{"foo.CBZ", "foo"},
		{"a.tar.gz", "a.tar"},
		{".epub", ".epub"},
		{"\xff\xfeTitle.cbz", "\xff\xfeTitle"},
	}
	for _, tc := range dbCases {
		if got := database.StripArchiveExt(tc.in); got != tc.want {
			t.Errorf("database.StripArchiveExt(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestMagazineIssueExtractionAndVariants(t *testing.T) {
	validCases := []struct {
		raw       string
		wantYear  int
		wantMonth int
	}{
		{"COMIC BAVEL 2020年7月号 [中国翻訳] [無修正] [DL版].zip", 2020, 7},
		{"COMIC BAVEL 2020年07月号", 2020, 7},
		{"COMIC BAVEL 2020年7月刊", 2020, 7},
		{"COMIC BAVEL 2020年07月", 2020, 7},
		{"COMIC BAVEL 2020-07 [Chinese] [Decensored] [Digital]", 2020, 7},
		{"COMIC BAVEL 2020-7", 2020, 7},
		{"COMIC BAVEL 2020.07", 2020, 7},
		{"COMIC BAVEL 2020/07", 2020, 7},
		{"COMIC BAVEL ２０２０年７月號", 2020, 7},
		{"COMIC BAVEL 2020-01.cbz", 2020, 1},
		{"COMIC BAVEL 2020-10.cbz", 2020, 10},
		{"COMIC BAVEL 2020-11 [Digital]", 2020, 11},
		{"COMIC BAVEL 2020-12.cbz", 2020, 12},
		{"COMIC BAVEL 2020年10月号", 2020, 10},
		{"COMIC BAVEL 2020年12月号", 2020, 12},
		{"COMIC BAVEL 2020-03 [Digital]", 2020, 3},
		{"COMIC BAVEL 2020-07 [2020-08-01]", 2020, 7},
	}
	for _, tc := range validCases {
		got, ok := ExtractMagazineIssue(tc.raw)
		if !ok || got.Year != tc.wantYear || got.Month != tc.wantMonth {
			t.Errorf("ExtractMagazineIssue(%q) = (%+v, %v), want (%d-%02d, true)", tc.raw, got, ok, tc.wantYear, tc.wantMonth)
		}
	}

	invalidCases := []string{
		"COMIC BAVEL 2020-07-15",
		"COMIC BAVEL 2020.07.15",
		"COMIC BAVEL 2020/07/15",
		"COMIC BAVEL 2020年7月15日",
		"2020-07 [Author] Regular Manga",
		"2020年07月 [Author] Regular Manga",
		"Title 1999-2005",
		"Title 2020-13",
		"Title 2020-00",
		"Title 1969-07",
		"Title 2100-07",
		"Title 2020-07~08",
		"Title Vol.01-12",
		"3月的狮子",
		"20世纪少年",
		"COMIC BAVEL 2020",
	}
	for _, raw := range invalidCases {
		if got, ok := ExtractMagazineIssue(raw); ok {
			t.Errorf("ExtractMagazineIssue(%q) = (%+v, true), want false", raw, got)
		}
	}

	canonJP, issueJP, okJP := CanonicalizeMagazineIssue("COMIC BAVEL 2020年7月号")
	canonEN, issueEN, okEN := CanonicalizeMagazineIssue("COMIC BAVEL 2020-7")
	canonDot, issueDot, okDot := CanonicalizeMagazineIssue("COMIC BAVEL 2020.07")
	if !okJP || !okEN || !okDot || canonJP != "COMIC BAVEL 2020-07" || canonJP != canonEN || canonJP != canonDot || issueJP != issueEN || issueJP != issueDot {
		t.Fatalf("canonical forms diverged: jp=%q(%v) en=%q(%v) dot=%q(%v)", canonJP, okJP, canonEN, okEN, canonDot, okDot)
	}

	variantsFromJP := MagazineIssueQueryVariants("COMIC BAVEL 2020年7月号")
	if !slices.Contains(variantsFromJP, "COMIC BAVEL 2020-07") {
		t.Fatalf("expected 2020-07 variant from JP issue, got %v", variantsFromJP)
	}
	variantsFromEN := MagazineIssueQueryVariants("COMIC BAVEL 2020-07")
	if !slices.Contains(variantsFromEN, "COMIC BAVEL 2020年7月号") {
		t.Fatalf("expected 2020年7月号 variant from EN issue, got %v", variantsFromEN)
	}
}

func TestParseSeriesNamePreservesMagazineIssuesAndStripsArchiveExt(t *testing.T) {
	jp := ParseSeriesName("COMIC BAVEL 2020年7月号 [中国翻訳] [無修正] [DL版].zip")
	if !slices.Equal(jp.Candidates, []string{"COMIC BAVEL 2020年7月号"}) {
		t.Fatalf("JP magazine candidates = %q, want [COMIC BAVEL 2020年7月号]", jp.Candidates)
	}
	if len(jp.Authors) != 0 {
		t.Fatalf("JP magazine release tags misclassified as authors: %q", jp.Authors)
	}

	en07 := ParseSeriesName("COMIC BAVEL 2020-07 [Chinese] [Decensored] [Digital]")
	en03 := ParseSeriesName("COMIC BAVEL 2020-03 [Digital]")
	if !slices.Equal(en07.Candidates, []string{"COMIC BAVEL 2020-07"}) {
		t.Fatalf("EN 2020-07 candidates = %q, want [COMIC BAVEL 2020-07]", en07.Candidates)
	}
	if !slices.Equal(en03.Candidates, []string{"COMIC BAVEL 2020-03"}) {
		t.Fatalf("EN 2020-03 candidates = %q, want [COMIC BAVEL 2020-03]", en03.Candidates)
	}
	if len(en07.Authors) != 0 || len(en03.Authors) != 0 {
		t.Fatalf("EN magazine release tags misclassified as authors: %q / %q", en07.Authors, en03.Authors)
	}

	// Ensure ordinary bilingual Latin+CJK titles and volume ranges still parse normally.
	if got := splitLatinCJKPair("TSUKIHIME 月姬"); !slices.Equal(got, []string{"月姬", "TSUKIHIME"}) {
		t.Fatalf("bilingual title starting with 月 regressed: %q", got)
	}
	volParsed := ParseSeriesName("银色列车 01-12.kepub.epub")
	if !slices.Equal(volParsed.Candidates, []string{"银色列车"}) {
		t.Fatalf("volume range + kepub.epub candidates = %q, want [银色列车]", volParsed.Candidates)
	}
}

func TestBangumiSearchStripsArchiveExtAndRanksExactMatchFirst(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	idx, err := NewArchiveIndex(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer idx.Close()

	dumpPath := filepath.Join(dir, "dump.zip")
	f, err := os.Create(dumpPath)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(f)
	w, err := zw.Create("subject.jsonlines")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fprintln(w,
		`{"id":201,"type":1,"platform":1001,"name":"十个字的超长漫画标题","name_cn":"十个字的超长漫画标题","series":false}`+"\n"+
			`{"id":202,"type":1,"platform":1001,"name":"十个字的超长漫画标题2","name_cn":"十个字的超长漫画标题2","series":true,"rank":1}`,
	); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if err := idx.ImportFromZipFile(ctx, dumpPath, "dump.zip", ""); err != nil {
		t.Fatal(err)
	}

	var receivedKeyword string
	live := NewLiveClient()
	live.http = &http.Client{Transport: matchingTransport(func(r *http.Request) (*http.Response, error) {
		bodyBytes, _ := io.ReadAll(r.Body)
		receivedKeyword = string(bodyBytes)
		// Live API returns only the non-exact prefix series 202; local archive has exact 201.
		body := `{"data":[{"id":202,"type":1,"platform":"漫画","name":"十个字的超长漫画标题2","name_cn":"十个字的超长漫画标题2","series":true,"rating":{"rank":1,"score":8.8},"nsfw":false}]}`
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	})}
	live.limiter = rate.NewLimiter(rate.Inf, 1)

	svc := Service{archive: idx, live: live}
	series := database.Series{Name: "十个字的超长漫画标题.kepub.epub"}

	// OfflineMatch must strip .kepub.epub and rank exact title 201 first.
	meta, found, err := svc.OfflineMatch(ctx, series)
	if err != nil || !found || meta.SubjectID != 201 {
		t.Fatalf("OfflineMatch = (found=%v, id=%d, err=%v), want 201", found, meta.SubjectID, err)
	}

	// Manual SearchCandidates with .zip suffix must strip suffix before live API query
	// and re-rank merged live + offline candidates so exact match 201 is #1.
	cands, _, err := svc.SearchCandidates(ctx, series, "十个字的超长漫画标题.zip")
	if err != nil || len(cands) != 2 {
		t.Fatalf("SearchCandidates = %+v, err=%v", cands, err)
	}
	if strings.Contains(receivedKeyword, ".zip") {
		t.Fatalf("live search keyword leaked .zip suffix: %s", receivedKeyword)
	}
	if cands[0].ID != 201 {
		t.Fatalf("exact match 201 was not ranked first over prefix hit 202: got %+v", cands)
	}
}

func TestVolumeMatchSupportsKepubAndAzw3(t *testing.T) {
	books := []VolumeMatchBook{
		{BookID: "b1", Name: "Series Name Vol.01.kepub.epub"},
		{BookID: "b2", Name: "Series Name Vol.02.azw3"},
	}
	tankobons := []TankobonSubject{
		{SubjectID: 1001, Name: "Series Name (1)", Order: 1},
		{SubjectID: 1002, Name: "Series Name (2)", Order: 2},
	}
	got := MatchBooksToTankobons(1000, false, books, tankobons)
	if len(got) != 2 || got[0].SubjectID != 1001 || got[1].SubjectID != 1002 {
		t.Fatalf("MatchBooksToTankobons(.kepub.epub/.azw3) = %+v", got)
	}
}

func TestSortSubjectCandidatesStrictWeakOrderingAllPermutations(t *testing.T) {
	candA := SubjectCandidate{
		ID:         101,
		Name:       "测试标题外传",
		NameCN:     "测试标题外传",
		Confidence: 0.94,
		Breakdown:  &ScoreBreakdown{ExactTitle: false, PlatformDelta: 0.08},
	}
	candB := SubjectCandidate{
		ID:         102,
		Name:       "测试标题",
		NameCN:     "测试标题",
		Confidence: 0.91,
		Breakdown:  &ScoreBreakdown{ExactTitle: true, PlatformDelta: 0.08},
	}
	candC := SubjectCandidate{
		ID:         103,
		Name:       "测试标题公式集",
		NameCN:     "测试标题公式集",
		Confidence: 0.92,
		Breakdown:  &ScoreBreakdown{ExactTitle: false, PlatformDelta: -0.18},
	}

	perms := [][]SubjectCandidate{
		{candA, candB, candC},
		{candA, candC, candB},
		{candB, candA, candC},
		{candB, candC, candA},
		{candC, candA, candB},
		{candC, candB, candA},
	}
	wantIDs := []int64{102, 101, 103}
	for i, perm := range perms {
		items := append([]SubjectCandidate(nil), perm...)
		sortSubjectCandidates(items, "测试标题", false)
		gotIDs := []int64{items[0].ID, items[1].ID, items[2].ID}
		if !slices.Equal(gotIDs, wantIDs) {
			t.Fatalf("permutation %d produced order %v, want %v", i, gotIDs, wantIDs)
		}
	}

	// Verify an exact-title negative-platform candidate (e.g. light novel) does NOT outrank
	// a higher-confidence manga candidate, while order remains invariant across reversals.
	candNovelExact := SubjectCandidate{
		ID:         104,
		Name:       "测试标题",
		NameCN:     "测试标题",
		Confidence: 0.92,
		Breakdown:  &ScoreBreakdown{ExactTitle: true, PlatformDelta: -0.18},
	}
	forward := []SubjectCandidate{candA, candB, candC, candNovelExact}
	backward := []SubjectCandidate{candNovelExact, candC, candB, candA}
	sortSubjectCandidates(forward, "测试标题", false)
	sortSubjectCandidates(backward, "测试标题", false)
	want4 := []int64{102, 101, 104, 103}
	gotFwd := []int64{forward[0].ID, forward[1].ID, forward[2].ID, forward[3].ID}
	gotBwd := []int64{backward[0].ID, backward[1].ID, backward[2].ID, backward[3].ID}
	if !slices.Equal(gotFwd, want4) || !slices.Equal(gotBwd, want4) {
		t.Fatalf("4-way sort order mismatch: fwd=%v bwd=%v want=%v", gotFwd, gotBwd, want4)
	}
}
