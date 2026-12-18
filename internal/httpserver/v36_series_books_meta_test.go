package httpserver

import (
	"bytes"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/xJogger/fake-komga-115/internal/archive"
	"github.com/xJogger/fake-komga-115/internal/database"
)

type v36SeriesDTO struct {
	ID       string `json:"id"`
	Metadata struct {
		Title       string   `json:"title"`
		Summary     string   `json:"summary"`
		Tags        []string `json:"tags"`
		SummaryLock bool     `json:"summaryLock"`
	} `json:"metadata"`
	BooksMetadata struct {
		Summary       string            `json:"summary"`
		SummaryNumber string            `json:"summaryNumber"`
		ReleaseDate   *string           `json:"releaseDate"`
		Authors       []database.Author `json:"authors"`
		Tags          []string          `json:"tags"`
		Created       string            `json:"created"`
		LastModified  string            `json:"lastModified"`
	} `json:"booksMetadata"`
}

func TestV36KomgaSeriesBooksMetadataAndTags(t *testing.T) {
	t.Parallel()
	f := newV33HTTPFixture(t, false, false)
	f.library(t, "visible", "Visible", true)
	f.library(t, "private", "Private", true)
	f.book(t, "visible", "series", "volume-one", false)
	f.book(t, "visible", "series", "volume-two", false)
	f.book(t, "visible", "empty", "no-metadata", false)
	f.book(t, "visible", "adult", "adult-volume", false)
	f.book(t, "private", "private-work", "private-volume", false)
	f.user(t, "reader", false, "visible")
	f.user(t, "empty-reader", false)

	ctx := t.Context()
	author := database.Author{Name: "Volume Author", Role: "writer"}
	if err := f.store.SaveSeriesMetadata(ctx, database.SeriesMetadata{
		SeriesID: "series", Summary: "Series summary", SummaryLock: true, Tags: []string{"Series-Only", "Both"},
		Authors: []database.Author{{Name: "Series Author", Role: "writer"}}, ReleaseDate: "2001-01-01",
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.store.SaveSeriesMetadata(ctx, database.SeriesMetadata{SeriesID: "adult", IsNSFW: true}); err != nil {
		t.Fatal(err)
	}
	for id, meta := range map[string]database.BookScrapedMetadata{
		"volume-one":     {Summary: "Volume summary", Number: "01A", ReleaseDate: "2022-01-01", Authors: []database.Author{author}, Tags: []string{"Volume-Only", "Both"}},
		"volume-two":     {Summary: "Later volume", ReleaseDate: "2021-01-01", Authors: []database.Author{author}, Tags: []string{"Both"}},
		"adult-volume":   {Tags: []string{"Adult", "Volume-Only"}},
		"private-volume": {Tags: []string{"Private", "Volume-Only"}},
	} {
		if err := f.store.UpsertBookScrapedMetadata(ctx, id, meta); err != nil {
			t.Fatal(err)
		}
	}
	f.exec(t, "UPDATE books SET number_sort=2 WHERE id='volume-two'")
	detail := decodeV33[v36SeriesDTO](t, f.request(t, "reader", http.MethodGet, "/api/v1/series/series", "", http.StatusOK))
	agg := detail.BooksMetadata
	if detail.Metadata.Summary != "Series summary" || !detail.Metadata.SummaryLock ||
		!slices.Equal(detail.Metadata.Tags, []string{"Series-Only", "Both"}) ||
		agg.Summary != "Volume summary" || agg.SummaryNumber != "01A" ||
		agg.ReleaseDate == nil || *agg.ReleaseDate != "2021-01-01" || !slices.Equal(agg.Authors, []database.Author{author}) ||
		!slices.Equal(agg.Tags, []string{"Volume-Only", "Both"}) || agg.Created == "" || agg.LastModified == "" {
		t.Fatalf("unexpected detail: %+v", detail)
	}
	empty := decodeV33[v36SeriesDTO](t, f.request(t, "reader", http.MethodGet, "/api/v1/series/empty", "", http.StatusOK)).BooksMetadata
	if empty.Summary != "" || empty.SummaryNumber != "" || empty.ReleaseDate != nil ||
		empty.Authors == nil || len(empty.Authors) != 0 || empty.Tags == nil || len(empty.Tags) != 0 {
		t.Fatalf("unexpected empty aggregate: %+v", empty)
	}

	for _, req := range []struct {
		method, path, body string
	}{
		{http.MethodGet, "/api/v1/series?tag=Volume-Only&tag=Both", ""},
		{http.MethodGet, "/admin/api/bookshelf/series?tag=Volume-Only", ""},
		{http.MethodPost, "/api/v1/series/list", `{"condition":{"tag":{"operator":"is","value":"Volume-Only"}}}`},
	} {
		page := decodeV33[struct {
			Content       []v36SeriesDTO `json:"content"`
			TotalElements int            `json:"totalElements"`
		}](t, f.request(t, "reader", req.method, req.path, req.body, http.StatusOK))
		if page.TotalElements != 1 || len(page.Content) != 1 || !reflect.DeepEqual(page.Content[0], detail) {
			t.Fatalf("%s %s page = %+v", req.method, req.path, page)
		}
	}
	for _, path := range []string{"/api/v1/tags", "/api/v1/tags/series"} {
		tags := decodeV33[[]string](t, f.request(t, "reader", http.MethodGet, path, "", http.StatusOK))
		if !slices.Equal(tags, []string{"Both", "Series-Only", "Volume-Only"}) {
			t.Fatalf("%s tags = %v", path, tags)
		}
		tags = decodeV33[[]string](t, f.request(t, "empty-reader", http.MethodGet, path+"?library_id=visible", "", http.StatusOK))
		if len(tags) != 0 {
			t.Fatalf("empty whitelist returned tags: %v", tags)
		}
	}
}

type v36OneShotDetail struct {
	Series             v36SeriesDTO                 `json:"series"`
	OneShotBookDetail  json.RawMessage              `json:"oneShotBookDetail"`
	UnionSeriesSources []database.UnionSeriesSource `json:"unionSeriesSources"`
}

type v36BookDetail struct {
	Book struct {
		ID        string `json:"id"`
		SizeBytes int64  `json:"sizeBytes"`
		Media     struct {
			Status     string `json:"status"`
			MediaType  string `json:"mediaType"`
			PagesCount int    `json:"pagesCount"`
		} `json:"media"`
	} `json:"book"`
	RawBookMeta     map[string]any             `json:"rawBookMeta"`
	RelativePath    string                     `json:"relativePath"`
	ArchiveType     string                     `json:"archiveType"`
	Encrypted       bool                       `json:"encrypted"`
	Unlocked        bool                       `json:"unlocked"`
	BgmVolume       map[string]any             `json:"bgmVolume"`
	ExtSource       map[string]any             `json:"extSource"`
	CoverCandidates []map[string]any           `json:"coverCandidates"`
	UnionSources    []database.UnionBookSource `json:"unionSources"`
}

func decodeV36BookDetail(t *testing.T, raw json.RawMessage) v36BookDetail {
	t.Helper()
	var book v36BookDetail
	if err := json.Unmarshal(raw, &book); err != nil {
		t.Fatal(err)
	}
	return book
}

func TestV36OneShotDetailAndAtomicEdit(t *testing.T) {
	t.Parallel()
	f := newV33HTTPFixture(t, true, false)
	f.library(t, "local", "Local", true)
	f.book(t, "local", "shot", "single", false)
	f.book(t, "local", "regular", "other", false)
	f.user(t, "reader", false, "local")
	ctx := t.Context()
	if err := f.store.SetSeriesOneShotOverride(ctx, "shot", true); err != nil {
		t.Fatal(err)
	}
	parent := int64(900)
	if err := f.store.SaveSeriesMetadata(ctx, database.SeriesMetadata{
		SeriesID: "shot", BgmSubjectID: &parent, Title: "Original Series", Authors: []database.Author{{Name: "Series Author", Role: "writer"}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.store.UpsertBookScrapedMetadata(ctx, "single", database.BookScrapedMetadata{
		Title: "Volume", Summary: "Original Volume Summary", BgmSubjectID: 901,
		ExtSourceID: "catalog", ExtEntryID: "entry", MatchOrigin: "manual",
	}); err != nil {
		t.Fatal(err)
	}
	if err := f.store.SetBookCustomCover(ctx, "single", "fixture.jpg", ""); err != nil {
		t.Fatal(err)
	}
	if err := f.store.UpsertBookCoverCandidates(ctx, []database.BookCoverCandidate{{
		BookID: "single", SourceID: "catalog", EntryID: "entry", CoverKind: database.CoverKindHTTPURL,
		CoverRef: "https://covers.example.test/volume.jpg", NSFWKnown: true,
	}}); err != nil {
		t.Fatal(err)
	}
	if err := f.store.UpsertBookSourceBindings(ctx, []database.BookSourceBinding{
		{BookID: "single", SourceID: "bangumi", EntryID: "901", SeriesEntryID: "900", MatchOrigin: "manual"},
		{BookID: "single", SourceID: "catalog", EntryID: "entry", SeriesEntryID: "work", MatchOrigin: "manual"},
	}); err != nil {
		t.Fatal(err)
	}
	book, err := f.store.BookByID(ctx, "single")
	if err != nil {
		t.Fatal(err)
	}
	version := archive.BookVersion(book)
	if err := f.store.SetBookComicInfoSentinel(ctx, book.ID, version, archive.ComicInfoSkippedEncrypted); err != nil {
		t.Fatal(err)
	}
	detailPath := "/admin/api/series/shot/detail"
	detail := func() v36OneShotDetail {
		return decodeV33[v36OneShotDetail](t, f.request(t, "owner", http.MethodGet, detailPath, "", http.StatusOK))
	}
	locked := decodeV36BookDetail(t, detail().OneShotBookDetail)
	if !locked.Encrypted || locked.Unlocked {
		t.Fatalf("cached lock status = %+v", locked)
	}
	if err := f.store.RecordArchiveIndexBuild(ctx, book.ID, version, `[{"encrypted":true}]`, 1, 0); err != nil {
		t.Fatal(err)
	}
	data := detail()
	nested := decodeV36BookDetail(t, data.OneShotBookDetail)
	direct := decodeV33[v36BookDetail](t, f.request(t, "owner", http.MethodGet, "/admin/api/books/single/detail", "", http.StatusOK))
	rawAuthors, _ := nested.RawBookMeta["authors"].([]any)
	if !reflect.DeepEqual(nested, direct) ||
		nested.Book.ID != "single" || nested.Book.SizeBytes != 100 || nested.Book.Media.PagesCount != 1 ||
		nested.Book.Media.Status != "READY" || nested.Book.Media.MediaType == "" ||
		nested.ArchiveType == "" || nested.RelativePath != "shot/single.cbz" ||
		!nested.Encrypted || !nested.Unlocked || nested.RawBookMeta["title"] != "Volume" || len(rawAuthors) != 0 ||
		nested.RawBookMeta["effectiveCoverSource"] != "custom" || len(nested.CoverCandidates) != 2 ||
		nested.BgmVolume["subjectId"] != float64(901) || nested.BgmVolume["binding"] == nil ||
		nested.ExtSource["sourceId"] != "catalog" || nested.ExtSource["binding"] == nil {
		t.Fatalf("unexpected nested book: %+v, direct: %+v", nested, direct)
	}
	regular := decodeV33[v36OneShotDetail](t, f.request(t, "owner", http.MethodGet, "/admin/api/series/regular/detail", "", http.StatusOK))
	if len(regular.OneShotBookDetail) != 0 {
		t.Fatalf("regular series returned one-shot payload: %s", regular.OneShotBookDetail)
	}
	reader := decodeV33[v36OneShotDetail](t, f.request(t, "reader", http.MethodGet, detailPath, "", http.StatusOK))
	if book := decodeV36BookDetail(t, reader.OneShotBookDetail); book.ExtSource != nil || book.RawBookMeta["extSourceId"] != "" {
		t.Fatalf("reader received source details: %+v", book)
	}

	patchPath := "/admin/api/series/shot/oneshot-metadata"
	patch := `{"title":"New Series","summary":"New Series Summary","summaryLock":true,"bookPatch":{"bookId":"single","summary":"New Volume Summary","number":"S-1","tags":["New"],"summaryLock":true}}`
	f.request(t, "reader", http.MethodPatch, patchPath, patch, http.StatusForbidden)
	f.request(t, "owner", http.MethodPatch, patchPath, `{"title":"Wrong","bookPatch":{"bookId":"other","summary":"Wrong"}}`, http.StatusConflict)
	f.request(t, "owner", http.MethodPatch, "/admin/api/series/regular/oneshot-metadata", `{"title":"Wrong","bookPatch":{"bookId":"other"}}`, http.StatusConflict)
	// Force a late write failure, after the series update has occurred.
	f.exec(t, `
CREATE TRIGGER reject_v36_book_patch BEFORE UPDATE OF summary ON book_metadata
WHEN NEW.book_id='single' AND NEW.summary='New Volume Summary' BEGIN SELECT RAISE(ABORT,'test rejection'); END`)
	f.request(t, "owner", http.MethodPatch, patchPath, patch, http.StatusInternalServerError)
	rolledBack := detail()
	if rolledBack.Series.Metadata.Title != "Original Series" || rolledBack.Series.BooksMetadata.Summary != "Original Volume Summary" ||
		decodeV36BookDetail(t, rolledBack.OneShotBookDetail).RawBookMeta["summary"] != "Original Volume Summary" {
		t.Fatalf("failed save left partial changes: %+v", rolledBack.Series)
	}
	f.exec(t, "DROP TRIGGER reject_v36_book_patch")
	f.request(t, "owner", http.MethodPatch, patchPath, patch, http.StatusNoContent)
	saved := detail()
	if saved.Series.Metadata.Title != "New Series" || saved.Series.Metadata.Summary != "New Series Summary" || !saved.Series.Metadata.SummaryLock ||
		saved.Series.BooksMetadata.Summary != "New Volume Summary" || saved.Series.BooksMetadata.SummaryNumber != "S-1" ||
		!slices.Equal(saved.Series.BooksMetadata.Tags, []string{"New"}) ||
		decodeV36BookDetail(t, saved.OneShotBookDetail).RawBookMeta["summaryLock"] != true {
		t.Fatalf("edits not reflected in series and book: %+v", saved.Series)
	}
}

func TestV36OneShotUnionLayersPreserveActiveFlagAndScope(t *testing.T) {
	t.Parallel()
	f := newV33HTTPFixture(t, false, false)
	f.library(t, "top", "Top", true)
	f.library(t, "fallback", "Fallback", true)
	f.book(t, "top", "top-series", "top-volume", false)
	f.book(t, "fallback", "fallback-series", "fallback-volume", false)
	f.exec(t, "UPDATE series SET relative_path=library_id||'/Work'")
	f.exec(t, "UPDATE books SET name='Volume.cbz'")
	ctx := t.Context()
	union, _, err := f.store.CreateUnionLibrary(ctx, "Union", true, []string{"top", "fallback"})
	if err != nil {
		t.Fatal(err)
	}
	series, total, err := f.store.SeriesPage(ctx, database.SeriesQuery{LibraryIDs: []string{union.ID}, Size: 10})
	if err != nil || total != 1 {
		t.Fatalf("union series=%v total=%d err=%v", series, total, err)
	}
	if err := f.store.SetSeriesOneShotOverride(ctx, series[0].ID, true); err != nil {
		t.Fatal(err)
	}
	f.user(t, "reader", false, union.ID, "fallback")
	path := "/admin/api/series/" + series[0].ID + "/detail"
	admin := decodeV33[v36OneShotDetail](t, f.request(t, "owner", http.MethodGet, path, "", http.StatusOK))
	sources := decodeV36BookDetail(t, admin.OneShotBookDetail).UnionSources
	if len(sources) != 2 || sources[0].SourceBookID != "top-volume" || !sources[0].Active ||
		sources[1].SourceBookID != "fallback-volume" || sources[1].Active {
		t.Fatalf("unexpected active source: %+v", sources)
	}
	fallbackPub, err := f.store.PublicLibraryID(ctx, "fallback")
	if err != nil {
		t.Fatal(err)
	}
	reader := decodeV33[v36OneShotDetail](t, f.request(t, "reader", http.MethodGet, path, "", http.StatusOK))
	sources = decodeV36BookDetail(t, reader.OneShotBookDetail).UnionSources
	if len(sources) != 1 || sources[0].SourceBookID != "fallback-volume" || sources[0].Active ||
		len(reader.UnionSeriesSources) != 1 || reader.UnionSeriesSources[0].SourceLibraryID != fallbackPub {
		t.Fatalf("unexpected scoped layers: %+v, %+v", sources, reader.UnionSeriesSources)
	}
}

func TestV36UnionEncryptedOneShotVisibleToUnionOnlyReader(t *testing.T) {
	t.Parallel()
	f := newV33HTTPFixture(t, false, false)
	f.library(t, "phys", "Physical", true)
	f.book(t, "phys", "phys-series", "phys-volume", false)
	f.exec(t, "UPDATE series SET relative_path='phys/Work'")
	f.exec(t, "UPDATE books SET name='Secret.cbz'")
	ctx := t.Context()
	union, _, err := f.store.CreateUnionLibrary(ctx, "Union", true, []string{"phys"})
	if err != nil {
		t.Fatal(err)
	}
	uSeries, total, err := f.store.SeriesPage(ctx, database.SeriesQuery{LibraryIDs: []string{union.ID}, Size: 10})
	if err != nil || total != 1 {
		t.Fatalf("union series=%v total=%d err=%v", uSeries, total, err)
	}
	if err := f.store.SetSeriesOneShotOverride(ctx, uSeries[0].ID, true); err != nil {
		t.Fatal(err)
	}
	uBooks, bTotal, err := f.store.BooksPage(ctx, database.BookQuery{SeriesID: uSeries[0].ID, Size: 10})
	if err != nil || bTotal != 1 {
		t.Fatalf("union books=%v total=%d err=%v", uBooks, bTotal, err)
	}

	// Reader is ONLY authorized for the union library, NOT the hidden physical member library.
	f.user(t, "union-only", false, union.ID)

	physBook, err := f.store.BookByIDAny(ctx, "phys-volume")
	if err != nil {
		t.Fatal(err)
	}
	physVersion := archive.BookVersion(physBook)
	if err := f.store.SetBookComicInfoSentinel(ctx, physBook.ID, physVersion, archive.ComicInfoSkippedEncrypted); err != nil {
		t.Fatal(err)
	}

	seriesPath := "/admin/api/series/" + uSeries[0].ID + "/detail"
	bookPath := "/admin/api/books/" + uBooks[0].ID + "/detail"

	// 1. Locked state: union-only reader sees encrypted=true, unlocked=false, while unionSources remains empty.
	sLocked := decodeV33[v36OneShotDetail](t, f.request(t, "union-only", http.MethodGet, seriesPath, "", http.StatusOK))
	nestedLocked := decodeV36BookDetail(t, sLocked.OneShotBookDetail)
	directLocked := decodeV33[v36BookDetail](t, f.request(t, "union-only", http.MethodGet, bookPath, "", http.StatusOK))
	if !nestedLocked.Encrypted || nestedLocked.Unlocked || len(nestedLocked.UnionSources) != 0 ||
		!directLocked.Encrypted || directLocked.Unlocked || len(directLocked.UnionSources) != 0 {
		t.Fatalf("locked union-only reader: nested=%+v direct=%+v", nestedLocked, directLocked)
	}

	// 2. Unlocked state: active physical book has encrypted page entries in zip_indexes; union-only reader sees encrypted=true, unlocked=true.
	if err := f.store.RecordArchiveIndexBuild(ctx, physBook.ID, physVersion, `[{"encrypted":true}]`, 12, 0); err != nil {
		t.Fatal(err)
	}
	sUnlocked := decodeV33[v36OneShotDetail](t, f.request(t, "union-only", http.MethodGet, seriesPath, "", http.StatusOK))
	nestedUnlocked := decodeV36BookDetail(t, sUnlocked.OneShotBookDetail)
	directUnlocked := decodeV33[v36BookDetail](t, f.request(t, "union-only", http.MethodGet, bookPath, "", http.StatusOK))
	if !nestedUnlocked.Encrypted || !nestedUnlocked.Unlocked || len(nestedUnlocked.UnionSources) != 0 ||
		!directUnlocked.Encrypted || !directUnlocked.Unlocked || len(directUnlocked.UnionSources) != 0 {
		t.Fatalf("unlocked union-only reader: nested=%+v direct=%+v", nestedUnlocked, directUnlocked)
	}
}

func TestV36OneShotCustomBookCoverServedBySeriesThumbnail(t *testing.T) {
	t.Parallel()
	f := newAdminV34Fixture(t)
	f.library(t, "local", "Local", true)
	f.book(t, "local", "shot", "single", false)
	f.user(t, "reader", false, "local")
	f.user(t, "unassigned", false)
	ctx := t.Context()
	if err := f.store.SetSeriesOneShotOverride(ctx, "shot", true); err != nil {
		t.Fatal(err)
	}

	customPNG := makeTestPNGBytes(t, 210, 40, 30)
	f.coverUpload(t, "owner", "single", "file", customPNG, http.StatusOK)

	bookThumb := f.request(t, "reader", http.MethodGet, "/api/v1/books/single/thumbnail", "", http.StatusOK)
	seriesThumb := f.request(t, "reader", http.MethodGet, "/api/v1/series/shot/thumbnail", "", http.StatusOK)
	if seriesThumb.Header().Get("Cache-Control") != "private, no-cache" ||
		seriesThumb.Header().Get("Content-Type") != "image/jpeg" ||
		!bytes.Equal(seriesThumb.Body.Bytes(), bookThumb.Body.Bytes()) {
		t.Fatalf("series thumbnail did not serve uploaded one-shot book custom cover: headers=%v len=%d vs %d",
			seriesThumb.Header(), seriesThumb.Body.Len(), bookThumb.Body.Len())
	}
	f.request(t, "unassigned", http.MethodGet, "/api/v1/series/shot/thumbnail", "", http.StatusNotFound)
}
