package thumbnail

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"image"
	"log/slog"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/archive"
	"github.com/xJogger/fake-komga-115/internal/cache"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/importedcover"
	"github.com/xJogger/fake-komga-115/internal/oneonefive"
	"github.com/xJogger/fake-komga-115/internal/testutil/fixturetime"
	"github.com/xJogger/fake-komga-115/internal/webdav"
)

func decodeCoverSize(t *testing.T, data Data) (int, int) {
	t.Helper()
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data.Bytes))
	if err != nil {
		t.Fatalf("decode cover image: %v", err)
	}
	return cfg.Width, cfg.Height
}

func TestSeriesAndBookCoverPolicyPriorityChainAndZeroUnpack(t *testing.T) {
	ctx := t.Context()
	tmp := t.TempDir()
	store, err := database.Open(filepath.Join(tmp, "policy-chain.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	// Put corrupt archive bytes on disk: if cover resolution ever attempted an implicit unpack,
	// zip_indexes or read errors would immediately catch it.
	libRoot := filepath.Join(tmp, "comics")
	if err := os.MkdirAll(filepath.Join(libRoot, "Work"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(libRoot, "Work", "01.cbz"), []byte("not-a-zip-must-never-be-opened"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib1", Name: "LocalLib", ProviderType: database.ProviderLocal,
		RootCID: "local:" + libRoot, RootPath: libRoot, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	now := "2026-01-01T00:00:00Z"
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('ser1','lib1','ser1','Work','Work',1,?,?,'scan')`, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,pick_code,name,size,number_sort,created_at,updated_at,seen_scan_id)
VALUES('book1','ser1','lib1','Work/01.cbz','ser1','','01.cbz',30,1,?,?,'scan')`, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series_metadata(series_id,bgm_subject_id,cover_source,updated_at)
VALUES('ser1',501,'auto',?)`, now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO book_metadata(book_id,bgm_subject_id,cover_source,updated_at)
VALUES('book1',502,'auto',?)`, now); err != nil {
		t.Fatal(err)
	}

	s, err := NewWithDataDir(store, filepath.Join(tmp, "thumbs", "series"), tmp, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)

	bgmSeriesPNG := testPNG(t, 41, 61)
	bgmBookPNG := testPNG(t, 43, 63)
	localSeriesPNG := testPNG(t, 71, 91)
	localBookPNG := testPNG(t, 73, 93)
	manualSeriesPNG := testPNG(t, 51, 71)
	customBookPNG := testPNG(t, 53, 73)

	var bgmFetchCount atomic.Int32
	s.SetBangumiCoverFetcher(func(_ context.Context, _ string, subjectID int64) ([]byte, error) {
		bgmFetchCount.Add(1)
		if subjectID == 501 {
			return bgmSeriesPNG, nil
		}
		return bgmBookPNG, nil
	})
	s.SetPublicBangumiCoverFetcher(func(_ context.Context, _ string, subjectID int64) ([]byte, error) {
		bgmFetchCount.Add(1)
		if subjectID == 501 {
			return bgmSeriesPNG, nil
		}
		return bgmBookPNG, nil
	})

	assertSeriesSize := func(label string, wantW, wantH int) {
		t.Helper()
		data, ok, err := s.Get(ctx, "ser1")
		if err != nil || !ok {
			t.Fatalf("%s: Get(ser1) ok=%v err=%v", label, ok, err)
		}
		if w, h := decodeCoverSize(t, data); w != wantW || h != wantH {
			t.Fatalf("%s: series cover size = %dx%d, want %dx%d", label, w, h, wantW, wantH)
		}
	}
	assertBookSize := func(label string, wantW, wantH int, wantEffective string) {
		t.Helper()
		data, ok, err := s.GetBookCover(ctx, "book1")
		if err != nil || !ok {
			t.Fatalf("%s: GetBookCover(book1) ok=%v err=%v", label, ok, err)
		}
		if w, h := decodeCoverSize(t, data); w != wantW || h != wantH {
			t.Fatalf("%s: book cover size = %dx%d, want %dx%d", label, w, h, wantW, wantH)
		}
		eff, err := s.ResolveEffectiveBookCover(ctx, "book1", nil)
		if err != nil || eff.Source != wantEffective {
			t.Fatalf("%s: ResolveEffectiveBookCover = (%+v, %v), want source=%q", label, eff, err, wantEffective)
		}
	}
	assertZeroUnpack := func() {
		t.Helper()
		var n int
		if err := store.DB().QueryRowContext(ctx, `SELECT count(*) FROM zip_indexes`).Scan(&n); err != nil || n != 0 {
			t.Fatalf("cover lookup implicitly unpacked archive: zip_indexes=%d err=%v", n, err)
		}
	}

	// 1. local_first WITHOUT cached local thumbnails: MUST fall back to Bangumi with ZERO archive unpack!
	if err := store.SetSetting(ctx, database.DefaultCoverPolicyKey, database.CoverPolicyLocalFirst); err != nil {
		t.Fatal(err)
	}
	assertSeriesSize("local_first fallback without local cache", 41, 61)
	assertBookSize("local_first fallback without local cache", 43, 63, "bangumi")
	assertZeroUnpack()

	// 2. Cache local page-1 thumbnails for series and book.
	book1, err := store.BookByID(ctx, "book1")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Generate(ctx, book1, localSeriesPNG); err != nil {
		t.Fatal(err)
	}
	if err := s.GenerateBookThumbnail(ctx, book1, localBookPNG); err != nil {
		t.Fatal(err)
	}

	// Under global local_first (Tier 4), cached local covers now win immediately!
	assertSeriesSize("global local_first hits local cache", 71, 91)
	assertBookSize("global local_first hits local cache", 73, 93, "book")

	// 3. Tier 3: Library explicit metadata_first overrides global local_first!
	if _, err := store.DB().ExecContext(ctx, `UPDATE libraries SET cover_policy='metadata_first' WHERE id='lib1'`); err != nil {
		t.Fatal(err)
	}
	assertSeriesSize("library metadata_first overrides global local_first", 41, 61)
	assertBookSize("library metadata_first overrides global local_first", 43, 63, "bangumi")

	// Library explicit local_first overrides global metadata_first!
	if err := store.SetSetting(ctx, database.DefaultCoverPolicyKey, database.CoverPolicyMetadataFirst); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `UPDATE libraries SET cover_policy='local_first' WHERE id='lib1'`); err != nil {
		t.Fatal(err)
	}
	assertSeriesSize("library local_first overrides global metadata_first", 71, 91)
	assertBookSize("library local_first overrides global metadata_first", 73, 93, "book")

	// 4. Tier 2: Explicit item cover_source='bangumi' overrides library local_first!
	if _, err := store.DB().ExecContext(ctx, `UPDATE series_metadata SET cover_source='bangumi' WHERE series_id='ser1'`); err != nil {
		t.Fatal(err)
	}
	if err := store.SetBookCoverSource(ctx, "book1", database.CoverSourceBangumi); err != nil {
		t.Fatal(err)
	}
	assertSeriesSize("explicit series cover_source=bangumi overrides local_first", 41, 61)
	assertBookSize("explicit book cover_source=bangumi overrides local_first", 43, 63, "bangumi")

	// Explicit item cover_source='book' overrides metadata_first!
	if _, err := store.DB().ExecContext(ctx, `UPDATE libraries SET cover_policy='metadata_first' WHERE id='lib1'`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `UPDATE series_metadata SET cover_source='book' WHERE series_id='ser1'`); err != nil {
		t.Fatal(err)
	}
	if err := store.SetBookCoverSource(ctx, "book1", database.CoverSourceBook); err != nil {
		t.Fatal(err)
	}
	assertSeriesSize("explicit series cover_source=book overrides metadata_first", 71, 91)
	assertBookSize("explicit book cover_source=book overrides metadata_first", 73, 93, "book")

	// 5. Tier 1: Manual uploaded custom cover ALWAYS beats Tier 2 (cover_source) AND Tier 3/4 (local_first)!
	if _, err := store.DB().ExecContext(ctx, `UPDATE libraries SET cover_policy='local_first' WHERE id='lib1'`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `UPDATE series_metadata SET cover_source='auto' WHERE series_id='ser1'`); err != nil {
		t.Fatal(err)
	}
	if err := store.SetBookCoverSource(ctx, "book1", database.CoverSourceAuto); err != nil {
		t.Fatal(err)
	}
	manualRef := fmt.Sprintf("%x.png", sha256.Sum256(manualSeriesPNG))
	manualPath, _ := importedcover.Path(s.importedCoversDir, manualRef)
	if err := os.MkdirAll(filepath.Dir(manualPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(manualPath, manualSeriesPNG, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertSeriesCoverCandidates(ctx, []database.SeriesCoverCandidate{{
		SeriesID: "ser1", SourceID: database.CoverCandidateSourceManual, EntryID: "manual",
		CoverKind: database.CoverKindImportedFile, CoverRef: manualRef, NSFWKnown: true,
	}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveBookCustomCover(ctx, "book1", customBookPNG); err != nil {
		t.Fatal(err)
	}
	assertSeriesSize("Tier 1 manual series cover beats local_first", 51, 71)
	assertBookSize("Tier 1 custom book cover beats local_first", 53, 73, "custom")
	assertZeroUnpack()
}

func TestUnionCoverPolicyNeverPenetratesPhysicalMemberLibrary(t *testing.T) {
	ctx := t.Context()
	tmp := t.TempDir()
	store, err := database.Open(filepath.Join(tmp, "union-cover-policy.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	// Member physical library has explicit cover_policy='local_first'.
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "phys", Name: "Physical", ProviderType: database.ProviderLocal,
		RootCID: "local:" + tmp, RootPath: tmp, Enabled: true,
		CoverPolicy: database.CoverPolicyLocalFirst,
	}); err != nil {
		t.Fatal(err)
	}
	now := "2026-01-01T00:00:00Z"
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('ps','phys','ps','UnionWork','phys/UnionWork',1,?,?,'scan')`, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,pick_code,name,size,number_sort,created_at,updated_at,seen_scan_id)
VALUES('pb','ps','phys','UnionWork/01.cbz','ps','','01.cbz',128,1,?,?,'scan')`, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series_metadata(series_id,bgm_subject_id,cover_source,updated_at)
VALUES('ps',601,'auto',?)`, now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO book_metadata(book_id,bgm_subject_id,cover_source,updated_at)
VALUES('pb',602,'auto',?)`, now); err != nil {
		t.Fatal(err)
	}

	// Union library has cover_policy='' (follow global default metadata_first).
	unionLib, _, err := store.CreateUnionLibraryWithCoverPolicy(ctx, "UnionLib", true, []string{"phys"}, "")
	if err != nil {
		t.Fatal(err)
	}
	var unionSeriesID, unionBookID string
	if err := store.DB().QueryRowContext(ctx, `SELECT id FROM series WHERE library_id=? LIMIT 1`, unionLib.ID).Scan(&unionSeriesID); err != nil {
		t.Fatal(err)
	}
	if err := store.DB().QueryRowContext(ctx, `SELECT id FROM books WHERE library_id=? LIMIT 1`, unionLib.ID).Scan(&unionBookID); err != nil {
		t.Fatal(err)
	}

	s, err := NewWithDataDir(store, filepath.Join(tmp, "thumbs", "series"), tmp, slog.Default())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)

	bgmSeriesPNG := testPNG(t, 37, 57)
	bgmBookPNG := testPNG(t, 39, 59)
	localSeriesPNG := testPNG(t, 81, 101)
	localBookPNG := testPNG(t, 83, 103)
	s.SetBangumiCoverFetcher(func(_ context.Context, _ string, subjectID int64) ([]byte, error) {
		if subjectID == 601 {
			return bgmSeriesPNG, nil
		}
		return bgmBookPNG, nil
	})
	s.SetPublicBangumiCoverFetcher(func(_ context.Context, _ string, subjectID int64) ([]byte, error) {
		if subjectID == 601 {
			return bgmSeriesPNG, nil
		}
		return bgmBookPNG, nil
	})

	// Cache local page-1 covers on BOTH the union item and its physical source.
	unionBook, err := store.BookByID(ctx, unionBookID)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Generate(ctx, unionBook, localSeriesPNG); err != nil {
		t.Fatal(err)
	}
	if err := s.GenerateBookThumbnail(ctx, unionBook, localBookPNG); err != nil {
		t.Fatal(err)
	}

	assertUnionCovers := func(label string, serW, serH, bookW, bookH int, wantBookSource string) {
		t.Helper()
		sData, ok, err := s.Get(ctx, unionSeriesID)
		if err != nil || !ok {
			t.Fatalf("%s: Get(unionSeries) ok=%v err=%v", label, ok, err)
		}
		if w, h := decodeCoverSize(t, sData); w != serW || h != serH {
			t.Fatalf("%s: union series cover = %dx%d, want %dx%d", label, w, h, serW, serH)
		}
		bData, ok, err := s.GetBookCover(ctx, unionBookID)
		if err != nil || !ok {
			t.Fatalf("%s: GetBookCover(unionBook) ok=%v err=%v", label, ok, err)
		}
		if w, h := decodeCoverSize(t, bData); w != bookW || h != bookH {
			t.Fatalf("%s: union book cover = %dx%d, want %dx%d", label, w, h, bookW, bookH)
		}
		eff, err := s.ResolveEffectiveBookCover(ctx, unionBookID, nil)
		if err != nil || eff.Source != wantBookSource {
			t.Fatalf("%s: ResolveEffectiveBookCover = (%+v, %v), want %q", label, eff, err, wantBookSource)
		}
	}

	// Case 1: Global=metadata_first, Union="", Member="local_first" -> MUST stay metadata_first!
	assertUnionCovers("union empty follows global metadata_first (ignores member local_first)", 37, 57, 39, 59, "bangumi")

	// Case 2: Global=metadata_first, Union="local_first", Member="metadata_first" -> MUST use union's local_first!
	metaPolicy := database.CoverPolicyMetadataFirst
	localPolicy := database.CoverPolicyLocalFirst
	if _, _, err := store.UpdatePhysicalLibraryWithCoverPolicy(ctx, "phys", nil, nil, nil, nil, &metaPolicy); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := store.UpdateUnionLibraryWithCoverPolicy(ctx, unionLib.ID, nil, nil, nil, nil, nil, &localPolicy); err != nil {
		t.Fatal(err)
	}
	assertUnionCovers("union local_first overrides global metadata_first", 81, 101, 83, 103, "book")

	// Case 3: Global=local_first, Union="metadata_first", Member="local_first" -> MUST use union's metadata_first!
	if err := store.SetSetting(ctx, database.DefaultCoverPolicyKey, database.CoverPolicyLocalFirst); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.UpdatePhysicalLibraryWithCoverPolicy(ctx, "phys", nil, nil, nil, nil, &localPolicy); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := store.UpdateUnionLibraryWithCoverPolicy(ctx, unionLib.ID, nil, nil, nil, nil, nil, &metaPolicy); err != nil {
		t.Fatal(err)
	}
	assertUnionCovers("union metadata_first overrides global and member local_first", 37, 57, 39, 59, "bangumi")
}

func TestBatchManagerExtractsMatchedSeriesAndImmediatelyServesUnderLocalFirst(t *testing.T) {
	ctx := t.Context()
	tmp := t.TempDir()
	store, err := database.Open(filepath.Join(tmp, "batch-matched.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	libRoot := filepath.Join(tmp, "lib")
	seriesDir := filepath.Join(libRoot, "MatchedWork")
	if err := os.MkdirAll(seriesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	localPNG := testPNG(t, 77, 99)
	bgmPNG := testPNG(t, 33, 44)
	var cbzBuf bytes.Buffer
	zw := zip.NewWriter(&cbzBuf)
	fw, err := zw.Create("001.png")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write(localPNG); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	cbzPath := filepath.Join(seriesDir, "Vol01.cbz")
	if err := os.WriteFile(cbzPath, cbzBuf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	mod := fixturetime.ApplyRealisticFileMtime(t, cbzPath, 0).Format(time.RFC3339Nano)

	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib-m", Name: "LocalFirstLib", ProviderType: database.ProviderLocal,
		RootPath: libRoot, Enabled: true, CoverPolicy: database.CoverPolicyLocalFirst,
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('ser-m','lib-m','ser-m','MatchedWork','MatchedWork',1,?,?,'scan')`, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,pick_code,name,size,file_modified_at,number_sort,created_at,updated_at,seen_scan_id)
VALUES('vol-m','ser-m','lib-m','MatchedWork/Vol01.cbz','ser-m','','Vol01.cbz',?,?,1,?,?,'scan')`, cbzBuf.Len(), mod, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series_metadata(series_id,bgm_subject_id,cover_source,updated_at)
VALUES('ser-m',701,'auto',?)`, now); err != nil {
		t.Fatal(err)
	}

	logger := batchTestLogger()
	cacheMgr, err := cache.New(store, filepath.Join(tmp, "cache"))
	if err != nil {
		t.Fatal(err)
	}
	archSvc := archive.NewServiceWithWebDAV(store, oneonefive.New(store, logger), webdav.NewManager(), cacheMgr, logger)
	t.Cleanup(archSvc.Close)
	thumbSvc, err := New(store, filepath.Join(tmp, "thumbs"), logger)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(thumbSvc.Close)
	thumbSvc.SetPublicBangumiCoverFetcher(func(context.Context, string, int64) ([]byte, error) { return bgmPNG, nil })
	thumbSvc.SetBangumiCoverFetcher(func(context.Context, string, int64) ([]byte, error) { return bgmPNG, nil })

	manager := NewBatchManager(store, archSvc, thumbSvc, logger)
	t.Cleanup(manager.Close)

	// Before extraction: local_first falls back to Bangumi (33x44).
	before, ok, err := thumbSvc.Get(ctx, "ser-m")
	if err != nil || !ok {
		t.Fatalf("Get before extraction: ok=%v err=%v", ok, err)
	}
	if w, h := decodeCoverSize(t, before); w != 33 || h != 44 {
		t.Fatalf("before extraction size = %dx%d, want 33x44 (Bangumi fallback)", w, h)
	}

	// 1. MissingUnbound=true MUST still skip the already-matched series.
	unboundStart, err := manager.StartWithOptions(ctx, "lib-m", BatchOptions{All: true, MissingUnbound: true})
	if err != nil {
		t.Fatal(err)
	}
	unboundRun := waitBatchRun(t, manager, unboundStart.ID)
	if unboundRun.Status != "success" || unboundRun.TotalSeries != 0 || unboundRun.GeneratedCount != 0 {
		t.Fatalf("missingUnbound run unexpectedly touched matched series: %+v", unboundRun)
	}

	// 2. Explicit IncludeMatched=true / !MissingUnbound MUST extract page-1 for matched series
	//    and bump shelf_revision.catalog so local_first immediately serves the new cover!
	var revBefore int64
	if err := store.DB().QueryRowContext(ctx, `SELECT catalog FROM shelf_revision WHERE id=1`).Scan(&revBefore); err != nil {
		t.Fatal(err)
	}
	matchedStart, err := manager.StartWithOptions(ctx, "lib-m", BatchOptions{All: true, IncludeMatched: true})
	if err != nil {
		t.Fatal(err)
	}
	matchedRun := waitBatchRun(t, manager, matchedStart.ID)
	if matchedRun.Status != "success" || matchedRun.GeneratedCount != 1 {
		t.Fatalf("includeMatched run = %+v, want generated=1", matchedRun)
	}
	var revAfter int64
	if err := store.DB().QueryRowContext(ctx, `SELECT catalog FROM shelf_revision WHERE id=1`).Scan(&revAfter); err != nil {
		t.Fatal(err)
	}
	if revAfter <= revBefore {
		t.Fatalf("batch cover extraction did not bump shelf_revision.catalog: %d -> %d", revBefore, revAfter)
	}

	after, ok, err := thumbSvc.Get(ctx, "ser-m")
	if err != nil || !ok {
		t.Fatalf("Get after extraction: ok=%v err=%v", ok, err)
	}
	if w, h := decodeCoverSize(t, after); w != 77 || h != 99 {
		t.Fatalf("after extraction size = %dx%d, want 77x99 (local page-1)", w, h)
	}
}
