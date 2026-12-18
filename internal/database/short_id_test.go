package database

import (
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/id"
	"github.com/xJogger/fake-komga-115/internal/testsqlplan"
)

func TestShortIDEntityMintingResolutionAndPublicMaps(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store, err := OpenTestStore(t, filepath.Join(t.TempDir(), "shortid.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	// 1. UpsertLibrary with empty ID mints a canonical 13-char TSID for both id and short_id.
	if err := store.UpsertLibrary(ctx, Library{
		Name:         "Auto TSID Lib",
		ProviderType: ProviderLocal,
		RootCID:      "local:auto-tsid",
		RootPath:     "/tmp/auto-tsid",
		Enabled:      true,
	}); err != nil {
		t.Fatalf("UpsertLibrary auto-ID: %v", err)
	}
	libs, err := store.LibrariesBasic(ctx, false)
	if err != nil || len(libs) != 1 {
		t.Fatalf("LibrariesBasic = %d, %v", len(libs), err)
	}
	autoLib := libs[0]
	if !id.IsCanonicalTSID(autoLib.ID) || autoLib.ShortID != autoLib.ID || autoLib.PublicID() != autoLib.ID {
		t.Fatalf("auto-minted library unexpected IDs: id=%q short=%q pub=%q", autoLib.ID, autoLib.ShortID, autoLib.PublicID())
	}

	// 2. UpsertLibrary with legacy ID mints a TSID short_id and preserves it across updates.
	legacyLibID := id.Library("local:legacy-shelf")
	if err := store.UpsertLibrary(ctx, Library{
		ID:           legacyLibID,
		Name:         "Legacy Lib",
		ProviderType: ProviderLocal,
		RootCID:      "local:legacy-shelf",
		RootPath:     "/tmp/legacy-shelf",
		Enabled:      true,
	}); err != nil {
		t.Fatalf("UpsertLibrary legacy: %v", err)
	}
	legLib, err := store.Library(ctx, legacyLibID)
	if err != nil {
		t.Fatalf("Library(legacy): %v", err)
	}
	if !id.IsCanonicalTSID(legLib.ShortID) || legLib.PublicID() != legLib.ShortID {
		t.Fatalf("legacy library short_id invalid: id=%q short=%q", legLib.ID, legLib.ShortID)
	}
	origShortID := legLib.ShortID
	// Update name without passing ShortID: existing short_id MUST be preserved.
	if err := store.UpsertLibrary(ctx, Library{
		ID:           legacyLibID,
		Name:         "Legacy Lib Renamed",
		ProviderType: ProviderLocal,
		RootCID:      "local:legacy-shelf",
		RootPath:     "/tmp/legacy-shelf",
		Enabled:      true,
	}); err != nil {
		t.Fatalf("UpsertLibrary update: %v", err)
	}
	legLib2, err := store.LibraryBasic(ctx, legacyLibID)
	if err != nil || legLib2.ShortID != origShortID {
		t.Fatalf("UpsertLibrary overwrote short_id: before=%q after=%q err=%v", origShortID, legLib2.ShortID, err)
	}

	// 3. Seed legacy series & book with explicit TSID short_ids.
	legacySeriesID := id.Series(legacyLibID, "cid-01")
	seriesShortID := id.NewTSID()
	legacyBookID := id.Book(legacyLibID, "fid-01")
	bookShortID := id.NewTSID()
	now := FormatBatchMillis(time.Date(2026, 6, 11, 12, 0, 0, 0, time.UTC))
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,short_id,library_id,cid,name,relative_path,created_at,updated_at,seen_scan_id)
VALUES(?,?,?,?,?,?,?,?,'scan-1')`,
		legacySeriesID, seriesShortID, legacyLibID, "cid-01", "Test Series", "test-series", now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id)
VALUES(?,?,?,?,?,?,?,?,?,1,?,?,'scan-1')`,
		legacyBookID, bookShortID, legacySeriesID, legacyLibID, "fid-01", "cid-01", "Vol 01.cbz", 1024, "", now, now); err != nil {
		t.Fatal(err)
	}

	// Verify DB query scanners populate ShortID on Series and Book.
	gotSeries, err := store.SeriesByID(ctx, legacySeriesID)
	if err != nil || gotSeries.ShortID != seriesShortID || gotSeries.PublicID() != seriesShortID {
		t.Fatalf("SeriesByID short_id = %q, want %q (err=%v)", gotSeries.ShortID, seriesShortID, err)
	}
	gotBook, err := store.BookByID(ctx, legacyBookID)
	if err != nil || gotBook.ShortID != bookShortID || gotBook.PublicID() != bookShortID {
		t.Fatalf("BookByID short_id = %q, want %q (err=%v)", gotBook.ShortID, bookShortID, err)
	}

	// 4. Entity minting: Collection, ReadList, User, KoboDevice, KoboUpload.
	col, err := store.CreateCollection(ctx, "Favs", false, []string{legacySeriesID})
	if err != nil {
		t.Fatalf("CreateCollection: %v", err)
	}
	if !id.IsCanonicalTSID(col.ID) || col.ShortID != col.ID || col.PublicID() != col.ID {
		t.Fatalf("collection IDs unexpected: id=%q short=%q", col.ID, col.ShortID)
	}
	rl, err := store.CreateReadList(ctx, "To Read", "desc", true, []string{legacyBookID})
	if err != nil {
		t.Fatalf("CreateReadList: %v", err)
	}
	if !id.IsCanonicalTSID(rl.ID) || rl.ShortID != rl.ID || rl.PublicID() != rl.ID {
		t.Fatalf("readlist IDs unexpected: id=%q short=%q", rl.ID, rl.ShortID)
	}
	user, err := store.CreateUser(ctx, CreateUserInput{
		Username:     "reader_tsid",
		Password:     "reader-pass-1234",
		AllLibraries: true,
	})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	if !strings.HasPrefix(user.ID, "u_") || !id.IsCanonicalTSID(strings.TrimPrefix(user.ID, "u_")) {
		t.Fatalf("user ID = %q, want u_<13-char TSID>", user.ID)
	}
	userCtx := WithUserScope(ctx, user.Scope())
	dev, err := store.CreateKoboDevice(userCtx, "Kobo TSID", "hash-kobo-tsid", "tok")
	if err != nil {
		t.Fatalf("CreateKoboDevice: %v", err)
	}
	if !strings.HasPrefix(dev.ID, "kobo_") || !id.IsCanonicalTSID(strings.TrimPrefix(dev.ID, "kobo_")) {
		t.Fatalf("kobo device ID = %q, want kobo_<13-char TSID>", dev.ID)
	}
	upload, err := store.CreateKoboUpload(userCtx, KoboUpload{
		Filename: "sample.epub", Title: "Sample", FilePath: "sample.epub", SizeBytes: 123,
	})
	if err != nil {
		t.Fatalf("CreateKoboUpload: %v", err)
	}
	if !id.IsCanonicalTSID(upload.ID) {
		t.Fatalf("kobo upload ID = %q, want pure 13-char TSID", upload.ID)
	}

	// 5. Dual-compat resolution (legacy PK, uppercase TSID, lowercase TSID, unknown -> ErrNoRows).
	checkResolve := func(name string, fn func(string) (string, error), raw, want string) {
		t.Helper()
		got, err := fn(raw)
		if err != nil || got != want {
			t.Fatalf("%s(%q) = (%q, %v), want (%q, nil)", name, raw, got, err, want)
		}
	}
	checkResolve("ResolveLibraryID(legacy)", func(v string) (string, error) { return store.ResolveLibraryID(ctx, v) }, legacyLibID, legacyLibID)
	checkResolve("ResolveLibraryID(short)", func(v string) (string, error) { return store.ResolveLibraryID(ctx, v) }, origShortID, legacyLibID)
	checkResolve("ResolveLibraryID(lower)", func(v string) (string, error) { return store.ResolveLibraryID(ctx, v) }, strings.ToLower(origShortID), legacyLibID)
	checkResolve("ResolveLibraryID(auto-lower)", func(v string) (string, error) { return store.ResolveLibraryID(ctx, v) }, strings.ToLower(autoLib.ID), autoLib.ID)

	checkResolve("ResolveSeriesID(legacy)", func(v string) (string, error) { return store.ResolveSeriesID(ctx, v) }, legacySeriesID, legacySeriesID)
	checkResolve("ResolveSeriesID(short)", func(v string) (string, error) { return store.ResolveSeriesID(ctx, v) }, seriesShortID, legacySeriesID)
	checkResolve("ResolveSeriesID(lower)", func(v string) (string, error) { return store.ResolveSeriesID(ctx, v) }, strings.ToLower(seriesShortID), legacySeriesID)

	checkResolve("ResolveBookID(legacy)", func(v string) (string, error) { return store.ResolveBookID(ctx, v) }, legacyBookID, legacyBookID)
	checkResolve("ResolveBookID(short)", func(v string) (string, error) { return store.ResolveBookID(ctx, v) }, bookShortID, legacyBookID)
	checkResolve("ResolveBookID(lower)", func(v string) (string, error) { return store.ResolveBookID(ctx, v) }, strings.ToLower(bookShortID), legacyBookID)

	checkResolve("ResolveCollectionID(lower)", func(v string) (string, error) { return store.ResolveCollectionID(ctx, v) }, strings.ToLower(col.ID), col.ID)
	checkResolve("ResolveReadListID(lower)", func(v string) (string, error) { return store.ResolveReadListID(ctx, v) }, strings.ToLower(rl.ID), rl.ID)

	if _, err := store.ResolveSeriesID(ctx, strings.ToUpper(legacySeriesID)); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("case-corrupted legacy series ID should return ErrNoRows, got %v", err)
	}

	// 6. ResolveLibraryIDs MUST fail-closed (never drop unknown IDs).
	resolvedLibs, err := store.ResolveLibraryIDs(ctx, []string{strings.ToLower(origShortID), "UNKNOWN_LIB_ID"})
	if err != nil {
		t.Fatalf("ResolveLibraryIDs: %v", err)
	}
	if len(resolvedLibs) != 2 || resolvedLibs[0] != legacyLibID || resolvedLibs[1] != "UNKNOWN_LIB_ID" {
		t.Fatalf("ResolveLibraryIDs = %v, want [%q UNKNOWN_LIB_ID]", resolvedLibs, legacyLibID)
	}
	badOnly, err := store.ResolveLibraryIDs(ctx, []string{"0ZZZZZZZZZZZZ"})
	if err != nil || len(badOnly) != 1 || badOnly[0] != "0ZZZZZZZZZZZZ" {
		t.Fatalf("ResolveLibraryIDs(unknown only) must fail closed, got %v, err=%v", badOnly, err)
	}
	seriesItems, total, err := store.SeriesPage(ctx, SeriesQuery{LibraryIDs: badOnly})
	if err != nil || len(seriesItems) != 0 || total != 0 {
		t.Fatalf("SeriesPage with unresolved library ID must fail closed: len=%d total=%d err=%v", len(seriesItems), total, err)
	}

	// 7. Public ID lookups & batch maps & CanonicalPublicSeriesID idempotency.
	if pub, err := store.PublicLibraryID(ctx, legacyLibID); err != nil || pub != origShortID {
		t.Fatalf("PublicLibraryID = %q, %v; want %q", pub, err, origShortID)
	}
	if pubs, err := store.PublicLibraryIDs(ctx, []string{legacyLibID, autoLib.ID}); err != nil || len(pubs) != 2 || pubs[0] != origShortID || pubs[1] != autoLib.ID {
		t.Fatalf("PublicLibraryIDs = %v, %v", pubs, err)
	}
	if pub, err := store.PublicSeriesID(ctx, legacySeriesID); err != nil || pub != seriesShortID {
		t.Fatalf("PublicSeriesID = %q, %v; want %q", pub, err, seriesShortID)
	}
	if pub, err := store.CanonicalPublicSeriesID(ctx, strings.ToLower(seriesShortID)); err != nil || pub != seriesShortID {
		t.Fatalf("CanonicalPublicSeriesID(tsid) = %q, %v; want %q", pub, err, seriesShortID)
	}
	if pub, err := store.CanonicalPublicSeriesID(ctx, legacySeriesID); err != nil || pub != seriesShortID {
		t.Fatalf("CanonicalPublicSeriesID(legacy) = %q, %v; want %q", pub, err, seriesShortID)
	}
	if pub, err := store.PublicBookID(ctx, legacyBookID); err != nil || pub != bookShortID {
		t.Fatalf("PublicBookID = %q, %v; want %q", pub, err, bookShortID)
	}
	if pub, err := store.PublicCollectionID(ctx, col.ID); err != nil || pub != col.ID {
		t.Fatalf("PublicCollectionID = %q, %v; want %q", pub, err, col.ID)
	}
	if pub, err := store.PublicReadListID(ctx, rl.ID); err != nil || pub != rl.ID {
		t.Fatalf("PublicReadListID = %q, %v; want %q", pub, err, rl.ID)
	}

	libMap, err := store.LibraryPublicIDMap(ctx)
	if err != nil || libMap[legacyLibID] != origShortID || libMap[autoLib.ID] != autoLib.ID {
		t.Fatalf("LibraryPublicIDMap = %v, %v", libMap, err)
	}
	serMap, err := store.SeriesPublicIDMap(ctx, []string{legacySeriesID, seriesShortID})
	if err != nil || serMap[legacySeriesID] != seriesShortID || serMap[seriesShortID] != seriesShortID {
		t.Fatalf("SeriesPublicIDMap = %v, %v", serMap, err)
	}
	bookMap, err := store.BookPublicIDMap(ctx, []string{legacyBookID, bookShortID})
	if err != nil || bookMap[legacyBookID] != bookShortID || bookMap[bookShortID] != bookShortID {
		t.Fatalf("BookPublicIDMap = %v, %v", bookMap, err)
	}
}

