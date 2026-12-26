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

	"github.com/xJogger/fake-komga-115/internal/providercap"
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
	}, false)
	if err != nil {
		t.Fatalf("UpsertRemoteAccount(ma): %v", err)
	}
	if !strings.HasPrefix(maAcct.ID, "rm_") || !maAcct.HasSecret || maAcct.Secret != "" || maAcct.BaseURL != "https://nas.example.invalid" {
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
		{ID: "lib_loc2", Name: "LocalLib2", ProviderType: ProviderLocal, RootCID: "local:/comics2", RootPath: "/comics2", Enabled: true},
		{ID: "lib_phys", Name: "StandaloneLocal", ProviderType: ProviderLocal, RootCID: "local:/standalone", RootPath: "/standalone", Enabled: true},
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
		       ('ser_loc2','SERLOC2000001','lib_loc2','s1','SharedManga','LocalLib2/SharedManga',0,'` + now + `','` + now + `','s1')`,
		`INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,number_sort,created_at,updated_at,seen_scan_id)
		 VALUES('bk_loc','BKLOC00000001','ser_loc','lib_loc','SharedManga/Vol01.cbz','s1','Vol01.cbz',1024,'','',1,'` + now + `','` + now + `','s1'),
		       ('bk_loc2','BKLOC20000001','ser_loc2','lib_loc2','SharedManga/Vol01.cbz','s1','Vol01.cbz',2048,'','',1,'` + now + `','` + now + `','s1')`,
	} {
		if _, err := store.db.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("seed union members: %v", err)
		}
	}

	// Virtual remote mount libraries are strictly forbidden from joining Union libraries.
	if _, _, err := store.CreateUnionLibrary(ctx, "HybridUnion", true, []string{"lib_loc", "lib_rma", "lib_suw"}); !errors.Is(err, ErrUnionVirtualMember) {
		t.Fatalf("CreateUnionLibrary(with remote_ma/suwayomi) = %v, want ErrUnionVirtualMember", err)
	}
	// Pure physical union succeeds cleanly.
	unionLib, stats, err := store.CreateUnionLibrary(ctx, "PhysicalUnion", true, []string{"lib_loc", "lib_loc2"})
	if err != nil {
		t.Fatalf("CreateUnionLibrary: %v", err)
	}
	if stats.SeriesCount != 1 || stats.BooksCount != 1 {
		t.Fatalf("unexpected union refresh stats: %+v", stats)
	}
	// Deleting remote account referenced by a direct remote library must return RemoteAccountInUseError.
	delErr := store.DeleteRemoteAccount(ctx, maAcct.ID)
	var inUse *RemoteAccountInUseError
	if !errors.As(delErr, &inUse) || len(inUse.Libraries) != 1 || !strings.Contains(inUse.Libraries[0], "RemoteMALib") {
		t.Fatalf("DeleteRemoteAccount for direct remote lib: err=%v", delErr)
	}

	// --- User can_mount & UserScope.CanMountLibrary (strictly 1-Hop physical libraries only) ---
	admin, err := store.UserByID(ctx, PrimaryAdminUserID)
	if err != nil {
		t.Fatalf("UserByID(admin): %v", err)
	}
	if !admin.Scope().CanMountLibrary("lib_phys") || admin.Scope().CanMountLibrary("") {
		t.Fatalf("admin CanMountLibrary invariant failed")
	}

	// Non-physical libraries (union / suwayomi) MUST be rejected from MountableLibraryIDs while still allowed in AllowedLibraryIDs.
	for _, nonPhysID := range []string{unionLib.ID, "lib_suw"} {
		if _, err := store.CreateUser(ctx, CreateUserInput{
			Username:            "badmount-" + nonPhysID,
			Password:            "badmountpass123",
			AllLibraries:        false,
			AllowedLibraryIDs:   []string{nonPhysID},
			MountableLibraryIDs: []string{nonPhysID},
		}); !errors.Is(err, ErrLibraryNotMountable) {
			t.Fatalf("CreateUser(mountable=%s) = %v, want ErrLibraryNotMountable", nonPhysID, err)
		}
	}

	// Restricted user: default fail-closed even for allowed libraries; unallowed physical library in MountableLibraryIDs is ignored;
	// union and suwayomi remain valid in AllowedLibraryIDs for normal browsing.
	restricted, err := store.CreateUser(ctx, CreateUserInput{
		Username:            "alice",
		Password:            "alicepass123",
		AllLibraries:        false,
		AllowedLibraryIDs:   []string{"lib_phys", unionLib.ID, "lib_suw"},
		MountableLibraryIDs: []string{"lib_loc"}, // physical lib NOT in AllowedLibraryIDs -> must be ignored!
	})
	if err != nil {
		t.Fatalf("CreateUser(alice): %v", err)
	}
	if len(restricted.MountableLibraryIDs) != 0 || restricted.Scope().CanMountLibrary("lib_phys") || restricted.Scope().CanMountLibrary("lib_loc") {
		t.Fatalf("restricted user should fail closed on mount: %+v", restricted)
	}
	// Granting can_mount=true on union or suwayomi MUST return ErrLibraryNotMountable.
	for _, nonPhysID := range []string{unionLib.ID, "lib_suw"} {
		if err := store.SetUserLibraryCanMount(ctx, restricted.ID, nonPhysID, true); !errors.Is(err, ErrLibraryNotMountable) {
			t.Fatalf("SetUserLibraryCanMount(%s, true) = %v, want ErrLibraryNotMountable", nonPhysID, err)
		}
		badMount := []string{nonPhysID}
		if _, err := store.UpdateUser(ctx, restricted.ID, UpdateUserInput{MountableLibraryIDs: &badMount}); !errors.Is(err, ErrLibraryNotMountable) {
			t.Fatalf("UpdateUser(mountable=%s) = %v, want ErrLibraryNotMountable", nonPhysID, err)
		}
	}

	// Grant can_mount on authorized physical lib_phys via SetUserLibraryCanMount.
	if err := store.SetUserLibraryCanMount(ctx, restricted.ID, "lib_phys", true); err != nil {
		t.Fatalf("SetUserLibraryCanMount(allowed physical): %v", err)
	}
	// Granting can_mount on unauthorized physical library must fail closed.
	if err := store.SetUserLibraryCanMount(ctx, restricted.ID, "lib_loc", true); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("SetUserLibraryCanMount(unauthorized) = %v, want sql.ErrNoRows", err)
	}
	reloaded, err := store.UserByID(ctx, restricted.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(reloaded.MountableLibraryIDs, []string{"lib_phys"}) || !reloaded.Scope().CanMountLibrary("lib_phys") || reloaded.Scope().CanMountLibrary("lib_loc") {
		t.Fatalf("unexpected restricted user mount perms: %+v", reloaded)
	}

	// Defensive read-path filtering: if a legacy DB row has can_mount=1 on a union library,
	// UserByID and ListUsers MUST filter it out of MountableLibraryIDs.
	if _, err := store.db.ExecContext(ctx, `UPDATE user_library_access SET can_mount=1 WHERE user_id=? AND library_id=?`, restricted.ID, unionLib.ID); err != nil {
		t.Fatalf("inject legacy union can_mount=1: %v", err)
	}
	reloadedLegacy, err := store.UserByID(ctx, restricted.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(reloadedLegacy.MountableLibraryIDs, []string{"lib_phys"}) {
		t.Fatalf("UserByID leaked legacy non-physical can_mount=1: %v", reloadedLegacy.MountableLibraryIDs)
	}

	// Updating AllowedLibraryIDs without MountableLibraryIDs preserves existing physical can_mount
	// and cleanly scrubs any legacy non-physical can_mount=1 row.
	newAllowed := []string{"lib_phys", unionLib.ID, "lib_suw", "lib_loc"}
	preserved, err := store.UpdateUser(ctx, restricted.ID, UpdateUserInput{AllowedLibraryIDs: &newAllowed})
	if err != nil {
		t.Fatalf("UpdateUser preserve can_mount: %v", err)
	}
	if !slices.Equal(preserved.MountableLibraryIDs, []string{"lib_phys"}) {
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
	if allUser.Scope().CanMountLibrary("lib_phys") {
		t.Fatalf("all_libraries normal user must still fail closed on CanMountLibrary by default")
	}
	if err := store.SetUserLibraryCanMount(ctx, allUser.ID, unionLib.ID, true); !errors.Is(err, ErrLibraryNotMountable) {
		t.Fatalf("SetUserLibraryCanMount(allUser, union) = %v, want ErrLibraryNotMountable", err)
	}
	if err := store.SetUserLibraryCanMount(ctx, allUser.ID, "lib_phys", true); err != nil {
		t.Fatalf("SetUserLibraryCanMount(allUser, physical): %v", err)
	}
	bobByName, _, err := store.UserByUsername(ctx, "bob")
	if err != nil {
		t.Fatal(err)
	}
	if !bobByName.Scope().CanMountLibrary("lib_phys") || bobByName.Scope().CanMountLibrary("lib_loc") {
		t.Fatalf("unexpected all_libraries mount perms: %+v", bobByName)
	}
	// Editing unrelated field on all_libraries user preserves can_mount=1.
	allowNSFW := true
	bobAfterEdit, err := store.UpdateUser(ctx, allUser.ID, UpdateUserInput{AllowNSFW: &allowNSFW})
	if err != nil || !bobAfterEdit.Scope().CanMountLibrary("lib_phys") {
		t.Fatalf("UpdateUser on all_libraries user dropped can_mount: %+v err=%v", bobAfterEdit, err)
	}
	// Switching all_libraries true -> false without AllowedLibraryIDs clears stale rows fail-closed.
	allFalse := false
	bobRestricted, err := store.UpdateUser(ctx, allUser.ID, UpdateUserInput{AllLibraries: &allFalse})
	if err != nil {
		t.Fatalf("UpdateUser all_libraries=false: %v", err)
	}
	if len(bobRestricted.AllowedLibraryIDs) != 0 || len(bobRestricted.MountableLibraryIDs) != 0 || bobRestricted.Scope().CanMountLibrary("lib_phys") {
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
			if !slices.Equal(u.MountableLibraryIDs, []string{"lib_phys"}) {
				t.Fatalf("ListUsers alice mountableLibraryIds = %v, want [lib_phys]", u.MountableLibraryIDs)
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

func TestRemoteMountDropPushProgressMigrationAndUnionAndAdminOnlyGuards(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "drop-push-progress.db")
	store, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	// Simulate a legacy M1 database that still has remote_accounts.push_progress,
	// then close and reopen to verify idempotent ALTER TABLE DROP COLUMN migration.
	if _, err := store.db.ExecContext(ctx, `ALTER TABLE remote_accounts ADD COLUMN push_progress INTEGER NOT NULL DEFAULT 0`); err != nil {
		t.Fatalf("inject legacy push_progress column: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	reopened, err := Open(dbPath)
	if err != nil {
		t.Fatalf("reopen after legacy push_progress injection: %v", err)
	}
	defer reopened.Close()
	hasCol, err := columnExists(reopened.db, "remote_accounts", "push_progress")
	if err != nil || hasCol {
		t.Fatalf("expected push_progress dropped on reopen, hasCol=%v err=%v", hasCol, err)
	}

	// Second reopen must also be idempotent.
	if err := ensureV410RemoteMountSchema(reopened.db); err != nil {
		t.Fatalf("idempotent ensureV410RemoteMountSchema: %v", err)
	}

	maAcct, err := reopened.UpsertRemoteAccount(ctx, RemoteAccount{
		Name: "MA", Kind: RemoteAccountKindMangaAlpha, BaseURL: "https://ma.example.invalid",
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	suwAcct, err := reopened.UpsertRemoteAccount(ctx, RemoteAccount{
		Name: "Suw", Kind: RemoteAccountKindSuwayomi, BaseURL: "http://suw.example.invalid",
	}, false)
	if err != nil {
		t.Fatal(err)
	}

	for _, lib := range []Library{
		{ID: "lib_loc_1", Name: "Local1", ProviderType: ProviderLocal, RootCID: "local:/a", RootPath: "/a", Enabled: true},
		{ID: "lib_loc_2", Name: "Local2", ProviderType: ProviderLocal, RootCID: "local:/b", RootPath: "/b", Enabled: true},
		{ID: "lib_loc_3", Name: "LocalStandalone", ProviderType: ProviderLocal, RootCID: "local:/c", RootPath: "/c", Enabled: true},
		{ID: "lib_rma", Name: "RemoteMA", ProviderType: ProviderRemoteMA, RemoteAccountID: maAcct.ID, RemoteTargetID: "L1", RootCID: "remotema:" + maAcct.ID + ":L1", Enabled: true},
		{ID: "lib_suw", Name: "Suwayomi", ProviderType: ProviderSuwayomi, RemoteAccountID: suwAcct.ID, RemoteTargetID: "all", RootCID: "suwayomi:" + suwAcct.ID + ":all", Enabled: true},
	} {
		if err := reopened.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}

	// 1. Virtual libraries (remote_ma / suwayomi) are 100% rejected from CreateUnionLibrary and UpdateUnionLibrary.
	for _, members := range [][]string{
		{"lib_rma", "lib_loc_1"},
		{"lib_loc_1", "lib_suw"},
		{"lib_suw"},
		{"lib_rma"},
	} {
		if _, _, err := reopened.CreateUnionLibrary(ctx, "BadVirtUnion", true, members); !errors.Is(err, ErrUnionVirtualMember) {
			t.Fatalf("CreateUnionLibrary(%v) = %v, want ErrUnionVirtualMember", members, err)
		}
	}
	uPhys, _, err := reopened.CreateUnionLibrary(ctx, "PhysUnion", true, []string{"lib_loc_1", "lib_loc_2"})
	if err != nil {
		t.Fatalf("CreateUnionLibrary(phys): %v", err)
	}
	if _, _, err := reopened.UpdateUnionLibrary(ctx, uPhys.ID, nil, nil, []string{"lib_loc_1", "lib_rma"}); !errors.Is(err, ErrUnionVirtualMember) {
		t.Fatalf("UpdateUnionLibrary(add remote_ma) = %v, want ErrUnionVirtualMember", err)
	}

	// 2. AdminOnlyVisibility: remote_ma cannot be assigned to non-admin users, while suwayomi & union CAN be browsed
	//    but CANNOT be granted can_mount=1 (strictly physical libraries only).
	if _, err := reopened.CreateUser(ctx, CreateUserInput{
		Username: "sub-bad-rma", Password: "password-1234", AllLibraries: false, AllowedLibraryIDs: []string{"lib_rma"},
	}); !errors.Is(err, ErrAdminOnlyLibraryForbidden) {
		t.Fatalf("CreateUser(allowed remote_ma) = %v, want ErrAdminOnlyLibraryForbidden", err)
	}
	if _, err := reopened.CreateUser(ctx, CreateUserInput{
		Username: "sub-bad-union-mount", Password: "password-1234", AllLibraries: false,
		AllowedLibraryIDs: []string{uPhys.ID}, MountableLibraryIDs: []string{uPhys.ID},
	}); !errors.Is(err, ErrLibraryNotMountable) {
		t.Fatalf("CreateUser(mountable union) = %v, want ErrLibraryNotMountable", err)
	}
	sub, err := reopened.CreateUser(ctx, CreateUserInput{
		Username:            "sub-ok",
		Password:            "password-1234",
		AllLibraries:        false,
		AllowedLibraryIDs:   []string{"lib_loc_3", uPhys.ID, "lib_suw"},
		MountableLibraryIDs: []string{"lib_loc_3"},
	})
	if err != nil {
		t.Fatalf("CreateUser(physical+suwayomi+union): %v", err)
	}
	if err := reopened.SetUserLibraryCanMount(ctx, sub.ID, "lib_rma", true); !errors.Is(err, ErrAdminOnlyLibraryForbidden) {
		t.Fatalf("SetUserLibraryCanMount(remote_ma) = %v, want ErrAdminOnlyLibraryForbidden", err)
	}
	if err := reopened.SetUserLibraryCanMount(ctx, sub.ID, uPhys.ID, true); !errors.Is(err, ErrLibraryNotMountable) {
		t.Fatalf("SetUserLibraryCanMount(union) = %v, want ErrLibraryNotMountable", err)
	}
	if err := reopened.SetUserLibraryCanMount(ctx, sub.ID, "lib_suw", true); !errors.Is(err, ErrLibraryNotMountable) {
		t.Fatalf("SetUserLibraryCanMount(suwayomi) = %v, want ErrLibraryNotMountable", err)
	}

	// 3. Even an all_libraries=true sub-user cannot see remote_ma!
	subAll, err := reopened.CreateUser(ctx, CreateUserInput{
		Username: "sub-all", Password: "password-1234", AllLibraries: true,
	})
	if err != nil {
		t.Fatalf("CreateUser(all_libraries): %v", err)
	}
	if subAll.Scope().AllowsLibraryWithProvider("lib_rma", ProviderRemoteMA) {
		t.Fatal("non-admin AllLibraries=true scope must reject remote_ma")
	}
	if !subAll.Scope().AllowsLibraryWithProvider("lib_suw", ProviderSuwayomi) {
		t.Fatal("non-admin AllLibraries=true scope must allow suwayomi")
	}

	// 4. LibraryMountAccessSummaries returns viewers/mounters in a single query; only physical libraries list mounters.
	allLibs, err := reopened.Libraries(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	summaries, err := reopened.LibraryMountAccessSummaries(ctx, allLibs)
	if err != nil {
		t.Fatalf("LibraryMountAccessSummaries: %v", err)
	}
	if sum := summaries["lib_rma"]; len(sum.Viewers) != 0 || len(sum.Mounters) != 0 {
		t.Fatalf("remote_ma MountAccessSummary = %+v, want empty viewers/mounters", sum)
	}
	if sum := summaries["lib_loc_3"]; !slices.Contains(sum.Viewers, "sub-ok") || !slices.Contains(sum.Viewers, "sub-all") || !slices.Contains(sum.Mounters, "sub-ok") {
		t.Fatalf("physical MountAccessSummary = %+v, want viewers=[sub-all,sub-ok] mounters=[sub-ok]", sum)
	}
	if sum := summaries[uPhys.ID]; !slices.Contains(sum.Viewers, "sub-ok") || !slices.Contains(sum.Viewers, "sub-all") || len(sum.Mounters) != 0 {
		t.Fatalf("union MountAccessSummary = %+v, want viewers=[sub-all,sub-ok] mounters=[]", sum)
	}
	if sum := summaries["lib_suw"]; !slices.Contains(sum.Viewers, "sub-ok") || !slices.Contains(sum.Viewers, "sub-all") || len(sum.Mounters) != 0 {
		t.Fatalf("suwayomi MountAccessSummary = %+v, want viewers=[sub-all,sub-ok] mounters=[]", sum)
	}

	// 5. allow_downstream_mount defaults to false.
	if allow, err := reopened.AllowDownstreamMount(ctx); err != nil || allow {
		t.Fatalf("default AllowDownstreamMount = (%v, %v), want (false, nil)", allow, err)
	}
}

func TestUnknownScannedProviderFailClosed(t *testing.T) {
	ctx := context.Background()
	store, err := Open(filepath.Join(t.TempDir(), "unknown-provider-fail-closed.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	now := nowText()
	// Insert a library with an unrecognized future provider_type directly into SQLite
	// along with a union layer referencing it and a series for BangumiTrackerSeriesSnapshot.
	for _, stmt := range []string{
		`INSERT INTO libraries(id,short_id,name,provider_type,root_cid,enabled,created_at,updated_at) VALUES
		 ('lib_bogus','LBOGUS0000001','FutureSource','bogus_future','bogus:1',1,'` + now + `','` + now + `'),
		 ('lib_bogus_top','LBOGUST000001','FutureSourceTop','bogus_future','bogus:2',1,'` + now + `','` + now + `'),
		 ('lib_union_b','LUNIONB000001','UnionBogus','union','union:b',1,'` + now + `','` + now + `')`,
		`INSERT INTO union_layers(union_library_id,member_library_id,priority,created_at) VALUES('lib_union_b','lib_bogus',0,'` + now + `')`,
		`INSERT INTO series(id,short_id,library_id,cid,name,relative_path,one_shot,books_count,created_at,updated_at,seen_scan_id) VALUES
		 ('ser_bogus','SBOGUS0000001','lib_bogus_top','c1','BogusSeries','FutureSourceTop/BogusSeries',0,1,'` + now + `','` + now + `','s1')`,
	} {
		if _, err := store.db.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("seed bogus provider: %v", err)
		}
	}

	// 1. UnionLibraryLayerProviders must preserve "bogus_future" (never collapse to "" -> Provider115!).
	layers, err := store.UnionLibraryLayerProviders(ctx, "lib_union_b")
	if err != nil || len(layers) != 1 {
		t.Fatalf("UnionLibraryLayerProviders = %+v err=%v, want 1 layer", layers, err)
	}
	if layers[0].ProviderType != "bogus_future" || providercap.Spec(layers[0].ProviderType).HasPhysicalArchiveBytes {
		t.Fatalf("UnionLibraryLayerProviders failed open: %+v caps=%+v", layers[0], providercap.Spec(layers[0].ProviderType))
	}

	// 2. UnionLibraryLayerProvidersMap must also preserve "bogus_future" fail-closed.
	layersMap, err := store.UnionLibraryLayerProvidersMap(ctx, []string{"lib_union_b"})
	if err != nil || len(layersMap["lib_union_b"]) != 1 {
		t.Fatalf("UnionLibraryLayerProvidersMap = %+v err=%v", layersMap, err)
	}
	gotMapProv := layersMap["lib_union_b"][0].ProviderType
	if gotMapProv != "bogus_future" || providercap.Spec(gotMapProv).HasPhysicalArchiveBytes {
		t.Fatalf("UnionLibraryLayerProvidersMap failed open: prov=%q caps=%+v", gotMapProv, providercap.Spec(gotMapProv))
	}

	// 3. BangumiTrackerSeriesSnapshot must also preserve "bogus_future" fail-closed.
	snap, found, err := store.BangumiTrackerSeriesSnapshot(ctx, "ser_bogus")
	if err != nil || !found {
		t.Fatalf("BangumiTrackerSeriesSnapshot = (%+v, %v, %v)", snap, found, err)
	}
	if snap.ProviderType != "bogus_future" || providercap.Spec(snap.ProviderType).HasPhysicalArchiveBytes {
		t.Fatalf("BangumiTrackerSeriesSnapshot failed open: prov=%q caps=%+v", snap.ProviderType, providercap.Spec(snap.ProviderType))
	}
}

func TestReplaceUserHiddenLibrariesAndOPDSRowIDAdminOnlyIsolation(t *testing.T) {
	ctx := context.Background()
	store, err := Open(filepath.Join(t.TempDir(), "hidden-and-opds-admin-only.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer store.Close()

	if _, err := store.ClaimAdmin(ctx, "owner", "OwnerPass1234!"); err != nil {
		t.Fatal(err)
	}
	maAcct, err := store.UpsertRemoteAccount(ctx, RemoteAccount{
		Name: "UpMA", Kind: RemoteAccountKindMangaAlpha, BaseURL: "https://ma.example.invalid",
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, lib := range []Library{
		{ID: "lib_phys_vis", Name: "VisibleLocal", ProviderType: ProviderLocal, RootCID: "local:/vis", RootPath: "/vis", Enabled: true},
		{ID: "lib_rma_secret", Name: "SecretRemoteMA", ProviderType: ProviderRemoteMA, RemoteAccountID: maAcct.ID, RemoteTargetID: "T1", RootCID: "remotema:" + maAcct.ID + ":T1", Enabled: true},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}

	subAll, err := store.CreateUser(ctx, CreateUserInput{
		Username:     "sub-probe",
		Password:     "ProbePass1234!",
		AllLibraries: true,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Sub-user with all_libraries=1 attempting to hide a guessed remote_ma library ID
	//    must neither persist it nor echo it nor alter VisibilityCacheKey.
	keyBefore := subAll.Scope().VisibilityKey()
	hiddenGot, err := store.SetUserHiddenLibraries(ctx, subAll.ID, []string{"lib_rma_secret"})
	if err != nil {
		t.Fatalf("SetUserHiddenLibraries: %v", err)
	}
	if len(hiddenGot) != 0 {
		t.Fatalf("remote_ma library ID echoed in hiddenLibraryIds: %v", hiddenGot)
	}
	var dbRows int
	if err := store.db.QueryRowContext(ctx, `SELECT count(*) FROM user_hidden_libraries WHERE user_id=?`, subAll.ID).Scan(&dbRows); err != nil || dbRows != 0 {
		t.Fatalf("user_hidden_libraries persisted remote_ma probe: count=%d err=%v", dbRows, err)
	}
	reloadedSub, err := store.UserByID(ctx, subAll.ID)
	if err != nil {
		t.Fatal(err)
	}
	if reloadedSub.Scope().VisibilityKey() != keyBefore {
		t.Fatalf("VisibilityCacheKey mutated by remote_ma probe: before=%q after=%q", keyBefore, reloadedSub.Scope().VisibilityKey())
	}

	// Legitimate physical library hiding still works while filtering out remote_ma in the same request.
	hiddenMixed, err := store.SetUserHiddenLibraries(ctx, subAll.ID, []string{"lib_rma_secret", "lib_phys_vis"})
	if err != nil {
		t.Fatalf("SetUserHiddenLibraries(mixed): %v", err)
	}
	if !slices.Equal(hiddenMixed, []string{"lib_phys_vis"}) {
		t.Fatalf("mixed hiddenLibraryIds = %v, want [lib_phys_vis]", hiddenMixed)
	}

	// 2. OPDS LibraryByRowID must block remote_ma for non-admin even when UserScope lacks AdminOnlyLibraryIDs!
	rowIDs, err := store.LibraryRowIDs(ctx, []string{"lib_rma_secret", "lib_phys_vis"})
	if err != nil {
		t.Fatal(err)
	}
	bareNonAdminCtx := WithUserScope(ctx, UserScope{
		UserID:       subAll.ID,
		IsAdmin:      false,
		AllLibraries: true,
	})
	if _, err := store.LibraryByRowID(bareNonAdminCtx, rowIDs["lib_rma_secret"]); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("LibraryByRowID(non-admin, remote_ma) = %v, want sql.ErrNoRows", err)
	}
	if gotPhys, err := store.LibraryByRowID(bareNonAdminCtx, rowIDs["lib_phys_vis"]); err != nil || gotPhys.ID != "lib_phys_vis" {
		t.Fatalf("LibraryByRowID(non-admin, physical) = %+v err=%v", gotPhys, err)
	}
	adminCtx := WithUserScope(ctx, UserScope{UserID: PrimaryAdminUserID, IsAdmin: true, AllLibraries: true})
	if gotRMA, err := store.LibraryByRowID(adminCtx, rowIDs["lib_rma_secret"]); err != nil || gotRMA.ID != "lib_rma_secret" {
		t.Fatalf("LibraryByRowID(admin, remote_ma) = %+v err=%v", gotRMA, err)
	}
}

func TestLegacyM1VirtualUnionLayersMigrationAndRefreshFilter(t *testing.T) {
	ctx := context.Background()
	dbPath := filepath.Join(t.TempDir(), "legacy-m1-virtual-union.db")
	store, err := Open(dbPath)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}

	maAcct, err := store.UpsertRemoteAccount(ctx, RemoteAccount{
		Name: "LegacyMA", Kind: RemoteAccountKindMangaAlpha, BaseURL: "https://ma.example.invalid",
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	suwAcct, err := store.UpsertRemoteAccount(ctx, RemoteAccount{
		Name: "LegacySuw", Kind: RemoteAccountKindSuwayomi, BaseURL: "http://suw.example.invalid",
	}, false)
	if err != nil {
		t.Fatal(err)
	}

	for _, lib := range []Library{
		{ID: "lib_phys", Name: "Phys", ProviderType: ProviderLocal, RootCID: "local:/phys", RootPath: "/phys", Enabled: true},
		{ID: "lib_rma", Name: "LegacyRMA", ProviderType: ProviderRemoteMA, RemoteAccountID: maAcct.ID, RemoteTargetID: "L1", RootCID: "remotema:" + maAcct.ID + ":L1", Enabled: true},
		{ID: "lib_suw", Name: "LegacySuw", ProviderType: ProviderSuwayomi, RemoteAccountID: suwAcct.ID, RemoteTargetID: "all", RootCID: "suwayomi:" + suwAcct.ID + ":all", Enabled: true},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}

	now := nowText()
	// Seed physical series/book and virtual series/books.
	for _, stmt := range []string{
		`INSERT INTO series(id,short_id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id) VALUES
		 ('ser_phys','0SRPHYS000001','lib_phys','SharedSeries','SharedSeries','Phys/SharedSeries',1,'` + now + `','` + now + `','s1'),
		 ('ser_rma_only','0SRRMA0000001','lib_rma','RMASeries','RMASeries','LegacyRMA/RMASeries',1,'` + now + `','` + now + `','s1'),
		 ('ser_rma_shared','0SRRMAS000001','lib_rma','SharedSeries','SharedSeries','LegacyRMA/SharedSeries',1,'` + now + `','` + now + `','s1'),
		 ('ser_suw_only','0SRSUW0000001','lib_suw','SuwSeries','SuwSeries','LegacySuw/SuwSeries',1,'` + now + `','` + now + `','s1')`,
		`INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id) VALUES
		 ('bk_phys','0BKPHYS000001','ser_phys','lib_phys','SharedSeries/Vol01.cbz','SharedSeries','Vol01.cbz',1000,'',1,'` + now + `','` + now + `','s1'),
		 ('bk_rma_only','0BKRMA0000001','ser_rma_only','lib_rma','RMASeries/Vol01.cbz','RMASeries','Vol01.cbz',1000,'',1,'` + now + `','` + now + `','s1'),
		 ('bk_rma_shared','0BKRMAS000001','ser_rma_shared','lib_rma','SharedSeries/Vol01.cbz','SharedSeries','Vol01.cbz',1000,'',1,'` + now + `','` + now + `','s1'),
		 ('bk_suw_only','0BKSUW0000001','ser_suw_only','lib_suw','SuwSeries/Ch01.cbz','SuwSeries','Ch01.cbz',0,'',1,'` + now + `','` + now + `','s1')`,
	} {
		if _, err := store.db.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("seed catalog: %v", err)
		}
	}

	uMix, _, err := store.CreateUnionLibrary(ctx, "LegacyMixedUnion", true, []string{"lib_phys"})
	if err != nil {
		t.Fatalf("CreateUnionLibrary: %v", err)
	}
	var sharedUnionSeriesID, sharedUnionBookID string
	if err := store.db.QueryRowContext(ctx, `SELECT id FROM series WHERE library_id=?`, uMix.ID).Scan(&sharedUnionSeriesID); err != nil {
		t.Fatal(err)
	}
	if err := store.db.QueryRowContext(ctx, `SELECT id FROM books WHERE library_id=?`, uMix.ID).Scan(&sharedUnionBookID); err != nil {
		t.Fatal(err)
	}

	// Simulate legacy M1 DB state: virtual members enrolled in union_layers + materialized virtual union rows.
	for _, stmt := range []string{
		`INSERT INTO union_layers(union_library_id,member_library_id,priority,created_at) VALUES
		 ('` + uMix.ID + `','lib_rma',1,'` + now + `'),
		 ('` + uMix.ID + `','lib_suw',2,'` + now + `')`,
		`INSERT INTO series(id,short_id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id) VALUES
		 ('u_ser_rma','0USRRMA000001','` + uMix.ID + `','RMASeries','RMASeries','LegacyMixedUnion/RMASeries',1,'` + now + `','` + now + `','u1'),
		 ('u_ser_suw','0USRSUW000001','` + uMix.ID + `','SuwSeries','SuwSeries','LegacyMixedUnion/SuwSeries',1,'` + now + `','` + now + `','u1')`,
		`INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id) VALUES
		 ('u_bk_rma','0UBKRMA000001','u_ser_rma','` + uMix.ID + `','RMASeries'||char(0)||'Vol01.cbz','RMASeries','Vol01.cbz',1000,'',1,'` + now + `','` + now + `','u1'),
		 ('u_bk_suw','0UBKSUW000001','u_ser_suw','` + uMix.ID + `','SuwSeries'||char(0)||'Ch01.cbz','SuwSeries','Ch01.cbz',0,'',1,'` + now + `','` + now + `','u1')`,
		`INSERT INTO union_series_sources(union_series_id,priority,source_series_id,source_library_id) VALUES
		 ('u_ser_rma',1,'ser_rma_only','lib_rma'),
		 ('u_ser_suw',2,'ser_suw_only','lib_suw'),
		 ('` + sharedUnionSeriesID + `',1,'ser_rma_shared','lib_rma')`,
		`INSERT INTO union_book_sources(union_book_id,priority,source_book_id,source_library_id,source_size) VALUES
		 ('u_bk_rma',1,'bk_rma_only','lib_rma',1000),
		 ('u_bk_suw',2,'bk_suw_only','lib_suw',0),
		 ('` + sharedUnionBookID + `',1,'bk_rma_shared','lib_rma',1000)`,
	} {
		if _, err := store.db.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("inject legacy M1 union state: %v", err)
		}
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	// Reopen DB: ensureV410RemoteMountSchema MUST strip virtual union_layers + virtual sources + purely-virtual union rows!
	reopened, err := Open(dbPath)
	if err != nil {
		t.Fatalf("reopen DB: %v", err)
	}
	defer reopened.Close()

	var layerCount int
	if err := reopened.db.QueryRowContext(ctx, `SELECT count(*) FROM union_layers WHERE union_library_id=?`, uMix.ID).Scan(&layerCount); err != nil || layerCount != 1 {
		t.Fatalf("union_layers count after migration = %d (err=%v), want 1 (only lib_phys)", layerCount, err)
	}
	var virtSrcBooks, virtSrcSeries int
	_ = reopened.db.QueryRowContext(ctx, `SELECT count(*) FROM union_book_sources WHERE source_library_id IN ('lib_rma','lib_suw')`).Scan(&virtSrcBooks)
	_ = reopened.db.QueryRowContext(ctx, `SELECT count(*) FROM union_series_sources WHERE source_library_id IN ('lib_rma','lib_suw')`).Scan(&virtSrcSeries)
	if virtSrcBooks != 0 || virtSrcSeries != 0 {
		t.Fatalf("expected 0 virtual union source rows after migration, got books=%d series=%d", virtSrcBooks, virtSrcSeries)
	}
	var uSeriesCount, uBookCount int
	_ = reopened.db.QueryRowContext(ctx, `SELECT count(*) FROM series WHERE library_id=?`, uMix.ID).Scan(&uSeriesCount)
	_ = reopened.db.QueryRowContext(ctx, `SELECT count(*) FROM books WHERE library_id=?`, uMix.ID).Scan(&uBookCount)
	if uSeriesCount != 1 || uBookCount != 1 {
		t.Fatalf("expected only physical union series/book surviving after migration, got series=%d books=%d", uSeriesCount, uBookCount)
	}

	// Idempotent re-run must keep physical union intact.
	if err := ensureV410RemoteMountSchema(reopened.db); err != nil {
		t.Fatalf("idempotent ensureV410RemoteMountSchema: %v", err)
	}

	// Runtime Fail-Closed filter check: even if a non-physical row exists in union_layers,
	// both RefreshUnionLibrary and RefreshUnionSeriesKeys MUST ignore it completely.
	if _, err := reopened.db.ExecContext(ctx, `
