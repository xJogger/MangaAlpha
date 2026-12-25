package maintenance

import (
	"archive/zip"
	"bytes"
	"context"
	"database/sql"
	"errors"
	"image"
	"image/png"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/archive"
	"github.com/xJogger/fake-komga-115/internal/cache"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/extmeta"
	"github.com/xJogger/fake-komga-115/internal/testutil/pdffixture"
	"github.com/xJogger/fake-komga-115/internal/thumbnail"
)

func TestBatchBookCoversOnlyReadsPageWhenRequested(t *testing.T) {
	store, thumbs, manager, page := bookBatchFixture(t)
	ctx := t.Context()
	if _, err := store.DB().Exec(`INSERT INTO series_metadata(series_id,bgm_subject_id,updated_at) VALUES('series',40,'')`); err != nil {
		t.Fatal(err)
	}
	var matchCalls atomic.Int32
	thumbs.SetTankobonMatcher(func(_ context.Context, _ database.Series, _ database.SeriesMetadata, books []thumbnail.VolumeMatchBook, live bool) ([]thumbnail.VolumeMatchResult, error) {
		matchCalls.Add(1)
		if !live || len(books) != 2 {
			t.Errorf("batch matcher received live=%v books=%v", live, books)
		}
		return []thumbnail.VolumeMatchResult{{BookID: "book-1", SubjectID: 41, NSFWKnown: true}}, nil
	})
	thumbs.SetBangumiCoverFetcher(func(context.Context, string, int64) ([]byte, error) { return page, nil })

	run := startBookBatch(t, manager, OperationBatchBookCovers, TargetSeries, "series", JobOptions{})
	if run.GeneratedCount != 1 || run.SkippedCount != 1 || matchCalls.Load() != 1 {
		t.Fatalf("metadata-only batch: %+v, match calls=%d", run, matchCalls.Load())
	}
	assertBatchTableCount(t, store, "zip_indexes", 0)
	assertBatchTableCount(t, store, "book_thumbnails", 0)
	if err := store.UpsertBookCoverCandidates(ctx, []database.BookCoverCandidate{{
		BookID: "book-1", SourceID: "fixture", CoverKind: database.CoverKindImportedFile, CoverRef: strings.Repeat("a", 64) + ".png",
	}}); err != nil {
		t.Fatal(err)
	}
	run = startBookBatch(t, manager, OperationBatchBookCovers, TargetLibrary, "library", JobOptions{FallbackPage1: true})
	if run.GeneratedCount != 1 || run.SkippedCount != 1 || matchCalls.Load() != 1 {
		t.Fatalf("page fallback batch: %+v, match calls=%d", run, matchCalls.Load())
	}
	assertBatchTableCount(t, store, "zip_indexes", 1)
	assertBatchTableCount(t, store, "book_thumbnails", 1)
	meta, found, err := store.BookMetadataByID(ctx, "book-1")
	if err != nil || !found || meta.BgmSubjectID != 41 {
		t.Fatalf("Bangumi binding was not stored: %+v %v", meta, err)
	}
}