func TestShortIDResolveAndSeedFloorQueryPlans(t *testing.T) {
	restoreDriver := SetTestSQLiteDriver(testsqlplan.Register())
	t.Cleanup(restoreDriver)

	ctx := t.Context()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "shortid-plan.db")

	store, err := OpenWithOptions(dbPath, OpenOptions{FTSStartDelay: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	if err := store.UpsertLibrary(ctx, Library{
		ID: "l_plan", Name: "Plan Lib", ProviderType: ProviderLocal, RootCID: "local:plan", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	lib, err := store.LibraryBasic(ctx, "l_plan")
	if err != nil {
		t.Fatal(err)
	}
	serShort := id.NewTSID()
	bookShort := id.NewTSID()
	now := FormatBatchMillis(time.Now().UTC())
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,short_id,library_id,cid,name,relative_path,created_at,updated_at,seen_scan_id)
VALUES('s_plan',?,'l_plan','c1','Plan Series','plan',?,?,'scan')`, serShort, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id)
VALUES('b_plan',?,'s_plan','l_plan','f1','c1','Vol 1.cbz',100,'',1,?,?,'scan')`, bookShort, now, now); err != nil {
		t.Fatal(err)
	}
	planUserID := "u_" + id.NewTSID()
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO users(id,username,password_hash,role,created_at,updated_at)
VALUES(?,'plan_user','h','user',?,?)`, planUserID, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO kobo_devices(id,user_id,name,token_hash,token_preview,created_at,updated_at)
VALUES(?,?,'PlanKobo','thash','prev',?,?)`, "kobo_"+id.NewTSID(), planUserID, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO metadata_sources(id,source_key,kind,name,schema_type,created_at,updated_at)
VALUES(?,'plan_src','catalog','PlanSource','gallery_v1',?,?)`, "msrc_"+id.NewTSID(), now, now); err != nil {
		t.Fatal(err)
	}

	cfg := mainDBPlanGateConfig()
	cfg.DSNContains = dir
	tr := testsqlplan.NewSession(t, cfg)

	if got, err := store.ResolveLibraryID(ctx, strings.ToLower(lib.ShortID)); err != nil || got != "l_plan" {
		t.Fatalf("ResolveLibraryID = %q, %v", got, err)
	}
	if got, err := store.ResolveSeriesID(ctx, strings.ToLower(serShort)); err != nil || got != "s_plan" {
		t.Fatalf("ResolveSeriesID = %q, %v", got, err)
	}
	if got, err := store.ResolveBookID(ctx, strings.ToLower(bookShort)); err != nil || got != "b_plan" {
		t.Fatalf("ResolveBookID = %q, %v", got, err)
	}
	if err := store.SeedTSIDFloor(ctx); err != nil {
		t.Fatalf("SeedTSIDFloor: %v", err)
	}
	tr.AssertNoViolations(t)
}
