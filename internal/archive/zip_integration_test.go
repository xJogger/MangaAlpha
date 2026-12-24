package archive

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/cache"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/oneonefive"
)

func TestRemoteZIPIndexAndPages(t *testing.T) {
	archiveBytes := makeTestZIP(t)
	var requests atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		start, end, ok := parseRangeHeader(r.Header.Get("Range"), int64(len(archiveBytes)))
		if !ok {
			http.Error(w, "range required", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(archiveBytes)))
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write(archiveBytes[start : end+1])
	}))
	defer server.Close()

	store, err := database.Open(t.TempDir() + "/test.db")
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx := context.Background()
	if err := store.SetSetting(ctx, "range_block_size", "64"); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib", Name: "Library", RootCID: "root", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := store.DB().Exec(`
INSERT INTO series(id,library_id,cid,name,relative_path,created_at,updated_at,seen_scan_id)
VALUES('series','lib','cid','Series','Series',?,?, 'scan')`, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().Exec(`
INSERT INTO books(
 id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,
 file_created_at,file_modified_at,number_sort,created_at,updated_at,seen_scan_id
) VALUES('book','series','lib','file','cid','book.cbz',?,'pick','sha',?,?,1,?,?,'scan')`,
		len(archiveBytes), now, now, now, now); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(oneonefive.UserAgent))
	uaHash := hex.EncodeToString(sum[:])
	if _, err := store.DB().Exec(`
INSERT INTO downurl_cache(cache_key,pick_code,ua_hash,url,user_agent,expire_at,created_at)
VALUES(?,?,?,?,?,?,?)`,
		"pick:"+uaHash, "pick", uaHash, server.URL, oneonefive.UserAgent,
		time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano), now); err != nil {
		t.Fatal(err)
	}
	cacheManager, err := cache.New(store, t.TempDir()+"/cache")
	if err != nil {
		t.Fatal(err)
	}
	book, err := store.BookByID(ctx, "book")
	if err != nil {
		t.Fatal(err)
	}
	service := NewZIPService(store, nil, cacheManager, testLogger())
	pages, err := service.ListPages(ctx, book)
	if err != nil {
		t.Fatal(err)
	}
	if len(pages) != 2 || pages[0].Name != "1.jpg" || pages[1].Name != "10.png" {
		t.Fatalf("unexpected pages: %+v", pages)
	}
	page1, err := service.ReadPage(ctx, book, 1)
	if err != nil {
		t.Fatal(err)
	}
	if page1.TotalPages != 2 {
		t.Fatalf("total pages=%d, want 2", page1.TotalPages)
	}
	if string(page1.Data) != strings.Repeat("jpeg-data-", 30) {
		t.Fatalf("unexpected first page")
	}
	page2, err := service.ReadPage(ctx, book, 2)
	if err != nil {
		t.Fatal(err)
	}
	if string(page2.Data) != strings.Repeat("png-data-", 40) {
		t.Fatalf("unexpected second page")
	}
	before := requests.Load()
	if _, err := service.ReadPage(ctx, book, 2); err != nil {
		t.Fatal(err)
	}
	if requests.Load() != before {
		t.Fatalf("page cache miss: requests before=%d after=%d", before, requests.Load())
	}
}

func makeTestZIP(t *testing.T) []byte {
	t.Helper()
	var output bytes.Buffer
	writer := zip.NewWriter(&output)
	storeHeader := &zip.FileHeader{Name: "1.jpg", Method: zip.Store, Modified: time.Unix(0, 0)}
	first, err := writer.CreateHeader(storeHeader)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = first.Write([]byte(strings.Repeat("jpeg-data-", 30)))
	deflateHeader := &zip.FileHeader{Name: "10.png", Method: zip.Deflate, Modified: time.Unix(0, 0)}
	second, err := writer.CreateHeader(deflateHeader)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = second.Write([]byte(strings.Repeat("png-data-", 40)))
	other, _ := writer.Create("__MACOSX/ignored.jpg")
	_, _ = other.Write([]byte("ignored"))
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return output.Bytes()
}

func parseRangeHeader(value string, size int64) (int64, int64, bool) {
	if !strings.HasPrefix(value, "bytes=") {
		return 0, 0, false
	}
	parts := strings.SplitN(strings.TrimPrefix(value, "bytes="), "-", 2)
	if len(parts) != 2 {
		return 0, 0, false
	}
	start, err1 := strconv.ParseInt(parts[0], 10, 64)
	end, err2 := strconv.ParseInt(parts[1], 10, 64)
	return start, end, err1 == nil && err2 == nil && start >= 0 && end >= start && end < size
}

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

type countingZIPReader struct {
	*bytes.Reader
	reads *atomic.Int64
}

func (r countingZIPReader) ReadAt(p []byte, off int64) (int, error) {
	r.reads.Add(1)
	return r.Reader.ReadAt(p, off)
}

func (countingZIPReader) Close() error { return nil }

func zipIndexTestService(t *testing.T, size int) (*Service, database.Book) {
	t.Helper()
	store, err := database.Open(t.TempDir() + "/catalog.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	ctx := t.Context()
	if err := store.UpsertLibrary(ctx, database.Library{ID: "lib", Name: "Test", RootCID: "root", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,created_at,updated_at,seen_scan_id)
VALUES('series','lib','folder','Series','Series',CURRENT_TIMESTAMP,CURRENT_TIMESTAMP,'scan');
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,
 number_sort,created_at,updated_at,seen_scan_id)
VALUES('book','series','lib','file','folder','book.cbz',?,'fixture','',1,CURRENT_TIMESTAMP,CURRENT_TIMESTAMP,'scan');`, size); err != nil {
		t.Fatal(err)
	}
	book, err := store.BookByID(ctx, "book")
	if err != nil {
		t.Fatal(err)
	}
	caches, err := cache.New(store, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	service := NewService(store, nil, caches, testLogger())
	t.Cleanup(service.Close)
	return service, book
}

