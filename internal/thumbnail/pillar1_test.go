package thumbnail

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/jpeg"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/archive"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/importedcover"
)

func TestLegacyBangumiCoverMigrationAndReadFallback(t *testing.T) {
	store, _, _ := thumbnailTestStore(t)
	dataDir := t.TempDir()
	root := filepath.Join(dataDir, "thumbnails", "series")
	newBgmDir := filepath.Join(dataDir, "thumbnails", "bangumi")
	legacyDir := filepath.Join(dataDir, "bangumi")
	if err := os.MkdirAll(newBgmDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(legacyDir, 0o700); err != nil {
		t.Fatal(err)
	}

	write := func(path string, content []byte) {
		t.Helper()
		if err := os.WriteFile(path, content, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// Pre-populate legacy directory with migratable covers AND protected files.
	write(filepath.Join(legacyDir, "bgm_101.jpg"), []byte("legacy-101-public"))
	write(filepath.Join(legacyDir, "bgm_101.jpg.public"), nil)
	write(filepath.Join(legacyDir, "bgm_102.jpg"), []byte("legacy-102-private"))
	write(filepath.Join(legacyDir, "bgm_103.jpg"), []byte("legacy-103-dup"))
	write(filepath.Join(legacyDir, "bgm_103.jpg.public"), nil)
	write(filepath.Join(legacyDir, "bgm_104.jpg.public"), nil) // orphan marker
	write(filepath.Join(legacyDir, "bangumi-archive.db"), []byte("sqlite-db-bytes"))
	write(filepath.Join(legacyDir, "bangumi-archive.db-wal"), []byte("wal-bytes"))
	write(filepath.Join(legacyDir, "bangumi-archive.db-shm"), []byte("shm-bytes"))
	write(filepath.Join(legacyDir, "bgm_42_unverified.jpg"), []byte("unverified-bytes"))
	write(filepath.Join(legacyDir, "notes.txt"), []byte("keep-me"))

	// Target already has bgm_103.jpg (without .public): must stay intact and NOT gain .public.
	write(filepath.Join(newBgmDir, "bgm_103.jpg"), []byte("target-103-private"))

	svc, err := NewWithDataDir(store, root, dataDir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	if svc.bookBgmDir != svc.bgmDir || svc.bgmDir != newBgmDir {
		t.Fatalf("expected unified bgmDir=%q, got bgmDir=%q bookBgmDir=%q", newBgmDir, svc.bgmDir, svc.bookBgmDir)
	}
	if err := svc.WaitLegacyMigration(t.Context()); err != nil {
		t.Fatal(err)
	}

	// Verify 101 moved with .public pair.
	if got, err := os.ReadFile(filepath.Join(newBgmDir, "bgm_101.jpg")); err != nil || string(got) != "legacy-101-public" {
		t.Fatalf("bgm_101.jpg not migrated: %q %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(newBgmDir, "bgm_101.jpg.public")); err != nil {
		t.Fatalf("bgm_101.jpg.public missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(legacyDir, "bgm_101.jpg")); !os.IsNotExist(err) {
		t.Fatalf("legacy bgm_101.jpg remained: %v", err)
	}

	// Verify 102 moved without .public.
	if got, err := os.ReadFile(filepath.Join(newBgmDir, "bgm_102.jpg")); err != nil || string(got) != "legacy-102-private" {
		t.Fatalf("bgm_102.jpg not migrated: %q %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(newBgmDir, "bgm_102.jpg.public")); !os.IsNotExist(err) {
		t.Fatalf("private bgm_102 gained .public: %v", err)
	}

	// Verify 103 kept target bytes & private status, and removed legacy duplicates.
	if got, err := os.ReadFile(filepath.Join(newBgmDir, "bgm_103.jpg")); err != nil || string(got) != "target-103-private" {
		t.Fatalf("target bgm_103.jpg overwritten: %q %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(newBgmDir, "bgm_103.jpg.public")); !os.IsNotExist(err) {
		t.Fatalf("target bgm_103 unexpectedly gained .public from legacy")
	}
	for _, old := range []string{"bgm_103.jpg", "bgm_103.jpg.public", "bgm_104.jpg.public"} {
		if _, err := os.Stat(filepath.Join(legacyDir, old)); !os.IsNotExist(err) {
			t.Fatalf("legacy duplicate/orphan %s was not removed", old)
		}
	}
	if _, err := os.Stat(filepath.Join(newBgmDir, "bgm_104.jpg.public")); !os.IsNotExist(err) {
		t.Fatalf("orphan .public was moved into target")
	}

	// Verify protected non-cover files in legacyDir are completely untouched.
	for name, want := range map[string]string{
		"bangumi-archive.db":     "sqlite-db-bytes",
		"bangumi-archive.db-wal": "wal-bytes",
		"bangumi-archive.db-shm": "shm-bytes",
		"bgm_42_unverified.jpg":  "unverified-bytes",
		"notes.txt":              "keep-me",
	} {
		got, err := os.ReadFile(filepath.Join(legacyDir, name))
		if err != nil || string(got) != want {
			t.Fatalf("protected file %s altered: got=%q err=%v", name, got, err)
		}
	}

	// Verify read-only legacy fallback when file exists only in legacyDir (e.g. before migration finishes).
	write(filepath.Join(legacyDir, "bgm_205.jpg"), []byte("legacy-205-public"))
	write(filepath.Join(legacyDir, "bgm_205.jpg.public"), nil)
	if got := svc.readBangumiCover(filepath.Join(newBgmDir, "bgm_205.jpg"), true); string(got) != "legacy-205-public" {
		t.Fatalf("read-only legacy fallback failed: got=%q", got)
	}

	// Verify private file in newBgmDir blocks fallback to legacy .public.
	write(filepath.Join(newBgmDir, "bgm_206.jpg"), []byte("new-private-206"))
	write(filepath.Join(legacyDir, "bgm_206.jpg"), []byte("legacy-public-206"))
	write(filepath.Join(legacyDir, "bgm_206.jpg.public"), nil)
	if got := svc.readBangumiCover(filepath.Join(newBgmDir, "bgm_206.jpg"), true); len(got) != 0 {
		t.Fatalf("private file in newBgmDir leaked legacy .public fallback: got=%q", got)
	}
}

func TestPublicBangumiCoverSkipsDBWriteSharesFlightAndUsesPublicFetcher(t *testing.T) {
	store, first, _ := thumbnailTestStore(t)
	dataDir := t.TempDir()
	svc, err := NewWithDataDir(store, filepath.Join(dataDir, "thumbnails", "series"), dataDir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	ctx := t.Context()
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series_metadata(series_id,bgm_subject_id,is_nsfw,nsfw_lock,cover_source,updated_at)
VALUES(?,777,0,0,'bangumi','')`, first.SeriesID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO book_metadata(book_id,bgm_subject_id,bgm_is_nsfw,cover_source,updated_at)
VALUES(?,777,0,'bangumi','')`, first.ID); err != nil {
		t.Fatal(err)
	}

	raw := testPNG(t, 36, 48)
	var publicCalls, authCalls atomic.Int32
	started, release := make(chan struct{}), make(chan struct{})
	svc.SetPublicBangumiCoverFetcher(func(ctx context.Context, _ string, subjectID int64) ([]byte, error) {
		if publicCalls.Add(1) == 1 {
			close(started)
		}
		<-release
		return raw, nil
	})
	svc.SetBangumiCoverFetcher(func(ctx context.Context, _ string, subjectID int64) ([]byte, error) {
		authCalls.Add(1)
		return raw, nil
	})

	// Concurrent requests from two different users (one with ShowNSFW=true, one false) and a book cover
	// for the same public subject must coalesce into ONE publicBgmFetcher download and ZERO authCalls.
	ctxA := database.WithUserScope(ctx, database.UserScope{UserID: "user-a", AllowNSFW: true, ShowNSFW: true, AllowedLibraryIDs: []string{first.LibraryID}})
	ctxB := database.WithUserScope(ctx, database.UserScope{UserID: "user-b", AllowNSFW: false, ShowNSFW: false, AllowedLibraryIDs: []string{first.LibraryID}})

	var wg sync.WaitGroup
	errs := make(chan error, 3)
	wg.Go(func() {
		if d, ok, err := svc.Get(ctxA, first.SeriesID); err != nil || !ok || len(d.Bytes) == 0 {
			errs <- fmt.Errorf("user-a series cover: ok=%v err=%v", ok, err)
		}
	})
	<-started
	wg.Go(func() {
		if d, ok, err := svc.Get(ctxB, first.SeriesID); err != nil || !ok || len(d.Bytes) == 0 {
			errs <- fmt.Errorf("user-b series cover: ok=%v err=%v", ok, err)
		}
	})
	wg.Go(func() {
		if d, ok, err := svc.GetBookCover(ctxB, first.ID); err != nil || !ok || len(d.Bytes) == 0 {
			errs <- fmt.Errorf("user-b book cover: ok=%v err=%v", ok, err)
		}
	})
	time.Sleep(25 * time.Millisecond)
	close(release)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if publicCalls.Load() != 1 || authCalls.Load() != 0 {
		t.Fatalf("expected 1 coalesced public fetch and 0 auth fetches, got public=%d auth=%d", publicCalls.Load(), authCalls.Load())
	}

	// Read path must NOT write bgm_cover_path back to series_metadata.
	var bgmCoverPath string
	if err := store.DB().QueryRowContext(ctx, `SELECT bgm_cover_path FROM series_metadata WHERE series_id=?`, first.SeriesID).Scan(&bgmCoverPath); err != nil {
		t.Fatal(err)
	}
	if bgmCoverPath != "" {
		t.Fatalf("read path unexpectedly wrote bgm_cover_path=%q", bgmCoverPath)
	}

	// When nsfw_lock=1 overrides is_nsfw=0, knownPublic must stay false so verified bgmFetcher is used.
	if err := svc.ClearBangumiCovers(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `UPDATE series_metadata SET nsfw_lock=1 WHERE series_id=?`, first.SeriesID); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := svc.Get(ctxA, first.SeriesID); err != nil || !ok {
		t.Fatalf("nsfw_lock series cover failed: ok=%v err=%v", ok, err)
	}
	if authCalls.Load() != 1 {
		t.Fatalf("nsfw_lock=1 bypassed verified fetcher: authCalls=%d", authCalls.Load())
	}
}

func TestUnionSeriesCoverCandidateFallbackRespectsScopeAndNSFW(t *testing.T) {
	store, memberBook, _ := thumbnailTestStore(t)
	ctx := t.Context()
	dataDir := t.TempDir()
	svc, err := NewWithDataDir(store, filepath.Join(dataDir, "thumbnails", "series"), dataDir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO libraries(id,name,root_cid,enabled,created_at,updated_at,provider_type)
VALUES ('union','Union','union-root',1,'','','union');
INSERT INTO union_layers(union_library_id,member_library_id,priority,created_at) VALUES ('union','lib',1,'');
INSERT INTO series(id,library_id,cid,name,relative_path,created_at,updated_at,seen_scan_id)
VALUES ('union-series','union','union-cid','Series','Series','','','scan');
INSERT INTO union_series_sources(union_series_id,priority,source_series_id,source_library_id)
VALUES ('union-series',1,'series','lib');
`); err != nil {
		t.Fatal(err)
	}

	importedPNG := testPNG(t, 44, 66)
	ref := fmt.Sprintf("%x.png", sha256.Sum256(importedPNG))
	origPath, _ := importedcover.Path(svc.importedCoversDir, ref)
	if err := os.MkdirAll(filepath.Dir(origPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(origPath, importedPNG, 0o600); err != nil {
		t.Fatal(err)
	}
	memberCand := database.SeriesCoverCandidate{
		SeriesID: memberBook.SeriesID, SourceID: "komga", EntryID: "imp-1",
		CoverKind: database.CoverKindImportedFile, CoverRef: ref, RankOrder: 0, NSFWKnown: true,
	}
	if err := store.UpsertSeriesCoverCandidates(ctx, []database.SeriesCoverCandidate{memberCand}); err != nil {
		t.Fatal(err)
	}

	allowedCtx := database.WithUserScope(ctx, database.UserScope{
		UserID: "reader-allowed", AllowedLibraryIDs: []string{"union", memberBook.LibraryID},
	})
	unionOnlyCtx := database.WithUserScope(ctx, database.UserScope{
		UserID: "reader-union-only", AllowedLibraryIDs: []string{"union"},
	})

	defaultSpec := DefaultCoverPreset()
	wantDerived, _, _, err := encodeCoverJPEG(importedPNG, defaultSpec.MaxEdge, defaultSpec.Quality)
	if err != nil {
		t.Fatal(err)
	}

	// Authorized caller gets member's imported cover even when union series has no own metadata/candidates.
	got, ok, err := svc.Get(allowedCtx, "union-series")
	if err != nil || !ok || !bytes.Equal(got.Bytes, wantDerived) {
		t.Fatalf("authorized union series fallback failed: ok=%v matched=%v err=%v", ok, bytes.Equal(got.Bytes, wantDerived), err)
	}

	// Unauthorized union-only caller must NOT receive physical member's cover candidate.
	if _, ok, err := svc.Get(unionOnlyCtx, "union-series"); err != nil || ok {
		t.Fatalf("unauthorized union-only caller leaked member cover: ok=%v err=%v", ok, err)
	}

	// Marking member candidate as NSFW hides it from non-NSFW authorized caller.
	memberCand.IsNSFW = true
	if err := store.UpsertSeriesCoverCandidates(ctx, []database.SeriesCoverCandidate{memberCand}); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := svc.Get(allowedCtx, "union-series"); err != nil || ok {
		t.Fatalf("NSFW member cover leaked to non-NSFW reader: ok=%v err=%v", ok, err)
	}
}

func TestSmallImportedJPEGCachesOriginalInThumbsDir(t *testing.T) {
	svc := newImportedCoverTestService(t)
	defer svc.Close()

	// Create a tiny already-compressed JPEG <= 420px where re-encoding at Q=75 is >= original size.
	img := image.NewRGBA(image.Rect(0, 0, 120, 180))
	for y := 0; y < 180; y++ {
		for x := 0; x < 120; x++ {
			img.Set(x, y, color.RGBA{R: 128, G: 128, B: 128, A: 255})
		}
	}
	var raw bytes.Buffer
	if err := jpeg.Encode(&raw, img, &jpeg.Options{Quality: 25}); err != nil {
		t.Fatal(err)
	}
	ref := fmt.Sprintf("%x.jpg", sha256.Sum256(raw.Bytes()))
	origPath, _ := importedcover.Path(svc.importedCoversDir, ref)
	if err := os.MkdirAll(filepath.Dir(origPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(origPath, raw.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}

	got := svc.importedCover(t.Context(), ref)
	if got.MediaType != "image/jpeg" || !bytes.Equal(got.Bytes, raw.Bytes()) {
		t.Fatalf("expected zero-reencode passthrough for small JPEG, media=%q len=%d want=%d", got.MediaType, len(got.Bytes), raw.Len())
	}
	// Small <= maxEdge && <= 256 KiB JPEG passes through verbatim without duplicating in derived/.
	if st := svc.DerivedStats(); st.Files != 0 {
		t.Fatalf("small JPEG passthrough should not duplicate into derived cache, stats=%+v", st)
	}
	// Removing the master ensures deleted imported covers are never resurrected.
	if err := os.Remove(origPath); err != nil {
		t.Fatal(err)
	}
	if got2 := svc.importedCover(t.Context(), ref); len(got2.Bytes) != 0 {
		t.Fatalf("deleted imported cover was unexpectedly served: len=%d", len(got2.Bytes))
	}
}

func TestBatchSkipsSolidRARAndUnsupportedArchive(t *testing.T) {
	store, lib := batchTestStore(t)
	ctx := t.Context()
	localRoot := t.TempDir()
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: lib, Name: "Local", ProviderType: database.ProviderLocal, RootCID: "local:" + localRoot, RootPath: localRoot, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(localRoot, "note.txt"), []byte("not an archive"), 0o600); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,created_at,updated_at,seen_scan_id)
VALUES('unsupported',?,'cid-u','Unsupported','Unsupported',?,?,'scan');
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,file_created_at,file_modified_at,number_sort,created_at,updated_at,seen_scan_id)
VALUES('book-u','unsupported',?,'note.txt','cid-u','note.txt',14,'','',?,?,1,?,?,'scan')`,
		lib, now, now, lib, now, now, now, now); err != nil {
		t.Fatal(err)
	}

	svc, err := New(store, filepath.Join(t.TempDir(), "thumbnails", "series"), batchTestLogger())
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	archSvc := archive.NewService(store, nil, nil, batchTestLogger())
	defer archSvc.Close()

	mgr := NewBatchManager(store, archSvc, svc, batchTestLogger())
	defer mgr.Close()

	started, err := mgr.Start(ctx, lib, true, 0)
	if err != nil {
		t.Fatal(err)
	}
	run := waitBatchRun(t, mgr, started.ID)
	if run.Status != "success" || run.SkippedCount != 1 || run.FailedCount != 0 || run.GeneratedCount != 0 {
		t.Fatalf("unsupported archive should be skipped, got run=%+v", run)
	}
}

func TestBgmSlotPoolFastWarmingLIFOAndCancelQueued(t *testing.T) {
	if foregroundBudget != 1500*time.Millisecond {
		t.Fatalf("default foregroundBudget = %v, want 1500ms", foregroundBudget)
	}

	store, first, _ := thumbnailTestStore(t)
	dataDir := t.TempDir()
	svc, err := NewWithDataDir(store, filepath.Join(dataDir, "thumbnails", "series"), dataDir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	if svc.bgmSlots.capacity != 10 {
		t.Fatalf("bgmSlots capacity = %d, want 10", svc.bgmSlots.capacity)
	}

	ctx := database.WithUserScope(t.Context(), database.UserScope{
		UserID: "scroller", AllowedLibraryIDs: []string{first.LibraryID},
	})
	for i := 1; i <= 14; i++ {
		id := fmt.Sprintf("scroll-s-%d", i)
		if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,created_at,updated_at,seen_scan_id)
VALUES(?,?,?,?,?,'','','scan')`, id, first.LibraryID, id, id, id); err != nil {
			t.Fatal(err)
		}
		if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series_metadata(series_id,bgm_subject_id,is_nsfw,cover_source,updated_at)
VALUES(?,?,0,'bangumi','')`, id, 5000+i); err != nil {
			t.Fatal(err)
		}
	}

	raw := testPNG(t, 20, 30)
	gates := make(map[int64]chan struct{})
	started := make(map[int64]chan struct{})
	var mu sync.Mutex
	var acquiredOrder []int64
	for i := 1; i <= 14; i++ {
		subj := int64(5000 + i)
		gates[subj] = make(chan struct{})
		started[subj] = make(chan struct{})
	}
	defer func() {
		for _, ch := range gates {
			select {
			case <-ch:
			default:
				close(ch)
			}
		}
	}()

	svc.SetPublicBangumiCoverFetcher(func(ctx context.Context, _ string, subjectID int64) ([]byte, error) {
		mu.Lock()
		acquiredOrder = append(acquiredOrder, subjectID)
		st := started[subjectID]
		gt := gates[subjectID]
		mu.Unlock()
		close(st)
		select {
		case <-gt:
			return raw, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	})

	// 1. Occupy all 10 slots with subjects 5001..5010.
	var activeWG sync.WaitGroup
	for i := 1; i <= 10; i++ {
		id := fmt.Sprintf("scroll-s-%d", i)
		activeWG.Go(func() {
			_, _, _ = svc.Get(ctx, id)
		})
	}
	for i := 1; i <= 10; i++ {
		select {
		case <-started[int64(5000+i)]:
		case <-time.After(3 * time.Second):
			t.Fatalf("slot %d did not start", i)
		}
	}

	waitBgmSlotQueued := func(subj int64, wantQueued bool) {
		t.Helper()
		key := fmt.Sprintf("pub:%s", filepath.Join(svc.bgmDir, fmt.Sprintf("bgm_%d.jpg", subj)))
		deadline := time.Now().Add(2 * time.Second)
		for {
			svc.bgmSlots.mu.Lock()
			_, queued := svc.bgmSlots.byKey[key]
			svc.bgmSlots.mu.Unlock()
			if queued == wantQueued {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("subject %d queued=%v, want %v", subj, queued, wantQueued)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}

	// 2. While all 10 slots are full, GetForThumbnail for subject 5011 must return ErrCoverWarming
	// quickly (~60ms queuedForegroundBudget), NOT waiting the full 1500ms foregroundBudget!
	t0 := time.Now()
	_, found, err := svc.GetForThumbnail(ctx, "scroll-s-11")
	elapsed := time.Since(t0)
	if found || err != ErrCoverWarming {
		t.Fatalf("queued GetForThumbnail: found=%v err=%v, want ErrCoverWarming", found, err)
	}
	if elapsed > 500*time.Millisecond {
		t.Fatalf("queued GetForThumbnail took %v, expected fast return (~60ms)", elapsed)
	}
	waitBgmSlotQueued(5011, true)

	// 3. Enqueue 5012 and 5013 (background warming), plus 5014 whose foreground ctx cancels immediately while queued.
	_, _, err = svc.GetForThumbnail(ctx, "scroll-s-12")
	if err != ErrCoverWarming {
		t.Fatalf("5012 err=%v", err)
	}
	waitBgmSlotQueued(5012, true)
	_, _, err = svc.GetForThumbnail(ctx, "scroll-s-13")
	if err != ErrCoverWarming {
		t.Fatalf("5013 err=%v", err)
	}
	waitBgmSlotQueued(5013, true)
	abortCtx, abortCancel := context.WithCancel(ctx)
	abortDone := make(chan error, 1)
	go func() {
		_, _, err := svc.GetForThumbnail(abortCtx, "scroll-s-14")
		abortDone <- err
	}()
	// Wait until 5014 is queued in bgmSlots, then abort it and verify it leaves the LIFO stack.
	waitBgmSlotQueued(5014, true)
	abortCancel()
	if err := <-abortDone; err != context.Canceled {
		t.Fatalf("aborted queued request err=%v, want context.Canceled", err)
	}
	waitBgmSlotQueued(5014, false)

	// 4. Release 1 slot (5001): LIFO must grant it to 5013 (latest non-aborted queued cover), NOT 5011 or aborted 5014!
	close(gates[5001])
	select {
	case <-started[5013]:
	case <-time.After(3 * time.Second):
		t.Fatal("LIFO top 5013 did not acquire freed slot")
	}
	select {
	case <-started[5011]:
		t.Fatal("older 5011 unexpectedly ran before LIFO top 5013")
	case <-started[5014]:
		t.Fatal("aborted 5014 unexpectedly ran")
	default:
	}

	// Release remaining gates and ensure 5011..5013 finish while 5014 was never fetched and never negative-cached.
	for i := 2; i <= 13; i++ {
		close(gates[int64(5000+i)])
	}
	activeWG.Wait()
	for _, subj := range []int64{5011, 5012, 5013} {
		select {
		case <-started[subj]:
		case <-time.After(3 * time.Second):
			t.Fatalf("queued subject %d did not complete", subj)
		}
	}
	select {
	case <-started[5014]:
		t.Fatal("aborted subject 5014 should never have been fetched")
	default:
	}
	svc.bgmMu.RLock()
	_, negCached := svc.bgmFailures["pub:"+filepath.Join(svc.bgmDir, "bgm_5014.jpg")]
	svc.bgmMu.RUnlock()
	if negCached {
		t.Fatal("aborted queued subject 5014 was erroneously negative-cached")
	}
}

func TestNonDeferBudgetAndLocalDiskWarming(t *testing.T) {
	ctx := t.Context()

	// 1. Non-defer callers must wait through queue contention instead of 60ms fast-bailing.
	data, found, err := waitForThumbnail(WithThumbnailDefer(ctx, false), func(rctx context.Context) (Data, bool, error) {
		coverWarmProbeFromContext(rctx).markQueued()
		time.Sleep(150 * time.Millisecond)
		return Data{Bytes: []byte("real"), MediaType: "image/jpeg"}, true, nil
	})
	if err != nil || !found || string(data.Bytes) != "real" {
		t.Fatalf("non-defer queued wait = (%q, %v, %v), want real cover", data.Bytes, found, err)
	}

	// 2. Local disk derivation extends deadline past 1.5s foregroundBudget even under CPU contention.
	data, found, err = waitForThumbnail(WithThumbnailDefer(ctx, true), func(rctx context.Context) (Data, bool, error) {
		coverWarmProbeFromContext(rctx).markLocalDisk()
		time.Sleep(1650 * time.Millisecond)
		return Data{Bytes: []byte("derived"), MediaType: "image/jpeg"}, true, nil
	})
	if err != nil || !found || string(data.Bytes) != "derived" {
		t.Fatalf("local-disk derivation wait = (%q, %v, %v), want derived cover", data.Bytes, found, err)
	}
}

func TestAsyncCleanupOrphansTOCTOUConcurrency(t *testing.T) {
	origDelay, origMinAge := orphanCleanupDelay, orphanMinAge
	orphanCleanupDelay = 15 * time.Millisecond
	orphanMinAge = 2 * time.Minute
	t.Cleanup(func() {
		orphanCleanupDelay = origDelay
		orphanMinAge = origMinAge
	})

	store, first, _ := thumbnailTestStore(t)
	ctx := t.Context()
	dataDir := t.TempDir()
	root := filepath.Join(dataDir, "thumbnails", "series")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}

	oldTime := time.Now().Add(-5 * time.Minute)
	oldOrphan := filepath.Join(root, "stale-orphan.jpg")
	freshOrphan := filepath.Join(root, "fresh-orphan.jpg")
	dotTemp := filepath.Join(root, ".thumbnail-in-flight-12345")
	for _, p := range []string{oldOrphan, freshOrphan, dotTemp} {
		if err := os.WriteFile(p, []byte("fixture"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chtimes(oldOrphan, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(dotTemp, oldTime, oldTime); err != nil {
		t.Fatal(err)
	}

	svc, err := NewWithDataDir(store, root, dataDir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	// Concurrently generate thumbnails, call writeAtomic directly, and run cleanupOrphans under -race.
	page := testPNG(t, 40, 60)
	var wg sync.WaitGroup
	errs := make(chan error, 64)
	for i := range 6 {
		wg.Go(func() {
			for iter := range 6 {
				if err := svc.GenerateWithOptions(ctx, first, page, true); err != nil {
					errs <- fmt.Errorf("worker %d GenerateWithOptions %d: %w", i, iter, err)
					return
				}
				target := filepath.Join(root, fmt.Sprintf("atomic-%d-%d.jpg", i, iter))
				if err := writeAtomic(target, []byte("fresh-atomic-payload")); err != nil {
					errs <- fmt.Errorf("worker %d writeAtomic %d: %w", i, iter, err)
					return
				}
			}
		})
	}
	wg.Go(func() {
		for range 8 {
			if err := svc.cleanupOrphans(ctx); err != nil {
				errs <- fmt.Errorf("concurrent cleanupOrphans: %w", err)
				return
			}
			time.Sleep(2 * time.Millisecond)
		}
	})
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if err := svc.WaitOrphanCleanup(ctx); err != nil {
		t.Fatalf("WaitOrphanCleanup: %v", err)
	}

	// Referenced thumbnail (even if backdated older than 2 minutes) must never be deleted.
	meta, ok, err := svc.metadata(ctx, first.SeriesID)
	if err != nil || !ok {
		t.Fatalf("series thumbnail metadata missing: ok=%v err=%v", ok, err)
	}
	refPath := svc.origSeriesPath(meta.Path)
	if err := os.Chtimes(refPath, oldTime, oldTime); err != nil {
		t.Fatalf("backdate referenced thumbnail: %v", err)
	}
	if err := svc.cleanupOrphans(ctx); err != nil {
		t.Fatalf("final cleanupOrphans: %v", err)
	}

	if _, err := os.Stat(oldOrphan); !os.IsNotExist(err) {
		t.Fatalf("old orphan %s should have been deleted, err=%v", oldOrphan, err)
	}
	for label, p := range map[string]string{
		"fresh orphan":         freshOrphan,
		"dot temp file":        dotTemp,
		"referenced thumbnail": refPath,
		"atomic target":        filepath.Join(root, "atomic-0-0.jpg"),
	} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("%s (%s) was wrongly removed: %v", label, p, err)
		}
	}

	// Verify Service.Close cancels a pending delayed orphan cleanup immediately.
	orphanCleanupDelay = 10 * time.Second
	svc2, err := NewWithDataDir(store, root, dataDir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	closeStart := time.Now()
	svc2.Close()
	if elapsed := time.Since(closeStart); elapsed > time.Second {
		t.Fatalf("Service.Close took %v while cancelling delayed cleanupOrphans", elapsed)
	}
}

func TestMigrateLegacyBangumiCoversConcurrentReadAndAtomicity(t *testing.T) {
	origDelay, origBatch, origYield := legacyMigrationDelay, legacyMigrateBatchSize, legacyMigrateYield
	legacyMigrationDelay = 0
	legacyMigrateBatchSize = 8
	legacyMigrateYield = 2 * time.Millisecond
	t.Cleanup(func() {
		legacyMigrationDelay = origDelay
		legacyMigrateBatchSize = origBatch
		legacyMigrateYield = origYield
	})

	store, _, _ := thumbnailTestStore(t)
	dataDir := t.TempDir()
	root := filepath.Join(dataDir, "thumbnails", "series")
	newBgmDir := filepath.Join(dataDir, "thumbnails", "bangumi")
	legacyDir := filepath.Join(dataDir, "bangumi")
	if err := os.MkdirAll(newBgmDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(legacyDir, 0o700); err != nil {
		t.Fatal(err)
	}

	const totalCovers = 64
	for i := 1; i <= totalCovers; i++ {
		base := fmt.Sprintf("bgm_%d.jpg", 1000+i)
		payload := fmt.Appendf(nil, "cover-%d", i)
		if err := os.WriteFile(filepath.Join(legacyDir, base), payload, 0o600); err != nil {
			t.Fatal(err)
		}
		if i%2 == 1 {
			if err := os.WriteFile(filepath.Join(legacyDir, base+".public"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}

	svc, err := NewWithDataDir(store, root, dataDir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	// Hammer concurrent readBangumiCover calls while background migration runs.
	var wg sync.WaitGroup
	errs := make(chan error, 32)
	for r := range 4 {
		wg.Go(func() {
			for iter := range 3 {
				for i := 1; i <= totalCovers; i++ {
					target := filepath.Join(newBgmDir, fmt.Sprintf("bgm_%d.jpg", 1000+i))
					isPublic := i%2 == 1
					start := time.Now()
					gotPublic := svc.readBangumiCover(target, true)
					if dur := time.Since(start); dur > 500*time.Millisecond {
						errs <- fmt.Errorf("reader %d iter %d cover %d blocked %v on readBangumiCover", r, iter, i, dur)
						return
					}
					if !isPublic && len(gotPublic) > 0 {
						errs <- fmt.Errorf("private cover %d leaked under publicOnly=true during migration", i)
						return
					}
					gotAll := svc.readBangumiCover(target, false)
					if len(gotAll) == 0 {
						errs <- fmt.Errorf("cover %d temporarily unreadable during migration", i)
						return
					}
				}
			}
		})
	}

	if err := svc.WaitLegacyMigration(t.Context()); err != nil {
		t.Fatalf("WaitLegacyMigration: %v", err)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}

	// Verify final on-disk state preserves exact .public vs private isolation.
	for i := 1; i <= totalCovers; i++ {
		target := filepath.Join(newBgmDir, fmt.Sprintf("bgm_%d.jpg", 1000+i))
		isPublic := i%2 == 1
		if raw := svc.readBangumiCover(target, false); string(raw) != fmt.Sprintf("cover-%d", i) {
			t.Fatalf("migrated cover %d bytes = %q", i, raw)
		}
		gotPub := svc.readBangumiCover(target, true)
		if isPublic && len(gotPub) == 0 {
			t.Fatalf("public cover %d lost .public marker after migration", i)
		}
		if !isPublic && len(gotPub) != 0 {
			t.Fatalf("private cover %d gained .public marker after migration", i)
		}
	}
}

func TestBangumiStatsMemoryIndexZeroDiskIncrementalAndClear(t *testing.T) {
	store, _, _ := thumbnailTestStore(t)
	dataDir := t.TempDir()
	root := filepath.Join(dataDir, "thumbnails", "series")
	svc, err := NewWithDataDir(store, root, dataDir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	ctx := database.WithUserScope(t.Context(), database.UserScope{
		UserID: database.PrimaryAdminUserID, IsAdmin: true, AllowNSFW: true, ShowNSFW: true,
	})

	// Seed 3 Bangumi covers on disk before the initial lazy BangumiStats load.
	var wantBytes int64
	for i := 1; i <= 3; i++ {
		raw := bytes.Repeat([]byte{byte('a' + i)}, 100*i)
		wantBytes += int64(len(raw))
		if err := os.WriteFile(filepath.Join(svc.bgmDir, fmt.Sprintf("bgm_%d.jpg", i)), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	// Non-.jpg sidecars must be ignored.
	if err := os.WriteFile(filepath.Join(svc.bgmDir, "bgm_1.jpg.public"), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	st1, err := svc.BangumiStats(ctx)
	if err != nil {
		t.Fatalf("first BangumiStats: %v", err)
	}
	if st1.Files != 3 || st1.Bytes != wantBytes {
		t.Fatalf("first BangumiStats = %+v, want files=3 bytes=%d", st1, wantBytes)
	}

	// Prove the second BangumiStats call performs zero disk ReadDir/Stat by temporarily moving bgmDir away.
	hiddenDir := svc.bgmDir + ".moved"
	if err := os.Rename(svc.bgmDir, hiddenDir); err != nil {
		t.Fatalf("rename bgmDir: %v", err)
	}
	st2, err := svc.BangumiStats(ctx)
	restoreErr := os.Rename(hiddenDir, svc.bgmDir)
	if restoreErr != nil {
		t.Fatalf("restore bgmDir: %v", restoreErr)
	}
	if err != nil {
		t.Fatalf("second BangumiStats unexpectedly failed: %v", err)
	}
	if st2 != st1 {
		t.Fatalf("second BangumiStats = %+v, want cached %+v", st2, st1)
	}

	// Incremental maintenance via fetchBangumiCover (GetOrFetchBangumiCover).
	pngBytes := testPNG(t, 40, 60)
	svc.SetBangumiCoverFetcher(func(_ context.Context, _ string, _ int64) ([]byte, error) {
		return pngBytes, nil
	})
	fetched, err := svc.GetOrFetchBangumiCover(ctx, 9001, "")
	if err != nil || len(fetched.Bytes) == 0 {
		t.Fatalf("GetOrFetchBangumiCover: len=%d err=%v", len(fetched.Bytes), err)
	}
	st3, err := svc.BangumiStats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// BangumiStats tracks raw master file size stored zero-transcode in bangumi/originals/.
	if st3.Files != 4 || st3.Bytes != wantBytes+int64(len(pngBytes)) {
		t.Fatalf("BangumiStats after fetch = %+v, want files=4 bytes=%d", st3, wantBytes+int64(len(pngBytes)))
	}

	// ClearBangumiCovers resets the in-memory index directly to (0, 0).
	if err := svc.ClearBangumiCovers(ctx); err != nil {
		t.Fatalf("ClearBangumiCovers: %v", err)
	}
	st4, err := svc.BangumiStats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st4.Files != 0 || st4.Bytes != 0 {
		t.Fatalf("BangumiStats after Clear = %+v, want (0, 0)", st4)
	}
}

func TestThumbnailStatsRollupAndClearZeroing(t *testing.T) {
	store, first, _ := thumbnailTestStore(t)
	svc, err := New(store, filepath.Join(t.TempDir(), "thumbs"), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	ctx := t.Context()
	if err := svc.Generate(ctx, first, testPNG(t, 40, 60)); err != nil {
		t.Fatalf("Generate: %v", err)
	}
	st, err := svc.Stats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st.Files != 1 || st.Bytes <= 0 {
		t.Fatalf("Stats after Generate = %+v, want files=1 bytes>0", st)
	}

	// Verify Clear performs double-insurance zeroing even if global_stats_rollup drifted.
	if _, err := store.DB().ExecContext(ctx, `UPDATE global_stats_rollup SET thumb_count=77, thumb_bytes=77777 WHERE id=1`); err != nil {
		t.Fatal(err)
	}
	if err := svc.Clear(ctx); err != nil {
		t.Fatalf("Clear: %v", err)
	}
	st, err = svc.Stats(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if st.Files != 0 || st.Bytes != 0 {
		t.Fatalf("Stats after Clear = %+v, want (0, 0)", st)
	}
}

func TestClearBangumiCoversReleasesLockBeforeDBWriteAndSelfHealsOnDiskError(t *testing.T) {
	ctx := t.Context()
	dbPath := filepath.Join(t.TempDir(), "bgm-clear-lock.db")
	store, err := database.OpenTestStore(t, dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib1", Name: "Lib 1", RootCID: "r1", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339)
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,created_at,updated_at,seen_scan_id)
VALUES('s1','lib1','c1','Work 1','Work 1',?,?,'sc1')`, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series_metadata(series_id,bgm_subject_id,bgm_cover_path,updated_at)
VALUES('s1',1001,'bgm_1001.jpg',?)`, now); err != nil {
		t.Fatal(err)
	}

	svc, err := New(store, filepath.Join(t.TempDir(), "thumbs"), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	coverPath := filepath.Join(svc.bgmDir, "bgm_1001.jpg")
	if err := os.WriteFile(coverPath, []byte("fake-jpg-1001"), 0o600); err != nil {
		t.Fatal(err)
	}
	if st, err := svc.BangumiStats(ctx); err != nil || st.Files != 1 {
		t.Fatalf("initial BangumiStats = %+v, err=%v", st, err)
	}

	// Part 1: Hold SQLite exclusive write lock; ClearBangumiCovers must release bgmMu
	// BEFORE waiting on SQLite so BangumiStats and readBangumiCover never block.
	locker, err := sql.Open("sqlite", database.SQLiteFileURI(dbPath, "_txlock=immediate&_pragma=busy_timeout(0)"))
	if err != nil {
		t.Fatal(err)
	}
	defer locker.Close()
	lockTx, err := locker.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}

	clearDone := make(chan error, 1)
	go func() {
		clearDone <- svc.ClearBangumiCovers(ctx)
	}()

	// Wait until ClearBangumiCovers finishes the disk clear phase and is blocked on SQLite.
	deadline := time.Now().Add(3 * time.Second)
	for {
		if _, statErr := os.Stat(coverPath); errors.Is(statErr, os.ErrNotExist) {
			break
		}
		if time.Now().After(deadline) {
			_ = lockTx.Rollback()
			t.Fatal("ClearBangumiCovers did not clear bgmDir in time")
		}
		time.Sleep(10 * time.Millisecond)
	}
	select {
	case err := <-clearDone:
		_ = lockTx.Rollback()
		t.Fatalf("ClearBangumiCovers unexpectedly returned while SQLite write lock was held: %v", err)
	default:
	}

	// Verify BangumiStats and readBangumiCover do not block on bgmMu while SQLite lock is held.
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		st, err := svc.BangumiStats(ctx)
		if err != nil || st.Files != 0 || st.Bytes != 0 {
			t.Errorf("BangumiStats during SQLite lock = %+v, err=%v", st, err)
		}
		if raw := svc.readBangumiCover(coverPath, false); raw != nil {
			t.Errorf("readBangumiCover during SQLite lock returned %d bytes, want nil", len(raw))
		}
	}()
	select {
	case <-readDone:
	case <-time.After(500 * time.Millisecond):
		_ = lockTx.Rollback()
		t.Fatal("BangumiStats / readBangumiCover blocked on bgmMu while ClearBangumiCovers waited for SQLite lock")
	}

	if err := lockTx.Rollback(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-clearDone:
		if err != nil {
			t.Fatalf("ClearBangumiCovers after lock release: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("ClearBangumiCovers did not finish after SQLite lock release")
	}
	var dbCoverPath string
	if err := store.DB().QueryRowContext(ctx, `SELECT bgm_cover_path FROM series_metadata WHERE series_id='s1'`).Scan(&dbCoverPath); err != nil {
		t.Fatal(err)
	}
	if dbCoverPath != "" {
		t.Fatalf("series_metadata.bgm_cover_path = %q, want empty", dbCoverPath)
	}

	// Part 2: Mid-clear disk error must leave bgmStatsLoaded=false so BangumiStats self-heals.
	cover2 := filepath.Join(svc.bgmDir, "bgm_2002.jpg")
	if err := os.WriteFile(cover2, []byte("fake-jpg-2002-payload"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Reset loaded flag and warm in-memory stats so files=1.
	svc.bgmMu.Lock()
	svc.bgmStatsLoaded = false
	svc.bgmMu.Unlock()
	if st, err := svc.BangumiStats(ctx); err != nil || st.Files != 1 {
		t.Fatalf("BangumiStats before partial error = %+v, err=%v", st, err)
	}

	// Point legacyBgmDir to a regular file so os.ReadDir fails AFTER os.RemoveAll(s.bgmDir).
	badLegacy := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(badLegacy, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	svc.legacyBgmDir = badLegacy
	if err := svc.ClearBangumiCovers(ctx); err == nil {
		t.Fatal("expected ClearBangumiCovers to fail when legacyBgmDir is a file")
	}
	svc.bgmMu.RLock()
	loadedAfterErr := svc.bgmStatsLoaded
	svc.bgmMu.RUnlock()
	if loadedAfterErr {
		t.Fatal("bgmStatsLoaded must be reset to false after mid-clear disk error")
	}

	// Clear broken legacy path and verify BangumiStats rescans disk and self-heals to (0, 0).
	svc.legacyBgmDir = ""
	stHealed, err := svc.BangumiStats(ctx)
	if err != nil || stHealed.Files != 0 || stHealed.Bytes != 0 {
		t.Fatalf("self-healed BangumiStats = %+v, err=%v, want (0, 0)", stHealed, err)
	}
}

func TestBangumiPreviewURLNeverOverwritesCanonicalSubjectCover(t *testing.T) {
	store, _, _ := thumbnailTestStore(t)
	dataDir := t.TempDir()
	svc, err := NewWithDataDir(store, filepath.Join(dataDir, "thumbnails", "series"), dataDir, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	makeSolidJPEG := func(c color.RGBA) []byte {
		t.Helper()
		img := image.NewRGBA(image.Rect(0, 0, 24, 32))
		for y := range 32 {
			for x := range 24 {
				img.SetRGBA(x, y, c)
			}
		}
		var buf bytes.Buffer
		if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 95}); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}
	previewRedJPEG := makeSolidJPEG(color.RGBA{R: 225, G: 20, B: 20, A: 255})
	canonicalBlueJPEG := makeSolidJPEG(color.RGBA{R: 20, G: 40, B: 230, A: 255})

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/jpeg")
		switch r.URL.Path {
		case "/preview.jpg":
			_, _ = w.Write(previewRedJPEG)
		case "/canonical.jpg":
			_, _ = w.Write(canonicalBlueJPEG)
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()

	svc.SetBangumiCoverFetcher(func(ctx context.Context, coverURL string, _ int64) ([]byte, error) {
		target := coverURL
		if target == "" {
			target = ts.URL + "/canonical.jpg"
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
		if err != nil {
			return nil, err
		}
		resp, err := ts.Client().Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("unexpected status %d", resp.StatusCode)
		}
		return io.ReadAll(resp.Body)
	})

	const subjectID int64 = 424242
	previewURL := ts.URL + "/preview.jpg"
	adminCtx := database.WithUserScope(t.Context(), database.UserScope{
		UserID:    "admin",
		IsAdmin:   true,
		AllowNSFW: true,
		ShowNSFW:  true,
	})

	// 1. Fetch custom previewURL first: must write only to preview_<id>_<sha256>.jpg.
	prevData, err := svc.GetOrFetchBangumiCover(adminCtx, subjectID, previewURL)
	if err != nil || len(prevData.Bytes) == 0 {
		t.Fatalf("preview fetch failed: len=%d err=%v", len(prevData.Bytes), err)
	}
	canonicalPath := filepath.Join(svc.bgmOrigDir, fmt.Sprintf("bgm_%d.common.jpg", subjectID))
	legacyCanonicalPath := filepath.Join(svc.bgmDir, fmt.Sprintf("bgm_%d.jpg", subjectID))
	previewSum := sha256.Sum256([]byte(previewURL))
	previewPath := filepath.Join(svc.bgmDir, fmt.Sprintf("preview_%d_%x.jpg", subjectID, previewSum))

	if _, err := os.Stat(canonicalPath); !os.IsNotExist(err) {
		t.Fatalf("preview fetch unexpectedly created canonical cover %q (stat err=%v)", canonicalPath, err)
	}
	if _, err := os.Stat(legacyCanonicalPath); !os.IsNotExist(err) {
		t.Fatalf("preview fetch unexpectedly created legacy canonical cover %q (stat err=%v)", legacyCanonicalPath, err)
	}
	previewDiskBytes, err := os.ReadFile(previewPath)
	if err != nil || len(previewDiskBytes) == 0 {
		t.Fatalf("expected isolated preview file %q on disk: err=%v", previewPath, err)
	}

	// 2. Fetch canonical cover for the same subjectID: must write raw canonical blue image to originals/bgm_<id>.common.jpg.
	canonData, err := svc.GetOrFetchBangumiCover(adminCtx, subjectID, "")
	if err != nil || len(canonData.Bytes) == 0 {
		t.Fatalf("canonical fetch failed: len=%d err=%v", len(canonData.Bytes), err)
	}
	defaultSpec := DefaultCoverPreset()
	wantPrevCompressed, _, _, err := encodeCoverJPEG(previewRedJPEG, defaultSpec.MaxEdge, defaultSpec.Quality)
	if err != nil {
		t.Fatal(err)
	}

	canonicalDiskBytes, err := os.ReadFile(canonicalPath)
	if err != nil {
		t.Fatalf("read canonical cover %q: %v", canonicalPath, err)
	}
	if !bytes.Equal(canonicalDiskBytes, canonicalBlueJPEG) {
		t.Fatalf("canonical cover bytes mismatch (got %d bytes, want %d bytes of raw canonical blue image)", len(canonicalDiskBytes), len(canonicalBlueJPEG))
	}
	if bytes.Equal(canonicalDiskBytes, wantPrevCompressed) {
		t.Fatal("canonical cover bytes match preview red image instead of canonical blue image")
	}

	// Verify decoded pixel color of canonical (blue) vs preview (red) files on disk.
	canonImg, err := jpeg.Decode(bytes.NewReader(canonicalDiskBytes))
	if err != nil {
		t.Fatalf("decode canonical JPEG: %v", err)
	}
	cr, _, cb, _ := canonImg.At(12, 16).RGBA()
	if cb>>8 < 180 || cr>>8 > 60 {
		t.Fatalf("canonical cover center pixel = R:%d B:%d, want blue", cr>>8, cb>>8)
	}

	previewDiskAfter, err := os.ReadFile(previewPath)
	if err != nil || !bytes.Equal(previewDiskAfter, wantPrevCompressed) {
		t.Fatalf("preview cover %q missing or altered after canonical fetch: err=%v", previewPath, err)
	}
	prevImg, err := jpeg.Decode(bytes.NewReader(previewDiskAfter))
	if err != nil {
		t.Fatalf("decode preview JPEG: %v", err)
	}
	pr, _, pb, _ := prevImg.At(12, 16).RGBA()
	if pr>>8 < 180 || pb>>8 > 60 {
		t.Fatalf("preview cover center pixel = R:%d B:%d, want red", pr>>8, pb>>8)
	}

	// 3. Re-fetching a second preview URL must still leave canonical master untouched.
	secondPreviewURL := ts.URL + "/preview.jpg?alt=2"
	if _, err := svc.GetOrFetchBangumiCover(adminCtx, subjectID, secondPreviewURL); err != nil {
		t.Fatalf("second preview fetch failed: %v", err)
	}
	canonicalDiskFinal, err := os.ReadFile(canonicalPath)
	if err != nil || !bytes.Equal(canonicalDiskFinal, canonicalBlueJPEG) {
		t.Fatalf("canonical cover overwritten by subsequent preview fetch: err=%v", err)
	}
}
