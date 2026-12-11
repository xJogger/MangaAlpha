package httpserver

import (
	"archive/zip"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/bangumi"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/oneonefive"
)

type bookBangumiTestTransport func(*http.Request) (*http.Response, error)

func (f bookBangumiTestTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func newBookBangumiFixture(t *testing.T, offline bool) (*bangumi.Service, adminV34Fixture) {
	t.Helper()
	f := adminV34Fixture{v33HTTPFixture: newV33HTTPFixture(t, false, false)}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	bgm, err := bangumi.NewService(f.store, filepath.Join(f.dir, "bangumi"), logger)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = bgm.Close() })
	f.handler = New(f.store, oneonefive.New(f.store, logger), nil, nil, nil, nil, nil, nil, RuntimeInfo{}, logger).
		WithServices(nil, bgm).Handler()
	f.library(t, "catalog", "Fixture catalog", true)
	f.library(t, "hidden", "Hidden catalog", false)
	f.book(t, "catalog", "series", "book", false)
	f.book(t, "catalog", "empty-series", "empty-book", false)
	f.book(t, "hidden", "hidden-series", "hidden-book", false)
	f.user(t, "reader", false, "catalog")
	if offline {
		writeV35BookRelationsZip(t, bgm, f.store, f.dir)
	}
	return bgm, f
}

func waitBangumiArchiveBackfill(t *testing.T, store *database.Store) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		val, err := store.GetSetting(t.Context(), "bangumi_archive_synced_books_dump")
		if err == nil && val != "" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for bangumi_archive_synced_books_dump (val=%q, err=%v)", val, err)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func writeV35BookRelationsZip(t *testing.T, bgm *bangumi.Service, store *database.Store, dir string) {
	t.Helper()
	path := filepath.Join(dir, "books.zip")
	out, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	zipper := zip.NewWriter(out)
	for file, contents := range map[string]string{
		"subject.jsonlines": `
{"id":100,"type":1,"name":"Fixture Series","series":true,"nsfw":false}
{"id":101,"type":1,"name":"Fixture Series (1)","date":"2020-01-01","infobox":"{{Infobox\n|ISBN= 978-1\n}}","nsfw":false,"summary":"Main volume"}
{"id":102,"type":1,"name":"Fixture Side Story","name_cn":"示例番外","nsfw":false,"summary":"Side volume"}
{"id":103,"type":1,"name":"Fixture Version","nsfw":false}
{"id":104,"type":1,"name":"Fixture Art","series":true,"nsfw":false}
{"id":105,"type":1,"name":"Fixture Art (2)","nsfw":false}
{"id":106,"type":1,"name":"Fixture Restricted","nsfw":true}
{"id":109,"type":1,"name":"Unrelated Book","nsfw":false}
{"id":120,"type":1,"name":"Another Series","series":true,"nsfw":false}
`,
		"subject-relations.jsonlines": `
{"subject_id":100,"related_subject_id":101,"relation_type":1003,"order":1}
{"subject_id":100,"related_subject_id":102,"relation_type":1007,"order":2}
{"subject_id":100,"related_subject_id":103,"relation_type":1010,"order":3}
{"subject_id":100,"related_subject_id":104,"relation_type":1004,"order":4}
{"subject_id":104,"related_subject_id":105,"relation_type":1003,"order":1}
{"subject_id":100,"related_subject_id":106,"relation_type":1005,"order":5}
`,
	} {
		entry, err := zipper.Create(file)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(entry, strings.TrimSpace(contents)+"\n"); err != nil {
			t.Fatal(err)
		}
	}
	if err := zipper.Close(); err != nil {
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
	if err := bgm.ImportArchiveZip(t.Context(), path, "book-fixture", ""); err != nil {
		t.Fatal(err)
	}
	waitBangumiArchiveBackfill(t, store)
}

