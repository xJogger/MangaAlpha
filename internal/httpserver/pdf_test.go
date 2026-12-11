package httpserver

import (
	"bytes"
	"fmt"
	"image/jpeg"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/scanner"
	"github.com/xJogger/fake-komga-115/internal/testutil/pdffixture"
	"github.com/xJogger/fake-komga-115/internal/webdav"
)

func TestPDFOPDSBrowseAndRead(t *testing.T) {
	t.Parallel()
	f := newV33HTTPFixture(t, true, false)
	f.library(t, "fixture", "Fixture library", true)
	f.book(t, "fixture", "series", "book", false)
	f.exec(t, "UPDATE books SET name='book.pdf',file_id='series/book.pdf' WHERE id='book'")
	seriesRows, err := f.store.SeriesRowIDs(t.Context(), []string{"series"})
	if err != nil {
		t.Fatal(err)
	}
	bookRows, err := f.store.BookRowIDs(t.Context(), []string{"book"})
	if err != nil {
		t.Fatal(err)
	}
	standardDetail := opdsKomgaBase + "/books/book"
	chapters := fmt.Sprintf("%s/series/%d/chapters", opdsSuwayomiBase, seriesRows["series"])
	chapter := fmt.Sprintf("%s/series/%d/chapter/%d/metadata", opdsSuwayomiBase, seriesRows["series"], bookRows["book"])

	// The book is deliberately absent on disk while browsing.
	f.request(t, "owner", http.MethodGet, opdsKomgaBase+"/series/series", "", http.StatusOK)
	cold := f.request(t, "owner", http.MethodGet, standardDetail, "", http.StatusOK)
	if !strings.Contains(cold.Body.String(), standardDetail+"/read") || strings.Contains(cold.Body.String(), "pse:count=") {
		t.Fatalf("cold OPDS detail has no explicit reading entry: %s", cold.Body.String())
	}
	f.request(t, "owner", http.MethodGet, chapters, "", http.StatusOK)
	komga := f.request(t, "owner", http.MethodGet, "/api/v1/books/book", "", http.StatusOK)
	if !strings.Contains(komga.Body.String(), `"mediaType":"application/pdf"`) {
		t.Fatalf("unexpected Komga book media type: %s", komga.Body.String())
	}
	if _, found, err := f.store.ArchiveIndexRaw(t.Context(), "book"); found || err != nil {
		t.Fatalf("browse populated an index: found=%v err=%v", found, err)
	}

	filename := filepath.Join(f.dir, "fixture", "series", "book.pdf")
	if err := os.MkdirAll(filepath.Dir(filename), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filename, pdffixture.Blank(1), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, reading := range []string{standardDetail + "/read", chapter} {
		if err := f.store.DeleteArchiveIndex(t.Context(), "book"); err != nil {
			t.Fatal(err)
		}
		feed := f.request(t, "owner", http.MethodGet, reading, "", http.StatusOK)
		if !strings.Contains(feed.Body.String(), `pse:count="1"`) {
			t.Fatalf("reading feed did not build an index: %s", feed.Body.String())
		}
	}

	f.request(t, "owner", http.MethodGet, "/api/v1/books/book/pages", "", http.StatusOK)
	page := f.request(t, "owner", http.MethodGet, "/api/v1/books/book/pages/1", "", http.StatusOK)
	if page.Header().Get("Content-Type") != "image/jpeg" || page.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatalf("PDF page headers: %v", page.Header())
	}

	// Reading page one queues asynchronous thumbnail writes. Wait for both
	// writes before checking the effective source and cleaning the fixture.
	deadline := time.Now().Add(10 * time.Second)
	for {
		var cached bool
		err := f.store.DB().QueryRowContext(t.Context(), `
SELECT EXISTS(SELECT 1 FROM book_thumbnails WHERE book_id='book')
   AND EXISTS(SELECT 1 FROM series_thumbnails WHERE series_id='series')`).Scan(&cached)
		if err != nil {
			t.Fatal(err)
		}
		if cached {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("page one thumbnails were not cached")
		}
		time.Sleep(10 * time.Millisecond)
	}
	detail := f.request(t, "owner", http.MethodGet, "/admin/api/books/book/detail", "", http.StatusOK)
	raw := decodeV33[struct{ RawBookMeta map[string]any }](t, detail).RawBookMeta
	assertAdminV34Fields(t, raw, map[string]any{
		"effectiveCoverSource": "book", "effectiveCoverLabel": "归档首页（已缓存）",
	})
}