func TestBatchPageOneSkipsExistingBookCoversUnlessForced(t *testing.T) {
	const coverURL = "https://covers.example.test/volume.jpg"
	for _, tc := range []struct {
		name, metadata, kind, ref, source string
		userCover                         bool
	}{
		{name: "custom cover", metadata: "custom_cover_url", ref: coverURL, userCover: true},
		{name: "Bangumi binding", metadata: "bgm_subject_id", ref: "41"},
		{name: "Bangumi candidate", kind: database.CoverKindBangumi, ref: coverURL, source: "bangumi"},
		{name: "external candidate", kind: database.CoverKindHTTPURL, ref: coverURL, source: "external", userCover: true},
		{name: "imported candidate", kind: database.CoverKindImportedFile, ref: strings.Repeat("a", 64) + ".png", source: "import", userCover: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, thumbs, manager, _ := bookBatchFixture(t)
			ctx := t.Context()
			switch {
			case tc.metadata != "":
				if _, err := store.DB().ExecContext(ctx, "INSERT INTO book_metadata(book_id,"+tc.metadata+") VALUES('book-1',?)", tc.ref); err != nil {
					t.Fatal(err)
				}
			default:
				if err := store.UpsertBookCoverCandidates(ctx, []database.BookCoverCandidate{{
					BookID: "book-1", SourceID: tc.source, EntryID: "41", CoverKind: tc.kind, CoverRef: tc.ref, NSFWKnown: true,
				}}); err != nil {
					t.Fatal(err)
				}
			}
			book, err := store.BookByID(ctx, "book-1")
			if err != nil {
				t.Fatal(err)
			}
			if got, err := thumbs.HasBookUserCover(ctx, book); err != nil || got != tc.userCover {
				t.Fatalf("user cover=%v want=%v err=%v", got, tc.userCover, err)
			}
			run := startBookBatch(t, manager, OperationBatchBookCovers, TargetSeries, "series", JobOptions{FallbackPage1: true})
			if run.GeneratedCount != 1 || run.SkippedCount != 1 {
				t.Fatalf("page-one batch: %+v", run)
			}
			assertBatchTableCount(t, store, "zip_indexes", 1)
			run = startBookBatch(t, manager, OperationBatchBookCovers, TargetSeries, "series", JobOptions{FallbackPage1: true})
			if run.GeneratedCount != 0 || run.SkippedCount != 2 {
				t.Fatalf("repeat page-one batch: %+v", run)
			}
			assertBatchTableCount(t, store, "zip_indexes", 1)
			run = startBookBatch(t, manager, OperationBatchBookCovers, TargetSeries, "series", JobOptions{FallbackPage1: true, Force: true})
			// Force=true re-extracts cached local page-1 thumbnails (book-2) while STILL skipping
			// volumes that already have custom / Bangumi / external / imported covers (book-1) with zero unpack!
			if run.GeneratedCount != 1 || run.SkippedCount != 1 {
				t.Fatalf("forced page-one batch must still preserve book-1 metadata/custom cover: %+v", run)
			}
			assertBatchTableCount(t, store, "zip_indexes", 1)
			assertBatchTableCount(t, store, "book_thumbnails", 1)
			var book1Indexed int
			if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM zip_indexes WHERE book_id='book-1'`).Scan(&book1Indexed); err != nil || book1Indexed != 0 {
				t.Fatalf("forced page-one batch unexpectedly unpacked book-1: count=%d err=%v", book1Indexed, err)
			}
		})
	}
}

func TestBatchBookCoversCoverSourceBookAndSeriesThumbnailDualWrite(t *testing.T) {
	t.Run("cover_source_book_extracts_page1_without_force_and_skips_bangumi_batch", func(t *testing.T) {
		store, thumbs, manager, page := bookBatchFixture(t)
		ctx := t.Context()
		if _, err := store.DB().ExecContext(ctx, `INSERT INTO series_metadata(series_id,bgm_subject_id,updated_at) VALUES('series',40,'')`); err != nil {
			t.Fatal(err)
		}
		if _, err := store.DB().ExecContext(ctx,
			`INSERT INTO book_metadata(book_id,bgm_subject_id,ext_cover_url,cover_source) VALUES('book-1',41,'https://covers.example.test/ext.jpg','book')`,
		); err != nil {
			t.Fatal(err)
		}
		book1, err := store.BookByID(ctx, "book-1")
		if err != nil {
			t.Fatal(err)
		}
		// No Tier 1 custom cover + explicit cover_source='book' => HasBookMetadataCover returns false.
		if has, err := thumbs.HasBookMetadataCover(ctx, book1); err != nil || has {
			t.Fatalf("HasBookMetadataCover(cover_source='book') = (%v, %v), want (false, nil)", has, err)
		}

		// 1. Bangumi batch (!force) must respect cover_source='book' (and legacy alias 'archive') and skip book-1!
		var bgmFetchCalls atomic.Int32
		thumbs.SetTankobonMatcher(func(_ context.Context, _ database.Series, _ database.SeriesMetadata, _ []thumbnail.VolumeMatchBook, _ bool) ([]thumbnail.VolumeMatchResult, error) {
			return []thumbnail.VolumeMatchResult{
				{BookID: "book-1", SubjectID: 41, NSFWKnown: true},
				{BookID: "book-2", SubjectID: 42, NSFWKnown: true},
			}, nil
		})
		thumbs.SetBangumiCoverFetcher(func(context.Context, string, int64) ([]byte, error) {
			bgmFetchCalls.Add(1)
			return page, nil
		})
		bgmRun := startBookBatch(t, manager, OperationBatchBookCovers, TargetSeries, "series", JobOptions{FallbackPage1: false, Force: false})
		if bgmRun.GeneratedCount != 1 || bgmRun.SkippedCount != 1 || bgmFetchCalls.Load() != 1 {
			t.Fatalf("Bangumi batch with book-1 cover_source='book': run=%+v fetchCalls=%d, want generated=1 skipped=1 fetchCalls=1",
				bgmRun, bgmFetchCalls.Load())
		}
		// Also verify batchBookCover directly skips in-memory legacy alias cover_source='archive'.
		genArchive, errArchive := manager.batchBookCover(ctx, book1, database.BookMetadata{CoverSource: "archive"}, &thumbnail.VolumeMatchResult{BookID: "book-1", SubjectID: 41, NSFWKnown: true}, nil, JobOptions{Force: false})
		if genArchive || errArchive != nil || bgmFetchCalls.Load() != 1 {
			t.Fatalf("batchBookCover(cover_source='archive', !force) = (%v, %v) fetchCalls=%d, want (false, nil, 1)", genArchive, errArchive, bgmFetchCalls.Load())
		}

		// 2. Local page-1 extraction (!force) must extract book-1 (since cover_source='book' bypasses Tier 2)
		//    while skipping book-2 (which now has Bangumi binding with cover_source='auto')!
		pageRun := startBookBatch(t, manager, OperationBatchBookCovers, TargetSeries, "series", JobOptions{FallbackPage1: true, Force: false})
		if pageRun.GeneratedCount != 1 || pageRun.SkippedCount != 1 {
			t.Fatalf("FallbackPage1 batch with book-1 cover_source='book': run=%+v, want generated=1 skipped=1", pageRun)
		}
		if hasThumb1, err := thumbs.HasBookThumbnail(ctx, book1); err != nil || !hasThumb1 {
			t.Fatalf("expected book-1 thumbnail generated, got (%v, %v)", hasThumb1, err)
		}
		book2, err := store.BookByID(ctx, "book-2")
		if err != nil {
			t.Fatal(err)
		}
		if hasThumb2, err := thumbs.HasBookThumbnail(ctx, book2); err != nil || hasThumb2 {
			t.Fatalf("expected book-2 (with Bangumi cover) to stay without local thumbnail, got (%v, %v)", hasThumb2, err)
		}
	})

	t.Run("cover_source_book_with_custom_cover_still_protects_from_unpack", func(t *testing.T) {
		store, thumbs, manager, _ := bookBatchFixture(t)
		ctx := t.Context()
		if _, err := store.DB().ExecContext(ctx,
			`INSERT INTO book_metadata(book_id,custom_cover_url,cover_source) VALUES('book-1','https://covers.example.test/custom.jpg','book')`,
		); err != nil {
			t.Fatal(err)
		}
		book1, err := store.BookByID(ctx, "book-1")
		if err != nil {
			t.Fatal(err)
		}
		if has, err := thumbs.HasBookMetadataCover(ctx, book1); err != nil || !has {
			t.Fatalf("HasBookMetadataCover with Tier 1 custom cover + cover_source='book' = (%v, %v), want (true, nil)", has, err)
		}
		run := startBookBatch(t, manager, OperationBatchBookCovers, TargetSeries, "series", JobOptions{FallbackPage1: true, Force: true})
		if run.GeneratedCount != 1 || run.SkippedCount != 1 {
			t.Fatalf("forced batch with book-1 custom cover: %+v, want generated=1 skipped=1", run)
		}
		var book1Indexed int
		if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM zip_indexes WHERE book_id='book-1'`).Scan(&book1Indexed); err != nil || book1Indexed != 0 {
			t.Fatalf("book-1 with custom cover must not be unpacked even with cover_source='book' + Force=true: count=%d err=%v", book1Indexed, err)
		}
	})

	t.Run("series_thumbnail_maintenance_dual_writes_first_volume_book_thumbnail", func(t *testing.T) {
		store, thumbs, manager, _ := bookBatchFixture(t)
		ctx := t.Context()
		run, err := manager.StartSeriesThumbnail(ctx, "series", false)
		if err != nil {
			t.Fatal(err)
		}
		run = waitRun(t, manager, run.ID)
		if run.Status != "success" || run.GeneratedCount != 1 {
			t.Fatalf("StartSeriesThumbnail(force=false): %+v", run)
		}
		if valid, err := thumbs.HasValid(ctx, "series"); err != nil || !valid {
			t.Fatalf("expected series thumbnail valid, got (%v, %v)", valid, err)
		}
		book1, err := store.BookByID(ctx, "book-1")
		if err != nil {
			t.Fatal(err)
		}
		book2, err := store.BookByID(ctx, "book-2")
		if err != nil {
			t.Fatal(err)
		}
		if has1, err := thumbs.HasBookThumbnail(ctx, book1); err != nil || !has1 {
			t.Fatalf("expected volume 1 book_thumbnail dual-written, got (%v, %v)", has1, err)
		}
		if has2, err := thumbs.HasBookThumbnail(ctx, book2); err != nil || has2 {
			t.Fatalf("expected volume 2 book_thumbnail untouched, got (%v, %v)", has2, err)
		}
		assertBatchTableCount(t, store, "zip_indexes", 1)
	})
}