func TestBookBangumiBindingAdminAndAgent(t *testing.T) {
	t.Parallel()
	_, f := newBookBangumiFixture(t, true)
	ctx := t.Context()
	const admin = "/admin/api/books/book/bangumi/"
	const agent = "/api/agent/v1/books/book/bangumi/"
	f.request(t, "", http.MethodGet, admin+"candidates", "", http.StatusUnauthorized)
	f.request(t, "reader", http.MethodGet, admin+"candidates", "", http.StatusForbidden)
	f.jsonRequest(t, "reader", http.MethodPut, agent+"binding", `{"subjectId":101}`, http.StatusForbidden)
	f.request(t, "owner", http.MethodGet, "/admin/api/books/hidden-book/bangumi/candidates", "", http.StatusNotFound)
	unbound := decodeV33[map[string]any](t, f.request(t, "owner", http.MethodGet, admin+"candidates", "", http.StatusOK))
	assertAdminV34Fields(t, unbound, map[string]any{"seriesBound": false})
	if len(unbound["candidates"].([]any)) != 0 {
		t.Fatalf("unbound candidates = %+v", unbound)
	}
	unbound = decodeV33[map[string]any](t, f.jsonRequest(t, "owner", http.MethodPut, admin+"binding", `{"subjectId":101}`, http.StatusConflict))
	assertAdminV34Fields(t, unbound, map[string]any{"error": "BANGUMI_SERIES_UNBOUND"})
	manifest := f.request(t, "owner", http.MethodGet, "/api/agent/v1/manifest", "", http.StatusOK).Body.String()
	for _, path := range []string{"/api/agent/v1/books/{bookID}/bangumi/candidates", "/api/agent/v1/books/{bookID}/bangumi/binding"} {
		if !strings.Contains(manifest, path) {
			t.Fatalf("missing endpoint %s", path)
		}
	}
	f.exec(t, `INSERT INTO series_metadata(series_id,bgm_subject_id,nsfw_lock,updated_at) VALUES ('series',100,1,'')`)
	f.exec(t, `UPDATE books SET name='Fixture Series (1).cbz' WHERE id='book'`)
	f.exec(t, `INSERT INTO book_metadata(book_id,title,title_lock,ext_source_id,ext_entry_id,custom_cover_path)
VALUES ('book','Locked volume',1,'fixture-other','other-entry','custom.jpg')`)
	for _, source := range []database.MetadataSource{
		{ID: "fixture-other", Kind: "offline_sqlite", Name: "Other", Enabled: true, Ready: true},
		{ID: "fixture-bangumi", Kind: "bangumi_archive", Name: "Bangumi", Enabled: true, Ready: true},
	} {
		if _, err := f.store.UpsertMetadataSource(ctx, source); err != nil {
			t.Fatal(err)
		}
	}
	if err := f.store.SetLibraryMetadataSources(ctx, "catalog", []string{"fixture-other", "fixture-bangumi"}); err != nil {
		t.Fatal(err)
	}
	f.exec(t, `INSERT INTO book_source_bindings(book_id,source_id,entry_id,match_origin,updated_at)
VALUES ('book','fixture-other','other-entry','auto','')`)
	f.exec(t, `INSERT INTO book_cover_candidates(book_id,source_id,entry_id,cover_kind,cover_ref,updated_at)
VALUES ('book','fixture-other','other-entry','http_url','https://covers.example/volume','')`)
	page := 2
	book, err := f.store.BookByID(ctx, "book")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.store.UpdateBookReadProgress(ctx, book, nil, &page); err != nil {
		t.Fatal(err)
	}
	type result struct {
		SeriesBound bool                   `json:"seriesBound"`
		Candidates  []bookBangumiCandidate `json:"candidates"`
	}
	response := f.request(t, "owner", http.MethodGet, agent+"candidates", "", http.StatusOK)
	raw := decodeV33[struct {
		Candidates []map[string]any `json:"candidates"`
	}](t, response)
	for _, item := range raw.Candidates {
		if _, old := item["nsfw"]; old || item["isNsfw"] == nil || item["nsfwKnown"] == nil {
			t.Fatalf("unexpected NSFW candidate fields: %+v", item)
		}
	}
	list := decodeV33[result](t, response)
	candidates := make(map[int64]bookBangumiCandidate)
	for _, candidate := range list.Candidates {
		candidates[candidate.SubjectID] = candidate
	}
	if !list.SeriesBound || len(list.Candidates) != 7 || candidates[101].Group != "tankobon" || candidates[101].ISBN != "978-1" ||
		candidates[102].Group != "related" || candidates[102].RelationLabel != "番外篇" ||
		candidates[101].Name != "Fixture Series (1)" || candidates[102].Name != "Fixture Side Story" || candidates[102].NameCN != "示例番外" ||
		candidates[103].RelationLabel != "不同版本" || candidates[105].RelatedSeriesName != "Fixture Art" ||
		candidates[100].Group != "parent" || !candidates[106].IsNSFW || !candidates[106].NSFWKnown {
		t.Fatalf("candidates = %+v", list)
	}
	for _, tc := range []struct{ prefix, id, origin string }{
		{"/admin/api", "manual-volume", "manual"},
		{"/api/agent/v1", "agent-volume", "agent"},
	} {
		f.book(t, "catalog", "series", tc.id, false)
		f.jsonRequest(t, "owner", http.MethodPut, tc.prefix+"/books/"+tc.id+"/bangumi/binding", `{"subjectId":101}`, http.StatusOK)
		bm, found, err := f.store.BookMetadataByID(ctx, tc.id)
		if err != nil || !found || bm.HasTitle() || bm.MatchOrigin != tc.origin || bm.BgmSubjectID != 101 ||
			bm.BgmCoverURL != candidates[101].CoverURL || bm.BgmCoverURL == "" || bm.BgmIsNSFW ||
			bm.Summary != "Main volume" || bm.ReleaseDate != "2020-01-01" || bm.ISBN != "978-1" {
			t.Fatalf("%s title-free binding = %+v, found = %t, err = %v", tc.origin, bm, found, err)
		}
	}
	f.jsonRequest(t, "owner", http.MethodPut, admin+"binding", `{"subjectId":109}`, http.StatusBadRequest)
	conflict := decodeV33[map[string]any](t, f.jsonRequest(t, "owner", http.MethodPut, admin+"binding", `{"subjectId":106}`, http.StatusConflict))
	assertAdminV34Fields(t, conflict, map[string]any{"error": "BANGUMI_NSFW_CONFLICT"})
	for _, tc := range []struct {
		prefix, body, origin string
		id                   int64
	}{
		{admin, `{"subjectId":101}`, "manual", 101},
		{admin, `{"subjectId":102}`, "manual", 102},
		{agent, `{"subjectId":105}`, "agent", 105},
		{agent, `{"subjectId":100}`, "agent", 100},
	} {
		reply := decodeV33[map[string]any](t, f.jsonRequest(t, "owner", http.MethodPut, tc.prefix+"binding", tc.body, http.StatusOK))
		assertAdminV34Fields(t, reply, map[string]any{"subjectId": float64(tc.id), "matchOrigin": tc.origin})
		bm, _, err := f.store.BookMetadataByID(ctx, "book")
		if err != nil || bm.BgmSubjectID != tc.id || bm.MatchOrigin != tc.origin || !bm.TitleLock || bm.Title != "Locked volume" {
			t.Fatalf("bound metadata = %+v err = %v", bm, err)
		}
		if tc.id == 101 && (bm.Summary != "Main volume" || bm.ReleaseDate != "2020-01-01" || bm.ISBN != "978-1") {
			t.Fatalf("main volume fields = %+v", bm)
		}
		if tc.id == 102 && (bm.Summary != "Side volume" || bm.ReleaseDate != "" || bm.ISBN != "") {
			t.Fatalf("rebound volume retained stale fields: %+v", bm)
		}
		covers, err := f.store.ListBookCoverCandidates(ctx, "book")
		if err != nil || len(covers) != 2 || covers[1].SourceID != "fixture-bangumi" || covers[1].RankOrder != 1 {
			t.Fatalf("bound covers = %+v err = %v", covers, err)
		}
	}
	list = decodeV33[result](t, f.request(t, "owner", http.MethodGet, admin+"candidates", "", http.StatusOK))
	for _, candidate := range list.Candidates {
		if candidate.Selected != (candidate.SubjectID == 100) {
			t.Fatalf("selection = %+v", candidate)
		}
	}
	detail := decodeV33[map[string]any](t, f.request(t, "owner", http.MethodGet, "/admin/api/books/book/detail", "", http.StatusOK))
	assertAdminV34Fields(t, detail, map[string]any{"seriesBangumiBound": true})
	assertAdminV34Fields(t, detail["rawBookMeta"].(map[string]any), map[string]any{"bgmSubjectId": float64(100)})
	reply := decodeV33[map[string]any](t, f.request(t, "owner", http.MethodDelete, agent+"binding", "", http.StatusOK))
	assertAdminV34Fields(t, reply, map[string]any{"subjectId": float64(0), "matchOrigin": "manual_unmatched"})
	bm, _, err := f.store.BookMetadataByID(ctx, "book")
	if err != nil || bm.BgmSubjectID != 0 || bm.BgmCoverURL != "" || bm.BgmCoverPath != "" || bm.MatchOrigin != "manual_unmatched" ||
		bm.ExtEntryID != "other-entry" || bm.CustomCoverPath != "custom.jpg" || !bm.TitleLock {
		t.Fatalf("cleared metadata = %+v err = %v", bm, err)
	}
	bindings, err := f.store.ListBookSourceBindings(ctx, "book")
	if err != nil || len(bindings) != 1 || bindings[0].SourceID != "fixture-other" {
		t.Fatalf("remaining bindings = %+v err = %v", bindings, err)
	}
	covers, err := f.store.ListBookCoverCandidates(ctx, "book")
	if err != nil || len(covers) != 1 || covers[0].SourceID != "fixture-other" {
		t.Fatalf("remaining covers = %+v err = %v", covers, err)
	}
	progress, found, err := f.store.BookReadProgress(ctx, book.ID)
	if err != nil || !found || progress.Page == nil || *progress.Page != page {
		t.Fatalf("progress = %+v found = %v err = %v", progress, found, err)
	}
	detail = decodeV33[map[string]any](t, f.request(t, "owner", http.MethodGet, "/admin/api/books/book/detail", "", http.StatusOK))
	assertAdminV34Fields(t, detail["rawBookMeta"].(map[string]any), map[string]any{"bgmSubjectId": float64(0), "matchOrigin": "manual_unmatched"})

	f.exec(t, `UPDATE series_metadata SET nsfw_lock=0 WHERE series_id='series'`)
	f.jsonRequest(t, "owner", http.MethodPut, admin+"binding", `{"subjectId":106}`, http.StatusOK)
	f.request(t, "reader", http.MethodGet, "/api/v1/books/book", "", http.StatusNotFound)
	series, err := f.store.SeriesByIDAny(ctx, "series", false)
	if err != nil {
		t.Fatal(err)
	}
	f.book(t, "catalog", "series", "automatic-book", false)
	f.book(t, "catalog", "series", "cleared-book", false)
	f.exec(t, `
INSERT INTO book_metadata(book_id,bgm_subject_id,match_origin)
VALUES ('automatic-book',101,'auto'),('cleared-book',0,'manual_unmatched');
INSERT INTO book_source_bindings(book_id,source_id,series_entry_id,entry_id,match_origin,updated_at)
VALUES ('automatic-book','bangumi','100','101','auto','');
INSERT INTO book_cover_candidates(book_id,source_id,series_entry_id,entry_id,cover_kind,cover_ref,updated_at)
VALUES ('automatic-book','bangumi','100','101','bangumi','https://covers.example/fixture','');
`)
	if _, err := f.store.ClearSeriesBangumiBinding(ctx, series); err != nil {
		t.Fatal(err)
	}
	seriesMeta, err := f.store.ApplyScrapedMetadata(ctx, series, database.ScrapedMetadata{SubjectID: 120, MatchOrigin: "manual"})
	if err != nil || !seriesMeta.IsNSFW {
		t.Fatalf("rebound series lost restricted volume protection: %+v (%v)", seriesMeta, err)
	}
	bm, _, err = f.store.BookMetadataByID(ctx, "book")
	if err != nil || bm.BgmSubjectID != 106 || bm.MatchOrigin != "manual" {
		t.Fatalf("series rebind overwrote manual volume: %+v (%v)", bm, err)
	}
	for id, origin := range map[string]string{"automatic-book": "auto", "cleared-book": "manual_unmatched"} {
		before, _, err := f.store.BookMetadataByID(ctx, id)
		if err != nil || before.BgmSubjectID != 0 || before.MatchOrigin != origin {
			t.Fatalf("series rebind metadata for %s = %+v (%v)", id, before, err)
		}
		bindings, err := f.store.ListBookSourceBindings(ctx, id)
		if err != nil || len(bindings) != 0 {
			t.Fatalf("series rebind bindings for %s = %+v (%v)", id, bindings, err)
		}
		covers, err := f.store.ListBookCoverCandidates(ctx, id)
		if err != nil || len(covers) != 0 {
			t.Fatalf("series rebind covers for %s = %+v (%v)", id, covers, err)
		}
	}

}

