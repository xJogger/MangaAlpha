package httpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"image"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/testutil/fixturetime"
	"github.com/xJogger/fake-komga-115/internal/thumbnail"
)

func TestAdminAndAgentCoverPolicySettingsAndEinkOffload(t *testing.T) {
	t.Parallel()
	f := newAdminV34Fixture(t)
	ctx := t.Context()
	f.user(t, "reader", false)

	readCatalogRev := func() int64 {
		t.Helper()
		var rev int64
		if err := f.store.DB().QueryRowContext(ctx, `SELECT catalog FROM shelf_revision WHERE id=1`).Scan(&rev); err != nil {
			t.Fatalf("query catalog rev: %v", err)
		}
		return rev
	}

	// 1. Both admin and agent GET settings return normalized defaults.
	for _, path := range []string{"/admin/api/settings", "/api/agent/v1/settings"} {
		rec := f.jsonRequest(t, "owner", http.MethodGet, path, "", http.StatusOK)
		got := decodeV33[map[string]string](t, rec)
		if got[database.DefaultCoverPolicyKey] != database.CoverPolicyMetadataFirst {
			t.Fatalf("GET %s default_cover_policy = %q, want %q", path, got[database.DefaultCoverPolicyKey], database.CoverPolicyMetadataFirst)
		}
		if got[database.EinkServerOffloadEnabledKey] != "true" {
			t.Fatalf("GET %s eink_server_offload_enabled = %q, want \"true\"", path, got[database.EinkServerOffloadEnabledKey])
		}
	}

	// Non-admin user is forbidden from modifying settings.
	f.jsonRequest(t, "reader", http.MethodPut, "/admin/api/settings", `{"default_cover_policy":"local_first"}`, http.StatusForbidden)
	f.jsonRequest(t, "reader", http.MethodPatch, "/api/agent/v1/settings", `{"default_cover_policy":"local_first"}`, http.StatusForbidden)

	// 2. Invalid values return 400 INVALID_SETTING without mutating DB or bumping catalog.
	rev0 := readCatalogRev()
	for _, body := range []string{
		`{"default_cover_policy":""}`,
		`{"default_cover_policy":"invalid"}`,
		`{"default_cover_policy":"auto"}`,
		`{"default_cover_policy":true}`,
		`{"default_cover_policy":1}`,
		`{"eink_server_offload_enabled":""}`,
		`{"eink_server_offload_enabled":"yes"}`,
		`{"eink_server_offload_enabled":"1"}`,
		`{"eink_server_offload_enabled":1}`,
		`{"eink_server_offload_enabled":null}`,
	} {
		recAdmin := f.jsonRequest(t, "owner", http.MethodPut, "/admin/api/settings", body, http.StatusBadRequest)
		if got := decodeV33[map[string]any](t, recAdmin)["error"]; got != "INVALID_SETTING" {
			t.Fatalf("PUT /admin/api/settings %s error=%v, want INVALID_SETTING", body, got)
		}
		recAgent := f.jsonRequest(t, "owner", http.MethodPatch, "/api/agent/v1/settings", body, http.StatusBadRequest)
		if got := decodeV33[map[string]any](t, recAgent)["error"]; got != "INVALID_SETTING" {
			t.Fatalf("PATCH /api/agent/v1/settings %s error=%v, want INVALID_SETTING", body, got)
		}
	}
	if rev := readCatalogRev(); rev != rev0 {
		t.Fatalf("invalid settings bumped catalog %d -> %d", rev0, rev)
	}

	// 3. Re-saving default_cover_policy=metadata_first is a no-op (+0 catalog).
	f.jsonRequest(t, "owner", http.MethodPut, "/admin/api/settings", `{"default_cover_policy":"metadata_first"}`, http.StatusOK)
	if rev := readCatalogRev(); rev != rev0 {
		t.Fatalf("no-op PUT metadata_first bumped catalog %d -> %d", rev0, rev)
	}

	// 4. PUT /admin/api/settings changing default_cover_policy -> local_first bumps catalog by +1,
	//    and eink_server_offload_enabled supports JSON bool and string "true"/"false".
	rec := f.jsonRequest(t, "owner", http.MethodPut, "/admin/api/settings",
		`{"default_cover_policy":"local_first","eink_server_offload_enabled":false}`, http.StatusOK)
	got := decodeV33[map[string]string](t, rec)
	if got[database.DefaultCoverPolicyKey] != database.CoverPolicyLocalFirst || got[database.EinkServerOffloadEnabledKey] != "false" {
		t.Fatalf("PUT settings response = %+v", got)
	}
	rev1 := readCatalogRev()
	if rev1 != rev0+1 {
		t.Fatalf("PUT default_cover_policy=local_first catalog = %d -> %d, want +1", rev0, rev1)
	}

	// Toggling eink_server_offload_enabled alone via string "true" does NOT bump catalog.
	rec = f.jsonRequest(t, "owner", http.MethodPut, "/admin/api/settings", `{"eink_server_offload_enabled":"true"}`, http.StatusOK)
	if decodeV33[map[string]string](t, rec)[database.EinkServerOffloadEnabledKey] != "true" {
		t.Fatalf("expected eink_server_offload_enabled=true")
	}
	if rev := readCatalogRev(); rev != rev1 {
		t.Fatalf("eink_server_offload_enabled toggle bumped catalog %d -> %d", rev1, rev)
	}

	// 5. PATCH /api/agent/v1/settings changing default_cover_policy -> metadata_first bumps catalog by +1.
	rec = f.jsonRequest(t, "owner", http.MethodPatch, "/api/agent/v1/settings",
		`{"default_cover_policy":"metadata_first","eink_server_offload_enabled":false}`, http.StatusOK)
	got = decodeV33[map[string]string](t, rec)
	if got[database.DefaultCoverPolicyKey] != database.CoverPolicyMetadataFirst || got[database.EinkServerOffloadEnabledKey] != "false" {
		t.Fatalf("PATCH agent settings response = %+v", got)
	}
	rev2 := readCatalogRev()
	if rev2 != rev1+1 {
		t.Fatalf("PATCH default_cover_policy=metadata_first catalog = %d -> %d, want +1", rev1, rev2)
	}

	// Agent string "true" works and re-saving same default_cover_policy gives +0 catalog.
	rec = f.jsonRequest(t, "owner", http.MethodPatch, "/api/agent/v1/settings",
		`{"default_cover_policy":"metadata_first","eink_server_offload_enabled":"true"}`, http.StatusOK)
	got = decodeV33[map[string]string](t, rec)
	if got[database.EinkServerOffloadEnabledKey] != "true" {
		t.Fatalf("PATCH agent eink_server_offload_enabled = %q, want true", got[database.EinkServerOffloadEnabledKey])
	}
	if rev := readCatalogRev(); rev != rev2 {
		t.Fatalf("no-op PATCH agent default_cover_policy bumped catalog %d -> %d", rev2, rev)
	}
}