func TestBatchComicInfoSeriesAndLibraryResume(t *testing.T) {
	store, _, manager, _ := bookBatchFixture(t)
	run := startBookBatch(t, manager, OperationBatchComicInfo, TargetSeries, "series", JobOptions{})
	if run.TotalItems != 2 || run.GeneratedCount != 2 {
		t.Fatalf("series ComicInfo: %+v", run)
	}
	assertBatchTableCount(t, store, "zip_indexes", 0)
	assertBatchTableCount(t, store, "book_thumbnails", 0)
	run = startBookBatch(t, manager, OperationBatchComicInfo, TargetLibrary, "library", JobOptions{})
	if run.TotalItems != 2 || run.SkippedCount != 2 {
		t.Fatalf("library ComicInfo resume: %+v", run)
	}
	run = startBookBatch(t, manager, OperationBatchComicInfo, TargetLibrary, "library", JobOptions{ExtractPage1: true})
	if run.GeneratedCount != 2 {
		t.Fatalf("library ComicInfo and page thumbnails: %+v", run)
	}
	assertBatchTableCount(t, store, "book_thumbnails", 2)
	run = startBookBatch(t, manager, OperationBatchComicInfo, TargetLibrary, "library", JobOptions{Force: true, ExtractPage1: true})
	if run.GeneratedCount != 2 {
		t.Fatalf("library ComicInfo force: %+v", run)
	}
	assertBatchTableCount(t, store, "book_thumbnails", 2)
}

