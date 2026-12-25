package database

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
)

var uuidV4RE = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

func TestRemoteMountProviderPredicatesAndAccountCRUD(t *testing.T) {
	ctx := context.Background()
	for _, p := range []string{Provider115, ProviderLocal, ProviderWebDAV, ProviderGDrive} {
		if !IsPhysicalArchiveProvider(p) || IsRemoteMountProvider(p) {
			t.Fatalf("provider %q: physical=%v remote=%v", p, IsPhysicalArchiveProvider(p), IsRemoteMountProvider(p))
		}
	}
	for _, p := range []string{ProviderRemoteMA, ProviderSuwayomi} {
		if IsPhysicalArchiveProvider(p) || !IsRemoteMountProvider(p) {
			t.Fatalf("provider %q: physical=%v remote=%v", p, IsPhysicalArchiveProvider(p), IsRemoteMountProvider(p))
		}
	}
	for _, p := range []string{ProviderUnion, "", "unknown"} {
		if IsPhysicalArchiveProvider(p) || IsRemoteMountProvider(p) {
			t.Fatalf("provider %q must be neither physical nor remote mount", p)
		}
	}

	store, err := Open(filepath.Join(t.TempDir(), "remote-mount.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	// Concurrent InstanceIdentityID generation must be atomic and return identical UUIDv4.
	const workers = 16
	ids := make([]string, workers)
	errs := make([]error, workers)
	var wg sync.WaitGroup
	for i := range workers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			ids[idx], errs[idx] = store.InstanceIdentityID(ctx)
		}(i)
	}
	wg.Wait()
	for i := range workers {
		if errs[i] != nil {
			t.Fatalf("InstanceIdentityID[%d] error: %v", i, errs[i])
		}
		if !uuidV4RE.MatchString(ids[i]) {
			t.Fatalf("InstanceIdentityID[%d]=%q is not valid UUIDv4", i, ids[i])
		}
		if ids[i] != ids[0] {
			t.Fatalf("InstanceIdentityID mismatch: [%d]=%q vs [0]=%q", i, ids[i], ids[0])
		}
	}

	// Reject invalid account kind.
	if _, err := store.UpsertRemoteAccount(ctx, RemoteAccount{
		Name: "Bad", Kind: "invalid", BaseURL: "http://example.invalid",
	}, false); !errors.Is(err, ErrInvalidRemoteAccountKind) {
		t.Fatalf("expected ErrInvalidRemoteAccountKind, got %v", err)
	}

	// Upsert MangaAlpha remote account and verify Secret redaction in DTO + JSON.
	maAcct, err := store.UpsertRemoteAccount(ctx, RemoteAccount{
		Name:             "Home NAS MA",
		Kind:             RemoteAccountKindMangaAlpha,
		BaseURL:          "https://nas.example.invalid/",
		AuthMode:         RemoteAuthModeAPIKey,
		Username:         "sync-bot",
		Secret:           "super-secret-api-key",
		RemoteInstanceID: "upstream-uuid-1",
		InsecureTLS:      true,
		RatePerSecond:    10,
		PushProgress:     true,
	}, false)
	if err != nil {
		t.Fatalf("UpsertRemoteAccount(ma): %v", err)
	}
	if !strings.HasPrefix(maAcct.ID, "rm_") || !maAcct.HasSecret || maAcct.Secret != "" || maAcct.BaseURL != "https://nas.example.invalid" || !maAcct.PushProgress {
		t.Fatalf("unexpected sanitized maAcct: %+v", maAcct)
	}
	rawJSON, err := json.Marshal(maAcct)
	if err != nil {
		t.Fatalf("marshal RemoteAccount: %v", err)
	}
	if strings.Contains(string(rawJSON), "super-secret-api-key") {
		t.Fatalf("RemoteAccount JSON leaked secret: %s", string(rawJSON))
	}

	// Secret retrieval returns stored secret, still omitted by json:"-".
	maSec, err := store.RemoteAccountSecret(ctx, maAcct.ID)
	if err != nil {
		t.Fatalf("RemoteAccountSecret: %v", err)
	}
	if maSec.Secret != "super-secret-api-key" {
		t.Fatalf("RemoteAccountSecret.Secret = %q", maSec.Secret)
	}
	secJSON, _ := json.Marshal(maSec)
	if strings.Contains(string(secJSON), "super-secret-api-key") {
		t.Fatalf("RemoteAccountSecret JSON leaked secret: %s", string(secJSON))
	}

	// Updating with keepExistingSecret preserves secret & remote_instance_id.
	maRenamed, err := store.UpsertRemoteAccount(ctx, RemoteAccount{
		ID:            maAcct.ID,
		Name:          "Home NAS MA Renamed",
		Kind:          RemoteAccountKindMangaAlpha,
		BaseURL:       "https://nas.example.invalid",
		AuthMode:      RemoteAuthModeAPIKey,
		Username:      "sync-bot",
		RatePerSecond: 0, // defaults to 6
		PushProgress:  true,
	}, true)
	if err != nil {
		t.Fatalf("UpsertRemoteAccount(keepExistingSecret): %v", err)
	}
	if !maRenamed.HasSecret || maRenamed.RemoteInstanceID != "upstream-uuid-1" || maRenamed.RatePerSecond != 6 {
		t.Fatalf("keepExistingSecret failed: %+v", maRenamed)
	}
	if err := store.UpdateRemoteAccountInstanceID(ctx, maAcct.ID, "upstream-uuid-2"); err != nil {
		t.Fatalf("UpdateRemoteAccountInstanceID: %v", err)
	}
	maAfterInst, err := store.RemoteAccount(ctx, maAcct.ID)
	if err != nil || maAfterInst.RemoteInstanceID != "upstream-uuid-2" {
		t.Fatalf("RemoteAccount after instance update: %+v err=%v", maAfterInst, err)
	}

	suwAcct, err := store.UpsertRemoteAccount(ctx, RemoteAccount{
		Name:     "Local Suwayomi",
		Kind:     RemoteAccountKindSuwayomi,
		BaseURL:  "http://suwayomi.example.invalid:4567",
		AuthMode: RemoteAuthModeBasic,
		Username: "reader",
		Secret:   "suw-pass",
	}, false)
	if err != nil {
		t.Fatalf("UpsertRemoteAccount(suwayomi): %v", err)
	}
	list, err := store.RemoteAccounts(ctx)
	if err != nil || len(list) != 2 {
		t.Fatalf("RemoteAccounts: len=%d err=%v", len(list), err)
	}
	for _, a := range list {
		if a.Secret != "" {
			t.Fatalf("RemoteAccounts must redact secret: %+v", a)
		}
	}

	// UpsertLibrary validation guardrails for remote mounts.
	if err := store.UpsertLibrary(ctx, Library{
		ID:              "lib_bad_missing",
		Name:            "Missing Acct",
		ProviderType:    ProviderRemoteMA,
		RemoteAccountID: "rm_missing",
		RootCID:         "remotema:rm_missing:lib1",
		Enabled:         true,
	}); !errors.Is(err, ErrRemoteAccountNotFound) {
		t.Fatalf("expected ErrRemoteAccountNotFound, got %v", err)
	}
	if err := store.UpsertLibrary(ctx, Library{
		ID:              "lib_bad_kind",
		Name:            "Wrong Kind",
		ProviderType:    ProviderRemoteMA,
		RemoteAccountID: suwAcct.ID,
		RootCID:         "remotema:" + suwAcct.ID + ":lib1",
		Enabled:         true,
	}); !errors.Is(err, ErrRemoteAccountKindMismatch) {
		t.Fatalf("expected ErrRemoteAccountKindMismatch, got %v", err)
	}
	if err := store.UpsertLibrary(ctx, Library{
		ID:              "lib_bad_crypt",
		Name:            "Bad Crypt",
		ProviderType:    ProviderRemoteMA,
		RemoteAccountID: maAcct.ID,
		RootCID:         "remotema:" + maAcct.ID + ":crypt",
		CryptEnabled:    true,
		Enabled:         true,
	}); !errors.Is(err, ErrCryptUnsupportedProvider) {
		t.Fatalf("expected ErrCryptUnsupportedProvider, got %v", err)
	}
	if err := store.UpsertLibrary(ctx, Library{
		ID:              "lib_bad_watch",
		Name:            "Bad Watch",
		ProviderType:    ProviderSuwayomi,
		RemoteAccountID: suwAcct.ID,
		RootCID:         "suwayomi:" + suwAcct.ID + ":all",
		WatchEnabled:    true,
		Enabled:         true,
	}); !errors.Is(err, ErrLibraryWatchUnsupportedProvider) {
		t.Fatalf("expected ErrLibraryWatchUnsupportedProvider, got %v", err)
	}

	// Create valid remote_ma & suwayomi libraries.
	if err := store.UpsertLibrary(ctx, Library{
		ID:              "lib_rma",
		Name:            "Remote MA Shelf",
		ProviderType:    ProviderRemoteMA,
		RemoteAccountID: maAcct.ID,
		RemoteTargetID:  "UPSTREAMLIB01",
		RootCID:         "remotema:" + maAcct.ID + ":UPSTREAMLIB01",
		Enabled:         true,
	}); err != nil {
		t.Fatalf("UpsertLibrary(remote_ma): %v", err)
	}
	if err := store.UpsertLibrary(ctx, Library{
		ID:              "lib_suw",
		Name:            "Suwayomi Shelf",
		ProviderType:    ProviderSuwayomi,
		RemoteAccountID: suwAcct.ID,
		RemoteTargetID:  "category:3",
		RootCID:         "suwayomi:" + suwAcct.ID + ":category:3",
		Enabled:         true,
	}); err != nil {
		t.Fatalf("UpsertLibrary(suwayomi): %v", err)
	}

	libRMA, err := store.Library(ctx, "lib_rma")
	if err != nil {
		t.Fatalf("Library(lib_rma): %v", err)
	}
	if !libRMA.IsRemoteMount() || libRMA.IsPhysicalArchive() ||
		libRMA.RemoteAccountID != maAcct.ID || libRMA.RemoteAccountName != "Home NAS MA Renamed" ||
		libRMA.RemoteTargetID != "UPSTREAMLIB01" {
		t.Fatalf("unexpected libRMA: %+v", libRMA)
	}

	// Secondary fail-closed rejections on existing remote mount libraries.
	if err := store.UpdateLibraryCryptSecret(ctx, "lib_rma", LibraryCryptSecret{Enabled: true, Password: "abc"}, false); !errors.Is(err, ErrCryptUnsupportedProvider) {
		t.Fatalf("UpdateLibraryCryptSecret on remote_ma = %v, want ErrCryptUnsupportedProvider", err)
	}
	if err := store.SetLibraryWatchEnabled(ctx, "lib_suw", true); !errors.Is(err, ErrLibraryWatchUnsupportedProvider) {
		t.Fatalf("SetLibraryWatchEnabled on suwayomi = %v, want ErrLibraryWatchUnsupportedProvider", err)
	}
	if _, err := store.RegroupLibraryOneShot(ctx, "lib_rma"); !errors.Is(err, ErrRemoteMountRegroupUnsupported) {
		t.Fatalf("RegroupLibraryOneShot on remote_ma = %v, want ErrRemoteMountRegroupUnsupported", err)
	}
	oneShotTrue := true
	if _, _, err := store.UpdatePhysicalLibrary(ctx, "lib_suw", nil, nil, &oneShotTrue, nil); !errors.Is(err, ErrRemoteMountRegroupUnsupported) {
		t.Fatalf("UpdatePhysicalLibrary OneShot on suwayomi = %v, want ErrRemoteMountRegroupUnsupported", err)
	}
	// Non-OneShot rename must succeed.
	newName := "Suwayomi Main"
	if updatedLib, _, err := store.UpdatePhysicalLibrary(ctx, "lib_suw", &newName, nil, nil, nil); err != nil || updatedLib.Name != newName {
		t.Fatalf("UpdatePhysicalLibrary rename on suwayomi: lib=%+v err=%v", updatedLib, err)
	}

	// UpdateLibraryRemoteCursor must persist cursor WITHOUT bumping shelf_revision.catalog.
	revBefore, err := store.shelfRevision(ctx, false)
	if err != nil {
		t.Fatalf("shelfRevision before cursor: %v", err)
	}
	if err := store.UpdateLibraryRemoteCursor(ctx, "lib_rma", `{"catalog":42}`); err != nil {
		t.Fatalf("UpdateLibraryRemoteCursor: %v", err)
	}
	revAfter, err := store.shelfRevision(ctx, false)
	if err != nil {
		t.Fatalf("shelfRevision after cursor: %v", err)
	}
	if revAfter.catalog != revBefore.catalog {
		t.Fatalf("UpdateLibraryRemoteCursor bumped shelf_revision.catalog: %d -> %d", revBefore.catalog, revAfter.catalog)
	}
	libRMABasic, err := store.LibraryBasic(ctx, "lib_rma")
	if err != nil || libRMABasic.RemoteSyncCursor != `{"catalog":42}` {
		t.Fatalf("LibraryBasic cursor = %q err=%v", libRMABasic.RemoteSyncCursor, err)
	}

	// Schedule & sweep pref auto-clamp cover extraction off for remote mounts.
	sched, err := store.UpsertLibrarySchedule(ctx, LibrarySchedule{
		LibraryID: "lib_rma", Enabled: true, Frequency: "daily", TimeOfDay: "04:00", AutoCoverLimit: 10,
	})
	if err != nil || sched.AutoCoverLimit != 0 {
		t.Fatalf("UpsertLibrarySchedule remote mount clamp: sched=%+v err=%v", sched, err)
	}

	// DeleteRemoteAccount fails with *RemoteAccountInUseError while referenced.
	err = store.DeleteRemoteAccount(ctx, maAcct.ID)
	var inUse *RemoteAccountInUseError
	if !errors.As(err, &inUse) || len(inUse.Libraries) != 1 || !strings.Contains(inUse.Libraries[0], "Remote MA Shelf") {
		t.Fatalf("DeleteRemoteAccount while in use: err=%v", err)
	}

	// Delete library then delete account cleanly.
	if err := store.DeleteLibraryWithOptions(ctx, "lib_rma", DeleteLibraryOptions{RetainUserRecords: false}); err != nil {
		t.Fatalf("DeleteLibraryWithOptions: %v", err)
	}
	if err := store.DeleteRemoteAccount(ctx, maAcct.ID); err != nil {
		t.Fatalf("DeleteRemoteAccount after library removal: %v", err)
	}
	if _, err := store.RemoteAccount(ctx, maAcct.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("expected sql.ErrNoRows after delete, got %v", err)
	}
}