func TestZIPListPagesDefersOffsetsExceptPasswordSample(t *testing.T) {
	entries := make(map[string][]byte, 50)
	for i := 1; i <= 50; i++ {
		var buf bytes.Buffer
		pixel := image.NewRGBA(image.Rect(0, 0, 1, 1))
		pixel.SetRGBA(0, 0, color.RGBA{R: uint8(i), G: 40, B: 80, A: 255})
		if err := png.Encode(&buf, pixel); err != nil {
			t.Fatal(err)
		}
		entries[fmt.Sprintf("%02d.png", i)] = buf.Bytes()
	}
	for _, mode := range []string{"plain", "zipcrypto-deflate", "aes256-ae2"} {
		t.Run(mode, func(t *testing.T) {
			const fixturePassword = "fixture-only"
			var raw []byte
			if mode == "plain" {
				var buf bytes.Buffer
				writer := zip.NewWriter(&buf)
				for name, data := range entries {
					page, err := writer.Create(name)
					if err != nil {
						t.Fatal(err)
					}
					if _, err := page.Write(data); err != nil {
						t.Fatal(err)
					}
				}
				if err := writer.Close(); err != nil {
					t.Fatal(err)
				}
				raw = buf.Bytes()
			} else {
				raw = buildEncryptedTestZIP(t, entries, fixturePassword, mode)
			}
			service, book := zipIndexTestService(t, len(raw))

			var reads atomic.Int64
			service.zip.open = func(context.Context, database.Book) (ReaderAtCloser, int64, error) {
				return countingZIPReader{bytes.NewReader(raw), &reads}, int64(len(raw)), nil
			}

			maxReads := int64(3)
			if mode != "plain" {
				if err := service.store.SaveArchivePasswordBinding(t.Context(), book, fixturePassword); err != nil {
					t.Fatal(err)
				}
				maxReads += 2 // Local header and compressed bytes of one encrypted page.
			}
			pages, err := service.zip.ListPages(t.Context(), book)
			if err != nil || len(pages) != len(entries) {
				t.Fatalf("ListPages returned %d pages, error %v", len(pages), err)
			}
			if count := reads.Load(); count > maxReads || count == 0 {
				t.Fatalf("50-page ListPages made %d ReadAt calls, want at most %d", count, maxReads)
			}
			for _, number := range []int{1, 50} {
				page, err := service.zip.ReadPage(t.Context(), book, number)
				name := fmt.Sprintf("%02d.png", number)
				if err != nil || page.Entry.Name != name || !bytes.Equal(page.Data, entries[name]) {
					t.Fatalf("page %d differs from original PNG: %v", number, err)
				}
			}
			if count := reads.Load(); count > maxReads+4 {
				t.Fatalf("index and two page reads made %d ReadAt calls", count)
			}
			// A new service can resolve a page from an index persisted with no data offsets.
			reopened := NewZIPService(service.store, nil, service.zip.cache, testLogger())
			reopened.open = service.zip.open
			ctx := context.WithValue(t.Context(), skipPageCacheKey{}, true)
			page, err := reopened.ReadPage(ctx, book, 50)
			if err != nil || !bytes.Equal(page.Data, entries["50.png"]) {
				t.Fatalf("read from persisted index: %v", err)
			}
			// Existing indexes carry the resolved offset and can skip the directory entirely.
			original, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
			if err != nil {
				t.Fatal(err)
			}
			legacy := pages[49]
			legacy.DataOffset, err = original.File[legacy.ArchiveIndex-1].DataOffset()
			if err != nil {
				t.Fatal(err)
			}
			legacy.ArchiveIndex = 0
			legacy.Number = 1
			index, err := json.Marshal([]PageEntry{legacy})
			if err != nil {
				t.Fatal(err)
			}
			if err := service.store.RecordArchiveIndexBuild(ctx, book.ID, bookVersion(book), string(index), 1, 0); err != nil {
				t.Fatal(err)
			}
			before := reads.Load()
			page, err = reopened.ReadPage(ctx, book, 1)
			if err != nil || !bytes.Equal(page.Data, entries["50.png"]) || reads.Load()-before != 1 {
				t.Fatalf("read from legacy index used %d reads, error %v", reads.Load()-before, err)
			}
		})
	}
}

