package database

import (
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"
)

func TestRetainedRestoreEnforcesBookToSeriesNSFWInvariant(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := openR1AStore(t)

	if err := store.UpsertLibrary(ctx, Library{ID: "lib-src", Name: "Src", RootCID: "r-src", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	seedRetainedTestSeries(t, store, "lib-src", "s-old-nsfw", "AdultBookSeries", "b-old-nsfw", "vol01.cbz", 1024)
	r1aExec(t, store, `
INSERT INTO book_metadata(book_id,title,title_lock,bgm_subject_id,bgm_is_nsfw,match_origin,updated_at)
VALUES('b-old-nsfw','Adult Vol 1',1,99001,1,'manual','2026-04-01T10:00:00Z')`)

	seedRetainedTestSeries(t, store, "lib-src", "s-old-safelock", "SafeLockedSeries", "b-old-safelock", "safe01.cbz", 1024)
	r1aExec(t, store, `
INSERT INTO series_metadata(series_id,title,title_lock,is_nsfw,nsfw_lock,match_origin,updated_at)
VALUES('s-old-safelock','Safe Locked Title',1,0,1,'manual','2026-04-01T10:00:00Z')`)

	if err := store.DeleteLibrary(ctx, "lib-src"); err != nil {
		t.Fatalf("DeleteLibrary: %v", err)
	}

	if err := store.UpsertLibrary(ctx, Library{ID: "lib-dst", Name: "Dst", RootCID: "r-dst", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	// 1. Restore NSFW book into a brand-new series with NO series_metadata row -> must promote parent to is_nsfw=1.
	seedRetainedTestSeries(t, store, "lib-dst", "s-dst-blank", "BlankTarget", "b-dst-blank", "blank01.cbz", 1024)
	var bookRecID string
	if err := store.DB().QueryRowContext(ctx,
		`SELECT id FROM retained_user_records WHERE record_kind='book' AND orig_file_name='vol01.cbz'`).Scan(&bookRecID); err != nil {
		t.Fatalf("query retained book: %v", err)
	}
	if _, err := store.RestoreRetainedRecord(ctx, bookRecID, "b-dst-blank"); err != nil {
		t.Fatalf("RestoreRetainedRecord(book -> blank series): %v", err)
	}
	var parentNSFW int
	if err := store.DB().QueryRowContext(ctx, `SELECT is_nsfw FROM series_metadata WHERE series_id='s-dst-blank'`).Scan(&parentNSFW); err != nil || parentNSFW != 1 {
		t.Fatalf("parent series_metadata.is_nsfw = %d (err=%v), want 1", parentNSFW, err)
	}
	childCtx := WithUserScope(ctx, UserScope{UserID: "child", AllLibraries: true, AllowNSFW: false, ShowNSFW: false})
	if _, err := store.BookByID(childCtx, "b-dst-blank"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("child user saw restored R18 book: err=%v, want sql.ErrNoRows", err)
	}
	if books, total, err := store.BooksPage(childCtx, BookQuery{SeriesID: "s-dst-blank", Size: 20}); err != nil || total != 0 || len(books) != 0 {
		t.Fatalf("child user BooksPage = (%d, total=%d, err=%v), want empty", len(books), total, err)
	}

	// 2. Restore NSFW book into a parent explicitly locked safe (nsfw_lock=1, is_nsfw=0) -> must fail closed!
	seedRetainedTestSeries(t, store, "lib-dst", "s-dst-locked", "LockedSafeTarget", "b-dst-locked", "locked01.cbz", 1024)
	r1aExec(t, store, `
INSERT INTO series_metadata(series_id,title,is_nsfw,nsfw_lock,match_origin,updated_at)
VALUES('s-dst-locked','LockedSafeTarget',0,1,'manual','2026-04-02T10:00:00Z')`)
	// Seed a second retained NSFW book record by deleting a temp library.
	if err := store.UpsertLibrary(ctx, Library{ID: "lib-src2", Name: "Src2", RootCID: "r-src2", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	seedRetainedTestSeries(t, store, "lib-src2", "s-old-nsfw2", "AdultBookSeries2", "b-old-nsfw2", "vol02.cbz", 1024)
	r1aExec(t, store, `
INSERT INTO book_metadata(book_id,title,title_lock,bgm_subject_id,bgm_is_nsfw,match_origin,updated_at)
VALUES('b-old-nsfw2','Adult Vol 2',1,99002,1,'manual','2026-04-01T10:00:00Z')`)
	if err := store.DeleteLibrary(ctx, "lib-src2"); err != nil {
		t.Fatal(err)
	}
	var bookRec2ID string
	if err := store.DB().QueryRowContext(ctx,
		`SELECT id FROM retained_user_records WHERE record_kind='book' AND orig_file_name='vol02.cbz'`).Scan(&bookRec2ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.RestoreRetainedRecord(ctx, bookRec2ID, "b-dst-locked"); !errors.Is(err, ErrBookBangumiNSFWConflict) {
		t.Fatalf("RestoreRetainedRecord(NSFW book -> locked safe parent) err = %v, want ErrBookBangumiNSFWConflict", err)
	}
	if bm, found, err := store.BookMetadataByID(ctx, "b-dst-locked"); err != nil || (found && bm.BgmIsNSFW) {
		t.Fatalf("failed restore mutated target book_metadata: found=%v bm=%+v err=%v", found, bm, err)
	}

	// 3. Restore safe-locked series snapshot (nsfw_lock=1, is_nsfw=0) onto a series that already
	//    contains a bgm_is_nsfw=1 volume -> must fail closed and preserve parent is_nsfw=1!
	var seriesSafeRecID string
	if err := store.DB().QueryRowContext(ctx,
		`SELECT id FROM retained_user_records WHERE record_kind='series' AND orig_name='SafeLockedSeries'`).Scan(&seriesSafeRecID); err != nil {
		t.Fatalf("query retained safe series: %v", err)
	}
	if _, err := store.RestoreRetainedRecord(ctx, seriesSafeRecID, "s-dst-blank"); !errors.Is(err, ErrBookBangumiNSFWConflict) {
		t.Fatalf("RestoreRetainedRecord(safe-locked series -> series with R18 book) err = %v, want ErrBookBangumiNSFWConflict", err)
	}
	if err := store.DB().QueryRowContext(ctx, `SELECT is_nsfw FROM series_metadata WHERE series_id='s-dst-blank'`).Scan(&parentNSFW); err != nil || parentNSFW != 1 {
		t.Fatalf("parent series_metadata.is_nsfw after rejected safe restore = %d (err=%v), want 1", parentNSFW, err)
	}
}

func TestGalleryTitleRowsHonorsGlobalDefaultMetadataChain(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "gallery-default-chain.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	if err := store.UpsertLibrary(ctx, Library{ID: "lib1", Name: "L1", RootCID: "l1", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	r1aExec(t, store, `
INSERT INTO metadata_repos(id,name,url,schema_version,enabled,created_at,updated_at)
VALUES('repo1','Repo','https://example.invalid/repo.json','mangaalpha-repo-v1',1,'now','now');
INSERT INTO metadata_sources(id,repo_id,source_key,kind,schema_type,name,enabled,ready,created_at,updated_at)
VALUES('gallery','repo1','gallery','metadata_source','gallery_v1','Gallery',1,1,'now','now'),
      ('other_ext','repo1','other','metadata_source','gallery_v1','OtherExt',1,1,'now','now');
INSERT INTO series(id,library_id,cid,name,relative_path,created_at,updated_at,seen_scan_id)
VALUES('s1','lib1','s1','SeriesOne','SeriesOne','now','now','scan');
INSERT INTO series_metadata(series_id,title,bgm_subject_id,ext_source_id,ext_entry_id,updated_at)
VALUES('s1','Orig',12345,'gallery','g1','now');
INSERT INTO series_source_bindings(series_id,source_id,entry_id,updated_at)
VALUES('s1','gallery','g1','now'),
      ('s1','other_ext','o1','now');
`)

	// 1. Default chain unset -> built-in bangumi outranks gallery (HigherMatch == true).
	rows, err := store.ListGalleryTitleRows(ctx, "gallery", "")
	if err != nil || len(rows) != 1 || !rows[0].HigherMatch {
		t.Fatalf("unset default chain: rows=%+v err=%v, want HigherMatch=true", rows, err)
	}

	// 2. Default chain ranks gallery ahead of bangumi -> HigherMatch MUST be false!
	if err := store.SetDefaultMetadataChain(ctx, []string{"gallery", "bangumi"}); err != nil {
		t.Fatal(err)
	}
	rows, err = store.ListGalleryTitleRows(ctx, "gallery", "")
	if err != nil || len(rows) != 1 || rows[0].HigherMatch {
		t.Fatalf("gallery-first default chain: rows=%+v err=%v, want HigherMatch=false", rows, err)
	}

	// 3. Default chain ranks other_ext ahead of gallery -> bound other_ext makes HigherMatch true!
	if err := store.SetDefaultMetadataChain(ctx, []string{"other_ext", "gallery", "bangumi"}); err != nil {
		t.Fatal(err)
	}
	rows, err = store.ListGalleryTitleRows(ctx, "gallery", "")
	if err != nil || len(rows) != 1 || !rows[0].HigherMatch {
		t.Fatalf("other_ext-first default chain: rows=%+v err=%v, want HigherMatch=true", rows, err)
	}
}

func TestUpsertLibraryWithCryptSecretAtomicRollback(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "atomic-crypt-lib.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	// 1. Unsupported provider (union) with crypt secret MUST roll back atomically leaving 0 rows.
	err = store.UpsertLibraryWithCryptSecret(ctx, Library{
		ID:           "lib-bad-crypt",
		Name:         "BadCryptUnion",
		ProviderType: ProviderUnion,
		RootCID:      "union:bad",
		Enabled:      true,
	}, &LibraryCryptSecret{
		Enabled:  true,
		Password: "obscured-password",
	})
	if !errors.Is(err, ErrCryptUnsupportedProvider) {
		t.Fatalf("UpsertLibraryWithCryptSecret(union) err = %v, want ErrCryptUnsupportedProvider", err)
	}
	var count int
	if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM libraries WHERE id='lib-bad-crypt'`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("half-created library leaked after crypt failure: count=%d err=%v", count, err)
	}

	// 2. Valid local library with crypt secret commits atomically with watch_enabled forced off.
	err = store.UpsertLibraryWithCryptSecret(ctx, Library{
		ID:           "lib-good-crypt",
		Name:         "GoodCryptLocal",
		ProviderType: ProviderLocal,
		RootCID:      "local:/crypt",
		RootPath:     "/crypt",
		Enabled:      true,
		WatchEnabled: true,
	}, &LibraryCryptSecret{
		Enabled:                 true,
		Password:                "obscured-pw",
		FilenameEncryption:      "standard",
		DirectoryNameEncryption: true,
		FilenameEncoding:        "base32",
		EncryptedSuffix:         ".bin",
	})
	if err != nil {
		t.Fatalf("UpsertLibraryWithCryptSecret(local): %v", err)
	}
	lib, err := store.LibraryBasic(ctx, "lib-good-crypt")
	if err != nil || !lib.CryptEnabled || lib.WatchEnabled {
		t.Fatalf("loaded library = %+v (err=%v), want CryptEnabled=true WatchEnabled=false", lib, err)
	}
	sec, err := store.LibraryCryptSecret(ctx, "lib-good-crypt")
	if err != nil || !sec.Enabled || sec.Password != "obscured-pw" {
		t.Fatalf("loaded crypt secret = %+v (err=%v)", sec, err)
	}
}

func TestOptionalCacheWritesBoundedBusyTimeoutAcrossStoreWriters(t *testing.T) {
	ctx := t.Context()
	dbPath := filepath.Join(t.TempDir(), "optional-bounded.db")
	store, err := OpenTestStore(t, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	if err := store.UpsertLibrary(ctx, Library{ID: "l1", Name: "L1", RootCID: "l1", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	seedRetainedTestSeries(t, store, "l1", "s1", "S1", "b1", "v1.cbz", 1024)
	_ = store.DrainSearchFTSDirty(ctx)

	// Confirm pool runs with the real 30,000ms busy_timeout (NOT 0).
	var defaultBusy int64
	if err := store.DB().QueryRowContext(ctx, "PRAGMA busy_timeout").Scan(&defaultBusy); err != nil || defaultBusy < 5000 {
		t.Fatalf("expected production busy_timeout >= 5000ms, got %d (err=%v)", defaultBusy, err)
	}

	// Acquire an external exclusive WAL write lock.
	locker, err := sql.Open("sqlite", SQLiteFileURI(dbPath, "_txlock=immediate&_pragma=busy_timeout(5000)"))
	if err != nil {
		t.Fatal(err)
	}
	defer locker.Close()
	lockTx, err := locker.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lockTx.Rollback() }()

	// Caller context intentionally has NO deadline — only WithOptionalCacheWrites.
	optCtx := WithOptionalCacheWrites(ctx, slog.New(slog.NewTextHandler(io.Discard, nil)))
	book := Book{ID: "b1", SeriesID: "s1", LibraryID: "l1", ParentCID: "s1"}

	checkBounded := func(name string, fn func() error) {
		t.Helper()
		start := time.Now()
		err := fn()
		elapsed := time.Since(start)
		if !IsBusyError(err) {
			t.Fatalf("%s under write lock returned err=%v, want IsBusyError=true", name, err)
		}
		if elapsed > 2*time.Second {
			t.Fatalf("%s stalled for %v (>2s) instead of bounding busy_timeout", name, elapsed)
		}
	}

	checkBounded("RecordArchiveIndexBuild", func() error {
		return store.RecordArchiveIndexBuild(optCtx, "b1", "v1", "[]", 5, time.Millisecond)
	})
	checkBounded("RecordEPUBArchiveIndexBuild", func() error {
		_, err := store.RecordEPUBArchiveIndexBuild(optCtx, "b1", "v1", "[]", 5, time.Millisecond, EPUBModeAuto)
		return err
	})
	checkBounded("RecordBookEPUBState", func() error {
		return store.RecordBookEPUBState(optCtx, "b1", "v1", EPUBLayoutComic, "rtl", EPUBModeAuto)
	})
	checkBounded("SaveArchivePasswordBinding", func() error {
		return store.SaveArchivePasswordBinding(optCtx, book, "secret-pw")
	})
	checkBounded("UpsertDownloadURLCache", func() error {
		return store.UpsertDownloadURLCache(optCtx, "k1", "pc1", "uah1", "https://example.invalid/f", "ua", "2099-01-01T00:00:00Z", "2026-01-01T00:00:00Z")
	})
	checkBounded("DeleteDownloadURLCache", func() error {
		return store.DeleteDownloadURLCache(optCtx, "k1", "")
	})

	if err := lockTx.Rollback(); err != nil {
		t.Fatal(err)
	}

	// Verify pool connection restored its original busy_timeout (no poisoned 0ms/250ms conn in pool).
	var restoredBusy int64
	if err := store.DB().QueryRowContext(ctx, "PRAGMA busy_timeout").Scan(&restoredBusy); err != nil || restoredBusy != defaultBusy {
		t.Fatalf("PRAGMA busy_timeout after bounded optional writes = %d, want %d (err=%v)", restoredBusy, defaultBusy, err)
	}
}

// [A-P1-2] Single storage-layer NSFW invariant across ALL sister write paths:
// never produce sm.is_nsfw=0 while any child book carries bm.bgm_is_nsfw=1.
func TestSeriesNSFWInvariantAcrossAllSisterWritePaths(t *testing.T) {
	t.Parallel()
	ctx := t.Context()

	assertNoNSFWLeak := func(t *testing.T, store *Store) {
		t.Helper()
		var leakCount int
		if err := store.DB().QueryRowContext(ctx, `
SELECT count(*) FROM books b
JOIN book_metadata bm ON bm.book_id=b.id
JOIN series_metadata sm ON sm.series_id=b.series_id
WHERE bm.bgm_is_nsfw=1 AND sm.is_nsfw=0`).Scan(&leakCount); err != nil {
			t.Fatalf("leak invariant query: %v", err)
		}
		if leakCount != 0 {
			t.Fatalf("NSFW invariant violated: found %d book(s) with bm.bgm_is_nsfw=1 under sm.is_nsfw=0", leakCount)
		}
	}

	t.Run("prevSubjectID=0 scrape safe demotes automatic R18 book and preserves manual R18 book", func(t *testing.T) {
		store := openR1AStore(t)
		r1aLibrary(t, store, "lib-scrape", true)

		// 1. Automatic R18 book under unbound series (prevSubjectID == 0) -> scrape safe subject demotes book cleanly.
		seedV33Book(t, store, "lib-scrape", "s-auto", "b-auto")
		r1aExec(t, store, `
INSERT INTO series_metadata(series_id,title,is_nsfw,updated_at) VALUES('s-auto','Auto',1,'2026-04-01T00:00:00Z');
INSERT INTO book_metadata(book_id,bgm_subject_id,bgm_is_nsfw,match_origin,updated_at) VALUES('b-auto',501,1,'auto','2026-04-01T00:00:00Z');`)
		sAuto, err := store.SeriesByIDAny(ctx, "s-auto", false)
		if err != nil {
			t.Fatal(err)
		}
		metaAuto, err := store.ApplyScrapedMetadata(ctx, sAuto, ScrapedMetadata{SubjectID: 200, Title: "Safe Series", IsNSFW: false, MatchOrigin: "auto"})
		if err != nil {
			t.Fatalf("ApplyScrapedMetadata(auto): %v", err)
		}
		if metaAuto.IsNSFW {
			t.Fatalf("expected automatic R18 book demoted and series safe, got %+v", metaAuto)
		}
		bmAuto, _, err := store.BookMetadataByID(ctx, "b-auto")
		if err != nil || bmAuto.BgmIsNSFW || bmAuto.BgmSubjectID != 0 {
			t.Fatalf("automatic R18 book was not demoted: %+v err=%v", bmAuto, err)
		}
		assertNoNSFWLeak(t, store)

		// 2. Book protected via book_source_bindings(match_origin='manual') while book_metadata.match_origin='auto'
		//    under prevSubjectID == 0 -> safe scrape MUST keep series is_nsfw=1 (no leak!).
		seedV33Book(t, store, "lib-scrape", "s-bound", "b-bound")
		r1aExec(t, store, `
INSERT INTO series_metadata(series_id,title,is_nsfw,updated_at) VALUES('s-bound','Bound',1,'2026-04-01T00:00:00Z');
INSERT INTO book_metadata(book_id,bgm_subject_id,bgm_is_nsfw,match_origin,updated_at) VALUES('b-bound',502,1,'auto','2026-04-01T00:00:00Z');
INSERT INTO book_source_bindings(book_id,source_id,entry_id,match_origin,updated_at) VALUES('b-bound','bangumi','502','manual','2026-04-01T00:00:00Z');`)
		sBound, err := store.SeriesByIDAny(ctx, "s-bound", false)
		if err != nil {
			t.Fatal(err)
		}
		metaBound, err := store.ApplyScrapedMetadata(ctx, sBound, ScrapedMetadata{SubjectID: 201, Title: "Safe Bound", IsNSFW: false, MatchOrigin: "auto"})
		if err != nil {
			t.Fatalf("ApplyScrapedMetadata(binding-protected): %v", err)
		}
		if !metaBound.IsNSFW {
			t.Fatalf("expected binding-protected R18 book to keep series is_nsfw=1, got %+v", metaBound)
		}
		assertNoNSFWLeak(t, store)
	})

	t.Run("ClearSeriesExternalBindingWithCoverRefs enforces invariant for automatic and manual R18 books", func(t *testing.T) {
		store := openR1AStore(t)
		r1aLibrary(t, store, "lib-ext", true)

		// 1. Automatic R18 book under external-only series -> clearing external binding demotes book cleanly.
		seedV33Book(t, store, "lib-ext", "s-ext-auto", "b-ext-auto")
		r1aExec(t, store, `
INSERT INTO series_metadata(series_id,ext_source_id,ext_entry_id,title,is_nsfw,updated_at)
VALUES('s-ext-auto','gallery','g-1','ExtAuto',1,'2026-04-01T00:00:00Z');
INSERT INTO book_metadata(book_id,bgm_subject_id,bgm_is_nsfw,match_origin,updated_at)
VALUES('b-ext-auto',601,1,'auto','2026-04-01T00:00:00Z');`)
		sExtAuto, err := store.SeriesByIDAny(ctx, "s-ext-auto", false)
		if err != nil {
			t.Fatal(err)
		}
		metaExtAuto, _, err := store.ClearSeriesExternalBindingWithCoverRefs(ctx, sExtAuto)
		if err != nil || metaExtAuto.IsNSFW {
			t.Fatalf("ClearSeriesExternalBindingWithCoverRefs(auto) = (%+v, err=%v), want IsNSFW=false", metaExtAuto, err)
		}
		bmExtAuto, _, err := store.BookMetadataByID(ctx, "b-ext-auto")
		if err != nil || bmExtAuto.BgmIsNSFW {
			t.Fatalf("automatic R18 book survived external unbind: %+v err=%v", bmExtAuto, err)
		}
		assertNoNSFWLeak(t, store)

		// 2. Manual R18 book under external-only series -> clearing external binding preserves series is_nsfw=1!
		seedV33Book(t, store, "lib-ext", "s-ext-man", "b-ext-man")
		r1aExec(t, store, `
INSERT INTO series_metadata(series_id,ext_source_id,ext_entry_id,title,is_nsfw,updated_at)
VALUES('s-ext-man','gallery','g-2','ExtMan',1,'2026-04-01T00:00:00Z');
INSERT INTO book_metadata(book_id,bgm_subject_id,bgm_is_nsfw,match_origin,updated_at)
VALUES('b-ext-man',602,1,'manual','2026-04-01T00:00:00Z');`)
		sExtMan, err := store.SeriesByIDAny(ctx, "s-ext-man", false)
		if err != nil {
			t.Fatal(err)
		}
		metaExtMan, _, err := store.ClearSeriesExternalBindingWithCoverRefs(ctx, sExtMan)
		if err != nil || !metaExtMan.IsNSFW {
			t.Fatalf("ClearSeriesExternalBindingWithCoverRefs(manual) = (%+v, err=%v), want IsNSFW=true", metaExtMan, err)
		}
		assertNoNSFWLeak(t, store)
	})

	t.Run("SaveSeriesMetadata and PatchSeriesMetadata align with book_source_bindings protection", func(t *testing.T) {
		store := openR1AStore(t)
		r1aLibrary(t, store, "lib-save", true)
		seedV33Book(t, store, "lib-save", "s-save", "b-binding-man")
		seedV33Book(t, store, "lib-save", "s-save", "b-auto-sib")
		r1aExec(t, store, `
INSERT INTO series_metadata(series_id,bgm_subject_id,is_nsfw,updated_at) VALUES('s-save',700,1,'2026-04-01T00:00:00Z');
INSERT INTO book_metadata(book_id,bgm_subject_id,bgm_is_nsfw,match_origin,updated_at) VALUES
 ('b-binding-man',701,1,'auto','2026-04-01T00:00:00Z'),
 ('b-auto-sib',702,1,'auto','2026-04-01T00:00:00Z');
INSERT INTO book_source_bindings(book_id,source_id,entry_id,match_origin,updated_at)
VALUES('b-binding-man','bangumi','701','manual','2026-04-01T00:00:00Z');`)

		sSave, err := store.SeriesByIDAny(ctx, "s-save", false)
		if err != nil {
			t.Fatal(err)
		}
		// Patching IsNSFW=false, NSFWLock=true MUST conflict because b-binding-man is protected via book_source_bindings,
		// and MUST leave sibling b-auto-sib untouched.
		safe, lock := false, true
		if _, err := store.PatchSeriesMetadata(ctx, sSave, SeriesMetadataPatch{IsNSFW: &safe, NSFWLock: &lock}); !errors.Is(err, ErrBookBangumiNSFWConflict) {
			t.Fatalf("PatchSeriesMetadata with manual book_source_binding err = %v, want ErrBookBangumiNSFWConflict", err)
		}
		if sib, _, err := store.BookMetadataByID(ctx, "b-auto-sib"); err != nil || !sib.BgmIsNSFW {
			t.Fatalf("sibling auto book was cleared despite conflict: %+v err=%v", sib, err)
		}

		// Direct SaveSeriesMetadata(IsNSFW=false, NSFWLock=false) MUST enforce is_nsfw=1; NSFWLock=true MUST return conflict.
		if err := store.SaveSeriesMetadata(ctx, SeriesMetadata{SeriesID: "s-save", Title: "Direct", IsNSFW: false, NSFWLock: false}); err != nil {
			t.Fatalf("SaveSeriesMetadata(unlocked): %v", err)
		}
		if err := store.SaveSeriesMetadata(ctx, SeriesMetadata{SeriesID: "s-save", Title: "Direct", IsNSFW: false, NSFWLock: true}); !errors.Is(err, ErrBookBangumiNSFWConflict) {
			t.Fatalf("SaveSeriesMetadata(locked safe) err = %v, want ErrBookBangumiNSFWConflict", err)
		}
		assertNoNSFWLeak(t, store)
	})

	t.Run("union writeback safe-lock conflict falls back to is_nsfw=1 nsfw_lock=0 on physical series with R18 book", func(t *testing.T) {
		store := openR1AStore(t)
		r1aLibrary(t, store, "phys-wb", true)
		seedV33Book(t, store, "phys-wb", "s-phys-wb", "b-phys-wb")
		r1aExec(t, store, `
INSERT INTO series_metadata(series_id,title,is_nsfw,nsfw_lock,updated_at) VALUES('s-phys-wb','PhysWork',1,0,'2026-04-01T00:00:00Z');
INSERT INTO book_metadata(book_id,bgm_subject_id,bgm_is_nsfw,match_origin,updated_at) VALUES('b-phys-wb',801,1,'manual','2026-04-01T00:00:00Z');`)

		unionLib, _, err := store.CreateUnionLibrary(ctx, "UnionWB", true, []string{"phys-wb"})
		if err != nil {
			t.Fatal(err)
		}
		var unionSeriesID string
		if err := store.DB().QueryRowContext(ctx, `SELECT id FROM series WHERE library_id=?`, unionLib.ID).Scan(&unionSeriesID); err != nil {
			t.Fatal(err)
		}
		// Force union series to locked safe (nsfw_lock=1, is_nsfw=0) directly to test union writeback conflict fallback.
		r1aExec(t, store, `UPDATE series_metadata SET is_nsfw=0, nsfw_lock=1 WHERE series_id=?`, unionSeriesID)

		if err := store.DeleteLibrary(ctx, unionLib.ID); err != nil {
			t.Fatalf("DeleteLibrary(union) failed on writeback conflict: %v", err)
		}
		physSeries, err := store.SeriesByIDAny(ctx, "s-phys-wb", false)
		if err != nil {
			t.Fatal(err)
		}
		smPhys, err := store.SeriesMetadataByID(ctx, physSeries)
		if err != nil || !smPhys.IsNSFW || smPhys.NSFWLock {
			t.Fatalf("physical series after union writeback conflict = %+v (err=%v), want IsNSFW=true NSFWLock=false", smPhys, err)
		}
		assertNoNSFWLeak(t, store)
	})
}