func TestLibraryCreateUpdateCoverPolicyAndCatalogBumpHTTP(t *testing.T) {
	t.Parallel()
	f := newAdminV34Fixture(t)
	ctx := t.Context()

	readCatalogRev := func() int64 {
		t.Helper()
		var rev int64
		if err := f.store.DB().QueryRowContext(ctx, `SELECT catalog FROM shelf_revision WHERE id=1`).Scan(&rev); err != nil {
			t.Fatalf("query catalog rev: %v", err)
		}
		return rev
	}

	localRoot := filepath.Join(t.TempDir(), "local-lib")
	if err := os.MkdirAll(localRoot, 0o755); err != nil {
		t.Fatal(err)
	}

	// 1. Invalid coverPolicy on createLibrary returns 400.
	badCreate, _ := json.Marshal(map[string]any{
		"name": "BadLib", "providerType": "local", "rootPath": localRoot, "coverPolicy": "invalid",
	})
	f.jsonRequest(t, "owner", http.MethodPost, "/admin/api/libraries", string(badCreate), http.StatusBadRequest)

	// 2. Create physical library with explicit coverPolicy="local_first".
	physCreate, _ := json.Marshal(map[string]any{
		"name": "PhysPolicy", "providerType": "local", "rootPath": localRoot, "coverPolicy": "local_first",
	})
	recPhys := f.jsonRequest(t, "owner", http.MethodPost, "/admin/api/libraries", string(physCreate), http.StatusCreated)
	physLib := decodeV33[database.Library](t, recPhys)
	if physLib.CoverPolicy != database.CoverPolicyLocalFirst {
		t.Fatalf("created physical CoverPolicy = %q, want local_first", physLib.CoverPolicy)
	}

	// 3. Create union library with explicit coverPolicy="metadata_first" (invalid must 400).
	badUnionCreate, _ := json.Marshal(map[string]any{
		"name": "BadUnion", "providerType": "union", "memberLibraryIds": []string{physLib.ID}, "coverPolicy": "bogus",
	})
	f.jsonRequest(t, "owner", http.MethodPost, "/admin/api/libraries", string(badUnionCreate), http.StatusBadRequest)

	unionCreate, _ := json.Marshal(map[string]any{
		"name": "UnionPolicy", "providerType": "union", "memberLibraryIds": []string{physLib.ID}, "coverPolicy": "metadata_first",
	})
	recUnion := f.jsonRequest(t, "owner", http.MethodPost, "/admin/api/libraries", string(unionCreate), http.StatusCreated)
	unionResp := decodeV33[struct {
		Library database.Library `json:"library"`
	}](t, recUnion)
	if unionResp.Library.CoverPolicy != database.CoverPolicyMetadataFirst {
		t.Fatalf("created union CoverPolicy = %q, want metadata_first", unionResp.Library.CoverPolicy)
	}
	unionID := unionResp.Library.ID

	// 4. Updating union library without coverPolicy preserves existing coverPolicy.
	f.jsonRequest(t, "owner", http.MethodPut, "/admin/api/libraries/"+unionID, `{"name":"UnionPolicyRenamed"}`, http.StatusOK)
	gotUnion, err := f.store.Library(ctx, unionID)
	if err != nil || gotUnion.CoverPolicy != database.CoverPolicyMetadataFirst {
		t.Fatalf("omitted coverPolicy clobbered union value: %+v err=%v", gotUnion, err)
	}

	// 5. Updating union library coverPolicy to invalid value returns 400.
	f.jsonRequest(t, "owner", http.MethodPut, "/admin/api/libraries/"+unionID, `{"coverPolicy":"bad"}`, http.StatusBadRequest)

	// 6. Changing union library coverPolicy from metadata_first -> local_first bumps catalog (+1).
	revBefore := readCatalogRev()
	recUpd := f.jsonRequest(t, "owner", http.MethodPut, "/admin/api/libraries/"+unionID, `{"coverPolicy":"local_first"}`, http.StatusOK)
	if got := decodeV33[database.Library](t, recUpd).CoverPolicy; got != database.CoverPolicyLocalFirst {
		t.Fatalf("updated union CoverPolicy = %q, want local_first", got)
	}
	revAfter := readCatalogRev()
	if revAfter != revBefore+1 {
		t.Fatalf("union coverPolicy change catalog = %d -> %d, want +1", revBefore, revAfter)
	}

	// Re-saving same union coverPolicy gives +0 catalog.
	f.jsonRequest(t, "owner", http.MethodPut, "/admin/api/libraries/"+unionID, `{"coverPolicy":"local_first"}`, http.StatusOK)
	if revNoop := readCatalogRev(); revNoop != revAfter {
		t.Fatalf("no-op union coverPolicy bumped catalog %d -> %d", revAfter, revNoop)
	}

	// Explicit empty string "" resets union coverPolicy to follow global AND bumps catalog (+1).
	recReset := f.jsonRequest(t, "owner", http.MethodPut, "/admin/api/libraries/"+unionID, `{"coverPolicy":""}`, http.StatusOK)
	if got := decodeV33[database.Library](t, recReset).CoverPolicy; got != "" {
		t.Fatalf("reset union CoverPolicy = %q, want empty", got)
	}
	if revReset := readCatalogRev(); revReset != revAfter+1 {
		t.Fatalf("reset union coverPolicy catalog = %d -> %d, want +1", revAfter, revReset)
	}

	// 7. Physical library update via Agent PATCH also persists coverPolicy and bumps catalog (+1).
	revPhysBefore := readCatalogRev()
	recAgentPatch := f.jsonRequest(t, "owner", http.MethodPatch, "/api/agent/v1/libraries/"+physLib.ID, `{"coverPolicy":""}`, http.StatusOK)
	if got := decodeV33[database.Library](t, recAgentPatch).CoverPolicy; got != "" {
		t.Fatalf("agent patch phys CoverPolicy = %q, want empty", got)
	}
	if revPhysAfter := readCatalogRev(); revPhysAfter != revPhysBefore+1 {
		t.Fatalf("agent patch phys coverPolicy catalog = %d -> %d, want +1", revPhysBefore, revPhysAfter)
	}
}

