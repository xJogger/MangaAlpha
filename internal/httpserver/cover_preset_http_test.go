package httpserver

import (
	"archive/zip"
	"bytes"
	"image"
	"image/color"
	"image/png"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/archive"
	"github.com/xJogger/fake-komga-115/internal/cache"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/thumbnail"
)

func TestCoverSizePresetSettingsCacheStatsClearAndForceCoverJobHTTP(t *testing.T) {
	t.Parallel()
	f := newAdminV34Fixture(t)
	ctx := t.Context()
	f.user(t, "reader", false)

	readCatalogRev := func() int64 {
		t.Helper()
		rev, err := f.store.CatalogRevision(ctx)
		if err != nil {
			t.Fatalf("CatalogRevision: %v", err)
		}
		return rev
	}

	// 1. Fresh install fixture starts in true HD mode (epoch=1, cover_size_preset_legacy="false").
	for _, path := range []string{"/admin/api/settings", "/api/agent/v1/settings"} {
		rec := f.jsonRequest(t, "owner", http.MethodGet, path, "", http.StatusOK)
		got := decodeV33[map[string]string](t, rec)
		if got[database.CoverSizePresetKey] != database.CoverSizePresetHD {
			t.Fatalf("GET %s cover_size_preset = %q, want %q", path, got[database.CoverSizePresetKey], database.CoverSizePresetHD)
		}
		if got[database.CoverSizePresetLegacyKey] != "false" {
			t.Fatalf("GET %s cover_size_preset_legacy = %q, want %q", path, got[database.CoverSizePresetLegacyKey], "false")
		}
	}

	// Non-admin cannot change cover_size_preset.
	f.jsonRequest(t, "reader", http.MethodPut, "/admin/api/settings", `{"cover_size_preset":"uhd"}`, http.StatusForbidden)
	f.jsonRequest(t, "reader", http.MethodPatch, "/api/agent/v1/settings", `{"cover_size_preset":"uhd"}`, http.StatusForbidden)

	// 2. Invalid values (and read-only cover_size_preset_legacy writes) return 400 INVALID_SETTING without mutating catalog or epoch.
	rev0 := readCatalogRev()
	for _, body := range []string{
		`{"cover_size_preset":""}`,
		`{"cover_size_preset":"4k"}`,
		`{"cover_size_preset":"medium"}`,
		`{"cover_size_preset":"legacy_400"}`,
		`{"cover_size_preset":800}`,
		`{"cover_size_preset":true}`,
		`{"cover_size_preset_legacy":false}`,
	} {
		for _, target := range []struct{ method, path string }{
			{http.MethodPut, "/admin/api/settings"},
			{http.MethodPatch, "/api/agent/v1/settings"},
		} {
			rec := f.jsonRequest(t, "owner", target.method, target.path, body, http.StatusBadRequest)
			if got := decodeV33[map[string]any](t, rec)["error"]; got != "INVALID_SETTING" {
				t.Fatalf("%s %s %s error=%v, want INVALID_SETTING", target.method, target.path, body, got)
			}
		}
	}
	if rev := readCatalogRev(); rev != rev0 {
		t.Fatalf("invalid preset bumped catalog %d -> %d", rev0, rev)
	}

	// 3. Re-saving "hd" on fresh install (epoch == 1) is no-op (+0 catalog, +0 epoch).
	f.jsonRequest(t, "owner", http.MethodPut, "/admin/api/settings", `{"cover_size_preset":"hd"}`, http.StatusOK)
	if rev := readCatalogRev(); rev != rev0 {
		t.Fatalf("no-op PUT hd bumped catalog %d -> %d", rev0, rev)
	}
	if ep, _ := f.store.CoverPresetEpoch(ctx); ep != 1 {
		t.Fatalf("no-op PUT hd bumped epoch to %d, want 1", ep)
	}

	// 4. PUT /admin/api/settings -> uhd bumps catalog +1, epoch 1->2, and immediately updates live ThumbnailService preset.
	rec := f.jsonRequest(t, "owner", http.MethodPut, "/admin/api/settings", `{"cover_size_preset":"uhd"}`, http.StatusOK)
	if got := decodeV33[map[string]string](t, rec)[database.CoverSizePresetKey]; got != database.CoverSizePresetUHD {
		t.Fatalf("PUT cover_size_preset response = %q, want uhd", got)
	}
	if rev := readCatalogRev(); rev != rev0+1 {
		t.Fatalf("PUT uhd catalog = %d, want %d", rev, rev0+1)
	}
	if ep, _ := f.store.CoverPresetEpoch(ctx); ep != 2 {
		t.Fatalf("PUT uhd epoch = %d, want 2", ep)
	}
	if spec := f.thumbs.ActiveCoverPreset(); spec.Name != database.CoverSizePresetUHD || spec.MaxEdge != 800 || spec.Quality != 85 {
		t.Fatalf("live ActiveCoverPreset = %+v, want uhd 800/85", spec)
	}

	// 5. PATCH /api/agent/v1/settings -> compact bumps catalog +1, epoch 2->3, and updates page thumbnail resampling to 420px!
	rec = f.jsonRequest(t, "owner", http.MethodPatch, "/api/agent/v1/settings", `{"cover_size_preset":"compact"}`, http.StatusOK)
	if got := decodeV33[map[string]string](t, rec)[database.CoverSizePresetKey]; got != database.CoverSizePresetCompact {
		t.Fatalf("PATCH cover_size_preset response = %q, want compact", got)
	}
	if rev := readCatalogRev(); rev != rev0+2 {
		t.Fatalf("PATCH compact catalog = %d, want %d", rev, rev0+2)
	}
	if ep, _ := f.store.CoverPresetEpoch(ctx); ep != 3 {
		t.Fatalf("PATCH compact epoch = %d, want 3", ep)
	}
	if spec := f.thumbs.ActiveCoverPreset(); spec.Name != database.CoverSizePresetCompact || spec.MaxEdge != 420 || spec.Quality != 78 {
		t.Fatalf("live ActiveCoverPreset = %+v, want compact 420/78", spec)
	}

	// Verify /api/v1/books/{id}/pages/{n}/thumbnail stays independent at 300px/Q75 regardless of active cover preset.
	f.library(t, "lib-preset", "LibPreset", true)
	f.book(t, "lib-preset", "ser-preset", "book-preset", false)
	book, err := f.store.BookByID(ctx, "book-preset")
	if err != nil {
		t.Fatal(err)
	}
	var pagePNG bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, 1000, 1200))
	for y := 0; y < 1200; y++ {
		for x := 0; x < 1000; x++ {
			img.SetRGBA(x, y, color.RGBA{R: 50, G: 90, B: 170, A: 255})
		}
	}
	if err := png.Encode(&pagePNG, img); err != nil {
		t.Fatal(err)
	}
	pageKey := book.ID + ":" + archive.BookVersion(book) + ":2"
	if err := f.server.cache.Put(ctx, cache.TypePage, pageKey, pagePNG.Bytes(), 10<<20); err != nil {
		t.Fatal(err)
	}
	pRec := f.request(t, "owner", http.MethodGet, "/api/v1/books/book-preset/pages/2/thumbnail", "", http.StatusOK)
	pCfg, pFmt, err := image.DecodeConfig(bytes.NewReader(pRec.Body.Bytes()))
	if err != nil || pFmt != "jpeg" || pCfg.Width != 250 || pCfg.Height != 300 {
		t.Fatalf("page thumbnail under compact preset = %s %dx%d err=%v, want independent jpeg 250x300", pFmt, pCfg.Width, pCfg.Height, err)
	}

	// 6. Seed covers + protected book-covers/ and page-favorites/, then verify GET /admin/api/cache & DELETE /admin/api/cache/{type}.
	if err := f.thumbs.Generate(ctx, book, pagePNG.Bytes()); err != nil {
		t.Fatal(err)
	}
	customName, err := f.thumbs.SaveBookCustomCover(ctx, book.ID, makeTestPNGBytes(t, 120, 40, 200))
	if err != nil {
		t.Fatal(err)
	}
	customPath := filepath.Join(f.dir, "book-covers", customName)
	pageFavDir := filepath.Join(f.dir, "page-favorites")
	if err := os.MkdirAll(pageFavDir, 0o700); err != nil {
		t.Fatal(err)
	}
	pageFavPath := filepath.Join(pageFavDir, "keep-me.jpg")
	if err := os.WriteFile(pageFavPath, []byte("keep-favorite"), 0o600); err != nil {
		t.Fatal(err)
	}

	type cacheStatsResp struct {
		SeriesThumbnails  thumbnail.Stats `json:"seriesThumbnails"`
		DerivedThumbnails thumbnail.Stats `json:"derivedThumbnails"`
		BangumiCovers     thumbnail.Stats `json:"bangumiCovers"`
	}
	stBefore := decodeV33[cacheStatsResp](t, f.request(t, "owner", http.MethodGet, "/admin/api/cache", "", http.StatusOK))
	if stBefore.SeriesThumbnails.Files != 1 || stBefore.DerivedThumbnails.Files < 1 || stBefore.DerivedThumbnails.Bytes <= 0 {
		t.Fatalf("GET /admin/api/cache before clear = %+v", stBefore)
	}

	// DELETE /admin/api/cache/thumbnail_derived clears ONLY derived cache, keeps series master + protected assets.
	f.request(t, "owner", http.MethodDelete, "/admin/api/cache/thumbnail_derived", "", http.StatusNoContent)
	stAfterDerived := decodeV33[cacheStatsResp](t, f.request(t, "owner", http.MethodGet, "/admin/api/cache", "", http.StatusOK))
	if stAfterDerived.DerivedThumbnails.Files != 0 || stAfterDerived.DerivedThumbnails.Bytes != 0 {
		t.Fatalf("derivedThumbnails after thumbnail_derived clear = %+v, want zero", stAfterDerived.DerivedThumbnails)
	}
	if stAfterDerived.SeriesThumbnails.Files != 1 {
		t.Fatalf("seriesThumbnails master was deleted by thumbnail_derived clear: %+v", stAfterDerived.SeriesThumbnails)
	}

	// DELETE /admin/api/cache/thumbnail clears series/book masters + derived, still protects book-covers/ & page-favorites/.
	f.request(t, "owner", http.MethodDelete, "/admin/api/cache/thumbnail", "", http.StatusNoContent)
	stAfterThumb := decodeV33[cacheStatsResp](t, f.request(t, "owner", http.MethodGet, "/admin/api/cache", "", http.StatusOK))
	if stAfterThumb.SeriesThumbnails.Files != 0 {
		t.Fatalf("seriesThumbnails after thumbnail clear = %+v, want zero", stAfterThumb.SeriesThumbnails)
	}

	// DELETE /admin/api/cache/all also protects book-covers/ & page-favorites/.
	f.request(t, "owner", http.MethodDelete, "/admin/api/cache/all", "", http.StatusNoContent)
	for _, protected := range []string{customPath, pageFavPath} {
		if _, err := os.Stat(protected); err != nil {
			t.Fatalf("cache clear deleted protected asset %s: %v", protected, err)
		}
	}

	// 7. POST /admin/api/cover-jobs with force:true runs force_all and re-extracts series cover.
	f.server.covers = thumbnail.NewBatchManager(f.store, f.archives, f.thumbs, slog.New(slog.NewTextHandler(io.Discard, nil)))
	t.Cleanup(f.server.covers.Close)

	localLibRoot := filepath.Join(f.dir, "force-manga")
	if err := os.MkdirAll(filepath.Join(localLibRoot, "ForceSeries"), 0o700); err != nil {
		t.Fatal(err)
	}
	var cbzBuf bytes.Buffer
	zw := zip.NewWriter(&cbzBuf)
	fw, err := zw.Create("001.png")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fw.Write(makeTestPNGBytes(t, 20, 210, 40)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	cbzFile := filepath.Join(localLibRoot, "ForceSeries", "01.cbz")
	if err := os.WriteFile(cbzFile, cbzBuf.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := f.store.UpsertLibrary(ctx, database.Library{
		ID: "lib-force-http", Name: "ForceHTTP", ProviderType: database.ProviderLocal,
		RootCID: "local:" + localLibRoot, RootPath: localLibRoot, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	f.exec(t, `
INSERT INTO series(id,library_id,cid,name,relative_path,created_at,updated_at,seen_scan_id)
VALUES('ser-fh','lib-force-http','cid-fh','ForceSeries','ForceSeries',?,?,'scan')`, now, now)
	f.exec(t, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,sha1,file_created_at,file_modified_at,number_sort,created_at,updated_at,seen_scan_id)
VALUES('book-fh','ser-fh','lib-force-http','ForceSeries/01.cbz','cid-fh','01.cbz',?,'','',?,?,1,?,?,'scan')`,
		cbzBuf.Len(), now, now, now, now)

	jobRec := f.jsonRequest(t, "owner", http.MethodPost, "/admin/api/cover-jobs",
		`{"libraryId":"lib-force-http","force":true,"missingUnbound":true,"limit":1}`, http.StatusAccepted)
	started := decodeV33[thumbnail.BatchRun](t, jobRec)
	if started.Mode != "force_all" {
		t.Fatalf("POST /admin/api/cover-jobs force=true mode = %q, want force_all", started.Mode)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		run, err := f.server.covers.Run(ctx, started.ID)
		if err != nil {
			t.Fatal(err)
		}
		if run.Status == "success" {
			if run.GeneratedCount != 1 {
				t.Fatalf("force cover job generated=%d, want 1", run.GeneratedCount)
			}
			break
		}
		if run.Status == "failed" || run.Status == "canceled" || time.Now().After(deadline) {
			t.Fatalf("force cover job did not succeed: %+v", run)
		}
		time.Sleep(15 * time.Millisecond)
	}
}

func TestCoverSizePresetLegacyUpgradeTransitionHTTP(t *testing.T) {
	t.Parallel()
	f := newAdminV34Fixture(t)
	ctx := t.Context()

	// Simulate an upgraded legacy DB: books present and cover_size_preset / cover_preset_epoch absent (epoch=0).
	f.library(t, "lib-legacy", "LegacyLib", true)
	f.book(t, "lib-legacy", "ser-legacy", "book-legacy", false)
	f.exec(t, `DELETE FROM settings WHERE key IN (?, ?)`, database.CoverSizePresetKey, database.CoverPresetEpochKey)
	f.thumbs.ApplyCoverPreset(database.CoverSizePresetHD, 0)

	// 1. Both admin and agent GET settings report cover_size_preset="hd" + cover_size_preset_legacy="true".
	for _, path := range []string{"/admin/api/settings", "/api/agent/v1/settings"} {
		rec := f.jsonRequest(t, "owner", http.MethodGet, path, "", http.StatusOK)
		got := decodeV33[map[string]string](t, rec)
		if got[database.CoverSizePresetKey] != database.CoverSizePresetHD {
			t.Fatalf("GET %s cover_size_preset = %q, want hd", path, got[database.CoverSizePresetKey])
		}
		if got[database.CoverSizePresetLegacyKey] != "true" {
			t.Fatalf("GET %s cover_size_preset_legacy = %q, want true", path, got[database.CoverSizePresetLegacyKey])
		}
	}

	// 2. Saving "hd" from legacy epoch=0 MUST transition epoch 0->1, bump catalog +1, and clear legacy permanently.
	rev0, err := f.store.CatalogRevision(ctx)
	if err != nil {
		t.Fatal(err)
	}
	rec := f.jsonRequest(t, "owner", http.MethodPut, "/admin/api/settings", `{"cover_size_preset":"hd"}`, http.StatusOK)
	got := decodeV33[map[string]string](t, rec)
	if got[database.CoverSizePresetKey] != database.CoverSizePresetHD || got[database.CoverSizePresetLegacyKey] != "false" {
		t.Fatalf("PUT hd from legacy = %+v, want hd + legacy=false", got)
	}
	if ep, _ := f.store.CoverPresetEpoch(ctx); ep != 1 {
		t.Fatalf("epoch after legacy->hd = %d, want 1", ep)
	}
	if rev1, _ := f.store.CatalogRevision(ctx); rev1 != rev0+1 {
		t.Fatalf("catalog after legacy->hd = %d, want %d", rev1, rev0+1)
	}
	if f.thumbs.ActiveCoverPresetEpoch() != 1 {
		t.Fatalf("live thumbs epoch = %d, want 1", f.thumbs.ActiveCoverPresetEpoch())
	}

	// 3. Re-saving "hd" once epoch >= 1 is a pure no-op (+0 epoch, +0 catalog).
	f.jsonRequest(t, "owner", http.MethodPut, "/admin/api/settings", `{"cover_size_preset":"hd"}`, http.StatusOK)
	if ep, _ := f.store.CoverPresetEpoch(ctx); ep != 1 {
		t.Fatalf("repeat PUT hd bumped epoch to %d", ep)
	}
	if rev2, _ := f.store.CatalogRevision(ctx); rev2 != rev0+1 {
		t.Fatalf("repeat PUT hd bumped catalog to %d", rev2)
	}
}