type indexWaitingContext struct {
	context.Context
	waiting chan struct{}
}

func (ctx indexWaitingContext) Done() <-chan struct{} {
	close(ctx.waiting)
	return ctx.Context.Done()
}

func TestZIPListPagesSharesBuildAfterFirstCallerCancels(t *testing.T) {
	raw := makeTestZIP(t)
	service, book := zipIndexTestService(t, len(raw))
	entered, release := make(chan struct{}), make(chan struct{})
	var opens, reads atomic.Int64
	service.zip.open = func(ctx context.Context, _ database.Book) (ReaderAtCloser, int64, error) {
		if opens.Add(1) == 1 {
			close(entered)
			select {
			case <-release:
			case <-ctx.Done():
				return nil, 0, ctx.Err()
			}
		}
		return countingZIPReader{bytes.NewReader(raw), &reads}, int64(len(raw)), nil
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	listed := make(chan error, 1)
	go func() {
		_, err := service.ListPages(ctx, book)
		listed <- err
	}()
	<-entered

	second := make(chan error, 1)
	waitCtx := indexWaitingContext{
		Context: database.WithOptionalCacheWrites(withLogicalBookContext(t.Context(), book), testLogger()),
		waiting: make(chan struct{}),
	}
	go func() {
		_, err := service.listPagesDirect(waitCtx, book)
		second <- err
	}()
	<-waitCtx.waiting
	cancel()
	if err := <-listed; !errors.Is(err, context.Canceled) {
		t.Errorf("canceled index waiter: %v", err)
	}
	close(release)
	if err := <-second; err != nil {
		t.Fatal(err)
	}
	if _, err := service.ReadPage(t.Context(), book, 1); err != nil {
		t.Fatal(err)
	}
	if got := opens.Load(); got != 2 {
		t.Fatalf("expected one index open and one image open, got %d", got)
	}
}

func TestZIPColdPasswordValidationRejectsInvalidEntrySizes(t *testing.T) {
	for _, tc := range []struct {
		name     string
		field    int
		declared uint32
		want     error
	}{
		{"compressed-limit", 20, 1<<20 + 1, ErrPageTooLarge},
		{"uncompressed-limit", 24, 1<<20 + 1, ErrPageTooLarge},
		{"outside-archive", 20, 2048, ErrInvalidZIP},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const password = "zip-fixture-password"
			raw := buildEncryptedTestZIP(t, map[string][]byte{"1.png": []byte("fixture image")}, password, "zipcrypto-store")
			directory := int(binary.LittleEndian.Uint32(raw[len(raw)-6:]))
			binary.LittleEndian.PutUint32(raw[directory+tc.field:], tc.declared)
			service, book := zipIndexTestService(t, len(raw))
			if err := service.store.SetSetting(t.Context(), "max_page_size", "1048576"); err != nil {
				t.Fatal(err)
			}
			if err := service.store.SaveArchivePasswordBinding(t.Context(), book, password); err != nil {
				t.Fatal(err)
			}
			var reads atomic.Int64
			service.zip.open = func(context.Context, database.Book) (ReaderAtCloser, int64, error) {
				return countingZIPReader{bytes.NewReader(raw), &reads}, int64(len(raw)), nil
			}
			if pages, err := service.zip.ListPages(t.Context(), book); !errors.Is(err, tc.want) || pages != nil {
				t.Fatalf("ListPages = %v, %v; want %v", pages, err, tc.want)
			}
			if _, found, err := service.store.ArchiveIndexRaw(t.Context(), book.ID); err != nil || found {
				t.Fatalf("invalid entry persisted an index: found=%v, err=%v", found, err)
			}
		})
	}
}