func TestBookBangumiLiveRefreshAndUnknownRating(t *testing.T) {
	t.Parallel()
	bgm, f := newBookBangumiFixture(t, false)
	f.exec(t, `INSERT INTO series_metadata(series_id,bgm_subject_id,updated_at) VALUES ('series',100,'')`)
	bgm.SetAPITransportForTest(bookBangumiTestTransport(func(req *http.Request) (*http.Response, error) {
		var body string
		status := http.StatusOK
		switch req.URL.Path {
		case "/v0/subjects/100/subjects":
			body = `[{"id":101,"type":1,"name":"Book","relation":"单行本"},{"id":102,"type":2,"relation":"单行本"}]`
		case "/v0/subjects/100":
			body = `{"id":100,"type":1,"name":"Parent","nsfw":false}`
		case "/v0/subjects/101":
			body = `{"id":101,"type":1,"name":"Unknown rating"}`
		default:
			status = http.StatusNotFound
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	}))
	const route = "/api/agent/v1/books/book/bangumi/"
	list := decodeV33[map[string]any](t, f.request(t, "owner", http.MethodGet, route+"candidates?live=1", "", http.StatusOK))
	if len(list["candidates"].([]any)) != 2 {
		t.Fatalf("live eligible candidates = %+v", list)
	}
	reply := decodeV33[map[string]any](t, f.jsonRequest(t, "owner", http.MethodPut, route+"binding?live=1", `{"subjectId":101}`, http.StatusBadGateway))
	assertAdminV34Fields(t, reply, map[string]any{"error": "BANGUMI_SUBJECT_UNVERIFIED"})
	_, found, err := f.store.BookMetadataByID(t.Context(), "book")
	if err != nil || found {
		t.Fatalf("unexpected book metadata: found=%t err=%v", found, err)
	}
}

func TestKomgaPatchSeriesNSFWOverridesAutomaticButConflictsWithManual(t *testing.T) {
	t.Parallel()
	_, f := newBookBangumiFixture(t, false)
	f.book(t, "catalog", "explicit-series", "explicit-book", false)
	f.exec(t, `
UPDATE users SET allow_nsfw=1,show_nsfw=1 WHERE id=?;
INSERT INTO series_metadata(series_id,bgm_subject_id,is_nsfw,updated_at)
 VALUES ('series',100,1,''), ('explicit-series',200,1,'');
INSERT INTO book_metadata(book_id,bgm_subject_id,bgm_is_nsfw,match_origin)
 VALUES ('book',101,1,'auto'), ('explicit-book',201,1,'manual');
`, database.PrimaryAdminUserID)
	const patch = `{"isNsfw":false,"nsfwLock":true}`
	f.jsonRequest(t, "owner", http.MethodPatch, "/api/v1/series/series/metadata", patch, http.StatusNoContent)
	f.request(t, "reader", http.MethodGet, "/api/v1/books/book", "", http.StatusOK)
	reply := decodeV33[map[string]any](t, f.jsonRequest(t, "owner", http.MethodPatch, "/api/v1/series/explicit-series/metadata", patch, http.StatusConflict))
	assertAdminV34Fields(t, reply, map[string]any{"error": "BANGUMI_NSFW_CONFLICT"})
	f.request(t, "reader", http.MethodGet, "/api/v1/books/explicit-book", "", http.StatusNotFound)
}