func TestRemoteMountUnionAndUserCanMountPermissions(t *testing.T) {
	ctx := context.Background()
	store, err := Open(filepath.Join(t.TempDir(), "remote-union-perms.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	if _, err := store.ClaimAdmin(ctx, "owner", "password123456"); err != nil {
		t.Fatalf("ClaimAdmin: %v", err)
	}
	maAcct, err := store.UpsertRemoteAccount(ctx, RemoteAccount{
		Name: "Upstream MA", Kind: RemoteAccountKindMangaAlpha, BaseURL: "https://ma.example.invalid",
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	suwAcct, err := store.UpsertRemoteAccount(ctx, RemoteAccount{
		Name: "Upstream Suwayomi", Kind: RemoteAccountKindSuwayomi, BaseURL: "https://suw.example.invalid",
	}, false)
	if err != nil {
		t.Fatal(err)
	}

	for _, lib := range []Library{
		{ID: "lib_loc", Name: "LocalLib", ProviderType: ProviderLocal, RootCID: "local:/comics", RootPath: "/comics", Enabled: true},
		{ID: "lib_rma", Name: "RemoteMALib", ProviderType: ProviderRemoteMA, RemoteAccountID: maAcct.ID, RemoteTargetID: "T1", RootCID: "remotema:" + maAcct.ID + ":T1", Enabled: true},
		{ID: "lib_suw", Name: "SuwayomiLib", ProviderType: ProviderSuwayomi, RemoteAccountID: suwAcct.ID, RemoteTargetID: "all", RootCID: "suwayomi:" + suwAcct.ID + ":all", Enabled: true},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatalf("UpsertLibrary(%s): %v", lib.ID, err)
		}
	}

	now := nowText()
	for _, stmt := range []string{
		`INSERT INTO series(id,short_id,library_id,cid,name,relative_path,one_shot,created_at,updated_at,seen_scan_id)
		 VALUES('ser_loc','SERLOC0000001','lib_loc','s1','SharedManga','LocalLib/SharedManga',0,'` + now + `','` + now + `','s1'),
		       ('ser_rma','SERRMA0000001','lib_rma','rma:1','SharedManga','RemoteMALib/SharedManga',0,'` + now + `','` + now + `','s1')`,
		`INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,number_sort,created_at,updated_at,seen_scan_id)
		 VALUES('bk_loc','BKLOC00000001','ser_loc','lib_loc','SharedManga/Vol01.cbz','s1','Vol01.cbz',1024,'','',1,'` + now + `','` + now + `','s1'),
		       ('bk_rma','BKRMA00000001','ser_rma','lib_rma','rma:b1','rma:1','Vol01.cbz',2048,'','',1,'` + now + `','` + now + `','s1')`,
	} {
		if _, err := store.db.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("seed union members: %v", err)
		}
	}

	// Union library mixing physical local + remote_ma + suwayomi must succeed and expose RemoteAccountName.
	unionLib, stats, err := store.CreateUnionLibrary(ctx, "HybridUnion", true, []string{"lib_loc", "lib_rma", "lib_suw"})
	if err != nil {
		t.Fatalf("CreateUnionLibrary: %v", err)
	}
	if stats.SeriesCount != 1 || stats.BooksCount != 1 {
		t.Fatalf("unexpected union refresh stats: %+v", stats)
	}
	if len(unionLib.UnionLayers) != 3 ||
		unionLib.UnionLayers[1].RemoteAccountName != "Upstream MA" ||
		unionLib.UnionLayers[2].RemoteAccountName != "Upstream Suwayomi" {
		t.Fatalf("unexpected union layers: %+v", unionLib.UnionLayers)
	}
	// Changing One-Shot rule on a union containing remote mount members must be rejected.
	oneShotTrue := true
	if _, _, _, err := store.UpdateUnionLibraryWithOneShot(ctx, unionLib.ID, nil, nil, nil, &oneShotTrue, nil); !errors.Is(err, ErrRemoteMountRegroupUnsupported) {
		t.Fatalf("UpdateUnionLibraryWithOneShot with remote member = %v, want ErrRemoteMountRegroupUnsupported", err)
	}
	// Deleting remote account referenced by a union member must report the owning union name.
	delErr := store.DeleteRemoteAccount(ctx, maAcct.ID)
	var inUse *RemoteAccountInUseError
	if !errors.As(delErr, &inUse) || len(inUse.Libraries) != 1 || !strings.Contains(inUse.Libraries[0], "HybridUnion") {
		t.Fatalf("DeleteRemoteAccount for union member: err=%v", delErr)
	}

	// Verify UnionSeriesSourceDetails populates RemoteAccountName without unconditional LEFT JOIN.
	unionSeries, _, err := store.SeriesPage(ctx, SeriesQuery{LibraryIDs: []string{unionLib.ID}, Page: 0, Size: 10})
	if err != nil || len(unionSeries) != 1 {
		t.Fatalf("union SeriesPage: len=%d err=%v", len(unionSeries), err)
	}
	unionBooks, _, err := store.BooksPage(ctx, BookQuery{SeriesID: unionSeries[0].ID, Unpaged: true})
	if err != nil || len(unionBooks) != 1 {
		t.Fatalf("union BooksPage: len=%d err=%v", len(unionBooks), err)
	}
	sSrc, bSrc, err := store.UnionSeriesSourceDetails(ctx, unionSeries[0].ID, []string{unionBooks[0].ID}, true)
	if err != nil || len(sSrc) != 2 || sSrc[1].RemoteAccountName != "Upstream MA" {
		t.Fatalf("UnionSeriesSourceDetails series: %+v err=%v", sSrc, err)
	}
	if len(bSrc[unionBooks[0].ID]) != 2 || bSrc[unionBooks[0].ID][1].RemoteAccountName != "Upstream MA" {
		t.Fatalf("UnionSeriesSourceDetails books: %+v", bSrc)
	}

	// --- User can_mount & UserScope.CanMountLibrary ---
	admin, err := store.UserByID(ctx, PrimaryAdminUserID)
	if err != nil {
		t.Fatalf("UserByID(admin): %v", err)
	}
	if !admin.Scope().CanMountLibrary(unionLib.ID) || admin.Scope().CanMountLibrary("") {
		t.Fatalf("admin CanMountLibrary invariant failed")
	}

	// Restricted user: default fail-closed even for allowed libraries; unallowed library in MountableLibraryIDs is ignored.
	restricted, err := store.CreateUser(ctx, CreateUserInput{
		Username:            "alice",
		Password:            "alicepass123",
		AllLibraries:        false,
		AllowedLibraryIDs:   []string{unionLib.ID},
		MountableLibraryIDs: []string{"lib_loc"}, // NOT in AllowedLibraryIDs -> must be ignored!
	})
	if err != nil {
		t.Fatalf("CreateUser(alice): %v", err)
	}
	if len(restricted.MountableLibraryIDs) != 0 || restricted.Scope().CanMountLibrary(unionLib.ID) || restricted.Scope().CanMountLibrary("lib_loc") {
		t.Fatalf("restricted user should fail closed on mount: %+v", restricted)
	}

	// Grant can_mount on authorized unionLib via SetUserLibraryCanMount.
	if err := store.SetUserLibraryCanMount(ctx, restricted.ID, unionLib.ID, true); err != nil {
		t.Fatalf("SetUserLibraryCanMount(allowed): %v", err)
	}
	// Granting can_mount on unauthorized library must fail closed.
	if err := store.SetUserLibraryCanMount(ctx, restricted.ID, "lib_loc", true); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("SetUserLibraryCanMount(unauthorized) = %v, want sql.ErrNoRows", err)
	}
	reloaded, err := store.UserByID(ctx, restricted.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(reloaded.MountableLibraryIDs, []string{unionLib.ID}) || !reloaded.Scope().CanMountLibrary(unionLib.ID) || reloaded.Scope().CanMountLibrary("lib_loc") {
		t.Fatalf("unexpected restricted user mount perms: %+v", reloaded)
	}

	// Updating AllowedLibraryIDs without MountableLibraryIDs preserves existing can_mount on surviving libraries.
	newAllowed := []string{unionLib.ID, "lib_loc"}
	preserved, err := store.UpdateUser(ctx, restricted.ID, UpdateUserInput{AllowedLibraryIDs: &newAllowed})
	if err != nil {
		t.Fatalf("UpdateUser preserve can_mount: %v", err)
	}
	if !slices.Equal(preserved.MountableLibraryIDs, []string{unionLib.ID}) {
		t.Fatalf("UpdateUser lost existing can_mount: %+v", preserved.MountableLibraryIDs)
	}

	// AllLibraries=true non-admin user: still fail-closed until explicitly granted can_mount=1!
	allUser, err := store.CreateUser(ctx, CreateUserInput{
		Username:     "bob",
		Password:     "bobpass12345",
		AllLibraries: true,
	})
	if err != nil {
		t.Fatalf("CreateUser(bob): %v", err)
	}
	if allUser.Scope().CanMountLibrary(unionLib.ID) {
		t.Fatalf("all_libraries normal user must still fail closed on CanMountLibrary by default")
	}
	if err := store.SetUserLibraryCanMount(ctx, allUser.ID, unionLib.ID, true); err != nil {
		t.Fatalf("SetUserLibraryCanMount(allUser): %v", err)
	}
	bobByName, _, err := store.UserByUsername(ctx, "bob")
	if err != nil {
		t.Fatal(err)
	}
	if !bobByName.Scope().CanMountLibrary(unionLib.ID) || bobByName.Scope().CanMountLibrary("lib_loc") {
		t.Fatalf("unexpected all_libraries mount perms: %+v", bobByName)
	}
	// Editing unrelated field on all_libraries user preserves can_mount=1.
	allowNSFW := true
	bobAfterEdit, err := store.UpdateUser(ctx, allUser.ID, UpdateUserInput{AllowNSFW: &allowNSFW})
	if err != nil || !bobAfterEdit.Scope().CanMountLibrary(unionLib.ID) {
		t.Fatalf("UpdateUser on all_libraries user dropped can_mount: %+v err=%v", bobAfterEdit, err)
	}
	// Switching all_libraries true -> false without AllowedLibraryIDs clears stale rows fail-closed.
	allFalse := false
	bobRestricted, err := store.UpdateUser(ctx, allUser.ID, UpdateUserInput{AllLibraries: &allFalse})
	if err != nil {
		t.Fatalf("UpdateUser all_libraries=false: %v", err)
	}
	if len(bobRestricted.AllowedLibraryIDs) != 0 || len(bobRestricted.MountableLibraryIDs) != 0 || bobRestricted.Scope().CanMountLibrary(unionLib.ID) {
		t.Fatalf("switching all_libraries false without allowed list must fail closed: %+v", bobRestricted)
	}
	// ListUsers reflects mountableLibraryIds accurately.
	users, err := store.ListUsers(ctx)
	if err != nil {
		t.Fatalf("ListUsers: %v", err)
	}
	foundAlice := false
	for _, u := range users {
		if u.ID == restricted.ID {
			foundAlice = true
			if !slices.Equal(u.MountableLibraryIDs, []string{unionLib.ID}) {
				t.Fatalf("ListUsers alice mountableLibraryIds = %v, want [%s]", u.MountableLibraryIDs, unionLib.ID)
			}
		}
	}
	if !foundAlice {
		t.Fatalf("alice not found in ListUsers")
	}
}

func TestRemoteMountRetainedZeroSizeGuard(t *testing.T) {
	ctx := context.Background()
	store, err := Open(filepath.Join(t.TempDir(), "retained-zero-size.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	suwAcct, err := store.UpsertRemoteAccount(ctx, RemoteAccount{
		Name: "Suw", Kind: RemoteAccountKindSuwayomi, BaseURL: "http://suw.example.invalid",
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertLibrary(ctx, Library{
		ID: "lib_suw", Name: "Suwayomi", ProviderType: ProviderSuwayomi,
		RemoteAccountID: suwAcct.ID, RemoteTargetID: "all", RootCID: "suwayomi:" + suwAcct.ID + ":all", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}

	now := nowText()
	seedSeriesAndChapter := func(seriesID, seriesShort, seriesName, bookID, bookShort, fileID string) {
		t.Helper()
		if _, err := store.db.ExecContext(ctx, `
INSERT INTO series(id,short_id,library_id,cid,name,relative_path,one_shot,books_count,created_at,updated_at,seen_scan_id)
VALUES(?,?, 'lib_suw', ?, ?, ?, 0, 1, ?, ?, 's1')`,
			seriesID, seriesShort, "suwayomi:manga:"+seriesID, seriesName, "Suwayomi/"+seriesName, now, now); err != nil {
			t.Fatalf("insert series %s: %v", seriesID, err)
		}
		if _, err := store.db.ExecContext(ctx, `
INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,number_sort,created_at,updated_at,seen_scan_id)
VALUES(?,?,?, 'lib_suw', ?, ?, '第 1 话.cbz', 0, '', '', 1, ?, ?, 's1')`,
			bookID, bookShort, seriesID, fileID, "suwayomi:manga:"+seriesID, now, now); err != nil {
			t.Fatalf("insert book %s: %v", bookID, err)
		}
		if _, err := store.db.ExecContext(ctx, `
INSERT INTO zip_indexes(book_id,version,page_count,index_json,created_at,updated_at)
VALUES(?, 'v1', 30, '[]', ?, ?)`, bookID, now, now); err != nil {
			t.Fatalf("insert zip_index %s: %v", bookID, err)
		}
	}

	// Two different manga both have size=0 chapter named "第 1 话.cbz" with distinct progress.
	seedSeriesAndChapter("ser_alpha", "SERALPHA00001", "AlphaManga", "bk_alpha_1", "BKALPHA000001", "suwayomi:ch:101")
	seedSeriesAndChapter("ser_beta", "SERBETA000001", "BetaManga", "bk_beta_1", "BKBETA0000001", "suwayomi:ch:201")
	bkAlpha, err := store.BookByID(ctx, "bk_alpha_1")
	if err != nil {
		t.Fatal(err)
	}
	bkBeta, err := store.BookByID(ctx, "bk_beta_1")
	if err != nil {
		t.Fatal(err)
	}
	pAlpha, pBeta := 7, 19
	notDone := false
	if err := store.UpdateBookReadProgress(ctx, bkAlpha, &notDone, &pAlpha); err != nil {
		t.Fatal(err)
	}
	if err := store.UpdateBookReadProgress(ctx, bkBeta, &notDone, &pBeta); err != nil {
		t.Fatal(err)
	}

	// Capture both into retained_user_records via DeleteLibraryWithOptions(RetainUserRecords: true).
	if err := store.DeleteLibraryWithOptions(ctx, "lib_suw", DeleteLibraryOptions{RetainUserRecords: true}); err != nil {
		t.Fatalf("DeleteLibraryWithOptions: %v", err)
	}
	var bookRetainedCount int
	if err := store.db.QueryRowContext(ctx, `SELECT count(*) FROM retained_user_records WHERE record_kind='book'`).Scan(&bookRetainedCount); err != nil {
		t.Fatal(err)
	}
	if bookRetainedCount != 2 {
		t.Fatalf("zero-size virtual chapters across distinct series must not merge into 1 record: got %d, want 2", bookRetainedCount)
	}

	// Recreate the library and both series/chapters with new IDs and size=0.
	if err := store.UpsertLibrary(ctx, Library{
		ID: "lib_suw", Name: "Suwayomi", ProviderType: ProviderSuwayomi,
		RemoteAccountID: suwAcct.ID, RemoteTargetID: "all", RootCID: "suwayomi:" + suwAcct.ID + ":all", Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	seedSeriesAndChapter("ser_alpha_new", "SERALPHANEW01", "AlphaManga", "bk_alpha_new", "BKALPHANEW001", "suwayomi:ch:101")
	seedSeriesAndChapter("ser_beta_new", "SERBETANEW001", "BetaManga", "bk_beta_new", "BKBETANEW0001", "suwayomi:ch:201")

	// MatchRetainedForBook must match strictly via norm_title (never file_name_size) and strictly per parent series!
	alphaBook, err := store.BookByID(ctx, "bk_alpha_new")
	if err != nil {
		t.Fatal(err)
	}
	alphaMatches, err := store.MatchRetainedForBook(ctx, alphaBook)
	if err != nil {
		t.Fatalf("MatchRetainedForBook(alpha): %v", err)
	}
	if len(alphaMatches) != 1 || alphaMatches[0].MatchReason != "norm_title" || alphaMatches[0].Payload.OrigSeriesName != "AlphaManga" {
		t.Fatalf("unexpected alpha book matches: %+v", alphaMatches)
	}

	betaSeries, err := store.SeriesByID(ctx, "ser_beta_new")
	if err != nil {
		t.Fatal(err)
	}
	betaSeriesMatches, err := store.MatchRetainedForSeries(ctx, betaSeries)
	if err != nil {
		t.Fatalf("MatchRetainedForSeries(beta): %v", err)
	}
	var betaBookMatches []RetainedEntityMatch
	for _, m := range betaSeriesMatches {
		if m.Record.RecordKind == RetainedKindBook {
			betaBookMatches = append(betaBookMatches, m)
		}
	}
	if len(betaBookMatches) != 1 || betaBookMatches[0].MatchReason != "norm_title" || betaBookMatches[0].Payload.OrigSeriesName != "BetaManga" {
		t.Fatalf("unexpected beta series book matches: %+v", betaBookMatches)
	}

	// Restore each retained book record and verify exact progress lands on its own parent series only!
	if _, err := store.RestoreRetainedRecord(ctx, alphaMatches[0].Record.ID, ""); err != nil {
		t.Fatalf("RestoreRetainedRecord(alpha): %v", err)
	}
	if _, err := store.RestoreRetainedRecord(ctx, betaBookMatches[0].Record.ID, ""); err != nil {
		t.Fatalf("RestoreRetainedRecord(beta): %v", err)
	}
	gotAlphaProg, okA, err := store.BookReadProgress(ctx, "bk_alpha_new")
	if err != nil || !okA || gotAlphaProg.Page == nil || *gotAlphaProg.Page != pAlpha {
		t.Fatalf("alpha restored progress = %+v (ok=%v err=%v), want page=%d", gotAlphaProg, okA, err, pAlpha)
	}
	gotBetaProg, okB, err := store.BookReadProgress(ctx, "bk_beta_new")
	if err != nil || !okB || gotBetaProg.Page == nil || *gotBetaProg.Page != pBeta {
		t.Fatalf("beta restored progress = %+v (ok=%v err=%v), want page=%d", gotBetaProg, okB, err, pBeta)
	}
}

func TestRemoteMountDuplicatesExportExcludesVirtualLibraries(t *testing.T) {
	ctx := context.Background()
	store, err := Open(filepath.Join(t.TempDir(), "dup-remote-exclude.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	maAcct, err := store.UpsertRemoteAccount(ctx, RemoteAccount{
		Name: "MA", Kind: RemoteAccountKindMangaAlpha, BaseURL: "https://ma.example.invalid",
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	suwAcct, err := store.UpsertRemoteAccount(ctx, RemoteAccount{
		Name: "Suw", Kind: RemoteAccountKindSuwayomi, BaseURL: "http://suw.example.invalid",
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, lib := range []Library{
		{ID: "lib_loc", Name: "Local", ProviderType: ProviderLocal, RootCID: "local:/a", RootPath: "/a", Enabled: true},
		{ID: "lib_rma", Name: "RemoteMA", ProviderType: ProviderRemoteMA, RemoteAccountID: maAcct.ID, RemoteTargetID: "L1", RootCID: "remotema:" + maAcct.ID + ":L1", Enabled: true},
		{ID: "lib_suw", Name: "Suwayomi", ProviderType: ProviderSuwayomi, RemoteAccountID: suwAcct.ID, RemoteTargetID: "all", RootCID: "suwayomi:" + suwAcct.ID + ":all", Enabled: true},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}

	now := nowText()
	for _, stmt := range []string{
		`INSERT INTO series(id,short_id,library_id,cid,name,relative_path,one_shot,books_count,created_at,updated_at,seen_scan_id) VALUES
		 ('s_loc','SLOC000000001','lib_loc','c1','CommonTitle','Local/CommonTitle',0,1,'` + now + `','` + now + `','s1'),
		 ('s_rma','SRMA000000001','lib_rma','c1','CommonTitle','RemoteMA/CommonTitle',0,1,'` + now + `','` + now + `','s1'),
		 ('s_suw1','SSUW100000001','lib_suw','c1','CommonTitle','Suwayomi/CommonTitle',0,1,'` + now + `','` + now + `','s1'),
		 ('s_suw2','SSUW200000001','lib_suw','c2','AnotherTitle','Suwayomi/AnotherTitle',0,1,'` + now + `','` + now + `','s1')`,
		`INSERT INTO series_metadata(series_id,bgm_subject_id,scrape_status,updated_at) VALUES
		 ('s_loc',12345,'matched','` + now + `'),
		 ('s_rma',12345,'matched','` + now + `'),
		 ('s_suw1',12345,'matched','` + now + `')`,
		`INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,number_sort,created_at,updated_at,seen_scan_id) VALUES
		 ('b_loc','BLOC000000001','s_loc','lib_loc','f1','c1','Vol01.cbz',4096,'','',1,'` + now + `','` + now + `','s1'),
		 ('b_rma','BRMA000000001','s_rma','lib_rma','f1','c1','Vol01.cbz',4096,'','',1,'` + now + `','` + now + `','s1'),
		 ('b_suw1','BSUW100000001','s_suw1','lib_suw','ch1','c1','第 1 话.cbz',0,'','',1,'` + now + `','` + now + `','s1'),
		 ('b_suw2','BSUW200000001','s_suw2','lib_suw','ch2','c2','第 1 话.cbz',0,'','',1,'` + now + `','` + now + `','s1')`,
	} {
		if _, err := store.db.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("seed duplicates: %v", err)
		}
	}

	physLibs, err := store.ListPhysicalLibraries(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(physLibs) != 1 || physLibs[0].ID != "lib_loc" {
		t.Fatalf("ListPhysicalLibraries = %+v, want only lib_loc", physLibs)
	}
	// Explicit request for virtual libraries must fail closed to empty.
	virtualOnly, err := store.ListPhysicalLibraries(ctx, []string{"lib_rma", "lib_suw"})
	if err != nil || len(virtualOnly) != 0 {
		t.Fatalf("ListPhysicalLibraries(virtual only) = %+v err=%v, want empty", virtualOnly, err)
	}

	report, err := store.BuildDuplicateAuditReport(ctx, DuplicateExportOptions{})
	if err != nil {
		t.Fatalf("BuildDuplicateAuditReport: %v", err)
	}
	if len(report.SeriesGroups) != 0 || len(report.BookGroups) != 0 {
		t.Fatalf("virtual remote mount libraries must never appear in duplicate audit: series=%+v books=%+v",
			report.SeriesGroups, report.BookGroups)
	}
}

func TestMetadataChainStateExcludesUncustomizedRemoteMA(t *testing.T) {
	ctx := context.Background()
	store, err := Open(filepath.Join(t.TempDir(), "metadata-chain-remote-ma.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	maAcct, err := store.UpsertRemoteAccount(ctx, RemoteAccount{
		Name: "MA", Kind: RemoteAccountKindMangaAlpha, BaseURL: "https://ma.example.invalid",
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	suwAcct, err := store.UpsertRemoteAccount(ctx, RemoteAccount{
		Name: "Suw", Kind: RemoteAccountKindSuwayomi, BaseURL: "http://suw.example.invalid",
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, lib := range []Library{
		{ID: "lib_loc", Name: "Local", ProviderType: ProviderLocal, RootCID: "local:/a", RootPath: "/a", Enabled: true},
		{ID: "lib_rma_default", Name: "RemoteMA Default", ProviderType: ProviderRemoteMA, RemoteAccountID: maAcct.ID, RemoteTargetID: "L1", RootCID: "remotema:" + maAcct.ID + ":L1", Enabled: true},
		{ID: "lib_rma_custom", Name: "RemoteMA Custom", ProviderType: ProviderRemoteMA, RemoteAccountID: maAcct.ID, RemoteTargetID: "L2", RootCID: "remotema:" + maAcct.ID + ":L2", Enabled: true},
		{ID: "lib_suw", Name: "Suwayomi", ProviderType: ProviderSuwayomi, RemoteAccountID: suwAcct.ID, RemoteTargetID: "all", RootCID: "suwayomi:" + suwAcct.ID + ":all", Enabled: true},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}

	// Register a custom metadata source and attach it ONLY to lib_rma_custom.
	src, err := store.CreateMetadataSource(ctx, MetadataSource{
		ID: "src-ext-1", Name: "Ext1", Kind: "offline_sqlite", Enabled: true, Ready: true,
	})
	if err != nil {
		t.Fatalf("CreateMetadataSource: %v", err)
	}
	if err := store.SetLibraryMetadataSources(ctx, "lib_rma_custom", []string{src.ID}); err != nil {
		t.Fatalf("SetLibraryMetadataSources: %v", err)
	}
	// Clear initial applied state on lib_rma_custom so we test source-change propagation cleanly.
	if err := store.DismissMetadataChainReminder(ctx, ""); err != nil {
		t.Fatalf("DismissMetadataChainReminder: %v", err)
	}

	// Trigger source chain change: local, suwayomi, and customized remote_ma must be marked;
	// uncustomized remote_ma (lib_rma_default) must NOT be marked!
	if err := store.MarkLibrariesUsingSourceChainChanged(ctx, src.ID, "rev-2"); err != nil {
		t.Fatalf("MarkLibrariesUsingSourceChainChanged: %v", err)
	}

	// Also inject a stale library_metadata_chain_state row for lib_rma_default to verify
	// GetLibraryMetadataChainState, ListAllLibraryMetadataChainStates, and metadataChainNeedsRematchSQL
	// all suppress NeedsRematch for uncustomized remote_ma.
	if err := store.MarkLibraryMetadataChainChanged(ctx, "lib_rma_default", "stale-v1"); err != nil {
		t.Fatalf("MarkLibraryMetadataChainChanged: %v", err)
	}

	// 1. GetLibraryMetadataChainState
	for _, tc := range []struct {
		id   string
		want bool
	}{
		{"lib_loc", true},
		{"lib_suw", true},
		{"lib_rma_custom", true},
		{"lib_rma_default", false},
	} {
		st, err := store.GetLibraryMetadataChainState(ctx, tc.id)
		if err != nil {
			t.Fatalf("GetLibraryMetadataChainState(%s): %v", tc.id, err)
		}
		if st.NeedsRematch != tc.want {
			t.Errorf("GetLibraryMetadataChainState(%s).NeedsRematch = %v, want %v (%+v)", tc.id, st.NeedsRematch, tc.want, st)
		}
	}

	// 2. ListAllLibraryMetadataChainStates
	allStates, err := store.ListAllLibraryMetadataChainStates(ctx)
	if err != nil {
		t.Fatalf("ListAllLibraryMetadataChainStates: %v", err)
	}
	for _, tc := range []struct {
		id   string
		want bool
	}{
		{"lib_loc", true},
		{"lib_suw", true},
		{"lib_rma_custom", true},
		{"lib_rma_default", false},
	} {
		if got := allStates[tc.id].NeedsRematch; got != tc.want {
			t.Errorf("ListAllLibraryMetadataChainStates[%s].NeedsRematch = %v, want %v", tc.id, got, tc.want)
		}
	}

	// 3. Library / LibraryBasic / Libraries (metadataChainNeedsRematchSQL)
	for _, tc := range []struct {
		id   string
		want bool
	}{
		{"lib_loc", true},
		{"lib_suw", true},
		{"lib_rma_custom", true},
		{"lib_rma_default", false},
	} {
		lib, err := store.LibraryBasic(ctx, tc.id)
		if err != nil {
			t.Fatalf("LibraryBasic(%s): %v", tc.id, err)
		}
		if lib.MetadataChainNeedsRematch != tc.want {
			t.Errorf("LibraryBasic(%s).MetadataChainNeedsRematch = %v, want %v", tc.id, lib.MetadataChainNeedsRematch, tc.want)
		}
	}

	// 4. Verify markLibrariesUsingSourceChainChanged did not insert a fresh row for uncustomized remote_ma.
	if _, err := store.db.ExecContext(ctx, `DELETE FROM library_metadata_chain_state WHERE library_id='lib_rma_default'`); err != nil {
		t.Fatal(err)
	}
	if err := store.MarkLibrariesUsingSourceChainChanged(ctx, src.ID, "rev-3"); err != nil {
		t.Fatal(err)
	}
	var cnt int
	if err := store.db.QueryRowContext(ctx, `SELECT count(*) FROM library_metadata_chain_state WHERE library_id='lib_rma_default'`).Scan(&cnt); err != nil {
		t.Fatal(err)
	}
	if cnt != 0 {
		t.Fatalf("expected 0 chain_state rows inserted for uncustomized remote_ma, got %d", cnt)
	}
}

func TestUnionMixedRemoteMountWithOneshotsDirectoryAndSourcesByIDs(t *testing.T) {
	ctx := context.Background()
	store, err := Open(filepath.Join(t.TempDir(), "union-mixed-remote.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	maAcct, err := store.UpsertRemoteAccount(ctx, RemoteAccount{
		Name: "MA", Kind: RemoteAccountKindMangaAlpha, BaseURL: "https://ma.example.invalid",
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	suwAcct, err := store.UpsertRemoteAccount(ctx, RemoteAccount{
		Name: "Suw", Kind: RemoteAccountKindSuwayomi, BaseURL: "http://suw.example.invalid",
	}, false)
	if err != nil {
		t.Fatal(err)
	}

	for _, lib := range []Library{
		{ID: "lib_loc_osdir", Name: "LocalDir", ProviderType: ProviderLocal, RootCID: "local:/a", RootPath: "/a", Enabled: true, OneShot: false, OneshotsDirectory: "_oneshots"},
		{ID: "lib_loc_osdir2", Name: "LocalDirOther", ProviderType: ProviderLocal, RootCID: "local:/b", RootPath: "/b", Enabled: true, OneShot: false, OneshotsDirectory: "_shorts"},
		{ID: "lib_loc_oneshot", Name: "LocalOneShot", ProviderType: ProviderLocal, RootCID: "local:/c", RootPath: "/c", Enabled: true, OneShot: true},
		{ID: "lib_rma", Name: "RemoteMA", ProviderType: ProviderRemoteMA, RemoteAccountID: maAcct.ID, RemoteTargetID: "L1", RootCID: "remotema:" + maAcct.ID + ":L1", Enabled: true},
		{ID: "lib_suw", Name: "Suwayomi", ProviderType: ProviderSuwayomi, RemoteAccountID: suwAcct.ID, RemoteTargetID: "all", RootCID: "suwayomi:" + suwAcct.ID + ":all", Enabled: true},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}

	// 1. Remote mount + physical OneShot=true MUST fail with ErrUnionOneShotMismatch (both orders).
	if _, _, err := store.CreateUnionLibrary(ctx, "Bad1", true, []string{"lib_rma", "lib_loc_oneshot"}); !errors.Is(err, ErrUnionOneShotMismatch) {
		t.Fatalf("[remote_ma, oneshot] err = %v, want ErrUnionOneShotMismatch", err)
	}
	if _, _, err := store.CreateUnionLibrary(ctx, "Bad2", true, []string{"lib_loc_oneshot", "lib_rma"}); !errors.Is(err, ErrUnionOneShotMismatch) {
		t.Fatalf("[oneshot, remote_ma] err = %v, want ErrUnionOneShotMismatch", err)
	}

	// 2. Remote mount + two physical serial libraries with DIFFERENT oneshots_directory MUST still fail.
	if _, _, err := store.CreateUnionLibrary(ctx, "Bad3", true, []string{"lib_rma", "lib_loc_osdir", "lib_loc_osdir2"}); !errors.Is(err, ErrUnionOneShotMismatch) {
		t.Fatalf("[remote_ma, _oneshots, _shorts] err = %v, want ErrUnionOneShotMismatch", err)
	}

	// 3. Remote mount FIRST + physical serial library with oneshots_directory="_oneshots" MUST succeed
	//    and inherit OneshotsDirectory="_oneshots" from the first physical member!
	now := nowText()
	for _, stmt := range []string{
		`INSERT INTO series(id,short_id,library_id,cid,name,relative_path,one_shot,books_count,created_at,updated_at,seen_scan_id) VALUES
		 ('s_rma','SRMA000000010','lib_rma','c1','MixedSeries','RemoteMA/MixedSeries',0,2,'` + now + `','` + now + `','s1'),
		 ('s_loc','SLOC000000010','lib_loc_osdir','c1','MixedSeries','LocalDir/MixedSeries',0,1,'` + now + `','` + now + `','s1')`,
		`INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,number_sort,created_at,updated_at,seen_scan_id) VALUES
		 ('b_rma_1','BRMA100000010','s_rma','lib_rma','rma:1','c1','Vol01.cbz',0,'','',1,'` + now + `','` + now + `','s1'),
		 ('b_rma_2','BRMA200000010','s_rma','lib_rma','rma:2','c1','Vol02.cbz',0,'','',2,'` + now + `','` + now + `','s1'),
		 ('b_loc_1','BLOC100000010','s_loc','lib_loc_osdir','/MixedSeries/Vol01.cbz','c1','Vol01.cbz',2048,'','',1,'` + now + `','` + now + `','s1')`,
	} {
		if _, err := store.db.ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}

	uLib, _, err := store.CreateUnionLibrary(ctx, "Mixed Union", true, []string{"lib_rma", "lib_loc_osdir"})
	if err != nil {
		t.Fatalf("CreateUnionLibrary([remote_ma, local(_oneshots)]): %v", err)
	}
	if uLib.OneShot || uLib.OneshotsDirectory != "_oneshots" {
		t.Fatalf("mixed union rules = (oneShot=%v, dir=%q), want (false, \"_oneshots\")", uLib.OneShot, uLib.OneshotsDirectory)
	}

	// Updating with explicit same rule (oneShot=false, dir="_oneshots") must NOT falsely trigger regroup error!
	keepOneShot := false
	keepDir := "_oneshots"
	if _, _, _, err := store.UpdateUnionLibraryWithOneShot(ctx, uLib.ID, nil, nil, nil, &keepOneShot, &keepDir); err != nil {
		t.Fatalf("UpdateUnionLibraryWithOneShot unchanged rule on mixed union: %v", err)
	}

	// Verify UnionBookSourcesByIDs returns ordered enabled sources for both books in batch!
	uBooks, _, err := store.BooksPage(ctx, BookQuery{LibraryIDs: []string{uLib.ID}, Unpaged: true})
	if err != nil || len(uBooks) != 2 {
		t.Fatalf("BooksPage(union) len=%d err=%v", len(uBooks), err)
	}
	bookIDs := []string{uBooks[0].ID, uBooks[1].ID}
	byBook, err := store.UnionBookSourcesByIDs(ctx, bookIDs)
	if err != nil {
		t.Fatalf("UnionBookSourcesByIDs: %v", err)
	}
	byName := make(map[string]Book, len(uBooks))
	for _, b := range uBooks {
		byName[b.Name] = b
	}
	v1Srcs := byBook[byName["Vol01.cbz"].ID]
	if len(v1Srcs) != 2 || v1Srcs[0].ProviderType != ProviderRemoteMA || !v1Srcs[0].Active || v1Srcs[1].ProviderType != ProviderLocal || v1Srcs[1].Active {
		t.Fatalf("Vol01.cbz UnionBookSourcesByIDs = %+v, want [remote_ma(active), local]", v1Srcs)
	}
	v2Srcs := byBook[byName["Vol02.cbz"].ID]
	if len(v2Srcs) != 1 || v2Srcs[0].ProviderType != ProviderRemoteMA || !v2Srcs[0].Active {
		t.Fatalf("Vol02.cbz UnionBookSourcesByIDs = %+v, want [remote_ma(active)]", v2Srcs)
	}

	// All-remote-mount union succeeds with empty OneshotsDirectory.
	uRemoteOnly, _, err := store.CreateUnionLibrary(ctx, "Remote Only Union", true, []string{"lib_suw"})
	if err != nil {
		t.Fatalf("CreateUnionLibrary([suwayomi]): %v", err)
	}
	if uRemoteOnly.OneShot || uRemoteOnly.OneshotsDirectory != "" {
		t.Fatalf("remote-only union rules = (oneShot=%v, dir=%q), want (false, \"\")", uRemoteOnly.OneShot, uRemoteOnly.OneshotsDirectory)
	}
}

func TestUnionLibraryLayerProvidersIgnoresUserScopeAndKoboSkipsVirtualEPUB(t *testing.T) {
	ctx := context.Background()
	store, err := Open(filepath.Join(t.TempDir(), "union-layer-providers-kobo-epub.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	maAcct, err := store.UpsertRemoteAccount(ctx, RemoteAccount{
		Name: "MA", Kind: RemoteAccountKindMangaAlpha, BaseURL: "https://ma.example.invalid",
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	suwAcct, err := store.UpsertRemoteAccount(ctx, RemoteAccount{
		Name: "Suw", Kind: RemoteAccountKindSuwayomi, BaseURL: "http://suw.example.invalid",
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, lib := range []Library{
		{ID: "lib_loc_mix", Name: "LocMix", ProviderType: ProviderLocal, RootCID: "local:/mix", RootPath: "/mix", Enabled: true},
		{ID: "lib_rma_mix", Name: "RMAMix", ProviderType: ProviderRemoteMA, RemoteAccountID: maAcct.ID, RemoteTargetID: "L1", RootCID: "remotema:" + maAcct.ID + ":L1", Enabled: true},
		{ID: "lib_suw_only", Name: "SuwOnly", ProviderType: ProviderSuwayomi, RemoteAccountID: suwAcct.ID, RemoteTargetID: "all", RootCID: "suwayomi:" + suwAcct.ID + ":all", Enabled: true},
		{ID: "lib_loc_direct", Name: "LocDirect", ProviderType: ProviderLocal, RootCID: "local:/direct", RootPath: "/direct", Enabled: true},
		{ID: "lib_rma_direct", Name: "RMADirect", ProviderType: ProviderRemoteMA, RemoteAccountID: maAcct.ID, RemoteTargetID: "L2", RootCID: "remotema:" + maAcct.ID + ":L2", Enabled: true},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatalf("UpsertLibrary(%s): %v", lib.ID, err)
		}
	}

	now := nowText()
	for _, stmt := range []string{
		`INSERT INTO series(id,short_id,library_id,cid,name,relative_path,one_shot,books_count,created_at,updated_at,seen_scan_id) VALUES
		 ('s_lmix','SLMIX00000001','lib_loc_mix','c1','MixTitle','LocMix/MixTitle',0,1,'` + now + `','` + now + `','s1'),
		 ('s_rmix','SRMIX00000001','lib_rma_mix','c1','MixTitle','RMAMix/MixTitle',0,3,'` + now + `','` + now + `','s1'),
		 ('s_suw','SSUW000000001','lib_suw_only','c2','SuwTitle','SuwOnly/SuwTitle',0,2,'` + now + `','` + now + `','s1'),
		 ('s_ldir','SLDIR00000001','lib_loc_direct','c3','LocTitle','LocDirect/LocTitle',0,1,'` + now + `','` + now + `','s1'),
		 ('s_rdir','SRDIR00000001','lib_rma_direct','c4','RMATitle','RMADirect/RMATitle',0,2,'` + now + `','` + now + `','s1')`,
		`INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,number_sort,created_at,updated_at,seen_scan_id) VALUES
		 ('b_lmix_shared','BLMIXS0000001','s_lmix','lib_loc_mix','/MixTitle/Shared.epub','c1','Shared.epub',2048,'','',1,'` + now + `','` + now + `','s1'),
		 ('b_rmix_shared','BRMIXS0000001','s_rmix','lib_rma_mix','rma:book:shared','c1','Shared.epub',0,'','',1,'` + now + `','` + now + `','s1'),
		 ('b_rmix_vepub','BRMIXV0000002','s_rmix','lib_rma_mix','rma:book:vepub','c1','OnlyVirtual.EPUB',0,'','',2,'` + now + `','` + now + `','s1'),
		 ('b_rmix_vcbz','BRMIXC0000003','s_rmix','lib_rma_mix','rma:book:vcbz','c1','OnlyVirtual.cbz',0,'','',3,'` + now + `','` + now + `','s1'),
		 ('b_suw_epub','BSUWE00000001','s_suw','lib_suw_only','suwayomi:ch:1','c2','SuwNovel.kepub.epub',0,'','',1,'` + now + `','` + now + `','s1'),
		 ('b_suw_cbz','BSUWC00000002','s_suw','lib_suw_only','suwayomi:ch:2','c2','SuwCh01.cbz',0,'','',2,'` + now + `','` + now + `','s1'),
		 ('b_ldir_epub','BLDIRE0000001','s_ldir','lib_loc_direct','/LocTitle/Physical.epub','c3','Physical.epub',4096,'','',1,'` + now + `','` + now + `','s1'),
		 ('b_rdir_epub','BRDIRE0000001','s_rdir','lib_rma_direct','rma:book:de','c4','DirectVirtual.epub',0,'','',1,'` + now + `','` + now + `','s1'),
		 ('b_rdir_cbz','BRDIRC0000002','s_rdir','lib_rma_direct','rma:book:dc','c4','DirectVirtual.cbz',0,'','',2,'` + now + `','` + now + `','s1')`,
	} {
		if _, err := store.db.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("seed kobo virtual epub fixture: %v", err)
		}
	}

	uMix, _, err := store.CreateUnionLibrary(ctx, "MixedUnion", true, []string{"lib_rma_mix", "lib_loc_mix"})
	if err != nil {
		t.Fatalf("CreateUnionLibrary(mix): %v", err)
	}
	uVirt, _, err := store.CreateUnionLibrary(ctx, "PureVirtUnion", true, []string{"lib_suw_only"})
	if err != nil {
		t.Fatalf("CreateUnionLibrary(virt): %v", err)
	}

	// Restricted sub-account authorized ONLY for top-level libraries (NOT member libraries).
	restricted, err := store.CreateUser(ctx, CreateUserInput{
		Username:          "restricted-reader",
		Password:          "restricted-pass-123",
		AllLibraries:      false,
		AllowedLibraryIDs: []string{uMix.ID, uVirt.ID, "lib_loc_direct", "lib_rma_direct"},
	})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	rCtx := WithUserScope(ctx, restricted.Scope())

	// Confirm LibraryBasic prunes UnionLayers for restricted users, whereas UnionLibraryLayerProviders* do NOT.
	basicMix, err := store.LibraryBasic(rCtx, uMix.ID)
	if err != nil {
		t.Fatalf("LibraryBasic(restricted): %v", err)
	}
	if len(basicMix.UnionLayers) != 0 {
		t.Fatalf("expected LibraryBasic.UnionLayers to be pruned for restricted user, got %+v", basicMix.UnionLayers)
	}

	mixProviders, err := store.UnionLibraryLayerProviders(rCtx, uMix.ID)
	if err != nil {
		t.Fatalf("UnionLibraryLayerProviders: %v", err)
	}
	if len(mixProviders) != 2 ||
		mixProviders[0] != (UnionLayerProviderSummary{ProviderType: ProviderRemoteMA, Enabled: true}) ||
		mixProviders[1] != (UnionLayerProviderSummary{ProviderType: ProviderLocal, Enabled: true}) {
		t.Fatalf("UnionLibraryLayerProviders = %+v, want [remote_ma(enabled), local(enabled)]", mixProviders)
	}
	// Short ID resolution works too.
	if uMix.ShortID != "" {
		byShort, err := store.UnionLibraryLayerProviders(rCtx, uMix.ShortID)
		if err != nil || !slices.Equal(byShort, mixProviders) {
			t.Fatalf("UnionLibraryLayerProviders(shortID) = %+v err=%v", byShort, err)
		}
	}

	providerMap, err := store.UnionLibraryLayerProvidersMap(rCtx, []string{uMix.ID, uVirt.ID, uMix.ID})
	if err != nil {
		t.Fatalf("UnionLibraryLayerProvidersMap: %v", err)
	}
	if !slices.Equal(providerMap[uMix.ID], mixProviders) {
		t.Fatalf("UnionLibraryLayerProvidersMap[uMix] = %+v, want %+v", providerMap[uMix.ID], mixProviders)
	}
	if len(providerMap[uVirt.ID]) != 1 || providerMap[uVirt.ID][0] != (UnionLayerProviderSummary{ProviderType: ProviderSuwayomi, Enabled: true}) {
		t.Fatalf("UnionLibraryLayerProvidersMap[uVirt] = %+v, want [suwayomi(enabled)]", providerMap[uVirt.ID])
	}

	// Verify Kobo synced books under restricted sub-account skip ONLY virtual-only .epub files
	// while retaining physical .epub (including mixed-union shared .epub) and all virtual comics.
	uMixSeries, _, err := store.SeriesPage(rCtx, SeriesQuery{LibraryIDs: []string{uMix.ID}, Unpaged: true})
	if err != nil || len(uMixSeries) != 1 {
		t.Fatalf("SeriesPage(uMix) = %+v err=%v", uMixSeries, err)
	}
	uVirtSeries, _, err := store.SeriesPage(rCtx, SeriesQuery{LibraryIDs: []string{uVirt.ID}, Unpaged: true})
	if err != nil || len(uVirtSeries) != 1 {
		t.Fatalf("SeriesPage(uVirt) = %+v err=%v", uVirtSeries, err)
	}

	col, err := store.CreateCollection(rCtx, "KoboRestrictedCol", false, []string{
		uMixSeries[0].ID, uVirtSeries[0].ID, "s_ldir", "s_rdir",
	})
	if err != nil {
		t.Fatalf("CreateCollection: %v", err)
	}
	koboOn := true
	if _, err := store.UpdateCollection(rCtx, col.ID, nil, nil, nil, &koboOn); err != nil {
		t.Fatalf("UpdateCollection: %v", err)
	}
	dev, err := store.CreateKoboDevice(rCtx, "RestrictedKobo", "restricted-kobo-hash", "")
	if err != nil {
		t.Fatalf("CreateKoboDevice: %v", err)
	}

	wantNames := []string{"DirectVirtual.cbz", "OnlyVirtual.cbz", "Physical.epub", "Shared.epub", "SuwCh01.cbz"}
	for name, loader := range map[string]func() ([]Book, error){
		"ListKoboSyncedBooksForDevice":              func() ([]Book, error) { return store.ListKoboSyncedBooksForDevice(rCtx, dev.ID) },
		"ListKoboSyncedBooksOrderedForDevice":       func() ([]Book, error) { return store.ListKoboSyncedBooksOrderedForDevice(rCtx, dev.ID) },
		"ListKoboSyncedUnreadBooksOrderedForDevice": func() ([]Book, error) { return store.ListKoboSyncedUnreadBooksOrderedForDevice(rCtx, dev.ID) },
	} {
		books, err := loader()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		got := make([]string, 0, len(books))
		for _, b := range books {
			got = append(got, b.Name)
		}
		slices.Sort(got)
		if !slices.Equal(got, wantNames) {
			t.Fatalf("%s names = %v, want %v", name, got, wantNames)
		}
	}

	// Single-book KoboSyncedBookForDevice also rejects virtual-only .epub while allowing shared physical .epub.
	uMixBooks, _, err := store.BooksPage(rCtx, BookQuery{LibraryIDs: []string{uMix.ID}, Unpaged: true})
	if err != nil {
		t.Fatal(err)
	}
	var onlyVirtEPUBID, sharedEPUBID string
	for _, b := range uMixBooks {
		switch b.Name {
		case "OnlyVirtual.EPUB":
			onlyVirtEPUBID = b.ID
		case "Shared.epub":
			sharedEPUBID = b.ID
		}
	}
	if _, err := store.KoboSyncedBookForDevice(rCtx, dev.ID, onlyVirtEPUBID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("KoboSyncedBookForDevice(virtual-only union epub) = %v, want sql.ErrNoRows", err)
	}
	if _, err := store.KoboSyncedBookForDevice(rCtx, dev.ID, "b_rdir_epub"); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("KoboSyncedBookForDevice(direct remote_ma epub) = %v, want sql.ErrNoRows", err)
	}
	if got, err := store.KoboSyncedBookForDevice(rCtx, dev.ID, sharedEPUBID); err != nil || got.Name != "Shared.epub" {
		t.Fatalf("KoboSyncedBookForDevice(shared physical epub) = %+v err=%v", got, err)
	}
}