func TestStartCoverJobIncludeMatchedHTTP(t *testing.T) {
	t.Parallel()
	f := newAdminV34Fixture(t)
	ctx := t.Context()
	covers := thumbnail.NewBatchManager(f.store, f.archives, f.thumbs, slog.New(slog.NewTextHandler(io.Discard, nil)))
	t.Cleanup(covers.Close)
	f.server.covers = covers

	libRoot := filepath.Join(t.TempDir(), "matched-cover-job")
	seriesDir := filepath.Join(libRoot, "MatchedSeries")
	if err := os.MkdirAll(seriesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	localPNG := makeTestPNGBytes(t, 12, 180, 90)
	bgmPNG := makeTestPNGBytes(t, 200, 40, 40)
	cbzBytes := makeCBZBytes(t, map[string][]byte{"001.png": localPNG})
	cbzPath := filepath.Join(seriesDir, "Vol01.cbz")
	if err := os.WriteFile(cbzPath, cbzBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	mod := fixturetime.ApplyRealisticFileMtime(t, cbzPath, 0).Format(time.RFC3339Nano)

	if err := f.store.UpsertLibrary(ctx, database.Library{
		ID: "lib-cj", Name: "CoverJobLib", ProviderType: database.ProviderLocal,
		RootCID: "local:" + libRoot, RootPath: libRoot, Enabled: true,
		CoverPolicy: database.CoverPolicyLocalFirst,
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := f.store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('ser-cj','lib-cj','ser-cj','MatchedSeries','MatchedSeries',1,?,?,'scan')`, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,pick_code,name,size,file_modified_at,number_sort,created_at,updated_at,seen_scan_id)
VALUES('book-cj','ser-cj','lib-cj','MatchedSeries/Vol01.cbz','ser-cj','','Vol01.cbz',?,?,1,?,?,'scan')`, len(cbzBytes), mod, now, now); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.DB().ExecContext(ctx, `
INSERT INTO series_metadata(series_id,bgm_subject_id,cover_source,updated_at)
VALUES('ser-cj',901,'auto',?)`, now); err != nil {
		t.Fatal(err)
	}
	f.thumbs.SetPublicBangumiCoverFetcher(func(context.Context, string, int64) ([]byte, error) { return bgmPNG, nil })
	f.thumbs.SetBangumiCoverFetcher(func(context.Context, string, int64) ([]byte, error) { return bgmPNG, nil })

	waitCoverJob := func(runID string) thumbnail.BatchRun {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			run, err := f.server.covers.Run(ctx, runID)
			if err != nil {
				t.Fatal(err)
			}
			if run.Status != "queued" && run.Status != "running" {
				return run
			}
			if time.Now().After(deadline) {
				t.Fatalf("cover job did not finish: %+v", run)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}

	pubLibID, err := f.store.PublicLibraryID(ctx, "lib-cj")
	if err != nil {
		t.Fatal(err)
	}

	// 1. missingUnbound=true preserves original unbound-only behavior (skips matched series).
	recUnbound := f.jsonRequest(t, "owner", http.MethodPost, "/admin/api/cover-jobs",
		`{"libraryId":"`+pubLibID+`","all":true,"missingUnbound":true}`, http.StatusAccepted)
	unboundRun := waitCoverJob(decodeV33[thumbnail.BatchRun](t, recUnbound).ID)
	if unboundRun.Status != "success" || unboundRun.GeneratedCount != 0 {
		t.Fatalf("missingUnbound cover job unexpectedly generated for matched series: %+v", unboundRun)
	}

	// 2. includeMatched=true (!missingUnbound) extracts page-1 for matched series.
	recMatched := f.jsonRequest(t, "owner", http.MethodPost, "/admin/api/cover-jobs",
		`{"libraryId":"`+pubLibID+`","all":true,"includeMatched":true}`, http.StatusAccepted)
	matchedRun := waitCoverJob(decodeV33[thumbnail.BatchRun](t, recMatched).ID)
	if matchedRun.Status != "success" || matchedRun.GeneratedCount != 1 {
		t.Fatalf("includeMatched cover job = %+v, want generated=1", matchedRun)
	}
	data, ok, err := f.thumbs.Get(ctx, "ser-cj")
	if err != nil || !ok {
		t.Fatalf("Get(ser-cj) after cover job: ok=%v err=%v", ok, err)
	}
	img, _, err := image.Decode(bytes.NewReader(data.Bytes))
	if err != nil {
		t.Fatalf("decode series cover: %v", err)
	}
	// makeTestPNGBytes(12, 180, 90) is strongly green; bgmPNG(200, 40, 40) is strongly red.
	r, g, _, _ := img.At(0, 0).RGBA()
	if g <= r {
		t.Fatalf("expected green local page-1 cover after batch extraction, got RGBA r=%d g=%d", r, g)
	}
}

func TestCatalogRevisionHeaderAcrossAuthenticatedCatalogEndpoints(t *testing.T) {
	t.Parallel()
	f := newAdminV34Fixture(t)
	ctx := t.Context()

	libRoot := filepath.Join(t.TempDir(), "catrev-lib")
	if err := os.MkdirAll(libRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := f.store.UpsertLibrary(ctx, database.Library{
		ID: "lib-rev", Name: "RevLib", ProviderType: database.ProviderLocal,
		RootCID: "local:" + libRoot, RootPath: libRoot, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := f.store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('ser-rev','lib-rev','ser-rev','RevSeries','RevSeries',1,?,?,'scan');
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,pick_code,name,size,number_sort,created_at,updated_at,seen_scan_id)
VALUES('book-rev','ser-rev','lib-rev','RevSeries/01.cbz','ser-rev','','01.cbz',100,1,?,?,'scan');`,
		now, now, now, now); err != nil {
		t.Fatal(err)
	}
	colRec := f.jsonRequest(t, "owner", http.MethodPost, "/api/v1/collections", `{"name":"RevCol","seriesIds":["ser-rev"]}`, http.StatusOK)
	colID := decodeV33[map[string]any](t, colRec)["id"].(string)
	rlRec := f.jsonRequest(t, "owner", http.MethodPost, "/api/v1/readlists", `{"name":"RevRL","bookIds":["book-rev"]}`, http.StatusOK)
	rlID := decodeV33[map[string]any](t, rlRec)["id"].(string)

	readCatalogRev := func() int64 {
		t.Helper()
		rev, err := f.store.CatalogRevision(ctx)
		if err != nil {
			t.Fatalf("CatalogRevision: %v", err)
		}
		return rev
	}

	endpoints := []struct {
		method string
		path   string
		body   string
	}{
		{http.MethodGet, "/admin/api/auth/status", ""},
		{http.MethodGet, "/admin/api/bookshelf/series", ""},
		{http.MethodGet, "/admin/api/bookshelf/tags", ""},
		{http.MethodGet, "/admin/api/bookshelf/genres", ""},
		{http.MethodGet, "/admin/api/bookshelf/continue-reading", ""},
		{http.MethodGet, "/admin/api/bookshelf/history", ""},
		{http.MethodGet, "/admin/api/series/ser-rev/detail", ""},
		{http.MethodGet, "/admin/api/books/book-rev/detail", ""},
		{http.MethodGet, "/admin/api/libraries", ""},
		{http.MethodGet, "/api/v1/libraries", ""},
		{http.MethodGet, "/api/v1/libraries/lib-rev", ""},
		{http.MethodGet, "/api/v1/series", ""},
		{http.MethodPost, "/api/v1/series/list", `{}`},
		{http.MethodGet, "/api/v1/series/ser-rev", ""},
		{http.MethodGet, "/api/v1/series/ser-rev/books", ""},
		{http.MethodGet, "/api/v1/books/book-rev", ""},
		{http.MethodGet, "/api/v1/collections", ""},
		{http.MethodGet, "/api/v1/collections/" + colID, ""},
		{http.MethodGet, "/api/v1/collections/" + colID + "/series", ""},
		{http.MethodGet, "/api/v1/readlists", ""},
		{http.MethodGet, "/api/v1/readlists/" + rlID, ""},
		{http.MethodGet, "/api/v1/readlists/" + rlID + "/books", ""},
	}

	assertAllCarryRev := func(wantRev int64) {
		t.Helper()
		wantStr := strconv.FormatInt(wantRev, 10)
		for _, ep := range endpoints {
			rec := f.jsonRequest(t, "owner", ep.method, ep.path, ep.body, http.StatusOK)
			if got := rec.Header().Get("X-FK115-Catalog-Revision"); got != wantStr {
				t.Fatalf("%s %s X-FK115-Catalog-Revision = %q, want %q", ep.method, ep.path, got, wantStr)
			}
		}
		// Read-only catalog accesses MUST NOT mutate shelf_revision.catalog (+0).
		if after := readCatalogRev(); after != wantRev {
			t.Fatalf("read-only catalog requests bumped shelf_revision.catalog: %d -> %d", wantRev, after)
		}
	}

	rev0 := readCatalogRev()
	assertAllCarryRev(rev0)

	// Switching coverPolicy immediately increments shelf_revision.catalog (+1) and all catalog endpoints reflect it.
	f.jsonRequest(t, "owner", http.MethodPut, "/admin/api/libraries/lib-rev", `{"coverPolicy":"local_first"}`, http.StatusOK)
	rev1 := readCatalogRev()
	if rev1 != rev0+1 {
		t.Fatalf("coverPolicy change catalog = %d -> %d, want +1", rev0, rev1)
	}
	assertAllCarryRev(rev1)

	// Unauthenticated requests MUST NEVER emit X-FK115-Catalog-Revision.
	handler := f.server.Handler()
	for _, unauthPath := range []string{"/admin/api/auth/status", "/api/v1/libraries", "/api/v1/series", "/api/v1/claim", "/health"} {
		req := httptest.NewRequest(http.MethodGet, unauthPath, nil)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if hdr := w.Header().Get("X-FK115-Catalog-Revision"); hdr != "" {
			t.Fatalf("unauthenticated GET %s leaked X-FK115-Catalog-Revision=%q", unauthPath, hdr)
		}
	}

	// Binary thumbnail hot path MUST NOT attach X-FK115-Catalog-Revision.
	recThumb := f.jsonRequest(t, "owner", http.MethodGet, "/api/v1/series/ser-rev/thumbnail?placeholder=1&defer=1", "", http.StatusOK)
	if hdr := recThumb.Header().Get("X-FK115-Catalog-Revision"); hdr != "" {
		t.Fatalf("binary thumbnail endpoint unexpectedly emitted X-FK115-Catalog-Revision=%q", hdr)
	}
}