func TestBatchComicInfoExtractPage1SkipsExistingMetadataAndCustomCovers(t *testing.T) {
	const coverURL = "https://covers.example.test/volume.jpg"
	for _, tc := range []struct {
		name, metadata, kind, ref, source string
	}{
		{name: "custom cover", metadata: "custom_cover_url", ref: coverURL},
		{name: "Bangumi binding", metadata: "bgm_subject_id", ref: "41"},
		{name: "external candidate", kind: database.CoverKindHTTPURL, ref: coverURL, source: "external"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, _, manager, _ := bookBatchFixture(t)
			ctx := t.Context()
			// Populate ComicInfo first without page extraction so the second pass isolates ExtractPage1.
			preRun := startBookBatch(t, manager, OperationBatchComicInfo, TargetSeries, "series", JobOptions{})
			if preRun.GeneratedCount != 2 {
				t.Fatalf("pre-pass ComicInfo: %+v", preRun)
			}
			assertBatchTableCount(t, store, "zip_indexes", 0)
			assertBatchTableCount(t, store, "book_thumbnails", 0)

			if tc.metadata != "" {
				if _, err := store.DB().ExecContext(ctx,
					"INSERT INTO book_metadata(book_id,"+tc.metadata+") VALUES('book-1',?) ON CONFLICT(book_id) DO UPDATE SET "+tc.metadata+"=excluded."+tc.metadata,
					tc.ref,
				); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := store.UpsertBookCoverCandidates(ctx, []database.BookCoverCandidate{{
					BookID: "book-1", SourceID: tc.source, EntryID: "41", CoverKind: tc.kind, CoverRef: tc.ref, NSFWKnown: true,
				}}); err != nil {
					t.Fatal(err)
				}
			}

			run := startBookBatch(t, manager, OperationBatchComicInfo, TargetSeries, "series", JobOptions{ExtractPage1: true})
			if run.GeneratedCount != 1 || run.SkippedCount != 1 {
				t.Fatalf("ComicInfo ExtractPage1 with existing book-1 cover: %+v, want generated=1 skipped=1", run)
			}
			assertBatchTableCount(t, store, "zip_indexes", 1)
			assertBatchTableCount(t, store, "book_thumbnails", 1)
			var book1Indexed, book1Thumb int
			if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM zip_indexes WHERE book_id='book-1'`).Scan(&book1Indexed); err != nil || book1Indexed != 0 {
				t.Fatalf("book-1 with %s must not be unpacked: zip_indexes=%d err=%v", tc.name, book1Indexed, err)
			}
			if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM book_thumbnails WHERE book_id='book-1'`).Scan(&book1Thumb); err != nil || book1Thumb != 0 {
				t.Fatalf("book-1 with %s must not create book_thumbnail: count=%d err=%v", tc.name, book1Thumb, err)
			}
		})
	}

	t.Run("pdf_with_custom_cover_skips_page1_unpack", func(t *testing.T) {
		store, _, manager, _ := bookBatchFixture(t)
		ctx := t.Context()
		lib, err := store.LibraryBasic(ctx, "library")
		if err != nil {
			t.Fatal(err)
		}
		// Write invalid PDF bytes for book-1: if batchPageOne attempted to open it, batch would fail!
		invalidPDF := []byte("not-a-real-pdf-must-not-be-opened")
		if err := os.WriteFile(filepath.Join(lib.RootPath, "file-1"), invalidPDF, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := store.DB().ExecContext(ctx, `UPDATE books SET name='custom.pdf', size=? WHERE id='book-1'`, len(invalidPDF)); err != nil {
			t.Fatal(err)
		}
		if _, err := store.DB().ExecContext(ctx, `INSERT INTO book_metadata(book_id,custom_cover_url) VALUES('book-1',?)`, coverURL); err != nil {
			t.Fatal(err)
		}
		run := startBookBatch(t, manager, OperationBatchComicInfo, TargetSeries, "series", JobOptions{ExtractPage1: true})
		if run.Status != "success" || run.FailedCount != 0 || run.GeneratedCount != 1 || run.SkippedCount != 1 {
			t.Fatalf("PDF with custom cover + CBZ ExtractPage1: %+v", run)
		}
		assertBatchTableCount(t, store, "book_thumbnails", 1)
		var book1Thumb int
		if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM book_thumbnails WHERE book_id='book-1'`).Scan(&book1Thumb); err != nil || book1Thumb != 0 {
			t.Fatalf("PDF with custom cover unexpectedly generated thumbnail: count=%d err=%v", book1Thumb, err)
		}
	})
}

func TestCancelLibraryStopsActiveAndQueuedLibraryBatches(t *testing.T) {
	store, thumbs, manager, _ := bookBatchFixture(t)
	ctx := t.Context()
	if _, err := store.DB().Exec(`INSERT INTO series_metadata(series_id,bgm_subject_id,updated_at) VALUES('series',40,'')`); err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	thumbs.SetTankobonMatcher(func(ctx context.Context, _ database.Series, _ database.SeriesMetadata, _ []thumbnail.VolumeMatchBook, _ bool) ([]thumbnail.VolumeMatchResult, error) {
		close(started)
		<-ctx.Done()
		return nil, ctx.Err()
	})
	active, err := manager.StartJob(ctx, OperationBatchBookCovers, TargetLibrary, "library", JobOptions{})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("cover batch did not start")
	}
	queued, err := manager.Enqueue(ctx, OperationBatchComicInfo, TargetLibrary, "library", JobOptions{})
	if err != nil {
		t.Fatal(err)
	}
	manager.CancelLibrary(ctx, "library")
	for _, id := range []string{active.ID, queued.ID} {
		run := waitRun(t, manager, id)
		if run.Status != "canceled" || run.ProcessedItems != 0 {
			t.Fatalf("library batch did not cancel: %+v", run)
		}
	}
	assertBatchTableCount(t, store, "zip_indexes", 0)
}

func bookBatchFixture(t *testing.T) (*database.Store, *thumbnail.Service, *Manager, []byte) {
	t.Helper()
	dir := t.TempDir()
	store, err := database.Open(filepath.Join(dir, "catalog.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	insertMaintenanceCatalog(t, store)
	var page, raw bytes.Buffer
	if err := png.Encode(&page, image.NewRGBA(image.Rect(0, 0, 64, 80))); err != nil {
		t.Fatal(err)
	}
	writer := zip.NewWriter(&raw)
	for name, data := range map[string][]byte{
		"0001.png":          page.Bytes(),
		"sub/ComicInfo.xml": []byte("<ComicInfo><Title>Embedded title</Title></ComicInfo>"),
	} {
		entry, err := writer.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := entry.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"file-1", "file-2"} {
		if err := os.WriteFile(filepath.Join(dir, name), raw.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.DB().Exec(`UPDATE libraries SET provider_type='local',root_path=? WHERE id='library'`, dir); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().Exec(`UPDATE books SET size=?; UPDATE series SET books_count=2`, raw.Len()); err != nil {
		t.Fatal(err)
	}
	cm, err := cache.New(store, filepath.Join(dir, "cache"))
	if err != nil {
		t.Fatal(err)
	}
	logger := slog.Default()
	archives := archive.NewService(store, nil, cm, logger)
	archives.SetComicInfoParser(func(reader io.Reader) (database.BookScrapedMetadata, database.SeriesComicInfoBackfill, error) {
		meta, err := extmeta.ParseComicInfoXML(reader)
		if err != nil {
			return database.BookScrapedMetadata{}, database.SeriesComicInfoBackfill{}, err
		}
		return database.BookScrapedMetadata{Title: meta.Title}, database.SeriesComicInfoBackfill{}, nil
	})
	t.Cleanup(archives.Close)
	thumbs, err := thumbnail.New(store, filepath.Join(dir, "series"), logger)
	if err != nil {
		t.Fatal(err)
	}
	manager := New(store, archives, thumbs, logger)
	t.Cleanup(manager.Close)
	return store, thumbs, manager, page.Bytes()
}

func startBookBatch(t *testing.T, manager *Manager, op, target, id string, options JobOptions) Run {
	t.Helper()
	run, err := manager.StartJob(t.Context(), op, target, id, options)
	if err != nil {
		t.Fatal(err)
	}
	run = waitRun(t, manager, run.ID)
	if run.Status != "success" || run.ProcessedItems != 2 {
		t.Fatalf("batch failed: %+v", run)
	}
	key := op + ":" + target + ":" + id
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		manager.mu.Lock()
		pending := manager.queued[key] == run.ID
		manager.mu.Unlock()
		if !pending {
			return run
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("completed batch %s still holds its queue slot", run.ID)
	return Run{}
}

func assertBatchTableCount(t *testing.T, store *database.Store, table string, want int) {
	t.Helper()
	var got int
	if err := store.DB().QueryRow("SELECT count(*) FROM " + table).Scan(&got); err != nil || got != want {
		t.Fatalf("%s count=%d want=%d err=%v", table, got, want, err)
	}
}

func TestBookBatchUnknownTankobonKeepsConfirmedBinding(t *testing.T) {
	store, thumbs, manager, raw := bookBatchFixture(t)
	ctx := t.Context()
	if err := store.UpsertBookScrapedMetadata(ctx, "book-1", database.BookScrapedMetadata{
		BgmSubjectID: 41, MatchOrigin: "auto",
	}); err != nil {
		t.Fatal(err)
	}
	thumbs.SetPublicBangumiCoverFetcher(func(_ context.Context, _ string, id int64) ([]byte, error) {
		if id != 41 {
			t.Errorf("unknown subject passed to the unchecked public fetcher: %d", id)
		}
		return raw, nil
	})
	book, err := store.BookByID(ctx, "book-1")
	if err != nil {
		t.Fatal(err)
	}
	meta, _, err := store.BookMetadataByID(ctx, book.ID)
	if err != nil {
		t.Fatal(err)
	}
	unknown := thumbnail.VolumeMatchResult{BookID: book.ID, SubjectID: 42}
	if generated, err := manager.batchBookCover(ctx, book, meta, &unknown, nil, JobOptions{Force: true}); err != nil || !generated {
		t.Fatalf("existing binding unavailable: generated=%v err=%v", generated, err)
	}
	if saved, _, err := store.BookMetadataByID(ctx, book.ID); err != nil || saved.BgmSubjectID != 41 {
		t.Fatalf("confirmed binding was replaced: %+v err=%v", saved, err)
	}
}

func TestBatchComicInfoSkipsPage1OnIOError(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	store, err := database.Open(filepath.Join(dir, "batch_io_err.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	var reqCount atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reqCount.Add(1)
		http.Error(w, "missing", http.StatusNotFound)
	}))
	defer srv.Close()

	acct, err := store.UpsertWebDAVAccount(ctx, database.WebDAVAccountSecret{
		WebDAVAccount: database.WebDAVAccount{
			Name:          "TestWD",
			BaseURL:       srv.URL,
			RatePerSecond: 100,
		},
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO libraries(id,name,provider_type,webdav_account_id,root_cid,root_path,enabled,one_shot,created_at,updated_at)
VALUES('lib_wd','WD','webdav',?,'','/',1,0,?,?);
INSERT INTO series(id,library_id,cid,name,relative_path,one_shot,books_count,created_at,updated_at,seen_scan_id)
VALUES('ser_wd','lib_wd','S','S','S',0,1,?,?,'sc1');
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,number_sort,created_at,updated_at,seen_scan_id)
VALUES('book_wd','ser_wd','lib_wd','S/bad.cbz','S','bad.cbz',1024,'','',1,?,?,'sc1')`,
		acct.ID, now, now, now, now, now, now); err != nil {
		t.Fatal(err)
	}

	cm, err := cache.New(store, filepath.Join(dir, "cache"))
	if err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	archives := archive.NewService(store, nil, cm, logger)
	archives.SetComicInfoParser(func(reader io.Reader) (database.BookScrapedMetadata, database.SeriesComicInfoBackfill, error) {
		return database.BookScrapedMetadata{}, database.SeriesComicInfoBackfill{}, nil
	})
	t.Cleanup(archives.Close)
	thumbs, err := thumbnail.New(store, filepath.Join(dir, "thumbs"), logger)
	if err != nil {
		t.Fatal(err)
	}
	manager := New(store, archives, thumbs, logger)
	t.Cleanup(manager.Close)

	baseRun, err := manager.StartJob(ctx, OperationBatchComicInfo, TargetSeries, "ser_wd", JobOptions{ExtractPage1: false})
	if err != nil {
		t.Fatal(err)
	}
	baseRun = waitRun(t, manager, baseRun.ID)
	if baseRun.Status != "failed" || baseRun.FailedCount != 1 {
		t.Fatalf("unexpected baseline run result: %+v", baseRun)
	}
	baseline := reqCount.Swap(0)

	run, err := manager.StartJob(ctx, OperationBatchComicInfo, TargetSeries, "ser_wd", JobOptions{ExtractPage1: true})
	if err != nil {
		t.Fatal(err)
	}
	run = waitRun(t, manager, run.ID)
	if run.Status != "failed" || run.FailedCount != 1 || run.GeneratedCount != 0 {
		t.Fatalf("unexpected run result: %+v", run)
	}
	if got := reqCount.Load(); baseline == 0 || got != baseline {
		t.Fatalf("ExtractPage1 retried failed archive: baseline=%d withExtractPage1=%d", baseline, got)
	}
	assertBatchTableCount(t, store, "book_thumbnails", 0)
}

func TestBatchPDFPageOneCoversAndComicInfoAccounting(t *testing.T) {
	store, thumbs, manager, _ := bookBatchFixture(t)
	ctx := t.Context()
	lib, err := store.LibraryBasic(ctx, "library")
	if err != nil {
		t.Fatal(err)
	}
	for _, fixture := range []struct {
		id, file, name string
		data           []byte
	}{
		{"book-1", "file-1", "locked.pdf", pdffixture.Encrypted(t, "fixture password")},
		{"book-2", "file-2", "readable.pdf", pdffixture.Blank(1)},
	} {
		if err := os.WriteFile(filepath.Join(lib.RootPath, fixture.file), fixture.data, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := store.DB().ExecContext(ctx, "UPDATE books SET name=?,size=? WHERE id=?", fixture.name, len(fixture.data), fixture.id); err != nil {
			t.Fatal(err)
		}
	}
	run := startBookBatch(t, manager, OperationBatchComicInfo, TargetSeries, "series", JobOptions{})
	if run.Status != "success" || run.SkippedCount != 2 {
		t.Fatalf("metadata-only PDF ComicInfo: %+v", run)
	}
	assertBatchTableCount(t, store, "zip_indexes", 0)
	assertBatchTableCount(t, store, "book_thumbnails", 0)
	for _, tc := range []struct {
		operation string
		options   JobOptions
		generated int
		skipped   int
	}{
		{OperationBatchComicInfo, JobOptions{ExtractPage1: true}, 0, 2},
		{OperationBatchBookCovers, JobOptions{FallbackPage1: true, Force: true}, 1, 1},
	} {
		job, err := manager.StartJob(ctx, tc.operation, TargetSeries, "series", tc.options)
		if err != nil {
			t.Fatal(err)
		}
		// A cold PDFium compile can take minutes under the race detector.
		run := waitRunTimeout(t, manager, job.ID, 5*time.Minute)
		if run.Status != "success" || run.ProcessedItems != 2 || run.GeneratedCount != tc.generated ||
			run.SkippedCount != tc.skipped || run.FailedCount != 0 {
			t.Fatalf("%s counters: %+v", tc.operation, run)
		}
		for _, id := range []string{"book-1", "book-2"} {
			meta, found, err := store.BookMetadataByID(ctx, id)
			if err != nil || !found || meta.ComicInfoStatus != archive.ComicInfoSkippedUnsupported {
				t.Fatalf("%s ComicInfo status=%q found=%v err=%v", id, meta.ComicInfoStatus, found, err)
			}
			book, err := store.BookByID(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			if has, err := thumbs.HasBookThumbnail(ctx, book); err != nil || has != (id == "book-2") {
				t.Fatalf("%s thumbnail=%v err=%v", id, has, err)
			}
		}
	}
}

func TestBatchBookCoversIncludeMatchedAndLocalFirstPolicy(t *testing.T) {
	t.Run("includeMatched_allows_auto_matched_volumes_while_extractPage1_alone_respects_metadata_first", func(t *testing.T) {
		for _, tc := range []struct {
			name          string
			opts          JobOptions
			wantGenerated int
			wantSkipped   int
			wantBook1     bool
		}{
			{"fallbackPage1_plus_includeMatched", JobOptions{FallbackPage1: true, IncludeMatched: true}, 2, 0, true},
			{"extractPage1_plus_includeMatched", JobOptions{ExtractPage1: true, IncludeMatched: true}, 2, 0, true},
			{"extractPage1_only_skips_matched_under_metadata_first", JobOptions{ExtractPage1: true, IncludeMatched: false}, 1, 1, false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				store, thumbs, manager, _ := bookBatchFixture(t)
				ctx := t.Context()
				if _, err := store.DB().ExecContext(ctx,
					`INSERT INTO book_metadata(book_id,bgm_subject_id,ext_cover_url) VALUES('book-1',41,'https://covers.example.test/ext.jpg')`,
				); err != nil {
					t.Fatal(err)
				}
				var revBefore int64
				if err := store.DB().QueryRowContext(ctx, `SELECT catalog FROM shelf_revision WHERE id=1`).Scan(&revBefore); err != nil {
					t.Fatal(err)
				}
				run := startBookBatch(t, manager, OperationBatchBookCovers, TargetSeries, "series", tc.opts)
				if run.GeneratedCount != tc.wantGenerated || run.SkippedCount != tc.wantSkipped {
					t.Fatalf("%s run = %+v, want generated=%d skipped=%d", tc.name, run, tc.wantGenerated, tc.wantSkipped)
				}
				b1, err := store.BookByID(ctx, "book-1")
				if err != nil {
					t.Fatal(err)
				}
				if ok, err := thumbs.HasBookThumbnail(ctx, b1); err != nil || ok != tc.wantBook1 {
					t.Fatalf("%s book-1 thumbnail ok=%v want=%v err=%v", tc.name, ok, tc.wantBook1, err)
				}
				b2, err := store.BookByID(ctx, "book-2")
				if err != nil {
					t.Fatal(err)
				}
				if ok, err := thumbs.HasBookThumbnail(ctx, b2); err != nil || !ok {
					t.Fatalf("%s expected cached page-1 thumbnail for book-2: ok=%v err=%v", tc.name, ok, err)
				}
				var revAfter int64
				if err := store.DB().QueryRowContext(ctx, `SELECT catalog FROM shelf_revision WHERE id=1`).Scan(&revAfter); err != nil {
					t.Fatal(err)
				}
				if revAfter <= revBefore {
					t.Fatalf("%s did not bump shelf_revision.catalog: %d -> %d", tc.name, revBefore, revAfter)
				}
			})
		}
	})

	t.Run("tier1_custom_and_tier2_explicit_external_locks_never_unpack_even_with_includeMatched_extractPage1_force", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			insertSQL string
			cand      *database.BookCoverCandidate
		}{
			{
				name:      "tier1_custom_cover_path",
				insertSQL: `INSERT INTO book_metadata(book_id,custom_cover_path,cover_source) VALUES('book-1','custom-vol1.jpg','book')`,
			},
			{
				name:      "tier1_custom_cover_url",
				insertSQL: `INSERT INTO book_metadata(book_id,custom_cover_url,cover_source) VALUES('book-1','https://covers.example.test/custom.jpg','auto')`,
			},
			{
				name:      "tier2_locked_bangumi",
				insertSQL: `INSERT INTO book_metadata(book_id,bgm_subject_id,cover_source) VALUES('book-1',41,'bangumi')`,
			},
			{
				name:      "tier2_locked_ext",
				insertSQL: `INSERT INTO book_metadata(book_id,ext_cover_url,cover_source) VALUES('book-1','https://covers.example.test/ext.jpg','ext')`,
			},
			{
				name:      "tier2_locked_ext_candidate",
				insertSQL: `INSERT INTO book_metadata(book_id,cover_source) VALUES('book-1','ext')`,
				cand: &database.BookCoverCandidate{
					BookID: "book-1", SourceID: "ext-src", EntryID: "e1",
					CoverKind: database.CoverKindHTTPURL, CoverRef: "https://covers.example.test/ext-cand.jpg", NSFWKnown: true,
				},
			},
		} {
			for _, op := range []string{OperationBatchBookCovers, OperationBatchComicInfo} {
				t.Run(tc.name+"/"+op, func(t *testing.T) {
					store, _, manager, _ := bookBatchFixture(t)
					ctx := t.Context()
					// Even under local_first policy + IncludeMatched + ExtractPage1 + Force, Tier-1/Tier-2 MUST skip page-1 unpack!
					localPolicy := database.CoverPolicyLocalFirst
					if _, _, err := store.UpdatePhysicalLibraryWithCoverPolicy(ctx, "library", nil, nil, nil, nil, &localPolicy); err != nil {
						t.Fatal(err)
					}
					if op == OperationBatchComicInfo {
						// Pre-extract ComicInfo without page-1 so the second pass isolates ExtractPage1 page-1 protection.
						pre := startBookBatch(t, manager, OperationBatchComicInfo, TargetSeries, "series", JobOptions{})
						if pre.GeneratedCount != 2 {
							t.Fatalf("pre-pass ComicInfo: %+v", pre)
						}
						assertBatchTableCount(t, store, "zip_indexes", 0)
						assertBatchTableCount(t, store, "book_thumbnails", 0)
						if _, err := store.DB().ExecContext(ctx, `DELETE FROM book_metadata WHERE book_id='book-1'`); err != nil {
							t.Fatal(err)
						}
					}
					if _, err := store.DB().ExecContext(ctx, tc.insertSQL); err != nil {
						t.Fatal(err)
					}
					if tc.cand != nil {
						if err := store.UpsertBookCoverCandidates(ctx, []database.BookCoverCandidate{*tc.cand}); err != nil {
							t.Fatal(err)
						}
					}
					opts := JobOptions{FallbackPage1: true, ExtractPage1: true, IncludeMatched: true, Force: true}
					if op == OperationBatchComicInfo {
						opts = JobOptions{ExtractPage1: true, IncludeMatched: true, Force: false}
					}
					run := startBookBatch(t, manager, op, TargetSeries, "series", opts)
					if run.FailedCount != 0 {
						t.Fatalf("%s/%s failed: %+v", tc.name, op, run)
					}
					// book-1 MUST have 0 zip_indexes and 0 book_thumbnails (zero page-1 unpack!).
					var book1Indexed, book1Thumb, book2Thumb int
					if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM zip_indexes WHERE book_id='book-1'`).Scan(&book1Indexed); err != nil || book1Indexed != 0 {
						t.Fatalf("%s/%s unexpectedly unpacked book-1: zip_indexes=%d err=%v", tc.name, op, book1Indexed, err)
					}
					if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM book_thumbnails WHERE book_id='book-1'`).Scan(&book1Thumb); err != nil || book1Thumb != 0 {
						t.Fatalf("%s/%s unexpectedly created book_thumbnail for book-1: count=%d err=%v", tc.name, op, book1Thumb, err)
					}
					if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM book_thumbnails WHERE book_id='book-2'`).Scan(&book2Thumb); err != nil || book2Thumb != 1 {
						t.Fatalf("%s/%s expected book-2 thumbnail generated: count=%d err=%v", tc.name, op, book2Thumb, err)
					}
				})
			}
		}
	})

	t.Run("local_first_fallbackPage1_extracts_matched_auto_books_and_protects_custom_and_explicit_bangumi", func(t *testing.T) {
		store, thumbs, manager, _ := bookBatchFixture(t)
		ctx := t.Context()
		localPolicy := database.CoverPolicyLocalFirst
		if _, _, err := store.UpdatePhysicalLibraryWithCoverPolicy(ctx, "library", nil, nil, nil, nil, &localPolicy); err != nil {
			t.Fatal(err)
		}
		// book-1 has matched Bangumi cover with cover_source='auto' -> MUST be extracted under local_first!
		// book-2 has Tier-1 custom cover -> MUST remain protected and skipped!
		if _, err := store.DB().ExecContext(ctx, `
INSERT INTO book_metadata(book_id,bgm_subject_id,cover_source) VALUES('book-1',41,'auto');
INSERT INTO book_metadata(book_id,custom_cover_url,cover_source) VALUES('book-2','https://covers.example.test/custom.jpg','auto');`); err != nil {
			t.Fatal(err)
		}
		var bgmPNG bytes.Buffer
		if err := png.Encode(&bgmPNG, image.NewRGBA(image.Rect(0, 0, 29, 39))); err != nil {
			t.Fatal(err)
		}
		thumbs.SetPublicBangumiCoverFetcher(func(context.Context, string, int64) ([]byte, error) { return bgmPNG.Bytes(), nil })
		thumbs.SetBangumiCoverFetcher(func(context.Context, string, int64) ([]byte, error) { return bgmPNG.Bytes(), nil })

		// Before extraction, local_first falls back to Bangumi (29x39) for book-1.
		before, ok, err := thumbs.GetBookCover(ctx, "book-1")
		if err != nil || !ok {
			t.Fatalf("GetBookCover before extraction: ok=%v err=%v", ok, err)
		}
		if cfg, _, err := image.DecodeConfig(bytes.NewReader(before.Bytes)); err != nil || cfg.Width != 29 || cfg.Height != 39 {
			t.Fatalf("before extraction size=%dx%d err=%v, want 29x39", cfg.Width, cfg.Height, err)
		}

		run := startBookBatch(t, manager, OperationBatchBookCovers, TargetSeries, "series", JobOptions{FallbackPage1: true})
		if run.GeneratedCount != 1 || run.SkippedCount != 1 {
			t.Fatalf("local_first FallbackPage1 run = %+v, want generated=1 skipped=1", run)
		}
		// After extraction, book-1 immediately serves local page-1 (64x80 from fixture)!
		after, ok, err := thumbs.GetBookCover(ctx, "book-1")
		if err != nil || !ok {
			t.Fatalf("GetBookCover after extraction: ok=%v err=%v", ok, err)
		}
		if cfg, _, err := image.DecodeConfig(bytes.NewReader(after.Bytes)); err != nil || cfg.Width != 64 || cfg.Height != 80 {
			t.Fatalf("after extraction size=%dx%d err=%v, want 64x80 (local page-1)", cfg.Width, cfg.Height, err)
		}
		var book2Indexed int
		if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM zip_indexes WHERE book_id='book-2'`).Scan(&book2Indexed); err != nil || book2Indexed != 0 {
			t.Fatalf("book-2 with custom cover was unexpectedly unpacked: %d (err=%v)", book2Indexed, err)
		}
	})
}

func TestBatchMaintenanceSkipsRemoteMountAndVirtualUnionBooks(t *testing.T) {
	store, _, manager, _ := bookBatchFixture(t)
	ctx := t.Context()

	maAcct, err := store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name: "MA", Kind: database.RemoteAccountKindMangaAlpha, BaseURL: "https://ma.example.invalid",
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	suwAcct, err := store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name: "Suw", Kind: database.RemoteAccountKindSuwayomi, BaseURL: "http://suw.example.invalid",
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, lib := range []database.Library{
		{ID: "lib_rma", Name: "RemoteMA", ProviderType: database.ProviderRemoteMA, RemoteAccountID: maAcct.ID, RemoteTargetID: "L1", RootCID: "remotema:" + maAcct.ID + ":L1", Enabled: true},
		{ID: "lib_suw", Name: "Suwayomi", ProviderType: database.ProviderSuwayomi, RemoteAccountID: suwAcct.ID, RemoteTargetID: "all", RootCID: "suwayomi:" + suwAcct.ID + ":all", Enabled: true},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, stmt := range []string{
		`INSERT INTO series(id,short_id,library_id,cid,name,relative_path,one_shot,books_count,created_at,updated_at,seen_scan_id) VALUES
		 ('ser_rma','SERRMA0000101','lib_rma','c1','Series','RemoteMA/Series',0,1,'` + now + `','` + now + `','s1'),
		 ('ser_suw','SERSUW0000101','lib_suw','c1','SuwOnly','Suwayomi/SuwOnly',0,1,'` + now + `','` + now + `','s1')`,
		`INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,number_sort,created_at,updated_at,seen_scan_id) VALUES
		 ('bk_rma_virt','BKRMAV0000101','ser_rma','lib_rma','rma:virt','c1','VirtualOnly.cbz',0,'','',3,'` + now + `','` + now + `','s1'),
		 ('bk_suw_ch1','BKSUWC0000101','ser_suw','lib_suw','suwayomi:ch:1','c1','Ch01.cbz',0,'','',1,'` + now + `','` + now + `','s1')`,
	} {
		if _, err := store.DB().ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}

	// 1. batchLibrary / StartJob(TargetLibrary) MUST reject remote_ma, suwayomi, and remote-only union libraries.
	for _, libID := range []string{"lib_rma", "lib_suw"} {
		for _, op := range []string{OperationBatchBookCovers, OperationBatchComicInfo} {
			if _, err := manager.StartJob(ctx, op, TargetLibrary, libID, JobOptions{FallbackPage1: true}); !errors.Is(err, sql.ErrNoRows) {
				t.Fatalf("StartJob(%s, %s) = %v, want sql.ErrNoRows", op, libID, err)
			}
		}
	}
	remoteOnlyUnion, _, err := store.CreateUnionLibrary(ctx, "RemoteOnlyUnion", true, []string{"lib_suw"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := manager.StartJob(ctx, OperationBatchBookCovers, TargetLibrary, remoteOnlyUnion.ID, JobOptions{FallbackPage1: true}); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("StartJob(remote-only union) = %v, want sql.ErrNoRows", err)
	}

	// 2. Direct batchPageOne / batchBookComicInfo on standalone remote_ma book cleanly skips with zero error.
	rmaBook, err := store.BookByID(ctx, "bk_rma_virt")
	if err != nil {
		t.Fatal(err)
	}
	if gen, err := manager.batchPageOne(ctx, rmaBook, true); err != nil || gen {
		t.Fatalf("batchPageOne(remote_ma) = (%v,%v), want (false,nil)", gen, err)
	}
	if parsed, coverGen, err := manager.batchBookComicInfo(ctx, rmaBook, JobOptions{ExtractPage1: true, Force: true}); err != nil || parsed || coverGen {
		t.Fatalf("batchBookComicInfo(remote_ma) = (%v,%v,%v), want (false,false,nil)", parsed, coverGen, err)
	}

	// 3. Mixed union [lib_rma (#1), library (local #2)]:
	//    - VirtualOnly.cbz (only in lib_rma) is skipped with 0 errors
	//    - book-1 & book-2 (physical in local) succeed for BOTH batchPageOne and batchBookComicInfo!
	mixedUnion, _, err := store.CreateUnionLibrary(ctx, "MixedBatchUnion", true, []string{"lib_rma", "library"})
	if err != nil {
		t.Fatalf("CreateUnionLibrary(mixed): %v", err)
	}
	covStarted, err := manager.StartJob(ctx, OperationBatchBookCovers, TargetLibrary, mixedUnion.ID, JobOptions{FallbackPage1: true})
	if err != nil {
		t.Fatalf("StartJob(mixed covers): %v", err)
	}
	covRun := waitRun(t, manager, covStarted.ID)
	if covRun.Status != "success" || covRun.ProcessedItems != 3 || covRun.FailedCount != 0 || covRun.GeneratedCount != 2 || covRun.SkippedCount != 1 {
		t.Fatalf("mixed union page-1 batch = %+v, want status=success processed=3 generated=2 skipped=1 failed=0", covRun)
	}
	ciStarted, err := manager.StartJob(ctx, OperationBatchComicInfo, TargetLibrary, mixedUnion.ID, JobOptions{ExtractPage1: true})
	if err != nil {
		t.Fatalf("StartJob(mixed comicinfo): %v", err)
	}
	ciRun := waitRun(t, manager, ciStarted.ID)
	if ciRun.Status != "success" || ciRun.ProcessedItems != 3 || ciRun.FailedCount != 0 || ciRun.GeneratedCount != 2 || ciRun.SkippedCount != 1 {
		t.Fatalf("mixed union ComicInfo batch = %+v, want status=success processed=3 generated=2 skipped=1 failed=0", ciRun)
	}
}
