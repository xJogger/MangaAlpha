package kobo

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/archive"
	"github.com/xJogger/fake-komga-115/internal/cache"
	"github.com/xJogger/fake-komga-115/internal/database"
)

func TestRemoteMountKoboSyncAndPreconvertGuard(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store, err := database.Open(filepath.Join(dir, "kobo-remote-guard.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	if hard, pw := classifyPreconvertHardError(archive.ErrVirtualRemoteBook); !hard || pw {
		t.Fatalf("classifyPreconvertHardError(ErrVirtualRemoteBook) = (%v,%v), want (true,false)", hard, pw)
	}

	suwAcct, err := store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name: "Suw", Kind: database.RemoteAccountKindSuwayomi, BaseURL: "http://suw.example.invalid",
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib_suw", Name: "SUW", ProviderType: database.ProviderSuwayomi,
		RemoteAccountID: suwAcct.ID, RemoteTargetID: "all", RootCID: "suwayomi:" + suwAcct.ID + ":all", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, stmt := range []string{
		`INSERT INTO series(id,short_id,library_id,cid,name,relative_path,one_shot,books_count,created_at,updated_at,seen_scan_id)
		 VALUES('ser_suw','SERSUW0000001','lib_suw','c1','SuwManga','SUW/SuwManga',0,1,'` + now + `','` + now + `','s1')`,
		`INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,number_sort,created_at,updated_at,seen_scan_id)
		 VALUES('bk_suw','BKSUW00000001','ser_suw','lib_suw','suwayomi:ch:1','c1','Ch01.cbz',0,'','',1,'` + now + `','` + now + `','s1')`,
	} {
		if _, err := store.DB().ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}

	user, err := store.CreateUser(ctx, database.CreateUserInput{
		Username: "kobo-remote-owner", Password: t.Name() + "-pass", AllLibraries: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx = database.WithUserScope(ctx, user.Scope())

	col, err := store.CreateCollection(ctx, "KoboRemoteCol", false, []string{"ser_suw"})
	if err != nil {
		t.Fatal(err)
	}
	koboOn := true
	if _, err := store.UpdateCollection(ctx, col.ID, nil, nil, nil, &koboOn); err != nil {
		t.Fatal(err)
	}
	dev, err := store.CreateKoboDevice(ctx, "Clara", "kobo-remote-digest", "")
	if err != nil {
		t.Fatal(err)
	}

	// nil archive service proves PlanSync and background enqueue NEVER touch archive bytes.
	cacheMgr, err := cache.New(store, filepath.Join(dir, "cache"))
	if err != nil {
		t.Fatal(err)
	}
	archSvc := archive.NewService(store, nil, cacheMgr, nil)
	defer archSvc.Close()

	svc, err := NewService(ctx, dir, store, archSvc)
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	plan, err := svc.PlanSync(ctx, dev.ID)
	if err != nil {
		t.Fatalf("PlanSync: %v", err)
	}
	if len(plan.Books) != 1 || plan.Books[0].ID != "bk_suw" {
		t.Fatalf("PlanSync books = %+v, want [bk_suw]", plan.Books)
	}
	if enq := svc.EnqueueSyncedWindowForDevice(ctx, dev.ID); enq != 0 {
		t.Fatalf("EnqueueSyncedWindowForDevice enqueued %d remote mount books, want 0", enq)
	}
	if err := svc.EnqueueSyncedBooks(ctx, dev.ID); err != nil {
		t.Fatalf("EnqueueSyncedBooks: %v", err)
	}
}

func TestRemoteMountKoboMixedUnionWindowAndEnqueueGuards(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store, err := database.Open(filepath.Join(dir, "kobo-mixed-union.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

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

	localRoot1 := t.TempDir()
	localRoot2 := t.TempDir()
	for _, lib := range []database.Library{
		{ID: "lib_loc1", Name: "Loc1", ProviderType: database.ProviderLocal, RootCID: "local:" + localRoot1, RootPath: localRoot1, Enabled: true},
		{ID: "lib_loc2", Name: "Loc2", ProviderType: database.ProviderLocal, RootCID: "local:" + localRoot2, RootPath: localRoot2, Enabled: true},
		{ID: "lib_rma", Name: "RMA", ProviderType: database.ProviderRemoteMA, RemoteAccountID: maAcct.ID, RemoteTargetID: "L1", RootCID: "remotema:" + maAcct.ID + ":L1", Enabled: true},
		{ID: "lib_suw", Name: "SUW", ProviderType: database.ProviderSuwayomi, RemoteAccountID: suwAcct.ID, RemoteTargetID: "all", RootCID: "suwayomi:" + suwAcct.ID + ":all", Enabled: true},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	// Union A: [local (#1), suwayomi (#2)] with 12 virtual-only suwayomi chapters (numbers 1..12, size=0)
	// and 1 physical local comic (number 13, size=2048). The 12 virtual chapters must NOT starve the 10-book window!
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,short_id,library_id,cid,name,relative_path,one_shot,books_count,created_at,updated_at,seen_scan_id) VALUES
 ('s_loc1','SLOC100000001','lib_loc1','ca','SeriesA','Loc1/SeriesA',0,1,?,?,'s1'),
 ('s_suw','SSUW100000001','lib_suw','ca','SeriesA','SUW/SeriesA',0,12,?,?,'s1'),
 ('s_rma','SRMA100000001','lib_rma','cb','SeriesB','RMA/SeriesB',0,2,?,?,'s1'),
 ('s_loc2','SLOC200000001','lib_loc2','cb','SeriesB','Loc2/SeriesB',0,2,?,?,'s1')`,
		now, now, now, now, now, now, now, now); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 12; i++ {
		if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,number_sort,created_at,updated_at,seen_scan_id)
VALUES(?,?, 's_suw','lib_suw',?,'ca',?,0,'','',?,?,?,'s1')`,
			fmt.Sprintf("bk_suw_%02d", i), fmt.Sprintf("BKSUW000000%02d", i),
			fmt.Sprintf("suwayomi:ch:%d", i), fmt.Sprintf("Ch%02d.cbz", i), float64(i), now, now); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,number_sort,created_at,updated_at,seen_scan_id) VALUES
 ('bk_loc1_13','BKLOC10000013','s_loc1','lib_loc1','/SeriesA/Vol13.cbz','ca','Vol13.cbz',2048,'','',13,?,?,'s1'),
 ('bk_rma_b1','BKRMAB1000001','s_rma','lib_rma','rma:b1','cb','Both.cbz',0,'','',1,?,?,'s1'),
 ('bk_loc2_b1','BKLOC2B100001','s_loc2','lib_loc2','/SeriesB/Both.cbz','cb','Both.cbz',4096,'','',1,?,?,'s1'),
 ('bk_loc2_b2','BKLOC2B200002','s_loc2','lib_loc2','/SeriesB/LocalOnly.cbz','cb','LocalOnly.cbz',4096,'','',2,?,?,'s1')`,
		now, now, now, now, now, now, now, now); err != nil {
		t.Fatal(err)
	}

	uLocalFirst, _, err := store.CreateUnionLibrary(ctx, "LocalPlusSuwayomi", true, []string{"lib_loc1", "lib_suw"})
	if err != nil {
		t.Fatalf("CreateUnionLibrary(local+suwayomi): %v", err)
	}
	// Union B: [remote_ma (#1), local (#2)] — Both.cbz has winning source remote_ma (MUST skip),
	// while LocalOnly.cbz has winning source local (MUST enqueue)!
	uRemoteFirst, _, err := store.CreateUnionLibrary(ctx, "RemotePlusLocal", true, []string{"lib_rma", "lib_loc2"})
	if err != nil {
		t.Fatalf("CreateUnionLibrary(remote_ma+local): %v", err)
	}

	user, err := store.CreateUser(ctx, database.CreateUserInput{
		Username: "kobo-mixed-owner", Password: t.Name() + "-pass", AllLibraries: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	userCtx := database.WithUserScope(ctx, user.Scope())

	// Lookup materialized union series IDs.
	uSeriesA, _, err := store.SeriesPage(userCtx, database.SeriesQuery{LibraryIDs: []string{uLocalFirst.ID}, Unpaged: true})
	if err != nil || len(uSeriesA) != 1 {
		t.Fatalf("union A series = %+v err=%v", uSeriesA, err)
	}
	uSeriesB, _, err := store.SeriesPage(userCtx, database.SeriesQuery{LibraryIDs: []string{uRemoteFirst.ID}, Unpaged: true})
	if err != nil || len(uSeriesB) != 1 {
		t.Fatalf("union B series = %+v err=%v", uSeriesB, err)
	}

	col, err := store.CreateCollection(userCtx, "MixedUnionKoboCol", false, []string{uSeriesA[0].ID, uSeriesB[0].ID})
	if err != nil {
		t.Fatal(err)
	}
	koboOn := true
	if _, err := store.UpdateCollection(userCtx, col.ID, nil, nil, nil, &koboOn); err != nil {
		t.Fatal(err)
	}
	dev, err := store.CreateKoboDevice(userCtx, "Libra", "kobo-mixed-digest", "")
	if err != nil {
		t.Fatal(err)
	}

	cacheMgr, err := cache.New(store, filepath.Join(dir, "cache"))
	if err != nil {
		t.Fatal(err)
	}
	archSvc := archive.NewService(store, nil, cacheMgr, nil)
	defer archSvc.Close()

	svc, err := NewService(ctx, dir, store, archSvc)
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	// Pause queue worker by passing nil archive service? No — check PlanSync and speculative skip set + EnqueueComics.
	plan, err := svc.PlanSync(userCtx, dev.ID)
	if err != nil {
		t.Fatalf("PlanSync: %v", err)
	}
	if len(plan.Books) != 15 {
		t.Fatalf("PlanSync expected 15 total books (12 suwayomi + 1 local + 2 unionB), got %d", len(plan.Books))
	}

	// Verify speculativeSkipRemoteMountBookSet marks all 12 suwayomi-only books AND Both.cbz (remote_ma #1),
	// while keeping ONLY Vol13.cbz and LocalOnly.cbz eligible!
	skip := svc.speculativeSkipRemoteMountBookSet(userCtx, plan.Books)
	var eligibleNames []string
	for _, b := range plan.Books {
		if !skip[b.ID] {
			eligibleNames = append(eligibleNames, b.Name)
		}
	}
	if len(eligibleNames) != 2 {
		t.Fatalf("eligible speculative books = %v, want exactly [Vol13.cbz, LocalOnly.cbz]", eligibleNames)
	}
	hasVol13, hasLocalOnly := false, false
	for _, name := range eligibleNames {
		if name == "Vol13.cbz" {
			hasVol13 = true
		}
		if name == "LocalOnly.cbz" {
			hasLocalOnly = true
		}
	}
	if !hasVol13 || !hasLocalOnly {
		t.Fatalf("eligible speculative books = %v, want [Vol13.cbz, LocalOnly.cbz]", eligibleNames)
	}

	// Verify EnqueueSyncedWindowForDevice skips the 12 virtual chapters without filling the 10-book window
	// and enqueues exactly the 2 physical-winning books!
	if enq := svc.EnqueueSyncedWindowForDevice(userCtx, dev.ID); enq != 2 {
		t.Fatalf("EnqueueSyncedWindowForDevice = %d, want 2 (12 virtual chapters must not starve 10-book window)", enq)
	}

	// Verify EnqueueComics(..., explicit=false) on Union B books enqueues only LocalOnly.cbz (1) and skips Both.cbz!
	uBooksB, _, err := store.BooksPage(userCtx, database.BookQuery{LibraryIDs: []string{uRemoteFirst.ID}, Unpaged: true})
	if err != nil {
		t.Fatal(err)
	}
	// Clear queue state via fresh Service to test EnqueueComics directly without deduplication against the earlier enqueue.
	svc2, err := NewService(ctx, t.TempDir(), store, archSvc)
	if err != nil {
		t.Fatal(err)
	}
	defer svc2.Close()
	enqB, err := svc2.EnqueueComics(userCtx, dev.ID, uBooksB, false)
	if err != nil {
		t.Fatalf("EnqueueComics(unionB, explicit=false): %v", err)
	}
	if enqB != 1 {
		t.Fatalf("EnqueueComics(unionB, explicit=false) = %d, want 1 (only LocalOnly.cbz)", enqB)
	}
}

func TestRemoteMountKoboRestrictedSubAccountMixedUnionGuard(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	store, err := database.Open(filepath.Join(dir, "kobo-restricted-mixed.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	suwAcct, err := store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name: "Suw", Kind: database.RemoteAccountKindSuwayomi, BaseURL: "http://suw.example.invalid",
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	maAcct, err := store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name: "MA", Kind: database.RemoteAccountKindMangaAlpha, BaseURL: "https://ma.example.invalid",
	}, false)
	if err != nil {
		t.Fatal(err)
	}

	localRoot := t.TempDir()
	for _, lib := range []database.Library{
		{ID: "lib_loc", Name: "Loc", ProviderType: database.ProviderLocal, RootCID: "local:" + localRoot, RootPath: localRoot, Enabled: true},
		{ID: "lib_suw", Name: "Suw", ProviderType: database.ProviderSuwayomi, RemoteAccountID: suwAcct.ID, RemoteTargetID: "all", RootCID: "suwayomi:" + suwAcct.ID + ":all", Enabled: true},
		{ID: "lib_rma", Name: "RMA", ProviderType: database.ProviderRemoteMA, RemoteAccountID: maAcct.ID, RemoteTargetID: "L1", RootCID: "remotema:" + maAcct.ID + ":L1", Enabled: true},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,short_id,library_id,cid,name,relative_path,one_shot,books_count,created_at,updated_at,seen_scan_id) VALUES
 ('s_loc','SLOC000000001','lib_loc','c1','MixTitle','Loc/MixTitle',0,2,?,?,'s1'),
 ('s_suw','SSUW000000001','lib_suw','suwayomi:manga:1','MixTitle','Suw/MixTitle',0,3,?,?,'s1'),
 ('s_rma','SRMA000000001','lib_rma','rma:series:1','PureVirt','RMA/PureVirt',0,1,?,?,'s1')`,
		now, now, now, now, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,number_sort,created_at,updated_at,seen_scan_id) VALUES
 ('b_suw_1','BSUW100000001','s_suw','lib_suw','suwayomi:ch:1','suwayomi:manga:1','Ch01.cbz',0,'','',1,?,?,'s1'),
 ('b_suw_2','BSUW200000002','s_suw','lib_suw','suwayomi:ch:2','suwayomi:manga:1','Ch02.cbz',0,'','',2,?,?,'s1'),
 ('b_suw_e','BSUWE00000003','s_suw','lib_suw','suwayomi:ch:3','suwayomi:manga:1','VirtOnly.epub',0,'','',3,?,?,'s1'),
 ('b_loc_4','BLOC400000004','s_loc','lib_loc','/MixTitle/Vol04.cbz','c1','Vol04.cbz',4096,'','',4,?,?,'s1'),
 ('b_loc_e','BLOCE00000005','s_loc','lib_loc','/MixTitle/Phys.epub','c1','Phys.epub',2048,'','',5,?,?,'s1'),
 ('b_rma_1','BRMA100000001','s_rma','lib_rma','rma:book:1','rma:series:1','PureVirtVol01.cbz',0,'','',1,?,?,'s1')`,
		now, now, now, now, now, now, now, now, now, now, now, now); err != nil {
		t.Fatal(err)
	}

	uMixed, _, err := store.CreateUnionLibrary(ctx, "RestrictedMixedUnion", true, []string{"lib_loc", "lib_suw"})
	if err != nil {
		t.Fatal(err)
	}
	uPureVirt, _, err := store.CreateUnionLibrary(ctx, "RestrictedPureVirtUnion", true, []string{"lib_rma"})
	if err != nil {
		t.Fatal(err)
	}

	// Restricted sub-account: AllLibraries=false, granted ONLY the top-level union libraries (NOT member libraries).
	restricted, err := store.CreateUser(ctx, database.CreateUserInput{
		Username:          "kobo-restricted-sub",
		Password:          t.Name() + "-pass",
		AllLibraries:      false,
		AllowedLibraryIDs: []string{uMixed.ID, uPureVirt.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	subCtx := database.WithUserScope(ctx, restricted.Scope())

	// Sanity check: LibraryBasic prunes UnionLayers to empty for restricted users.
	basicMixed, err := store.LibraryBasic(subCtx, uMixed.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(basicMixed.UnionLayers) != 0 {
		t.Fatalf("expected pruned UnionLayers for restricted user, got %+v", basicMixed.UnionLayers)
	}

	mixedSeries, _, err := store.SeriesPage(subCtx, database.SeriesQuery{LibraryIDs: []string{uMixed.ID}, Unpaged: true})
	if err != nil || len(mixedSeries) != 1 {
		t.Fatalf("SeriesPage(uMixed) = %+v err=%v", mixedSeries, err)
	}
	pureSeries, _, err := store.SeriesPage(subCtx, database.SeriesQuery{LibraryIDs: []string{uPureVirt.ID}, Unpaged: true})
	if err != nil || len(pureSeries) != 1 {
		t.Fatalf("SeriesPage(uPureVirt) = %+v err=%v", pureSeries, err)
	}

	col, err := store.CreateCollection(subCtx, "RestrictedUnionCol", false, []string{mixedSeries[0].ID, pureSeries[0].ID})
	if err != nil {
		t.Fatal(err)
	}
	koboOn := true
	if _, err := store.UpdateCollection(subCtx, col.ID, nil, nil, nil, &koboOn); err != nil {
		t.Fatal(err)
	}
	dev, err := store.CreateKoboDevice(subCtx, "SubClara", "kobo-restricted-hash", "")
	if err != nil {
		t.Fatal(err)
	}

	cacheMgr, err := cache.New(store, filepath.Join(dir, "cache"))
	if err != nil {
		t.Fatal(err)
	}
	archSvc := archive.NewService(store, nil, cacheMgr, nil)
	defer archSvc.Close()

	svc, err := NewService(ctx, dir, store, archSvc)
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	// PlanSync must exclude VirtOnly.epub while keeping Ch01.cbz, Ch02.cbz, Vol04.cbz, Phys.epub, PureVirtVol01.cbz (5 books).
	plan, err := svc.PlanSync(subCtx, dev.ID)
	if err != nil {
		t.Fatalf("PlanSync(restricted): %v", err)
	}
	if len(plan.Books) != 5 {
		t.Fatalf("PlanSync(restricted) len=%d books=%+v, want 5 (VirtOnly.epub excluded)", len(plan.Books), plan.Books)
	}
	for _, b := range plan.Books {
		if b.Name == "VirtOnly.epub" {
			t.Fatalf("PlanSync leaked virtual-only EPUB to Kobo: %+v", b)
		}
	}

	// speculativeSkipRemoteMountBookSet must skip Ch01.cbz, Ch02.cbz, PureVirtVol01.cbz and leave Vol04.cbz + Phys.epub unskipped.
	skip := svc.speculativeSkipRemoteMountBookSet(subCtx, plan.Books)
	for _, b := range plan.Books {
		wantSkip := b.Name == "Ch01.cbz" || b.Name == "Ch02.cbz" || b.Name == "PureVirtVol01.cbz"
		if skip[b.ID] != wantSkip {
			t.Fatalf("speculativeSkip[%s]=%v, want %v", b.Name, skip[b.ID], wantSkip)
		}
	}

	// EnqueueSyncedWindowForDevice must enqueue ONLY the 1 physical comic (Vol04.cbz; Phys.epub is passthrough, virtual chapters skipped).
	if enq := svc.EnqueueSyncedWindowForDevice(subCtx, dev.ID); enq != 1 {
		t.Fatalf("EnqueueSyncedWindowForDevice(restricted) = %d, want 1 (Vol04.cbz only)", enq)
	}

	// EnqueueComics(..., explicit=false) on a fresh Service must also enqueue ONLY Vol04.cbz (1).
	svc2, err := NewService(ctx, t.TempDir(), store, archSvc)
	if err != nil {
		t.Fatal(err)
	}
	defer svc2.Close()
	if enq, err := svc2.EnqueueComics(subCtx, dev.ID, plan.Books, false); err != nil || enq != 1 {
		t.Fatalf("EnqueueComics(restricted, explicit=false) = (%d, %v), want (1, nil)", enq, err)
	}
}
