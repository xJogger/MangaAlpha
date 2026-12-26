package archive

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/cache"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/gdrive"
)

func TestGDriveReaderAt_Truncated206And200NeverPoisonCacheOrMapTo422(t *testing.T) {
	ctx := t.Context()
	var mode atomic.Value
	mode.Store("truncated_206")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch mode.Load().(string) {
		case "truncated_206":
			w.Header().Set("Content-Range", "bytes 0-15/*")
			w.Header().Set("Content-Length", "16")
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write([]byte("short-payload-16"))
		case "200_oversized":
			w.Header().Set("Content-Length", "1048576")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(bytes.Repeat([]byte("Z"), 8192))
		}
	}))
	defer srv.Close()

	dir := t.TempDir()
	store, err := database.OpenTestStore(t, filepath.Join(dir, "gd_range.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	cacheDir := filepath.Join(dir, "cache")
	cm, err := cache.New(store, cacheDir)
	if err != nil {
		t.Fatal(err)
	}
	defer cm.Close()

	gdMgr := gdrive.NewManager(
		store,
		gdrive.WithEndpointsForTest(srv.URL+"/drive/v3", srv.URL+"/oauth2/auth", srv.URL+"/oauth2/v4/token", "", true),
	)
	defer gdMgr.Close()

	acct, err := store.UpsertGDriveAccount(ctx, database.GDriveAccountSecret{
		GDriveAccount: database.GDriveAccount{
			ID: "gd_rg", Name: "GDRange", AuthMode: database.GDriveAuthModeOAuth, ClientID: "cid", RatePerSecond: 100, UseProxy: false,
		},
		ClientSecret: "sec",
		TokenJSON:    `{"access_token":"tok-gd-rg","token_type":"Bearer","refresh_token":"ref","expiry":"2030-01-01T00:00:00Z"}`,
	}, false)
	if err != nil {
		t.Fatal(err)
	}
	lib := database.Library{
		ID: "lib_gd_rg", Name: "GDRangeLib", ProviderType: database.ProviderGDrive,
		GDriveAccountID: acct.ID, RootCID: "gdrive:" + acct.ID + ":/", RootPath: "/", Enabled: true,
	}
	if err := store.UpsertLibrary(ctx, lib); err != nil {
		t.Fatal(err)
	}
	nowStr := time.Now().UTC().Format(time.RFC3339Nano)
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES('s_gd_rg','lib_gd_rg','c1','SeriesGD','GDRangeLib/SeriesGD',1,?,?,'scan')`, nowStr, nowStr); err != nil {
		t.Fatal(err)
	}
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id)
VALUES('b_gd_rg','s_gd_rg','lib_gd_rg','gd-file-1','c1','Vol01.cbz',65536,'',1,?,?,'scan')`, nowStr, nowStr); err != nil {
		t.Fatal(err)
	}
	book, err := store.BookByID(ctx, "b_gd_rg")
	if err != nil {
		t.Fatal(err)
	}

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	svc := NewService(store, nil, cm, logger).WithGDrive(gdMgr)
	defer svc.Close()

	// 1. Truncated 206 MUST fail as a transport error (NOT 422 ErrInvalidZIP) and leave cache/range/ empty.
	mode.Store("truncated_206")
	if _, err := svc.ListPages(WithoutComicInfoCaching(ctx), book); err == nil {
		t.Fatal("expected error for truncated 206 response")
	} else {
		if errors.Is(err, ErrInvalidZIP) {
			t.Fatalf("truncated 206 misclassified as 422 ErrInvalidZIP: %v", err)
		}
		if !isTransportOrContextError(err) {
			t.Fatalf("truncated 206 must classify as transport error, got %v", err)
		}
	}
	if entries, rErr := os.ReadDir(filepath.Join(cacheDir, cache.TypeRange)); rErr == nil && len(entries) != 0 {
		t.Fatalf("truncated 206 polluted cache/range/ with %d file(s)", len(entries))
	}

	// 2. Oversized 200 OK MUST map to ErrRangeNotSupported (transport error, never 422 ErrInvalidZIP).
	mode.Store("200_oversized")
	if _, err := svc.ListPages(WithoutComicInfoCaching(ctx), book); !errors.Is(err, ErrRangeNotSupported) {
		t.Fatalf("oversized 200 OK err = %v, want ErrRangeNotSupported", err)
	} else if !isTransportOrContextError(err) {
		t.Fatalf("ErrRangeNotSupported must be transport error: %v", err)
	}

	// 3. Even if an existing range cache block is shorter than expected, GDriveReaderAt.ReadAt
	// MUST return a remoteIOError-wrapped transport error (never bare io.ErrUnexpectedEOF -> 422).
	reader := NewGDriveReaderAt(ctx, book, lib, store, gdMgr, cm, logger, 4096)
	if _, _, err := cm.GetOrLoad(ctx, cache.TypeRange, reader.blockKey(0), 1<<20, func(context.Context) ([]byte, error) {
		return []byte("only-10-by"), nil
	}); err != nil {
		t.Fatalf("seed short cache block: %v", err)
	}
	buf := make([]byte, 32)
	_, err = reader.ReadAt(buf, 0)
	if err == nil {
		t.Fatal("expected error reading past short cached block")
	}
	if !isTransportOrContextError(err) {
		t.Fatalf("short GDriveReaderAt block must return transport error (not bare io.ErrUnexpectedEOF), got %v", err)
	}
}
