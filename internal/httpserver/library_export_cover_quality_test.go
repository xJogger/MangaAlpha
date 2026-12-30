package httpserver

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"github.com/xJogger/fake-komga-115/internal/extmeta"
)

func makeHiResCoverPNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.SetRGBA(x, y, color.RGBA{
				R: uint8((x * 200) / max(1, w)),
				G: uint8((y * 200) / max(1, h)),
				B: 160,
				A: 255,
			})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestLibraryExportCoverQualityHTTPContract(t *testing.T) {
	t.Parallel()
	srv, store, bgm, _ := setupV27TestServer(t, "")
	ctx := t.Context()
	if _, err := store.ClaimAdmin(ctx, "owner", "FixturePassword123!"); err != nil {
		t.Fatal(err)
	}
	key, _, err := store.CreateAPIKey(ctx, "admin-export")
	if err != nil {
		t.Fatal(err)
	}

	netCalls := 0
	client := &http.Client{Transport: bangumiTestTransport(func(r *http.Request) (*http.Response, error) {
		netCalls++
		return nil, http.ErrHandlerTimeout
	})}
	manager, err := extmeta.NewManager(store, bgm, nil, srv.runtime.DataDir, nil, extmeta.ManagerOptions{HTTPClient: client})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(manager.Close)
	srv.WithMetadata(manager)

	hiResMaster := makeHiResCoverPNG(t, 1200, 1800)
	origSeriesDir := filepath.Join(srv.runtime.DataDir, "thumbnails", "originals", "series")
	if err := os.MkdirAll(origSeriesDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(origSeriesDir, "s_http_hi.png"), hiResMaster, 0o600); err != nil {
		t.Fatal(err)
	}

	now := "2026-12-30T10:00:00Z"
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO libraries(id,name,root_cid,provider_type,root_path,enabled,created_at,updated_at) VALUES
  ('lib_hq','HQ','root_hq','local','/nonexistent/archives',1,?,?);
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id) VALUES
  ('s_hq','lib_hq','c1','HQSeries','HQSeries',1,?,?,'scan1');
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id) VALUES
  ('b_hq','s_hq','lib_hq','f1','c1','Vol01.cbz',100,'',1,?,?,'scan1');
INSERT INTO series_metadata(series_id,title,updated_at) VALUES ('s_hq','HQSeriesTitle',?);
INSERT INTO series_thumbnails(series_id,source_book_id,source_version,path,media_type,width,height,size,created_at,updated_at) VALUES
  ('s_hq','b_hq','v1','s_http_hi.png','image/png',1200,1800,?, ?, ?);
`, now, now, now, now, now, now, now, len(hiResMaster), now, now); err != nil {
		t.Fatal(err)
	}

	handler := srv.Handler()
	postExport := func(body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, "/admin/api/metadata/export-library-source", bytes.NewBufferString(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-API-Key", key)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}

	// 1. Invalid coverQuality returns HTTP 400 INVALID_METADATA_CONFIG.
	badRec := postExport(`{"coverMode":"all_covers","coverQuality":"invalid_tier"}`)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("invalid coverQuality HTTP status = %d, want 400 (%s)", badRec.Code, badRec.Body.String())
	}
	var errPayload map[string]any
	if err := json.Unmarshal(badRec.Body.Bytes(), &errPayload); err != nil {
		t.Fatal(err)
	}
	if errPayload["error"] != "INVALID_METADATA_CONFIG" {
		t.Fatalf("invalid coverQuality error code = %v, want INVALID_METADATA_CONFIG", errPayload["error"])
	}

	readExportedBlob := func(sqliteBytes []byte) ([]byte, string) {
		t.Helper()
		p := filepath.Join(t.TempDir(), "resp.sqlite")
		if err := os.WriteFile(p, sqliteBytes, 0o600); err != nil {
			t.Fatal(err)
		}
		db, err := sql.Open("sqlite", p)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		var blob []byte
		var metaQ string
		if err := db.QueryRowContext(ctx, `SELECT cover_blob FROM entries WHERE title='HQSeriesTitle'`).Scan(&blob); err != nil {
			t.Fatal(err)
		}
		if err := db.QueryRowContext(ctx, `SELECT value FROM meta WHERE key='cover_quality'`).Scan(&metaQ); err != nil {
			t.Fatal(err)
		}
		return blob, metaQ
	}

	// 2. coverQuality="original" preserves exact 1200x1800 PNG master bytes.
	origRec := postExport(`{"coverMode":"series_only","coverQuality":"original"}`)
	if origRec.Code != http.StatusOK {
		t.Fatalf("original export status = %d (%s)", origRec.Code, origRec.Body.String())
	}
	origBlob, origMetaQ := readExportedBlob(origRec.Body.Bytes())
	if origMetaQ != extmeta.CoverQualityOriginal || !bytes.Equal(origBlob, hiResMaster) {
		t.Fatalf("original HTTP export mismatch: meta=%q len=%d want=%d", origMetaQ, len(origBlob), len(hiResMaster))
	}

	// 3. Default (omitted) and explicit "derived" downscale to 400x600 compact JPEG.
	for _, body := range []string{`{"coverMode":"series_only"}`, `{"coverMode":"series_only","coverQuality":"derived"}`} {
		derRec := postExport(body)
		if derRec.Code != http.StatusOK {
			t.Fatalf("derived export (%s) status = %d (%s)", body, derRec.Code, derRec.Body.String())
		}
		derBlob, derMetaQ := readExportedBlob(derRec.Body.Bytes())
		cfg, format, err := image.DecodeConfig(bytes.NewReader(derBlob))
		if derMetaQ != extmeta.CoverQualityDerived || err != nil || format != "jpeg" || cfg.Width != 400 || cfg.Height != 600 {
			t.Fatalf("derived HTTP export (%s) = meta=%q %s %dx%d err=%v, want derived jpeg 400x600",
				body, derMetaQ, format, cfg.Width, cfg.Height, err)
		}
	}

	if netCalls != 0 {
		t.Fatalf("expected 0 outbound network requests, got %d", netCalls)
	}
}
