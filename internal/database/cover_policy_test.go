package database

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
)

func TestCoverPolicyNormalizationValidationAndEffective(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		raw, want string
	}{
		{"", CoverPolicyMetadataFirst},
		{"metadata_first", CoverPolicyMetadataFirst},
		{"  METADATA_FIRST ", CoverPolicyMetadataFirst},
		{"local_first", CoverPolicyLocalFirst},
		{" Local_First ", CoverPolicyLocalFirst},
		{"first_book_prefer", CoverPolicyMetadataFirst},
		{"unknown", CoverPolicyMetadataFirst},
	} {
		if got := NormalizeDefaultCoverPolicy(tc.raw); got != tc.want {
			t.Fatalf("NormalizeDefaultCoverPolicy(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}

	for _, tc := range []struct {
		raw, want string
	}{
		{"", ""},
		{"   ", ""},
		{"metadata_first", CoverPolicyMetadataFirst},
		{" local_first ", CoverPolicyLocalFirst},
		{"invalid", ""},
	} {
		if got := NormalizeLibraryCoverPolicy(tc.raw); got != tc.want {
			t.Fatalf("NormalizeLibraryCoverPolicy(%q) = %q, want %q", tc.raw, got, tc.want)
		}
	}

	for _, tc := range []struct {
		raw         string
		validGlobal bool
		validLib    bool
	}{
		{"", false, true},
		{"metadata_first", true, true},
		{"local_first", true, true},
		{" LOCAL_FIRST ", true, true},
		{"auto", false, false},
		{"book", false, false},
		{"first_book_prefer", false, false},
	} {
		if got := IsValidDefaultCoverPolicy(tc.raw); got != tc.validGlobal {
			t.Fatalf("IsValidDefaultCoverPolicy(%q) = %v, want %v", tc.raw, got, tc.validGlobal)
		}
		if got := IsValidLibraryCoverPolicy(tc.raw); got != tc.validLib {
			t.Fatalf("IsValidLibraryCoverPolicy(%q) = %v, want %v", tc.raw, got, tc.validLib)
		}
	}

	for _, tc := range []struct {
		lib, global, want string
	}{
		{"", "", CoverPolicyMetadataFirst},
		{"", CoverPolicyMetadataFirst, CoverPolicyMetadataFirst},
		{"", CoverPolicyLocalFirst, CoverPolicyLocalFirst},
		{CoverPolicyLocalFirst, CoverPolicyMetadataFirst, CoverPolicyLocalFirst},
		{CoverPolicyMetadataFirst, CoverPolicyLocalFirst, CoverPolicyMetadataFirst},
		{"invalid", CoverPolicyLocalFirst, CoverPolicyLocalFirst},
	} {
		if got := EffectiveCoverPolicy(tc.lib, tc.global); got != tc.want {
			t.Fatalf("EffectiveCoverPolicy(%q, %q) = %q, want %q", tc.lib, tc.global, got, tc.want)
		}
	}

	for _, tc := range []struct {
		raw     string
		wantVal bool
		wantOK  bool
		norm    bool
	}{
		{"true", true, true, true},
		{" TRUE ", true, true, true},
		{"false", false, true, false},
		{"False", false, true, false},
		{"", false, false, true},
		{"1", false, false, true},
		{"0", false, false, true},
		{"yes", false, false, true},
	} {
		val, ok := ParseStrictBoolSetting(tc.raw)
		if val != tc.wantVal || ok != tc.wantOK {
			t.Fatalf("ParseStrictBoolSetting(%q) = (%v, %v), want (%v, %v)", tc.raw, val, ok, tc.wantVal, tc.wantOK)
		}
		if got := NormalizeEinkServerOffloadEnabled(tc.raw); got != tc.norm {
			t.Fatalf("NormalizeEinkServerOffloadEnabled(%q) = %v, want %v", tc.raw, got, tc.norm)
		}
	}
}

func TestCoverPolicyStoreUnionIsolationAndCatalogRevisionBumps(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, err := Open(filepath.Join(t.TempDir(), "cover-policy.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	readCatalogRev := func() int64 {
		t.Helper()
		var rev int64
		if err := store.DB().QueryRowContext(ctx, `SELECT catalog FROM shelf_revision WHERE id=1`).Scan(&rev); err != nil {
			t.Fatal(err)
		}
		return rev
	}

	// Default settings when absent.
	if got, err := store.DefaultCoverPolicy(ctx); err != nil || got != CoverPolicyMetadataFirst {
		t.Fatalf("DefaultCoverPolicy default = (%q, %v), want %q", got, err, CoverPolicyMetadataFirst)
	}
	if got, err := store.EinkServerOffloadEnabled(ctx); err != nil || !got {
		t.Fatalf("EinkServerOffloadEnabled default = (%v, %v), want true", got, err)
	}

	// Setting default_cover_policy to its effective default ("metadata_first") is a no-op (+0 catalog).
	rev0 := readCatalogRev()
	if err := store.SetSetting(ctx, DefaultCoverPolicyKey, CoverPolicyMetadataFirst); err != nil {
		t.Fatal(err)
	}
	if rev1 := readCatalogRev(); rev1 != rev0 {
		t.Fatalf("no-op default_cover_policy=metadata_first bumped catalog %d -> %d", rev0, rev1)
	}

	// Changing default_cover_policy to local_first MUST bump catalog by +1.
	if err := store.SetSetting(ctx, DefaultCoverPolicyKey, CoverPolicyLocalFirst); err != nil {
		t.Fatal(err)
	}
	rev2 := readCatalogRev()
	if rev2 != rev0+1 {
		t.Fatalf("changing default_cover_policy to local_first: catalog %d -> %d, want +1", rev0, rev2)
	}

	// Re-saving local_first is a no-op (+0 catalog).
	if err := store.SetSetting(ctx, DefaultCoverPolicyKey, CoverPolicyLocalFirst); err != nil {
		t.Fatal(err)
	}
	if rev3 := readCatalogRev(); rev3 != rev2 {
		t.Fatalf("repeat default_cover_policy=local_first bumped catalog %d -> %d", rev2, rev3)
	}

	// Changing back to metadata_first bumps catalog by +1.
	if err := store.SetSetting(ctx, DefaultCoverPolicyKey, CoverPolicyMetadataFirst); err != nil {
		t.Fatal(err)
	}
	rev4 := readCatalogRev()
	if rev4 != rev2+1 {
		t.Fatalf("changing default_cover_policy back to metadata_first: catalog %d -> %d, want +1", rev2, rev4)
	}

	// Physical member library has explicit local_first; union library has empty "" (follow global metadata_first).
	if err := store.UpsertLibrary(ctx, Library{
		ID: "phys-local", Name: "Phys Local", ProviderType: ProviderLocal,
		RootCID: "local:/phys-local", RootPath: "/phys-local", Enabled: true,
		CoverPolicy: CoverPolicyLocalFirst,
	}); err != nil {
		t.Fatal(err)
	}
	unionLib, _, err := store.CreateUnionLibraryWithCoverPolicy(ctx, "Union Inherit", true, []string{"phys-local"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if unionLib.CoverPolicy != "" {
		t.Fatalf("new union CoverPolicy = %q, want empty", unionLib.CoverPolicy)
	}

	// Physical library resolves to local_first; union library MUST NOT penetrate into member's local_first!
	if got, err := store.EffectiveLibraryCoverPolicy(ctx, "phys-local"); err != nil || got != CoverPolicyLocalFirst {
		t.Fatalf("phys-local effective policy = (%q, %v), want local_first", got, err)
	}
	if got, err := store.EffectiveLibraryCoverPolicy(ctx, unionLib.ID); err != nil || got != CoverPolicyMetadataFirst {
		t.Fatalf("union with empty policy effective = (%q, %v), want metadata_first (must not penetrate member)", got, err)
	}

	// Updating union library cover_policy to local_first bumps catalog (+1) without triggering full union refresh.
	revBeforeUnion := readCatalogRev()
	localPolicy := CoverPolicyLocalFirst
	updatedUnion, stats, _, err := store.UpdateUnionLibraryWithCoverPolicy(ctx, unionLib.ID, nil, nil, nil, nil, nil, &localPolicy)
	if err != nil {
		t.Fatal(err)
	}
	if updatedUnion.CoverPolicy != CoverPolicyLocalFirst || stats.SeriesCount != 0 {
		t.Fatalf("updatedUnion=%+v stats=%+v", updatedUnion, stats)
	}
	revAfterUnion := readCatalogRev()
	if revAfterUnion != revBeforeUnion+1 {
		t.Fatalf("union cover_policy change did not bump catalog: %d -> %d", revBeforeUnion, revAfterUnion)
	}
	if got, err := store.EffectiveLibraryCoverPolicy(ctx, unionLib.ID); err != nil || got != CoverPolicyLocalFirst {
		t.Fatalf("union explicit local_first effective = (%q, %v), want local_first", got, err)
	}

	// Re-saving same union cover_policy MUST NOT bump catalog (+0).
	if _, _, _, err := store.UpdateUnionLibraryWithCoverPolicy(ctx, unionLib.ID, nil, nil, nil, nil, nil, &localPolicy); err != nil {
		t.Fatal(err)
	}
	if revNoop := readCatalogRev(); revNoop != revAfterUnion {
		t.Fatalf("union cover_policy no-op bumped catalog %d -> %d", revAfterUnion, revNoop)
	}

	// Resetting union cover_policy back to "" bumps catalog (+1) and returns to global metadata_first.
	emptyPolicy := ""
	updatedUnion2, _, _, err := store.UpdateUnionLibraryWithCoverPolicy(ctx, unionLib.ID, nil, nil, nil, nil, nil, &emptyPolicy)
	if err != nil {
		t.Fatal(err)
	}
	if updatedUnion2.CoverPolicy != "" {
		t.Fatalf("reset union CoverPolicy = %q, want empty", updatedUnion2.CoverPolicy)
	}
	if revReset := readCatalogRev(); revReset != revAfterUnion+1 {
		t.Fatalf("union cover_policy reset did not bump catalog: %d -> %d", revAfterUnion, revReset)
	}
	if got, err := store.EffectiveLibraryCoverPolicy(ctx, unionLib.ID); err != nil || got != CoverPolicyMetadataFirst {
		t.Fatalf("reset union effective = (%q, %v), want metadata_first", got, err)
	}

	// Physical library update with cover_policy + validation error check.
	bad := "invalid_policy"
	if _, _, err := store.UpdatePhysicalLibraryWithCoverPolicy(ctx, "phys-local", nil, nil, nil, nil, &bad); !errors.Is(err, ErrInvalidCoverPolicy) {
		t.Fatalf("invalid physical coverPolicy err = %v, want ErrInvalidCoverPolicy", err)
	}
	if _, _, _, err := store.UpdateUnionLibraryWithCoverPolicy(ctx, unionLib.ID, nil, nil, nil, nil, nil, &bad); !errors.Is(err, ErrInvalidCoverPolicy) {
		t.Fatalf("invalid union coverPolicy err = %v, want ErrInvalidCoverPolicy", err)
	}
	revBeforePhys := readCatalogRev()
	metaPolicy := CoverPolicyMetadataFirst
	updatedPhys, _, err := store.UpdatePhysicalLibraryWithCoverPolicy(ctx, "phys-local", nil, nil, nil, nil, &metaPolicy)
	if err != nil || updatedPhys.CoverPolicy != CoverPolicyMetadataFirst {
		t.Fatalf("UpdatePhysicalLibraryWithCoverPolicy = (%+v, %v)", updatedPhys, err)
	}
	if revAfterPhys := readCatalogRev(); revAfterPhys != revBeforePhys+1 {
		t.Fatalf("physical cover_policy change did not bump catalog: %d -> %d", revBeforePhys, revAfterPhys)
	}
}

func TestUnionLegacyEmptyProviderTypeNormalizedTo115(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store, err := Open(filepath.Join(t.TempDir(), "legacy-empty-provider.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	now := "2026-01-01T00:00:00Z"
	// Insert a local member and a legacy 115 member with empty provider_type=''.
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO libraries(id,name,provider_type,root_cid,root_path,enabled,created_at,updated_at)
VALUES('m-local','LocalMember','local','local:/comics','/comics',1,?,?),
      ('m-legacy-115','Legacy115','','cid-115','',1,?,?)`, now, now, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('s-local','m-local','s-local','SharedWork','SharedWork',1,?,?,'scan'),
      ('s-115','m-legacy-115','s-115','SharedWork','SharedWork',1,?,?,'scan')`, now, now, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,pick_code,name,size,number_sort,created_at,updated_at,seen_scan_id)
VALUES('b-local','s-local','m-local','SharedWork/01.cbz','s-local','','01.cbz',100,1,?,?,'scan'),
      ('b-115','s-115','m-legacy-115','fid-115-1','s-115','pc1','01.cbz',200,1,?,?,'scan')`, now, now, now, now); err != nil {
		t.Fatal(err)
	}

	unionLib, _, err := store.CreateUnionLibrary(ctx, "MixedLegacyUnion", true, []string{"m-local", "m-legacy-115"})
	if err != nil {
		t.Fatalf("CreateUnionLibrary: %v", err)
	}

	// 1. Library() / Libraries() -> populateUnionLayers must normalize empty provider_type to "115".
	loaded, err := store.Library(ctx, unionLib.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.UnionLayers) != 2 {
		t.Fatalf("UnionLayers len = %d, want 2", len(loaded.UnionLayers))
	}
	layerByMember := make(map[string]UnionLayer, len(loaded.UnionLayers))
	for _, ly := range loaded.UnionLayers {
		layerByMember[ly.MemberLibraryID] = ly
	}
	if got := layerByMember["m-local"].ProviderType; got != ProviderLocal {
		t.Fatalf("local layer ProviderType = %q, want %q", got, ProviderLocal)
	}
	if got := layerByMember["m-legacy-115"].ProviderType; got != Provider115 {
		t.Fatalf("legacy empty-provider layer ProviderType = %q, want %q", got, Provider115)
	}

	// 2. UnionSeriesSourceDetails (series + book sources) and UnionBookSourceBooks must normalize "" -> "115".
	var unionSeriesID, unionBookID string
	if err := store.DB().QueryRowContext(ctx, `SELECT id FROM series WHERE library_id=? LIMIT 1`, unionLib.ID).Scan(&unionSeriesID); err != nil {
		t.Fatal(err)
	}
	if err := store.DB().QueryRowContext(ctx, `SELECT id FROM books WHERE series_id=? LIMIT 1`, unionSeriesID).Scan(&unionBookID); err != nil {
		t.Fatal(err)
	}
	seriesSources, bookSources, err := store.UnionSeriesSourceDetails(ctx, unionSeriesID, []string{unionBookID}, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(seriesSources) != 2 {
		t.Fatalf("seriesSources len = %d, want 2", len(seriesSources))
	}
	for _, src := range seriesSources {
		if src.SourceLibraryID == "m-legacy-115" && src.ProviderType != Provider115 {
			t.Fatalf("UnionSeriesSourceDetails series source ProviderType = %q, want %q", src.ProviderType, Provider115)
		}
	}
	for _, src := range bookSources[unionBookID] {
		if src.SourceLibraryID == "m-legacy-115" && src.ProviderType != Provider115 {
			t.Fatalf("UnionSeriesSourceDetails book source ProviderType = %q, want %q", src.ProviderType, Provider115)
		}
	}
	_, replicaSources, err := store.UnionBookSourceBooks(ctx, unionBookID)
	if err != nil {
		t.Fatal(err)
	}
	for _, src := range replicaSources {
		if src.SourceLibraryID == "m-legacy-115" && src.ProviderType != Provider115 {
			t.Fatalf("UnionBookSourceBooks source ProviderType = %q, want %q", src.ProviderType, Provider115)
		}
	}
}
