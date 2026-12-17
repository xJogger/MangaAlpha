package httpserver

import (
	"net/http"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
)

func TestLocalServiceURL(t *testing.T) {
	tests := map[string]string{
		"":          "http://127.0.0.1:25600",
		"0.0.0.0":   "http://127.0.0.1:25600",
		"::":        "http://[::1]:25600",
		"192.0.2.5": "http://192.0.2.5:25600",
	}
	for host, want := range tests {
		if got := localServiceURL(host, 25600); got != want {
			t.Fatalf("localServiceURL(%q) = %q, want %q", host, got, want)
		}
	}
}

func TestIsVirtualInterface(t *testing.T) {
	for _, name := range []string{
		"docker0", "br-1234", "vethabc", "virbr0", "vEthernet (Default Switch)", "WSL",
	} {
		if !isVirtualInterface(name) {
			t.Fatalf("%q should be treated as virtual", name)
		}
	}
	for _, name := range []string{"Ethernet", "Wi-Fi", "enp3s0", "wlan0"} {
		if isVirtualInterface(name) {
			t.Fatalf("%q should not be treated as virtual", name)
		}
	}
}

func TestAdminCacheUsageInvalidatesImmediatelyOnArchiveIndexCascadeDelete(t *testing.T) {
	f := newKoboHTTPFixture(t)
	ctx := t.Context()
	const owner = "fixture-owner"

	if err := f.store.UpsertLibrary(ctx, database.Library{
		ID:           "lib-cascade-cache",
		Name:         "Cascade Cache Library",
		ProviderType: database.ProviderLocal,
		RootCID:      "local:cascade-cache",
		RootPath:     t.TempDir(),
		Enabled:      true,
	}); err != nil {
		t.Fatalf("UpsertLibrary: %v", err)
	}

	now := time.Now().UTC().Format(time.RFC3339Nano)
	f.sql(`INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('s-cascade','lib-cascade-cache','s-cascade','Cascade Series','Cascade Series',1,?,?,'scan')`, now, now)
	f.sql(`INSERT INTO books(id,series_id,library_id,file_id,parent_cid,pick_code,name,size,number_sort,created_at,updated_at,seen_scan_id)
VALUES('b-cascade','s-cascade','lib-cascade-cache','/Cascade Series/01.cbz','s-cascade','','01.cbz',1024,1,?,?,'scan')`, now, now)
	if err := f.store.RecordArchiveIndexBuild(ctx, "b-cascade", "v1", `[{"name":"001.jpg"}]`, 1, time.Millisecond); err != nil {
		t.Fatalf("RecordArchiveIndexBuild: %v", err)
	}

	type cacheStatsResp struct {
		ArchiveIndexes int64 `json:"archiveIndexes"`
		ZipIndexes     int64 `json:"zipIndexes"`
	}

	// 1. Warm the 15s adminCacheUsage cache and verify archiveIndexes >= 1.
	firstRec := f.request(http.MethodGet, "/admin/api/cache", owner, nil, nil, http.StatusOK)
	first := koboTestDecode[cacheStatsResp](t, firstRec)
	if first.ArchiveIndexes < 1 || first.ZipIndexes < 1 {
		t.Fatalf("warm GET /admin/api/cache returned archiveIndexes=%d zipIndexes=%d, want >= 1", first.ArchiveIndexes, first.ZipIndexes)
	}
	if hit := f.server.cacheUsage.lookup(f.server.cacheUsageRevision()); hit == nil {
		t.Fatal("expected adminCacheUsage cache to be warm immediately after first GET /admin/api/cache")
	}

	// 2. Delete the library (triggers FK cascade removal of zip_indexes + invalidateArchiveIndexStats).
	//    Do NOT wait for adminCacheUsageTTL (15s).
	f.request(http.MethodDelete, "/admin/api/libraries/lib-cascade-cache", owner, nil, nil, http.StatusNoContent)

	// 3. Immediately query GET /admin/api/cache again and verify count dropped to 0.
	secondRec := f.request(http.MethodGet, "/admin/api/cache", owner, nil, nil, http.StatusOK)
	second := koboTestDecode[cacheStatsResp](t, secondRec)
	if second.ArchiveIndexes != 0 || second.ZipIndexes != 0 {
		t.Fatalf("GET /admin/api/cache immediately after cascade delete returned stale archiveIndexes=%d zipIndexes=%d, want 0", second.ArchiveIndexes, second.ZipIndexes)
	}
}