func TestPDFOpeningPasswordEndpoints(t *testing.T) {
	t.Parallel()
	f := newV33HTTPFixture(t, true, false)
	f.library(t, "fixture", "Fixture library", true)
	f.book(t, "fixture", "series", "book", false)
	raw := pdffixture.Encrypted(t, "fixture password")
	f.exec(t, "UPDATE books SET name='book.pdf',file_id='series/book.pdf',size=? WHERE id='book'", len(raw))
	filename := filepath.Join(f.dir, "fixture", "series", "book.pdf")
	if err := os.MkdirAll(filepath.Dir(filename), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filename, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	for _, request := range []struct{ method, path, body string }{
		{http.MethodGet, "/api/v1/books/book/pages", ""},
		{http.MethodPost, "/admin/api/books/book/unlock", `{"password":"fixture password"}`},
	} {
		rec := f.request(t, "owner", request.method, request.path, request.body, http.StatusUnprocessableEntity)
		body := decodeV33[struct{ Error string }](t, rec)
		if body.Error != "PDF_PASSWORD_NOT_SUPPORTED" {
			t.Fatalf("%s returned %s", request.path, rec.Body.String())
		}
	}
}

func TestPDFOPDSRescanHidesStalePageCount(t *testing.T) {
	t.Parallel()
	f := newV33HTTPFixture(t, true, false)
	ctx := t.Context()
	payloads := [][]byte{pdffixture.Blank(3), pdffixture.Blank(1)}
	var revision, readCount atomic.Int32
	dav := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		version := revision.Load()
		raw := payloads[version]
		modified := time.Date(2026, time.January, 1+int(version), 0, 0, 0, 0, time.UTC)
		if r.Method == "PROPFIND" {
			const collection = `<d:resourcetype><d:collection/></d:resourcetype>`
			response := func(href, props string) string {
				return fmt.Sprintf(`<d:response><d:href>%s</d:href><d:propstat><d:status>HTTP/1.1 200 OK</d:status><d:prop>%s</d:prop></d:propstat></d:response>`, href, props)
			}
			var entries string
			switch r.URL.Path {
			case "/fixtures/":
				entries = response("/fixtures/", collection) + response("/fixtures/series/", collection)
			case "/fixtures/series/":
				entries = response("/fixtures/series/", collection) + response("/fixtures/series/book.pdf",
					fmt.Sprintf(`<d:resourcetype/><d:getcontentlength>%d</d:getcontentlength><d:getlastmodified>%s</d:getlastmodified>`, len(raw), modified.Format(http.TimeFormat)))
			default:
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusMultiStatus)
			fmt.Fprintf(w, `<d:multistatus xmlns:d="DAV:">%s</d:multistatus>`, entries)
			return
		}
		readCount.Add(1)
		http.ServeContent(w, r, "book.pdf", modified, bytes.NewReader(raw))
	}))
	t.Cleanup(dav.Close)
	account, err := f.store.UpsertWebDAVAccount(ctx, database.WebDAVAccountSecret{WebDAVAccount: database.WebDAVAccount{
		Name: "Fixture WebDAV", BaseURL: dav.URL, RatePerSecond: 100,
	}}, false)
	if err != nil {
		t.Fatal(err)
	}
	lib := database.Library{
		ID: "dav-fixture", Name: "Fixture", ProviderType: database.ProviderWebDAV,
		WebDAVAccountID: account.ID, RootPath: "/fixtures", Enabled: true,
	}
	if err := f.store.UpsertLibrary(ctx, lib); err != nil {
		t.Fatal(err)
	}
	scans := scanner.NewWithWebDAV(f.store, nil, webdav.NewManager(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	t.Cleanup(scans.Close)
	scan := func() database.Book {
		t.Helper()
		run, err := scans.StartLibrary(ctx, lib.ID, "manual")
		if err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(10 * time.Second)
		for run.Status != "success" {
			if run.Status == "failed" || run.Status == "canceled" || time.Now().After(deadline) {
				t.Fatalf("scan did not succeed: %+v", run)
			}
			time.Sleep(10 * time.Millisecond)
			run, err = scans.Run(ctx, run.ID)
			if err != nil {
				t.Fatal(err)
			}
		}
		books, _, err := f.store.BooksPage(ctx, database.BookQuery{LibraryIDs: []string{lib.ID}, Size: 10})
		if err != nil || len(books) != 1 {
			t.Fatalf("scanned books=%+v err=%v", books, err)
		}
		return books[0]
	}
	before := scan()
	detail := opdsKomgaBase + "/books/" + before.ID
	first := f.request(t, "owner", http.MethodGet, detail+"/read", "", http.StatusOK)
	if !strings.Contains(first.Body.String(), `pse:count="3"`) || readCount.Load() == 0 {
		t.Fatalf("explicit reading did not index original PDF: %s", first.Body.String())
	}
	revision.Store(1)
	readCount.Store(0)
	after := scan()
	if after.ID != before.ID || before.Size == after.Size || after.PageCount != 3 {
		t.Fatalf("rescan did not preserve the stale-index fixture: before=%+v after=%+v", before, after)
	}
	seriesRows, err := f.store.SeriesRowIDs(ctx, []string{after.SeriesID})
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{
		detail, opdsKomgaBase + "/series/" + after.SeriesID,
		fmt.Sprintf("%s/series/%d/chapters", opdsSuwayomiBase, seriesRows[after.SeriesID]),
	} {
		feed := f.request(t, "owner", http.MethodGet, path, "", http.StatusOK)
		if strings.Contains(feed.Body.String(), "pse:count=") || strings.Contains(feed.Body.String(), "共 3 页") {
			t.Fatalf("%s exposed a stale page count: %s", path, feed.Body.String())
		}
		if path == detail && !strings.Contains(feed.Body.String(), detail+"/read") {
			t.Fatalf("replaced PDF has no explicit reading link: %s", feed.Body.String())
		}
	}
	if n := readCount.Load(); n != 0 {
		t.Fatalf("rescan or browse requested %d archive bodies", n)
	}
	fresh := f.request(t, "owner", http.MethodGet, detail+"/read", "", http.StatusOK)
	if !strings.Contains(fresh.Body.String(), `pse:count="1"`) {
		t.Fatalf("explicit read did not index replacement PDF: %s", fresh.Body.String())
	}
}

func TestPageEndpointsServeImageDuringSQLiteContention(t *testing.T) {
	for _, tc := range []struct {
		name, endpoint string
		warmIndex      bool
		remote         bool
		upstreamFails  bool
	}{
		{name: "PDF index upsert", endpoint: "/opds/v1.2/books/book/pages/1"},
		{name: "rendered PDF cache", endpoint: "/api/v1/books/book/pages/2", warmIndex: true},
		{name: "WebDAV range cache", endpoint: "/opds/v1.2/books/book/pages/1", warmIndex: true, remote: true},
		{name: "genuine upstream failure", endpoint: "/opds/v1.2/books/book/pages/1", warmIndex: true, remote: true, upstreamFails: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newV33HTTPFixture(t, true, false)
			f.library(t, "fixture", "Fixture library", true)
			f.book(t, "fixture", "series", "book", false)
			raw := pdffixture.Blank(2)
			f.exec(t, "UPDATE books SET name='book.pdf',file_id='series/book.pdf',size=? WHERE id='book'", len(raw))
			filename := filepath.Join(f.dir, "fixture", "series", "book.pdf")
			if err := os.MkdirAll(filepath.Dir(filename), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filename, raw, 0o600); err != nil {
				t.Fatal(err)
			}
			if tc.warmIndex {
				f.request(t, "owner", http.MethodGet, "/api/v1/books/book/pages", "", http.StatusOK)
			}

			ctx := t.Context()
			var rangeRequests atomic.Int32
			if tc.remote {
				dav := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Header.Get("Range") != "" {
						rangeRequests.Add(1)
					}
					if tc.upstreamFails {
						w.WriteHeader(http.StatusBadGateway)
						return
					}
					http.ServeContent(w, r, "book.pdf", time.Time{}, bytes.NewReader(raw))
				}))
				t.Cleanup(dav.Close)
				account, err := f.store.UpsertWebDAVAccount(ctx, database.WebDAVAccountSecret{WebDAVAccount: database.WebDAVAccount{
					Name: "Fixture WebDAV", BaseURL: dav.URL, RatePerSecond: 100,
				}}, false)
				if err != nil {
					t.Fatal(err)
				}
				f.exec(t, "UPDATE libraries SET provider_type='webdav',webdav_account_id=?,root_path='/' WHERE id='fixture'", account.ID)
			}
			f.lockSQLiteWriter(t)

			status := http.StatusOK
			if tc.upstreamFails {
				status = http.StatusBadGateway
			}
			page := f.request(t, "owner", http.MethodGet, tc.endpoint+"?updateProgress=false", "", status)
			if tc.remote && rangeRequests.Load() == 0 {
				t.Fatal("page read never requested a remote range")
			}
			if tc.upstreamFails {
				if !strings.Contains(page.Body.String(), "REMOTE_READ_FAILED") {
					t.Fatalf("upstream error response: %s", page.Body.String())
				}
				return
			}
			if page.Header().Get("Content-Type") != "image/jpeg" ||
				page.Header().Get("Cache-Control") != "private, no-store" ||
				page.Header().Get("Content-Length") != strconv.Itoa(page.Body.Len()) {
				t.Fatalf("page headers: %v", page.Header())
			}
			if _, err := jpeg.Decode(bytes.NewReader(page.Body.Bytes())); err != nil {
				t.Fatalf("page is not valid JPEG: %v", err)
			}
			if _, indexed, err := f.store.ArchiveIndexRaw(ctx, "book"); err != nil || indexed != tc.warmIndex {
				t.Fatalf("PDF index persisted=%v, err=%v", indexed, err)
			}
			if err := filepath.WalkDir(filepath.Join(f.dir, "cache"), func(path string, item fs.DirEntry, err error) error {
				if err == nil && !item.IsDir() {
					return fmt.Errorf("failed persistence left %s in the cache", item.Name())
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}
