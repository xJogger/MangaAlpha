package thumbnail

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/bangumi"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/diagnostics"
	"github.com/xJogger/fake-komga-115/internal/testutil/fixturetime"
)

func TestBangumiCoverFailureExpiryAndDiskReuse(t *testing.T) {
	store, first, _ := thumbnailTestStore(t)
	root := filepath.Join(t.TempDir(), "thumbnails", "series")
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	service, err := New(store, root, logger)
	if err != nil {
		t.Fatal(err)
	}
	ctx := database.WithUserScope(t.Context(), database.UserScope{
		UserID: "fixture-reader", AllowNSFW: true, ShowNSFW: true, AllowedLibraryIDs: []string{first.LibraryID},
	})
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series_metadata(series_id,bgm_subject_id,is_nsfw,cover_source,updated_at)
VALUES(?,42,1,'bangumi',?)`, first.SeriesID, time.Now().UTC().Format(time.RFC3339)); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	imageBytes := testPNG(t, 42, 24)
	service.SetBangumiCoverFetcher(func(got context.Context, _ string, _ int64) ([]byte, error) {
		scope, _ := database.UserScopeFromContext(got)
		if scope.UserID != "fixture-reader" || !scope.EffectiveShowNSFW() || !scope.AllowsLibrary(first.LibraryID) {
			t.Error("cover worker lost caller scope")
		}
		switch calls.Add(1) {
		case 1:
			return nil, errors.New("fixture upstream HTTP 403")
		case 2:
			return []byte("fixture missing image"), nil
		default:
			return imageBytes, nil
		}
	})
	miss := func(wantCalls int32) {
		t.Helper()
		if _, ok, err := service.Get(ctx, first.SeriesID); err != nil || ok || calls.Load() != wantCalls {
			t.Fatalf("cover miss returned ok=%v, err=%v, requests=%d want %d", ok, err, calls.Load(), wantCalls)
		}
	}
	miss(1)
	miss(1)
	service.bgmMu.Lock()
	if len(service.bgmFailures) != 1 {
		t.Errorf("negative entries = %d, want 1", len(service.bgmFailures))
	}
	for key, until := range service.bgmFailures {
		if remaining := time.Until(until); remaining <= 0 || remaining > bgmFailureTTL {
			t.Errorf("negative cache expiry = %v", remaining)
		}
		service.bgmFailures[key] = time.Now().Add(-time.Second)
	}
	service.bgmMu.Unlock()
	miss(2)
	miss(2)
	service.InvalidateBangumiCoverFailures()
	data, ok, err := service.Get(ctx, first.SeriesID)
	if err != nil || !ok || calls.Load() != 3 {
		t.Fatalf("cover after invalidation = %v, %v, requests=%d", ok, err, calls.Load())
	}
	file, err := os.ReadFile(filepath.Join(filepath.Dir(root), "bangumi", "originals", "bgm_42.common.png"))
	if err != nil || !bytes.Equal(file, imageBytes) {
		t.Fatalf("canonical raw master cover differs from fetched image: %v", err)
	}
	reopened, err := New(store, root, logger)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	dataAfter, ok, err := reopened.Get(ctx, first.SeriesID)
	if err != nil || !ok || !bytes.Equal(dataAfter.Bytes, data.Bytes) {
		t.Fatalf("cover after service restart = %v, %v", ok, err)
	}
}

func TestGenerateFirstBookSeriesThumbnail(t *testing.T) {
	store, first, second := thumbnailTestStore(t)
	service, err := New(
		store, t.TempDir()+"/thumbnails",
		slog.New(slog.NewTextHandler(io.Discard, nil)),
	)
	if err != nil {
		t.Fatal(err)
	}
	page := testPNG(t, 600, 900)
	if err := service.Generate(context.Background(), second, page); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := service.Get(context.Background(), first.SeriesID); err != nil || ok {
		t.Fatalf("second book generated thumbnail: ok=%v err=%v", ok, err)
	}
	if err := service.Generate(context.Background(), first, page); err != nil {
		t.Fatal(err)
	}
	item, ok, err := service.Get(context.Background(), first.SeriesID)
	if err != nil || !ok {
		t.Fatalf("thumbnail missing: ok=%v err=%v", ok, err)
	}
	if item.MediaType != "image/jpeg" || item.Width != 400 || item.Height != 600 {
		t.Fatalf("unexpected thumbnail metadata: %+v", item)
	}
	config, err := jpeg.DecodeConfig(bytes.NewReader(item.Bytes))
	if err != nil {
		t.Fatal(err)
	}
	if config.Width != 400 || config.Height != 600 {
		t.Fatalf("unexpected JPEG dimensions: %+v", config)
	}
	stats, err := service.Stats(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if stats.Files != 1 || stats.Bytes != int64(len(page)) {
		t.Fatalf("unexpected stats: %+v (want master bytes=%d)", stats, len(page))
	}

	if _, err := store.DB().Exec(`UPDATE books SET size=size+1 WHERE id=?`, first.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := service.Get(context.Background(), first.SeriesID); err != nil || ok {
		t.Fatalf("stale thumbnail returned: ok=%v err=%v", ok, err)
	}
	stats, err = service.Stats(context.Background())
	if err != nil || stats.Files != 0 {
		t.Fatalf("stale metadata remains: stats=%+v err=%v", stats, err)
	}
}

func TestClearSeriesThumbnails(t *testing.T) {
	store, first, _ := thumbnailTestStore(t)
	root := t.TempDir() + "/thumbnails"
	service, err := New(store, root, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Generate(context.Background(), first, testPNG(t, 100, 150)); err != nil {
		t.Fatal(err)
	}
	if err := service.Clear(context.Background()); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Fatalf("thumbnail files remain: %v", entries)
	}
	stats, err := service.Stats(context.Background())
	if err != nil || stats.Files != 0 || stats.Bytes != 0 {
		t.Fatalf("unexpected stats after clear: %+v err=%v", stats, err)
	}
}

func TestMaybeGenerateAfterReadingFirstPage(t *testing.T) {
	store, first, _ := thumbnailTestStore(t)
	service, err := New(
		store, t.TempDir()+"/thumbnails",
		slog.New(slog.NewTextHandler(io.Discard, nil)),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(service.Close)
	page := testPNG(t, 400, 600)
	service.MaybeGenerate(first, 2, page)
	if _, ok, err := service.Get(context.Background(), first.SeriesID); err != nil || ok {
		t.Fatalf("non-first page generated thumbnail: ok=%v err=%v", ok, err)
	}
	service.MaybeGenerate(first, 1, page)
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, ok, err := service.Get(context.Background(), first.SeriesID); err != nil {
			t.Fatal(err)
		} else if ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("thumbnail was not generated asynchronously")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func thumbnailTestStore(t *testing.T) (*database.Store, database.Book, database.Book) {
	t.Helper()
	store, err := database.Open(t.TempDir() + "/test.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	ctx := context.Background()
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib", Name: "Library", RootCID: "root", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := store.DB().Exec(`
INSERT INTO series(id,library_id,cid,name,relative_path,created_at,updated_at,seen_scan_id)
VALUES('series','lib','cid','Series','Series',?,?,'scan')`, now, now); err != nil {
		t.Fatal(err)
	}
	for i, book := range []struct {
		id, fileID, name string
		number           int
	}{
		{"first", "file-1", "001.cbz", 1},
		{"second", "file-2", "002.cbz", 2},
	} {
		modTS := fixturetime.NanosecondTimestamp(i)
		if _, err := store.DB().Exec(`
INSERT INTO books(
 id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,
 file_created_at,file_modified_at,number_sort,created_at,updated_at,seen_scan_id
) VALUES(?,'series','lib',?,'cid',?,123,'pick','sha',?,?,?, ?,?,'scan')`,
			book.id, book.fileID, book.name, modTS, modTS, book.number, now, now); err != nil {
			t.Fatal(err)
		}
	}
	first, err := store.BookByID(ctx, "first")
	if err != nil {
		t.Fatal(err)
	}
	second, err := store.BookByID(ctx, "second")
	if err != nil {
		t.Fatal(err)
	}
	return store, first, second
}

func testPNG(t *testing.T, width, height int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			img.Set(x, y, color.RGBA{R: uint8(x), G: uint8(y), B: 120, A: 255})
		}
	}
	var output bytes.Buffer
	if err := png.Encode(&output, img); err != nil {
		t.Fatal(err)
	}
	return output.Bytes()
}

func TestScaledSize(t *testing.T) {
	tests := []struct {
		width, height int
		wantWidth     int
		wantHeight    int
	}{
		{100, 150, 100, 150},
		{600, 900, 200, 300},
		{1200, 600, 300, 150},
	}
	for _, test := range tests {
		width, height := scaledSize(test.width, test.height, 300)
		if width != test.wantWidth || height != test.wantHeight {
			t.Fatalf(
				"scaledSize(%d,%d)=(%d,%d), want (%d,%d)",
				test.width, test.height, width, height, test.wantWidth, test.wantHeight,
			)
		}
	}
}

func TestNSFWFallbackPreferredCoverModes(t *testing.T) {
	store, first, _ := thumbnailTestStore(t)
	service, err := New(store, filepath.Join(t.TempDir(), "thumbnails", "series"), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	scope := database.UserScope{UserID: "reader", AllowNSFW: true, ShowNSFW: true, AllowedLibraryIDs: []string{first.LibraryID}}
	ctx := database.WithUserScope(t.Context(), scope)
	if _, err := store.DB().Exec(`
INSERT INTO series_metadata(series_id,bgm_subject_id,is_nsfw,ext_source_id,ext_entry_id,updated_at)
VALUES(?,42,1,'existing-source','existing-entry','')`, first.SeriesID); err != nil {
		t.Fatal(err)
	}
	if err := service.Generate(ctx, first, testPNG(t, 9, 9)); err != nil {
		t.Fatal(err)
	}
	fallbackPNG := testPNG(t, 18, 12)
	var upstreamCalls, fallbackCalls int
	service.SetBangumiCoverFetcher(func(context.Context, string, int64) ([]byte, error) {
		upstreamCalls++
		return nil, bangumi.ErrCoverUnavailable
	})
	service.SetNSFWFallbackCoverFetcher(func(ctx context.Context, id string) ([]byte, string, error) {
		caller, _ := database.UserScopeFromContext(ctx)
		if id != first.SeriesID || caller.UserID != scope.UserID || !caller.EffectiveShowNSFW() {
			t.Fatal("fallback lost the caller scope")
		}
		fallbackCalls++
		return fallbackPNG, "image/png", nil
	}, nil)

	for _, mode := range []string{database.CoverSourceAuto, database.CoverSourceBangumi, database.CoverSourceBook} {
		if _, err := store.DB().Exec("UPDATE series_metadata SET cover_source=? WHERE series_id=?", mode, first.SeriesID); err != nil {
			t.Fatal(err)
		}
		series, err := store.SeriesByID(ctx, first.SeriesID)
		if err != nil {
			t.Fatal(err)
		}
		before, err := store.SeriesMetadataByID(ctx, series)
		if err != nil {
			t.Fatal(err)
		}
		data, ok, err := service.Get(ctx, first.SeriesID)
		if err != nil || !ok {
			t.Fatalf("mode %s: cover present=%v, err=%v", mode, ok, err)
		}
		if mode == database.CoverSourceBook {
			if data.MediaType != "image/jpeg" || bytes.Equal(data.Bytes, fallbackPNG) {
				t.Fatalf("book mode returned %s", data.MediaType)
			}
		} else if data.MediaType != "image/png" || !bytes.Equal(data.Bytes, fallbackPNG) {
			t.Fatalf("mode %s did not serve the fallback cover", mode)
		}
		after, err := store.SeriesMetadataByID(ctx, series)
		if err != nil || !reflect.DeepEqual(before, after) {
			t.Fatalf("mode %s changed series metadata: %v", mode, err)
		}
	}
	if upstreamCalls != 1 || fallbackCalls != 2 {
		t.Fatalf("upstream requests=%d, fallback requests=%d", upstreamCalls, fallbackCalls)
	}
	if _, err := store.DB().Exec("UPDATE series_metadata SET cover_source='auto' WHERE series_id=?", first.SeriesID); err != nil {
		t.Fatal(err)
	}
	for _, denied := range []database.UserScope{
		{UserID: scope.UserID, AllowNSFW: true, AllowedLibraryIDs: scope.AllowedLibraryIDs},
		{UserID: scope.UserID, ShowNSFW: true, AllowedLibraryIDs: scope.AllowedLibraryIDs},
	} {
		if _, ok, err := service.Get(database.WithUserScope(ctx, denied), first.SeriesID); ok || !errors.Is(err, sql.ErrNoRows) {
			t.Fatalf("denied NSFW cover: ok=%v, err=%v", ok, err)
		}
	}
	if upstreamCalls != 1 || fallbackCalls != 2 {
		t.Fatal("denied NSFW cover reached an upstream fetcher")
	}

	service.SetNSFWFallbackCoverFetcher(func(context.Context, string) ([]byte, string, error) {
		return []byte("invalid image fixture"), "image/png", nil
	}, nil)
	if data, ok, err := service.Get(ctx, first.SeriesID); err != nil || !ok || data.MediaType != "image/jpeg" {
		t.Fatalf("auto mode with invalid fallback did not reuse book cover: %v, %v", ok, err)
	}
	if _, err := store.DB().Exec("UPDATE series_metadata SET cover_source='bangumi' WHERE series_id=?", first.SeriesID); err != nil {
		t.Fatal(err)
	}
	if data, ok, err := service.Get(ctx, first.SeriesID); err != nil || !ok || data.MediaType != "image/jpeg" {
		t.Fatalf("bangumi mode with invalid fallback: %v, %v", ok, err)
	}
}

func TestBangumiNSFWCooldownIsPerUserAndResettable(t *testing.T) {
	store, first, _ := thumbnailTestStore(t)
	service, err := New(store, filepath.Join(t.TempDir(), "thumbnails", "series"), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	scope := func(user string) context.Context {
		return database.WithUserScope(t.Context(), database.UserScope{
			UserID: user, AllowNSFW: true, ShowNSFW: true, AllowedLibraryIDs: []string{first.LibraryID},
		})
	}
	ctx := scope("reader-a")
	for subject := 1; subject <= 7; subject++ {
		id := fmt.Sprintf("fixture-series-%d", subject)
		if _, err := store.DB().Exec(`
INSERT INTO series(id,library_id,cid,name,relative_path,created_at,updated_at,seen_scan_id)
VALUES(?,?,?,?,?,'','','fixture-scan')`, id, first.LibraryID, id, id, id); err != nil {
			t.Fatal(err)
		}
		if _, err := store.DB().Exec(`
INSERT INTO series_metadata(series_id,bgm_subject_id,is_nsfw,cover_source,updated_at)
VALUES(?,?,1,'bangumi','')`, id, subject); err != nil {
			t.Fatal(err)
		}
	}
	png := testPNG(t, 18, 12)
	var fetched, invalidations int
	service.SetBangumiCoverFetcher(func(_ context.Context, _ string, subject int64) ([]byte, error) {
		fetched++
		switch subject {
		case 3:
			return png, nil
		case 6:
			return nil, errors.New("temporary upstream fixture error")
		default:
			return nil, fmt.Errorf("fixture response: %w", bangumi.ErrCoverUnavailable)
		}
	})
	service.SetNSFWFallbackCoverFetcher(func(context.Context, string) ([]byte, string, error) {
		return png, "image/png", nil
	}, func() { invalidations++ })
	get := func(ctx context.Context, subject, wantCalls int, wantType string) {
		t.Helper()
		data, ok, err := service.Get(ctx, fmt.Sprintf("fixture-series-%d", subject))
		if err != nil || !ok || data.MediaType != wantType || fetched != wantCalls {
			t.Fatalf("subject %d: type=%s, cover=%v, err=%v, requests=%d want %d", subject, data.MediaType, ok, err, fetched, wantCalls)
		}
	}
	get(ctx, 1, 1, "image/png")
	get(ctx, 1, 1, "image/png") // a cache hit does not count toward the cooldown
	get(ctx, 3, 2, "image/jpeg")
	get(ctx, 2, 3, "image/png")
	get(ctx, 4, 4, "image/png") // the successful fetch reset the first failure
	get(ctx, 5, 4, "image/png")
	get(ctx, 3, 4, "image/jpeg") // cached Bangumi covers still win during cooldown
	get(scope("reader-b"), 5, 5, "image/png")
	service.bgmMu.Lock()
	if cooldown := time.Until(service.bgmNSFWFailures["reader-a"].until); cooldown < 29*time.Minute || cooldown > bgmNSFWCooldown {
		t.Errorf("reader cooldown is %s", cooldown)
	}
	expired := service.bgmNSFWFailures["reader-a"]
	expired.until = time.Now().Add(-time.Second)
	service.bgmNSFWFailures["reader-a"] = expired
	service.bgmMu.Unlock()
	get(ctx, 5, 6, "image/png") // expired cooldown starts a new streak
	get(ctx, 6, 7, "image/png") // unrelated failure breaks the streak
	get(ctx, 7, 8, "image/png")

	service.InvalidateBangumiCoverFailures()
	get(ctx, 1, 9, "image/png")
	get(ctx, 2, 10, "image/png")
	get(ctx, 4, 10, "image/png")
	if err := service.ClearBangumiCovers(ctx); err != nil {
		t.Fatal(err)
	}
	get(ctx, 4, 11, "image/png")
	get(ctx, 3, 12, "image/jpeg") // both the cooldown and disk image were cleared
	if invalidations != 2 {
		t.Fatalf("fallback cache invalidations=%d, want 2", invalidations)
	}

	// Per-user invalidation resets only the targeted user's cooldown and failure cache.
	get(ctx, 1, 13, "image/png")
	get(ctx, 2, 14, "image/png") // reader-a now cooling down
	get(scope("reader-b"), 1, 15, "image/png")
	get(scope("reader-b"), 2, 16, "image/png") // reader-b now cooling down
	service.InvalidateUserBangumiCoverFailures("reader-a")
	get(scope("reader-b"), 4, 16, "image/png") // reader-b still cooling down
	get(ctx, 4, 17, "image/png")               // reader-a retries Bangumi after per-user reset
}

func TestExternalCoverFailureOnlyUsesCachedFirstPage(t *testing.T) {
	store, first, _ := thumbnailTestStore(t)
	ctx := t.Context()
	if _, err := store.DB().ExecContext(ctx, `UPDATE libraries SET provider_type='local' WHERE id=?`, first.LibraryID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series_metadata(series_id,ext_source_id,ext_entry_id,ext_cover_url,updated_at)
VALUES(?,'offline','entry','https://example.test/cover',?)`, first.SeriesID, time.Now().UTC().Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	service, err := New(store, filepath.Join(t.TempDir(), "thumbnails", "series"), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	var externalCalls, pageCalls int
	service.SetExternalCoverFetcher(func(context.Context, string, string, string) ([]byte, string, error) {
		externalCalls++
		return nil, "", errors.New("fixture missing cover")
	})
	service.SetLocalFirstPageFetcher(func(context.Context, database.Book) ([]byte, error) {
		pageCalls++
		return testPNG(t, 24, 24), nil
	})
	if _, ok, err := service.Get(ctx, first.SeriesID); err != nil || ok || externalCalls != 1 || pageCalls != 0 {
		t.Fatalf("uncached fallback ok=%t err=%v external=%d archive=%d", ok, err, externalCalls, pageCalls)
	}
	if err := service.Generate(ctx, first, testPNG(t, 24, 24)); err != nil {
		t.Fatal(err)
	}
	data, ok, err := service.Get(ctx, first.SeriesID)
	if err != nil || !ok || data.MediaType != "image/jpeg" || externalCalls != 2 || pageCalls != 0 {
		t.Fatalf("cached fallback ok=%t err=%v external=%d archive=%d", ok, err, externalCalls, pageCalls)
	}
}

func TestBangumiCoverNegativeCacheTiering(t *testing.T) {
	store, first, _ := thumbnailTestStore(t)
	service, err := New(store, filepath.Join(t.TempDir(), "thumbnails", "series"), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 5; i++ {
		id := fmt.Sprintf("tier-series-%d", i)
		if _, err := store.DB().Exec(`
INSERT INTO series(id,library_id,cid,name,relative_path,created_at,updated_at,seen_scan_id)
VALUES(?,?,?,?,?,'','','scan')`, id, first.LibraryID, id, id, id); err != nil {
			t.Fatal(err)
		}
		if _, err := store.DB().Exec(`
INSERT INTO series_metadata(series_id,bgm_subject_id,is_nsfw,cover_source,updated_at)
VALUES(?,?,0,'bangumi','')`, id, 1000+i); err != nil {
			t.Fatal(err)
		}
	}
	ctx := database.WithUserScope(t.Context(), database.UserScope{
		UserID: "reader-tier", AllowNSFW: false, ShowNSFW: false, AllowedLibraryIDs: []string{first.LibraryID},
	})
	fetcher := func(_ context.Context, _ string, subjectID int64) ([]byte, error) {
		switch subjectID {
		case 1001, 2001:
			return nil, fmt.Errorf("wrapped: %w", bangumi.ErrCoverUnavailable)
		case 1002, 2002:
			return []byte("not-an-image"), nil
		case 1003, 2003:
			return nil, errors.New("Bangumi cover download returned HTTP 503")
		case 1004, 2004:
			return nil, context.Canceled
		default:
			return nil, context.DeadlineExceeded
		}
	}
	service.SetBangumiCoverFetcher(fetcher)
	service.SetPublicBangumiCoverFetcher(fetcher)

	expectTTL := func(seriesNum int, minTTL, maxTTL time.Duration) {
		t.Helper()
		seriesID := fmt.Sprintf("tier-series-%d", seriesNum)
		subjTag := fmt.Sprintf("bgm_%d.jpg", 1000+seriesNum)
		_, ok, err := service.Get(ctx, seriesID)
		if err != nil || ok {
			t.Fatalf("%s: ok=%v err=%v", seriesID, ok, err)
		}
		service.bgmMu.RLock()
		var found bool
		var remaining time.Duration
		for k, until := range service.bgmFailures {
			if bytes.Contains([]byte(k), []byte(subjTag)) {
				found = true
				remaining = time.Until(until)
				break
			}
		}
		service.bgmMu.RUnlock()
		if maxTTL == 0 {
			if found {
				t.Fatalf("%s: expected no negative cache entry, got %v", seriesID, remaining)
			}
			return
		}
		if !found || remaining <= minTTL || remaining > maxTTL {
			t.Fatalf("%s: negative cache TTL=%v (found=%v), want (%v, %v]", seriesID, remaining, found, minTTL, maxTTL)
		}
	}

	expectTTL(1, bgmTransientFailureTTL, bgmFailureTTL) // ErrCoverUnavailable -> 5m
	expectTTL(2, bgmTransientFailureTTL, bgmFailureTTL) // image decode error -> 5m
	expectTTL(3, 0, bgmTransientFailureTTL)             // transient HTTP 503 -> 15s
	expectTTL(4, 0, 0)                                  // context.Canceled -> none
	expectTTL(5, 0, 0)                                  // context.DeadlineExceeded -> none

	// Also verify public book cover path (knownPublic = true -> s.publicBgmFetcher).
	for i, bookID := range []string{"first", "second"} {
		subj := int64(2001 + i*2) // 2001 (permanent) and 2003 (transient)
		if _, err := store.DB().Exec(`
INSERT INTO book_metadata(book_id,bgm_subject_id,bgm_is_nsfw,cover_source,updated_at)
VALUES(?,?,0,'bangumi','')`, bookID, subj); err != nil {
			t.Fatal(err)
		}
		if _, ok, err := service.GetBookCover(ctx, bookID); err != nil || ok {
			t.Fatalf("book %s: ok=%v err=%v", bookID, ok, err)
		}
	}
	service.bgmMu.RLock()
	for _, tc := range []struct {
		subjTag        string
		minTTL, maxTTL time.Duration
	}{
		{"bgm_2001.jpg", bgmTransientFailureTTL, bgmFailureTTL},
		{"bgm_2003.jpg", 0, bgmTransientFailureTTL},
	} {
		var found bool
		var remaining time.Duration
		for k, until := range service.bgmFailures {
			if bytes.Contains([]byte(k), []byte(tc.subjTag)) {
				found = true
				remaining = time.Until(until)
				break
			}
		}
		if !found || remaining <= tc.minTTL || remaining > tc.maxTTL {
			t.Errorf("%s: book negative cache TTL=%v (found=%v), want (%v, %v]", tc.subjTag, remaining, found, tc.minTTL, tc.maxTTL)
		}
	}
	service.bgmMu.RUnlock()
}

func TestOneShotSeriesThumbnailUsesBookCustomCoverAndRespectsPrecedenceAndScope(t *testing.T) {
	store, err := database.Open(filepath.Join(t.TempDir(), "oneshot-cover.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	ctx := t.Context()
	dataDir := t.TempDir()
	service, err := NewWithDataDir(store, filepath.Join(dataDir, "thumbnails", "series"), dataDir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}

	if err := store.UpsertLibrary(ctx, database.Library{ID: "lib", Name: "Local", ProviderType: database.ProviderLocal, RootCID: "local:/comics", RootPath: "/comics", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, s := range []struct {
		id      string
		oneShot bool
	}{
		{"os", true},
		{"regular", false},
	} {
		if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,one_shot,created_at,updated_at,seen_scan_id)
VALUES(?,'lib',?,?,?, ?,?,?,'scan')`, s.id, s.id, s.id, s.id, s.oneShot, now, now); err != nil {
			t.Fatal(err)
		}
		if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,file_created_at,file_modified_at,number_sort,created_at,updated_at,seen_scan_id)
VALUES(?,?,'lib',?,?,'01.cbz',123,'','sha',?,?,1,?,?,'scan')`,
			s.id+"-book", s.id, s.id+"-file", s.id, now, now, now, now); err != nil {
			t.Fatal(err)
		}
	}

	solidPNG := func(r, g, b uint8, w, h int) []byte {
		img := image.NewRGBA(image.Rect(0, 0, w, h))
		for y := 0; y < h; y++ {
			for x := 0; x < w; x++ {
				img.Set(x, y, color.RGBA{R: r, G: g, B: b, A: 255})
			}
		}
		var buf bytes.Buffer
		if err := png.Encode(&buf, img); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}

	customBytes := solidPNG(220, 20, 20, 40, 60)
	bgmBytes := solidPNG(20, 20, 220, 48, 64)
	archiveBytes := solidPNG(20, 200, 20, 32, 48)

	osBook, err := store.BookByID(ctx, "os-book")
	if err != nil {
		t.Fatal(err)
	}
	regBook, err := store.BookByID(ctx, "regular-book")
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Generate(ctx, osBook, archiveBytes); err != nil {
		t.Fatal(err)
	}
	if err := service.Generate(ctx, regBook, archiveBytes); err != nil {
		t.Fatal(err)
	}
	if _, err := service.SaveBookCustomCover(ctx, osBook.ID, customBytes); err != nil {
		t.Fatal(err)
	}
	if _, err := service.SaveBookCustomCover(ctx, regBook.ID, customBytes); err != nil {
		t.Fatal(err)
	}
	wantCustom, ok, err := service.GetBookCover(ctx, osBook.ID)
	if err != nil || !ok || len(wantCustom.Bytes) == 0 {
		t.Fatalf("book custom cover missing: ok=%v err=%v", ok, err)
	}

	// 1. One-shot with NO series_metadata row uses book custom cover instead of archive first page.
	got, ok, err := service.Get(ctx, "os")
	if err != nil || !ok || !bytes.Equal(got.Bytes, wantCustom.Bytes) {
		t.Fatalf("unscraped one-shot did not serve book custom cover: ok=%v err=%v", ok, err)
	}

	// 2. Non-one-shot single-book series must NOT override series cover with book custom cover.
	regGot, ok, err := service.Get(ctx, "regular")
	if err != nil || !ok || bytes.Equal(regGot.Bytes, wantCustom.Bytes) {
		t.Fatalf("regular series unexpectedly used book custom cover: ok=%v err=%v", ok, err)
	}

	// 3. One-shot with series_metadata(cover_source='auto') + Bangumi cover still prefers uploaded book custom cover.
	var bgmAvailable atomic.Bool
	bgmAvailable.Store(true)
	service.SetBangumiCoverFetcher(func(context.Context, string, int64) ([]byte, error) {
		if !bgmAvailable.Load() {
			return nil, bangumi.ErrCoverUnavailable
		}
		return bgmBytes, nil
	})
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series_metadata(series_id,bgm_subject_id,cover_source,updated_at)
VALUES('os',777,'auto',?)`, now); err != nil {
		t.Fatal(err)
	}
	got, ok, err = service.Get(ctx, "os")
	if err != nil || !ok || !bytes.Equal(got.Bytes, wantCustom.Bytes) {
		t.Fatalf("auto-mode one-shot did not prefer book custom cover: ok=%v err=%v", ok, err)
	}

	// 4. cover_source='book' also serves book custom cover before archive first page.
	if _, err := store.DB().ExecContext(ctx, `UPDATE series_metadata SET cover_source='book' WHERE series_id='os'`); err != nil {
		t.Fatal(err)
	}
	got, ok, err = service.Get(ctx, "os")
	if err != nil || !ok || !bytes.Equal(got.Bytes, wantCustom.Bytes) {
		t.Fatalf("book-mode one-shot did not prefer book custom cover: ok=%v err=%v", ok, err)
	}

	// 5. cover_source='bangumi': respects Bangumi when book cover_source='auto',
	// prefers book custom cover when book cover_source='custom', and falls back to book custom cover if Bangumi fails.
	if _, err := store.DB().ExecContext(ctx, `UPDATE series_metadata SET cover_source='bangumi' WHERE series_id='os'`); err != nil {
		t.Fatal(err)
	}
	gotBgm, ok, err := service.Get(ctx, "os")
	if err != nil || !ok || bytes.Equal(gotBgm.Bytes, wantCustom.Bytes) {
		t.Fatalf("bangumi-mode one-shot with auto book did not serve Bangumi cover: ok=%v err=%v", ok, err)
	}
	if err := store.SetBookCoverSource(ctx, osBook.ID, "custom"); err != nil {
		t.Fatal(err)
	}
	got, ok, err = service.Get(ctx, "os")
	if err != nil || !ok || !bytes.Equal(got.Bytes, wantCustom.Bytes) {
		t.Fatalf("bangumi-mode one-shot with explicit custom book did not serve custom cover: ok=%v err=%v", ok, err)
	}
	if err := store.SetBookCoverSource(ctx, osBook.ID, database.CoverSourceAuto); err != nil {
		t.Fatal(err)
	}
	bgmAvailable.Store(false)
	if err := service.ClearBangumiCovers(ctx); err != nil {
		t.Fatal(err)
	}
	got, ok, err = service.Get(ctx, "os")
	if err != nil || !ok || !bytes.Equal(got.Bytes, wantCustom.Bytes) {
		t.Fatalf("bangumi-mode one-shot with unavailable Bangumi did not fall back to book custom cover: ok=%v err=%v", ok, err)
	}

	// 6. Manual series cover candidate takes precedence over book custom cover.
	manualRef := strings.Repeat("a", 64) + ".png"
	if err := os.MkdirAll(filepath.Join(dataDir, "imported-covers", "aa"), 0o700); err != nil {
		t.Fatal(err)
	}
	manualBytes := solidPNG(200, 200, 20, 30, 40)
	if err := os.WriteFile(filepath.Join(dataDir, "imported-covers", "aa", manualRef), manualBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `UPDATE series_metadata SET cover_source='auto' WHERE series_id='os'`); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertSeriesCoverCandidates(ctx, []database.SeriesCoverCandidate{{
		SeriesID: "os", SourceID: database.CoverCandidateSourceManual, EntryID: "manual",
		CoverKind: database.CoverKindImportedFile, CoverRef: manualRef, RankOrder: 0, NSFWKnown: true,
	}}); err != nil {
		t.Fatal(err)
	}
	defaultSpec := DefaultCoverPreset()
	manualThumbnail, _, _, err := encodeCoverJPEG(manualBytes, defaultSpec.MaxEdge, defaultSpec.Quality)
	if err != nil {
		t.Fatal(err)
	}
	got, ok, err = service.Get(ctx, "os")
	if err != nil || !ok || !bytes.Equal(got.Bytes, manualThumbnail) {
		t.Fatalf("manual series cover did not take precedence: ok=%v err=%v", ok, err)
	}

	// 7. NSFW & scope isolation: user with ShowNSFW=false or missing library gets sql.ErrNoRows.
	if _, err := store.DB().ExecContext(ctx, `UPDATE series_metadata SET is_nsfw=1 WHERE series_id='os'`); err != nil {
		t.Fatal(err)
	}
	hiddenNSFW := database.WithUserScope(ctx, database.UserScope{
		UserID: "reader", AllowNSFW: true, ShowNSFW: false, AllowedLibraryIDs: []string{"lib"},
	})
	if _, ok, err := service.Get(hiddenNSFW, "os"); ok || !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("NSFW-hidden reader got cover: ok=%v err=%v", ok, err)
	}
	noLib := database.WithUserScope(ctx, database.UserScope{
		UserID: "other", AllowNSFW: true, ShowNSFW: true, AllowedLibraryIDs: []string{},
	})
	if _, ok, err := service.Get(noLib, "os"); ok || !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("unassigned reader got cover: ok=%v err=%v", ok, err)
	}

	// 8. Union one-shot isolation: custom cover on unauthorized physical member library must not leak to union-only reader,
	// whereas custom cover uploaded directly on the union book IS served to the union-only reader.
	if err := store.UpsertLibrary(ctx, database.Library{ID: "phys", Name: "Phys", ProviderType: database.ProviderLocal, RootCID: "local:/phys", RootPath: "/phys", OneShot: true, Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,one_shot,created_at,updated_at,seen_scan_id)
VALUES('ps','phys','ps','PhysShot','PhysShot.cbz',1,?,?,'scan')`, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,file_created_at,file_modified_at,number_sort,created_at,updated_at,seen_scan_id)
VALUES('pb','ps','phys','pf','ps','PhysShot.cbz',123,'','sha',?,?,1,?,?,'scan')`, now, now, now, now); err != nil {
		t.Fatal(err)
	}
	union, _, err := store.CreateUnionLibrary(ctx, "UnionOS", true, []string{"phys"})
	if err != nil {
		t.Fatal(err)
	}
	// Attach a custom cover directly to the physical member book (not the union book).
	if err := os.WriteFile(filepath.Join(dataDir, "book-covers", "pb-member.jpg"), wantCustom.Bytes, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := store.SetBookCustomCover(ctx, "pb", "pb-member.jpg", ""); err != nil {
		t.Fatal(err)
	}
	uSeriesList, total, err := store.SeriesPage(ctx, database.SeriesQuery{LibraryIDs: []string{union.ID}, Size: 10})
	if err != nil || total != 1 {
		t.Fatalf("union oneshot series=%+v total=%d err=%v", uSeriesList, total, err)
	}
	uBooks, bTotal, err := store.BooksPage(ctx, database.BookQuery{SeriesID: uSeriesList[0].ID, Size: 10})
	if err != nil || bTotal != 1 {
		t.Fatalf("union oneshot books=%+v total=%d err=%v", uBooks, bTotal, err)
	}
	unionOnlyReader := database.WithUserScope(ctx, database.UserScope{
		UserID: "union-reader", AllowedLibraryIDs: []string{union.ID},
	})
	if _, ok, err := service.Get(unionOnlyReader, uSeriesList[0].ID); err != nil || ok {
		t.Fatalf("union-only reader unexpectedly received unauthorized physical member custom cover: ok=%v err=%v", ok, err)
	}
	if _, err := service.SaveBookCustomCover(ctx, uBooks[0].ID, customBytes); err != nil {
		t.Fatal(err)
	}
	unionGot, ok, err := service.Get(unionOnlyReader, uSeriesList[0].ID)
	if err != nil || !ok || len(unionGot.Bytes) == 0 {
		t.Fatalf("union-only reader did not receive union book custom cover: ok=%v err=%v", ok, err)
	}
}

func TestColdThumbnailReturnsBeforeBangumiDownloadAndWarmsDisk(t *testing.T) {
	originalBudget := foregroundBudget
	foregroundBudget = 25 * time.Millisecond
	t.Cleanup(func() { foregroundBudget = originalBudget })

	store, first, _ := thumbnailTestStore(t)
	service, err := New(store, t.TempDir(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(t.Context(), `
INSERT INTO series_metadata(series_id,bgm_subject_id,cover_source,updated_at)
VALUES(?,42,'bangumi',CURRENT_TIMESTAMP)`, first.SeriesID); err != nil {
		t.Fatal(err)
	}
	ctx := database.WithUserScope(t.Context(), database.UserScope{
		UserID: "fixture-reader", AllowedLibraryIDs: []string{first.LibraryID},
	})
	started, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	raw := testPNG(t, 42, 24)
	service.SetBangumiCoverFetcher(func(ctx context.Context, _ string, _ int64) ([]byte, error) {
		if calls.Add(1) == 1 {
			close(started)
		}
		scope, _ := database.UserScopeFromContext(ctx)
		if scope.UserID != "fixture-reader" || !scope.AllowsLibrary(first.LibraryID) || scope.EffectiveShowNSFW() {
			t.Error("background cover download lost the reader's scope")
		}
		select {
		case <-release:
			return raw, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	})
	defer func() {
		select {
		case <-release:
		default:
			close(release)
		}
	}()
	foreground := make(chan error, 1)
	go func() {
		data, found, err := service.GetForThumbnail(ctx, first.SeriesID)
		if !errors.Is(err, ErrCoverWarming) || found || len(data.Bytes) != 0 {
			foreground <- fmt.Errorf("cold request: found=%v, bytes=%d, err=%v", found, len(data.Bytes), err)
			return
		}
		foreground <- nil
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("cover download did not start")
	}
	select {
	case err := <-foreground:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("cold cover blocked the foreground request")
	}
	close(release)
	foregroundBudget = originalBudget

	data, found, err := service.GetForThumbnail(ctx, first.SeriesID)
	if err != nil || !found || data.MediaType != "image/jpeg" || calls.Load() != 1 {
		t.Fatalf("warmed cover found=%v media=%q calls=%d err=%v", found, data.MediaType, calls.Load(), err)
	}
	if _, err := os.Stat(filepath.Join(service.bgmOrigDir, "bgm_42.common.png")); err != nil {
		t.Fatal(err)
	}
}

func TestWaitForThumbnailCompletedWithoutCover(t *testing.T) {
	for _, wantErr := range []error{nil, errBangumiCoverUnavailable} {
		data, found, err := waitForThumbnail(t.Context(), func(context.Context) (Data, bool, error) {
			return Data{}, false, wantErr
		})
		if found || len(data.Bytes) != 0 || err != wantErr {
			t.Fatalf("completed lookup: found=%v, bytes=%d, err=%v, want %v", found, len(data.Bytes), err, wantErr)
		}
	}
}

func TestV451WaitForThumbnailRecordsCoverTimeoutDiagnostic(t *testing.T) {
	prevRec := diagnostics.Default()
	rec, err := diagnostics.New(t.TempDir(), false)
	if err != nil {
		t.Fatal(err)
	}
	diagnostics.SetDefault(rec)
	t.Cleanup(func() { diagnostics.SetDefault(prevRec) })

	origBudget := foregroundBudget
	foregroundBudget = 20 * time.Millisecond
	t.Cleanup(func() { foregroundBudget = origBudget })

	// 1. Canceled context must NOT record cover_timeout.
	cancelCtx, cancel := context.WithCancel(t.Context())
	cancel()
	releaseCancel := make(chan struct{})
	defer close(releaseCancel)
	_, _, err = waitForThumbnailWithMeta(cancelCtx, "series_cover", "s-cancel", func(ctx context.Context) (Data, bool, error) {
		select {
		case <-releaseCancel:
		case <-ctx.Done():
		}
		return Data{}, false, ctx.Err()
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled wait err=%v, want context.Canceled", err)
	}
	if events := rec.Recent(20); len(events) != 0 {
		t.Fatalf("canceled cover wait must not emit diagnostic events, got %+v", events)
	}

	// 2. Genuine foreground timeout emits throttled LevelWarn (component=thumbnail, stage=cover_timeout).
	releaseSlow := make(chan struct{})
	defer close(releaseSlow)
	for range 3 {
		_, _, err = waitForThumbnailWithMeta(t.Context(), "series_cover", "s-slow", func(ctx context.Context) (Data, bool, error) {
			select {
			case <-releaseSlow:
			case <-ctx.Done():
			}
			return Data{}, false, nil
		})
		if !errors.Is(err, ErrCoverWarming) {
			t.Fatalf("slow cover wait err=%v, want ErrCoverWarming", err)
		}
	}
	events := rec.Recent(20)
	if len(events) != 1 {
		t.Fatalf("expected 1 throttled cover_timeout event across 3 timeouts, got %d: %+v", len(events), events)
	}
	if events[0].Level != diagnostics.LevelWarn || events[0].Component != "thumbnail" || events[0].Stage != "cover_timeout" {
		t.Fatalf("unexpected cover_timeout event: %+v", events[0])
	}
}

func TestWaitInflightAndCloseDrainMaybeGenerate(t *testing.T) {
	ctx := t.Context()
	store, first, second := thumbnailTestStore(t)
	service, err := New(
		store, filepath.Join(t.TempDir(), "thumbnails"),
		slog.New(slog.NewTextHandler(io.Discard, nil)),
	)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(service.Close)

	if err := service.WaitInflight(ctx); err != nil {
		t.Fatalf("WaitInflight idle = %v, want nil", err)
	}

	page := testPNG(t, 400, 600)

	// Hold bookThumbnailMu so MaybeGenerate's goroutine deterministically blocks before completion.
	service.bookThumbnailMu.Lock()
	service.MaybeGenerate(first, 1, page)

	cancelCtx, cancel := context.WithCancel(ctx)
	cancel()
	if err := service.WaitInflight(cancelCtx); !errors.Is(err, context.Canceled) {
		service.bookThumbnailMu.Unlock()
		t.Fatalf("WaitInflight with canceled ctx = %v, want context.Canceled", err)
	}

	waitDone := make(chan error, 1)
	go func() {
		waitDone <- service.WaitInflight(ctx)
	}()
	service.bookThumbnailMu.Unlock()

	select {
	case err := <-waitDone:
		if err != nil {
			t.Fatalf("WaitInflight after unlock = %v, want nil", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("WaitInflight did not unblock after MaybeGenerate finished")
	}

	if _, ok, err := service.GetCachedBookThumbnail(ctx, first); err != nil || !ok {
		t.Fatalf("book thumbnail missing after WaitInflight: ok=%v err=%v", ok, err)
	}
	if _, ok, err := service.Get(ctx, first.SeriesID); err != nil || !ok {
		t.Fatalf("series thumbnail missing after WaitInflight: ok=%v err=%v", ok, err)
	}

	// Verify Close() drains active MaybeGenerate tasks without racing and ignores subsequent calls.
	service.bookThumbnailMu.Lock()
	service.MaybeGenerate(second, 1, page)

	closed := make(chan struct{})
	go func() {
		service.Close()
		close(closed)
	}()
	service.bookThumbnailMu.Unlock()

	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("Close did not drain in-flight MaybeGenerate")
	}

	if _, ok, err := service.GetCachedBookThumbnail(ctx, second); err != nil || !ok {
		t.Fatalf("second book thumbnail missing after Close drain: ok=%v err=%v", ok, err)
	}
	// Subsequent MaybeGenerate after Close must be a safe no-op.
	service.MaybeGenerate(second, 1, page)
	if err := service.WaitInflight(ctx); err != nil {
		t.Fatalf("WaitInflight after Close = %v, want nil", err)
	}
}

func TestServiceClearAndOrphanCleanupIncludeBookThumbnailsAndBgmCoverPath(t *testing.T) {
	store, first, second := thumbnailTestStore(t)
	ctx := t.Context()
	dataDir := t.TempDir()
	service, err := NewWithDataDir(store, filepath.Join(dataDir, "cache", "thumbnails"), dataDir, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()

	page := testPNG(t, 120, 160)
	if err := service.GenerateBookThumbnail(ctx, first, page); err != nil {
		t.Fatal(err)
	}
	if err := service.Generate(ctx, first, page); err != nil {
		t.Fatal(err)
	}
	// Plant an aged orphan in book-thumbnails/ and confirm cleanupOrphans removes it while preserving live thumbnail.
	orphanPath := filepath.Join(service.bookThumbnailDir, "aged-orphan.jpg")
	if err := os.WriteFile(orphanPath, []byte("stale"), 0o600); err != nil {
		t.Fatal(err)
	}
	oldTime := time.Now().Add(-10 * time.Minute)
	if err := os.Chtimes(orphanPath, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	if err := service.cleanupOrphans(ctx); err != nil {
		t.Fatalf("cleanupOrphans: %v", err)
	}
	if _, err := os.Stat(orphanPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("aged book thumbnail orphan was not deleted: err=%v", err)
	}
	if _, ok, err := service.GetCachedBookThumbnail(ctx, first); err != nil || !ok {
		t.Fatalf("live book thumbnail unexpectedly removed: ok=%v err=%v", ok, err)
	}

	// Clear() must wipe BOTH series_thumbnails and book_thumbnails (DB + disk).
	if err := service.Clear(ctx); err != nil {
		t.Fatalf("Clear: %v", err)
	}
	var bookThumbCount int
	if err := store.DB().QueryRowContext(ctx, `SELECT COUNT(*) FROM book_thumbnails`).Scan(&bookThumbCount); err != nil {
		t.Fatal(err)
	}
	if bookThumbCount != 0 {
		t.Fatalf("book_thumbnails count after Clear = %d, want 0", bookThumbCount)
	}
	entries, err := os.ReadDir(service.bookThumbnailDir)
	if err != nil || len(entries) != 0 {
		t.Fatalf("book-thumbnails dir not empty after Clear: entries=%d err=%v", len(entries), err)
	}

	// ClearBangumiCovers() must also clear book_metadata.bgm_cover_path.
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO book_metadata(book_id,bgm_subject_id,bgm_cover_path,updated_at) VALUES(?,123,'bgm_123.jpg','')`, second.ID); err != nil {
		t.Fatal(err)
	}
	if err := service.ClearBangumiCovers(ctx); err != nil {
		t.Fatalf("ClearBangumiCovers: %v", err)
	}
	var bgmPath string
	if err := store.DB().QueryRowContext(ctx, `SELECT bgm_cover_path FROM book_metadata WHERE book_id=?`, second.ID).Scan(&bgmPath); err != nil {
		t.Fatal(err)
	}
	if bgmPath != "" {
		t.Fatalf("book_metadata.bgm_cover_path after ClearBangumiCovers = %q, want empty", bgmPath)
	}
}

func TestServiceCloseCancelsAndDrainsDetachedWarmers(t *testing.T) {
	store, first, _ := thumbnailTestStore(t)
	ctx := t.Context()
	service, err := New(store, filepath.Join(t.TempDir(), "series"), slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series_metadata(series_id,bgm_subject_id,bgm_cover_url,updated_at) VALUES(?,555,'https://example.test/c.jpg','')`, first.SeriesID); err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	canceled := make(chan struct{})
	service.SetBangumiCoverFetcher(func(fctx context.Context, _ string, _ int64) ([]byte, error) {
		close(started)
		<-fctx.Done()
		close(canceled)
		return nil, fctx.Err()
	})
	reqCtx, reqCancel := context.WithTimeout(ctx, 20*time.Millisecond)
	defer reqCancel()
	_, _, _ = service.GetForThumbnail(reqCtx, first.SeriesID)
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("detached Bangumi cover fetcher never started")
	}
	service.Close()
	select {
	case <-canceled:
	case <-time.After(2 * time.Second):
		t.Fatal("Service.Close did not cancel detached cover warmer goroutine")
	}
}

func TestCompressWithMaxEdgeUsesEinkimgGuard(t *testing.T) {
	// 16-bit PNG exceeding 20M pixel cap (5000 x 5000 = 25M > 20M) must be rejected before full decode.
	var hdr bytes.Buffer
	hdr.Write([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'})
	// IHDR chunk: length=13, width=5000, height=5000, bitDepth=16, colorType=2 (RGB)
	ihdr := []byte{
		0x00, 0x00, 0x00, 0x0d,
		'I', 'H', 'D', 'R',
		0x00, 0x00, 0x13, 0x88, // 5000
		0x00, 0x00, 0x13, 0x88, // 5000
		16, 2, 0, 0, 0,
		0, 0, 0, 0, // dummy CRC (DecodeConfig reads dimensions/depth before CRC)
	}
	hdr.Write(ihdr)
	if _, _, _, err := compressWithMaxEdge(hdr.Bytes(), 300); err == nil {
		t.Fatal("expected 25M 16-bit PNG to be rejected by einkimg.CheckImageSafe 20M cap")
	}
}

func TestBatchSelectMissingUnboundSkipsUnionSeriesWithMemberThumbnail(t *testing.T) {
	ctx := t.Context()
	store, first, _ := thumbnailTestStore(t)
	dataDir := t.TempDir()
	service, err := NewWithDataDir(store, filepath.Join(dataDir, "cache", "thumbnails"), dataDir, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()

	// Cache thumbnail on physical member series ONLY (not on union series).
	if err := service.Generate(ctx, first, testPNG(t, 120, 160)); err != nil {
		t.Fatal(err)
	}
	unionLib, _, err := store.CreateUnionLibrary(ctx, "Cover Union", false, []string{first.LibraryID})
	if err != nil {
		t.Fatal(err)
	}
	batchMgr := NewBatchManager(store, nil, service, slog.Default())
	defer batchMgr.Close()

	missing, err := batchMgr.selectMissingUnbound(ctx, unionLib.ID, true, 0)
	if err != nil {
		t.Fatalf("selectMissingUnbound: %v", err)
	}
	if len(missing) != 0 {
		t.Fatalf("union series with valid physical member thumbnail should be skipped, got %+v", missing)
	}
	filtered, err := batchMgr.selectMissingUnboundFiltered(ctx, unionLib.ID, MissingUnboundOptions{
		IncludeLocal: true, IncludeRemote: true, RemoteAll: true,
	})
	if err != nil {
		t.Fatalf("selectMissingUnboundFiltered: %v", err)
	}
	if len(filtered) != 0 {
		t.Fatalf("selectMissingUnboundFiltered should skip union series with valid member thumbnail, got %+v", filtered)
	}
}
