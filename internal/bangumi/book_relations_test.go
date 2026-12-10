package bangumi

import (
	"archive/zip"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xJogger/fake-komga-115/internal/database"
	"golang.org/x/time/rate"
)

func writeBookRelationsZip(t *testing.T, path string) {
	t.Helper()
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	zw := zip.NewWriter(file)
	for name, content := range map[string]string{
		"subject.jsonlines": `
{"id":100,"type":1,"platform":1001,"name":"Fixture Main","series":true}
{"id":101,"type":1,"platform":1001,"name":"Fixture Main (1)"}
{"id":102,"type":1,"platform":1001,"name":"Fixture Main 0卷","date":"2019-04-01","infobox":"{{Infobox\n|ISBN= 978-100\n}}","summary":"Prequel details"}
{"id":103,"type":1,"platform":1001,"name":"Fixture Main 特別篇 夜色","date":"2020-04-01","infobox":"{{Infobox\n|ISBN= 978-103\n}}","summary":"Side story details"}
{"id":104,"type":1,"platform":1003,"name":"Art Collection","series":true}
{"id":105,"type":1,"platform":1003,"name":"Art Collection (2)"}
{"id":106,"type":1,"platform":1001,"name":"Fixture Main 公式书"}
{"id":107,"type":1,"platform":1001,"name":"Crossed Moon"}
{"id":108,"type":1,"platform":1001,"name":"Adapted Moon"}
{"id":109,"type":2,"name":"Non-book subject"}
`,
		"subject-relations.jsonlines": `
{"subject_id":100,"related_subject_id":101,"relation_type":1003,"order":1}
{"subject_id":100,"related_subject_id":102,"relation_type":1005,"order":2}
{"subject_id":100,"related_subject_id":103,"relation_type":1007,"order":3}
{"subject_id":100,"related_subject_id":104,"relation_type":1004,"order":4}
{"subject_id":104,"related_subject_id":105,"relation_type":1003,"order":1}
{"subject_id":100,"related_subject_id":106,"relation_type":1099,"order":5}
{"subject_id":100,"related_subject_id":107,"relation_type":1014,"order":6}
{"subject_id":100,"related_subject_id":108,"relation_type":1,"order":7}
{"subject_id":100,"related_subject_id":109,"relation_type":1,"order":8}
{"subject_id":109,"related_subject_id":100,"relation_type":1,"order":1}
{"subject_id":100,"related_subject_id":100,"relation_type":1099,"order":9}
{"subject_id":100,"related_subject_id":150,"relation_type":1099,"order":9}
`,
	} {
		entry, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := entry.Write([]byte(strings.TrimSpace(content) + "\n")); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestArchiveV6BookRelations(t *testing.T) {
	dir := t.TempDir()
	a, err := NewArchiveIndex(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	path := filepath.Join(dir, "fixture.zip")
	writeBookRelationsZip(t, path)
	if err := a.ImportFromZipFile(t.Context(), path, "fixture", ""); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := a.db.QueryRowContext(t.Context(), "SELECT count(*) FROM bgm_subject_relations").Scan(&count); err != nil || count != 8 {
		t.Fatalf("valid book edge count = %d, err = %v", count, err)
	}
	for id := int64(100); id <= 108; id++ {
		want := id != 101 && id != 105
		var indexed bool
		if err := a.db.QueryRowContext(t.Context(), "SELECT EXISTS(SELECT 1 FROM bgm_terms WHERE subject_id=?)", id).Scan(&indexed); err != nil || indexed != want {
			t.Fatalf("subject %d indexed = %t, want %t, err = %v", id, indexed, want, err)
		}
	}
	all, complete, err := a.bookRelations(t.Context(), 100, false)
	if err != nil || !complete || len(all.Tankobons) != 1 || len(all.Related) != 6 {
		t.Fatalf("all relations = %+v, complete = %t, err = %v", all, complete, err)
	}
	auto, _, err := a.bookRelations(t.Context(), 100, true)
	if err != nil || len(auto.Related) != 4 || auto.Related[2].RelationLabel != "画集" || !auto.Related[2].IsSeries ||
		len(auto.Related[2].SubTankobons) != 1 || auto.Related[2].SubTankobons[0].SubjectID != 105 {
		t.Fatalf("automatic relations = %+v, err = %v", auto, err)
	}
	for _, id := range []int{1, 1002, 1003, 1004, 1005, 1006, 1007, 1008, 1010, 1011, 1012, 1013, 1014, 1015, 1099} {
		if label := RelationTypeLabel(id); RelationTypeFromLabel(label) != id {
			t.Errorf("relation %d label = %q", id, label)
		}
	}
}

func TestLiveBookCandidatesFilterAndVerify(t *testing.T) {
	dir := t.TempDir()
	store, err := database.Open(filepath.Join(dir, "main.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	svc, err := NewService(store, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	svc.live.limiter = rate.NewLimiter(rate.Inf, 1)
	svc.SetAPITransportForTest(matchingTransport(func(req *http.Request) (*http.Response, error) {
		var body string
		switch req.URL.Path {
		case "/v0/subjects/100/subjects":
			body = `[{"id":101,"type":1,"relation":"单行本"},{"id":104,"type":1,"relation":"画集","name":"Art Collection"},{"id":107,"type":1,"relation":"联动"},{"id":109,"type":2,"relation":"改编"},{"id":110,"relation":"单行本"}]`
		case "/v0/subjects/104/subjects":
			body = `[{"id":105,"type":1,"relation":"单行本"},{"id":106,"type":1,"relation":"其他"}]`
		case "/v0/subjects/100":
			body = `{"id":100,"type":1,"name":"Fixture","nsfw":false}`
		case "/v0/subjects/101":
			body = `{"id":101,"type":1,"name":"Volume 1","nsfw":false}`
		case "/v0/subjects/104":
			body = `{"id":104,"type":1,"name":"Art Collection","series":true,"nsfw":false}`
		case "/v0/subjects/105":
			body = `{"id":105,"type":1,"name":"Art Collection (2)","nsfw":true,"infobox":[{"key":"ISBN","value":"978-2"}]}`
		case "/v0/subjects/107":
			body = `{"id":107,"type":1,"name":"Unverified"}`
		default:
			return nil, fmt.Errorf("unexpected test request %s", req.URL.Path)
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	}))
	ctx := database.WithUserScope(t.Context(), database.UserScope{IsAdmin: true, AllowNSFW: true, ShowNSFW: true})
	got, err := svc.BookCandidates(ctx, 100, true)
	if err != nil || len(got.Tankobons) != 1 || len(got.Related) != 2 || got.find(105).SubjectID != 105 ||
		got.find(106).SubjectID != 0 || got.find(109).SubjectID != 0 || got.find(110).SubjectID != 0 {
		t.Fatalf("live relations = %+v, err = %v", got, err)
	}
	target, found, err := svc.FindBookCandidate(ctx, 100, 105, true)
	if err != nil || !found || !target.NSFWKnown || !target.NSFW || target.ISBN != "978-2" {
		t.Fatalf("verified candidate = %+v, found = %t, err = %v", target, found, err)
	}
	target, found, err = svc.FindBookCandidate(ctx, 100, 107, false)
	if err != nil || !found || target.NSFWKnown {
		t.Fatalf("missing rating = %+v, found = %t, err = %v", target, found, err)
	}
}

func TestTankobonBackfillV3RelatedVolumes(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	store, err := database.Open(filepath.Join(dir, "main.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	execTankobonFixture(t, store, `INSERT INTO libraries(id,name,root_cid,enabled,created_at,updated_at) VALUES ('default','Catalog','root',1,'','')`)
	for _, tc := range []struct{ id, name, origin string }{
		{"zero", "Fixture Main Vol.00.cbz", ""},
		{"side", "Fixture Main 特別篇 夜色.cbz", ""},
		{"album", "Art Collection 画集 Vol.2.cbz", ""},
		{"manual", "Fixture Main Vol.00.cbz", "manual"},
		{"agent", "Fixture Main Vol.00.cbz", "agent"},
		{"cleared", "Fixture Main Vol.00.cbz", "manual_unmatched"},
	} {
		seedTankobonFixture(t, store, tc.id, "default", "manual")
		execTankobonFixture(t, store, `UPDATE books SET name=? WHERE id=?`, tc.name, tc.id)
		if tc.origin != "" {
			execTankobonFixture(t, store, `INSERT INTO book_metadata(book_id,match_origin,title) VALUES (?,?,'Protected')`, tc.id, tc.origin)
		}
	}
	path := filepath.Join(dir, "fixture.zip")
	writeBookRelationsZip(t, path)
	a, err := NewArchiveIndex(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.ImportFromZipFile(ctx, path, "fixture", ""); err != nil {
		t.Fatal(err)
	}
	if err := store.SetSetting(ctx, settingArchiveSyncedBooksDump, archiveDumpSignature(a.Status())+"|algo:v2"); err != nil {
		t.Fatal(err)
	}
	if err := a.Close(); err != nil {
		t.Fatal(err)
	}
	svc, err := NewService(store, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	waitTankobonCompletion(t, svc)
	for id, fixture := range map[string]struct {
		subject             int64
		summary, date, isbn string
	}{
		"zero":  {102, "Prequel details", "2019-04-01", "978-100"},
		"side":  {103, "Side story details", "2020-04-01", "978-103"},
		"album": {subject: 105}, "manual": {}, "agent": {}, "cleared": {},
	} {
		want := fixture.subject
		meta, found, err := store.BookMetadataByID(ctx, id)
		if err != nil || !found || meta.BgmSubjectID != want {
			t.Fatalf("book %s metadata = %+v, err = %v", id, meta, err)
		}
		bindings, err := store.ListBookSourceBindings(ctx, id)
		if err != nil || (want == 0 && len(bindings) != 0) || (want > 0 && (len(bindings) != 1 || bindings[0].EntryID != fmt.Sprint(want))) {
			t.Fatalf("book %s bindings = %+v, err = %v", id, bindings, err)
		}
		covers, err := store.ListBookCoverCandidates(ctx, id)
		if err != nil || len(covers) != len(bindings) || (want > 0 && covers[0].EntryID != fmt.Sprint(want)) {
			t.Fatalf("book %s covers = %+v, err = %v", id, covers, err)
		}
		if want == 0 {
			if meta.Title != "Protected" {
				t.Fatalf("book %s protected metadata changed: %+v", id, meta)
			}
		} else if meta.HasTitle() || meta.BgmCoverURL != CoverEndpointURL(want) || meta.BgmIsNSFW ||
			meta.Summary != fixture.summary || meta.ReleaseDate != fixture.date || meta.ISBN != fixture.isbn {
			t.Fatalf("book %s backfilled metadata = %+v", id, meta)
		}
	}
	if n, err := svc.syncOfflineTankobonBooks(context.Background(), false); err != nil || n != 0 {
		t.Fatalf("already completed signature updated %d books: %v", n, err)
	}
}

func TestOfflineRefreshPreservesRestrictedManualVolume(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	store, err := database.Open(filepath.Join(dir, "main.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	execTankobonFixture(t, store, `INSERT INTO libraries(id,name,root_cid,enabled,created_at,updated_at) VALUES ('default','Catalog','root',1,'','')`)
	seedTankobonFixture(t, store, "auto-parent", "default", "auto")
	execTankobonFixture(t, store, `
UPDATE series_metadata SET is_nsfw=1 WHERE series_id='auto-parent';
INSERT INTO book_metadata(book_id,bgm_subject_id,bgm_is_nsfw,match_origin) VALUES ('auto-parent',102,1,'manual');
`)
	svc, err := NewService(store, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	dump := filepath.Join(dir, "fixture.zip")
	writeBookRelationsZip(t, dump)
	if err := svc.ImportArchiveZip(ctx, dump, "fixture", ""); err != nil {
		t.Fatal(err)
	}
	waitTankobonCompletion(t, svc)
	if _, err := svc.syncOfflineMetadata(ctx, true); err != nil {
		t.Fatal(err)
	}
	series, err := store.SeriesMetadataByID(ctx, database.Series{ID: "auto-parent"})
	if err != nil || !series.IsNSFW {
		t.Fatalf("offline refresh changed the rating of a series with a manually bound adult volume: %+v (%v)", series, err)
	}
}

func TestRefreshBookCandidatesUsesCurrentOnlineRating(t *testing.T) {
	dir := t.TempDir()
	store, err := database.Open(filepath.Join(dir, "main.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	svc, err := NewService(store, dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	path := filepath.Join(dir, "fixture.zip")
	writeBookRelationsZip(t, path)
	if err := svc.ImportArchiveZip(t.Context(), path, "fixture", ""); err != nil {
		t.Fatal(err)
	}
	svc.live.limiter = rate.NewLimiter(rate.Inf, 1)
	calls := map[string]int{}
	svc.SetAPITransportForTest(matchingTransport(func(req *http.Request) (*http.Response, error) {
		calls[req.URL.Path]++
		var body string
		switch req.URL.Path {
		case "/v0/subjects/100/subjects":
			body = `[{"id":101,"type":1,"name":"List title","relation":"单行本"}]`
		case "/v0/subjects/100":
			body = `{"id":100,"type":1,"name":"Fresh parent","series":true,"nsfw":true}`
		case "/v0/subjects/101":
			body = `{"id":101,"type":1,"name":"Fresh volume","nsfw":true}`
		default:
			return nil, fmt.Errorf("unexpected test request %s", req.URL.Path)
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	}))
	ctx := database.WithUserScope(t.Context(), database.UserScope{IsAdmin: true, AllowNSFW: true, ShowNSFW: true})
	local, found, err := svc.FindBookCandidate(ctx, 100, 101, false)
	if err != nil || !found || !local.NSFWKnown || local.NSFW || len(calls) != 0 {
		t.Fatalf("offline candidate = %+v (%t, %v), requests = %v", local, found, err, calls)
	}
	got, err := svc.BookCandidates(ctx, 100, true)
	child := got.find(101)
	if err != nil || got.Parent.Name != "Fresh parent" || !got.Parent.NSFW || child.Name != "Fresh volume" ||
		!child.NSFW || !child.NSFWKnown || child.RelationType != relationTypeTankobon {
		t.Fatalf("refreshed candidates = %+v, err = %v", got, err)
	}
	fresh, found, err := svc.FindBookCandidate(ctx, 100, 101, true)
	if err != nil || !found || !fresh.NSFWKnown || !fresh.NSFW || fresh.Name != "Fresh volume" ||
		calls["/v0/subjects/100"] != 1 || calls["/v0/subjects/101"] != 2 {
		t.Fatalf("live candidate = %+v (%t, %v), requests = %v", fresh, found, err, calls)
	}
}

func TestArchiveBookRelationsIsolatesVersion1010FromAutomaticRelated(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	path := filepath.Join(dir, "ver1010.zip")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	zw := zip.NewWriter(file)
	for name, content := range map[string]string{
		"subject.jsonlines": `
{"id":100,"type":1,"platform":1001,"name":"SLAM DUNK","name_cn":"灌篮高手","series":true}
{"id":101,"type":1,"platform":1001,"name":"SLAM DUNK (1)","name_cn":"灌篮高手 (1)"}
{"id":200,"type":1,"platform":1001,"name":"SLAM DUNK 完全版","name_cn":"灌篮高手 完全版","series":true}
{"id":201,"type":1,"platform":1001,"name":"SLAM DUNK 完全版 (1)","name_cn":"灌篮高手 完全版 (1)"}
{"id":300,"type":1,"platform":1001,"name":"SLAM DUNK 番外篇","name_cn":"灌篮高手 番外篇"}
`,
		"subject-relations.jsonlines": `
{"subject_id":100,"related_subject_id":101,"relation_type":1003,"order":1}
{"subject_id":100,"related_subject_id":200,"relation_type":1010,"order":2}
{"subject_id":200,"related_subject_id":201,"relation_type":1003,"order":1}
{"subject_id":100,"related_subject_id":300,"relation_type":1007,"order":3}
`,
	} {
		entry, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := entry.Write([]byte(strings.TrimSpace(content) + "\n")); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}

	a, err := NewArchiveIndex(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	if err := a.ImportFromZipFile(ctx, path, "ver1010", ""); err != nil {
		t.Fatal(err)
	}

	auto, complete, err := a.bookRelations(ctx, 100, true)
	if err != nil || !complete {
		t.Fatalf("auto relations err=%v complete=%v", err, complete)
	}
	if len(auto.Related) != 1 || auto.Related[0].SubjectID != 300 {
		t.Fatalf("1010 must not enter auto.Related; got %+v", auto.Related)
	}
	if len(auto.Versions) != 1 || auto.Versions[0].SubjectID != 200 ||
		len(auto.Versions[0].SubTankobons) != 1 || auto.Versions[0].SubTankobons[0].SubjectID != 201 {
		t.Fatalf("expected 1010 series 200 with SubTankobon 201 in Versions, got %+v", auto.Versions)
	}

	all, _, err := a.bookRelations(ctx, 100, false)
	if err != nil || len(all.Related) != 2 || len(all.Versions) != 0 {
		t.Fatalf("non-automatic BookCandidates should keep 1010 in Related: %+v err=%v", all, err)
	}
}