func TestZIPColdIndexTriesLaterDirectPassword(t *testing.T) {
	const correct = "fixture-archive-password"
	for _, tc := range []struct {
		name, sourcePassword string
		want                 error
	}{
		{"later binding unlocks", correct, nil},
		{"all bindings invalid", "fixture-source-mismatch", ErrArchivePasswordBindingInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := buildEncryptedTestZIP(t, map[string][]byte{"1.png": []byte("fixture image")}, correct, "zipcrypto-store")
			service, book := zipIndexTestService(t, len(raw))
			ctx := t.Context()
			if _, err := service.store.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id)
VALUES('logical','series','lib','logical-file','folder','logical.cbz',?,'',2,CURRENT_TIMESTAMP,CURRENT_TIMESTAMP,'scan')`, len(raw)); err != nil {
				t.Fatal(err)
			}
			logical, err := service.store.BookByID(ctx, "logical")
			if err != nil {
				t.Fatal(err)
			}
			if err := service.store.SaveArchivePasswordBinding(ctx, book, tc.sourcePassword); err != nil {
				t.Fatal(err)
			}
			if err := service.store.SaveArchivePasswordBinding(ctx, logical, "fixture-logical-mismatch"); err != nil {
				t.Fatal(err)
			}
			if _, err := service.store.DB().ExecContext(ctx, `
UPDATE archive_password_bindings SET updated_at=? WHERE book_id=?`, time.Unix(1, 0).UTC().Format(time.RFC3339Nano), book.ID); err != nil {
				t.Fatal(err)
			}
			var reads atomic.Int64
			service.zip.open = func(context.Context, database.Book) (ReaderAtCloser, int64, error) {
				return countingZIPReader{bytes.NewReader(raw), &reads}, int64(len(raw)), nil
			}
			pages, err := service.zip.ListPages(withLogicalBookContext(ctx, logical), book)
			if !errors.Is(err, tc.want) || (len(pages) == 1) != (tc.want == nil) {
				t.Fatalf("cold ListPages returned %d pages and %v, want error %v", len(pages), err, tc.want)
			}
		})
	}
}
