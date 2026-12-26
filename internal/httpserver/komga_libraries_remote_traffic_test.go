package httpserver

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/xJogger/fake-komga-115/internal/database"
)

func TestKomgaLibrariesRequiresRemoteTrafficPrompt(t *testing.T) {
	t.Parallel()
	f := newThirdPartyContractFixture(t, nil)
	ctx := t.Context()

	// Seed physical libraries: 2 local for pure-local union, 1 local + 1 remote (115) for mixed union,
	// plus standalone local and 115 libraries.
	for _, lib := range []database.Library{
		{ID: "loc-u1-a", Name: "Local U1 A", ProviderType: database.ProviderLocal, RootCID: "local:/u1a", RootPath: t.TempDir(), Enabled: true},
		{ID: "loc-u1-b", Name: "Local U1 B", ProviderType: database.ProviderLocal, RootCID: "local:/u1b", RootPath: t.TempDir(), Enabled: true},
		{ID: "loc-u2-a", Name: "Local U2 A", ProviderType: database.ProviderLocal, RootCID: "local:/u2a", RootPath: t.TempDir(), Enabled: true},
		{ID: "cloud-u2-b", Name: "Cloud 115 U2 B", ProviderType: database.Provider115, RootCID: "cid-u2b", Enabled: true},
		{ID: "loc-standalone", Name: "Standalone Local", ProviderType: database.ProviderLocal, RootCID: "local:/solo", RootPath: t.TempDir(), Enabled: true},
		{ID: "cloud-standalone", Name: "Standalone 115", ProviderType: database.Provider115, RootCID: "cid-solo", Enabled: true},
	} {
		if err := f.store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatalf("UpsertLibrary(%s): %v", lib.ID, err)
		}
	}

	pureLocalUnion, _, err := f.store.CreateUnionLibrary(ctx, "Pure Local Union", true, []string{"loc-u1-a", "loc-u1-b"})
	if err != nil {
		t.Fatalf("CreateUnionLibrary(pure local): %v", err)
	}
	mixedRemoteUnion, _, err := f.store.CreateUnionLibrary(ctx, "Mixed Remote Union", true, []string{"loc-u2-a", "cloud-u2-b"})
	if err != nil {
		t.Fatalf("CreateUnionLibrary(mixed remote): %v", err)
	}

	// Non-admin user authorized ONLY to top-level unions + standalone libraries (no direct access to member libraries).
	readerPass := "ReaderPass123!"
	if _, err := f.store.CreateUser(ctx, database.CreateUserInput{
		Username:     "reader-sub",
		Password:     readerPass,
		AllLibraries: false,
		AllowedLibraryIDs: []string{
			pureLocalUnion.ID,
			mixedRemoteUnion.ID,
			"loc-standalone",
			"cloud-standalone",
		},
		AllowNSFW: false,
	}); err != nil {
		t.Fatalf("CreateUser(reader-sub): %v", err)
	}

	assertLibraryPrompt := func(t *testing.T, label string, dto map[string]any, wantPrompt bool, expectNoLayers bool) {
		t.Helper()
		got, ok := dto["requiresRemoteTrafficPrompt"].(bool)
		if !ok || got != wantPrompt {
			t.Fatalf("%s: requiresRemoteTrafficPrompt=%#v (ok=%v), want %v", label, dto["requiresRemoteTrafficPrompt"], ok, wantPrompt)
		}
		if expectNoLayers {
			if rawLayers, exists := dto["unionLayers"]; exists {
				if arr, ok := rawLayers.([]any); !ok || len(arr) != 0 {
					t.Fatalf("%s: non-admin must not receive hidden unionLayers details, got %#v", label, rawLayers)
				}
			}
		}
	}

	// 1. Non-admin GET /api/v1/libraries: pruned unionLayers, accurate derived requiresRemoteTrafficPrompt.
	wList := f.serve(http.MethodGet, "/api/v1/libraries", "reader-sub", readerPass, nil, nil)
	if wList.Code != http.StatusOK {
		t.Fatalf("non-admin GET /api/v1/libraries status=%d body=%s", wList.Code, wList.Body.String())
	}
	var nonAdminLibs []map[string]any
	if err := json.Unmarshal(wList.Body.Bytes(), &nonAdminLibs); err != nil {
		t.Fatalf("decode non-admin /api/v1/libraries: %v", err)
	}
	byName := make(map[string]map[string]any, len(nonAdminLibs))
	for _, item := range nonAdminLibs {
		name, _ := item["name"].(string)
		byName[name] = item
	}
	if len(byName) != 4 {
		t.Fatalf("expected 4 visible libraries for reader-sub, got %d: %#v", len(byName), byName)
	}
	assertLibraryPrompt(t, "non-admin list pure-local union", byName["Pure Local Union"], false, true)
	assertLibraryPrompt(t, "non-admin list mixed-remote union", byName["Mixed Remote Union"], true, true)
	assertLibraryPrompt(t, "non-admin list standalone local", byName["Standalone Local"], false, false)
	assertLibraryPrompt(t, "non-admin list standalone 115", byName["Standalone 115"], true, false)

	// 2. Non-admin GET /api/v1/libraries/{libraryId}: single-library DTO matches list endpoint.
	for _, tc := range []struct {
		name       string
		id         string
		wantPrompt bool
	}{
		{"pure-local union", pureLocalUnion.PublicID(), false},
		{"mixed-remote union", mixedRemoteUnion.PublicID(), true},
	} {
		wOne := f.serve(http.MethodGet, "/api/v1/libraries/"+tc.id, "reader-sub", readerPass, nil, nil)
		if wOne.Code != http.StatusOK {
			t.Fatalf("non-admin GET /api/v1/libraries/%s status=%d body=%s", tc.id, wOne.Code, wOne.Body.String())
		}
		var one map[string]any
		if err := json.Unmarshal(wOne.Body.Bytes(), &one); err != nil {
			t.Fatalf("decode non-admin library %s: %v", tc.name, err)
		}
		assertLibraryPrompt(t, "non-admin detail "+tc.name, one, tc.wantPrompt, true)
	}

	// 3. Admin GET /api/v1/libraries: agrees with non-admin on requiresRemoteTrafficPrompt while retaining unionLayers.
	wAdmin := f.serve(http.MethodGet, "/api/v1/libraries", "owner", thirdPartyContractPassword, nil, nil)
	if wAdmin.Code != http.StatusOK {
		t.Fatalf("admin GET /api/v1/libraries status=%d body=%s", wAdmin.Code, wAdmin.Body.String())
	}
	var adminLibs []map[string]any
	if err := json.Unmarshal(wAdmin.Body.Bytes(), &adminLibs); err != nil {
		t.Fatalf("decode admin /api/v1/libraries: %v", err)
	}
	adminByName := make(map[string]map[string]any, len(adminLibs))
	for _, item := range adminLibs {
		name, _ := item["name"].(string)
		adminByName[name] = item
	}
	assertLibraryPrompt(t, "admin list pure-local union", adminByName["Pure Local Union"], false, false)
	assertLibraryPrompt(t, "admin list mixed-remote union", adminByName["Mixed Remote Union"], true, false)
}