INSERT INTO union_layers(union_library_id,member_library_id,priority,created_at)
VALUES(?,'lib_rma',1,?), (?,'lib_suw',2,?)`, uMix.ID, now, uMix.ID, now); err != nil {
		t.Fatal(err)
	}
	if _, err := reopened.RefreshUnionLibrary(ctx, uMix.ID); err != nil {
		t.Fatalf("RefreshUnionLibrary with stale virtual layers: %v", err)
	}
	_ = reopened.db.QueryRowContext(ctx, `SELECT count(*) FROM series WHERE library_id=?`, uMix.ID).Scan(&uSeriesCount)
	_ = reopened.db.QueryRowContext(ctx, `SELECT count(*) FROM books WHERE library_id=?`, uMix.ID).Scan(&uBookCount)
	if uSeriesCount != 1 || uBookCount != 1 {
		t.Fatalf("RefreshUnionLibrary materialized virtual layers: series=%d books=%d, want 1/1", uSeriesCount, uBookCount)
	}
	if _, err := reopened.RefreshUnionSeriesKeys(ctx, uMix.ID, []string{"RMASeries", "SuwSeries", "SharedSeries"}); err != nil {
		t.Fatalf("RefreshUnionSeriesKeys with stale virtual layers: %v", err)
	}
	_ = reopened.db.QueryRowContext(ctx, `SELECT count(*) FROM series WHERE library_id=?`, uMix.ID).Scan(&uSeriesCount)
	_ = reopened.db.QueryRowContext(ctx, `SELECT count(*) FROM books WHERE library_id=?`, uMix.ID).Scan(&uBookCount)
	if uSeriesCount != 1 || uBookCount != 1 {
		t.Fatalf("RefreshUnionSeriesKeys materialized virtual layers: series=%d books=%d, want 1/1", uSeriesCount, uBookCount)
	}
}
