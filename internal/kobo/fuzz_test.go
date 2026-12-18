package kobo_test

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xJogger/fake-komga-115/internal/archive"
	"github.com/xJogger/fake-komga-115/internal/cache"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/httpserver"
	internalid "github.com/xJogger/fake-komga-115/internal/id"
	"github.com/xJogger/fake-komga-115/internal/kobo"
)

const (
	fuzzKoboMaxBytes   = 8 << 10
	fuzzKoboDeviceTok  = "fuzz-kobo-device-token"
	fuzzKoboDeviceName = "Fuzz Kobo Device"
)

func sanitizeHTTPPath(raw string) string {
	var b strings.Builder
	b.Grow(len(raw))
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if c < 0x20 || c == 0x7f || c == '?' || c == '#' || c == ' ' {
			continue
		}
		b.WriteByte(c)
	}
	return strings.TrimLeft(b.String(), "/")
}

// newFuzzHTTPRequest validates target as a legal HTTP request-target URI before
// calling httptest.NewRequest. httptest.NewRequest panics on malformed targets
// (such as invalid percent-escapes like "%0X000000000"), whereas production
// net/http.Server rejects them with 400 Bad Request during protocol parsing
// before routing.
func newFuzzHTTPRequest(method, target string, body io.Reader) (*http.Request, bool) {
	if _, err := url.ParseRequestURI(target); err != nil {
		return nil, false
	}
	if _, err := http.NewRequest(method, target, nil); err != nil {
		return nil, false
	}
	if _, err := http.ReadRequest(bufio.NewReader(strings.NewReader(method + " " + target + " HTTP/1.0\r\n\r\n"))); err != nil {
		return nil, false
	}
	return httptest.NewRequest(method, target, body), true
}

func FuzzKoboSyncTokenAndRoutes(f *testing.F) {
	dir := f.TempDir()
	store, err := database.Open(filepath.Join(dir, "fuzz-kobo.db"))
	if err != nil {
		f.Fatalf("open db: %v", err)
	}
	f.Cleanup(func() { _ = store.Close() })

	ctx := context.Background()
	if _, err := store.ClaimAdmin(ctx, "fuzzadmin", "FuzzPass123!"); err != nil {
		f.Fatalf("claim admin: %v", err)
	}
	adminUser, err := store.UserByID(ctx, database.PrimaryAdminUserID)
	if err != nil {
		f.Fatalf("load admin user: %v", err)
	}
	adminCtx := database.WithUserScope(ctx, adminUser.Scope())
	sum := sha256.Sum256([]byte(fuzzKoboDeviceTok))
	if _, err := store.CreateKoboDevice(adminCtx, fuzzKoboDeviceName, hex.EncodeToString(sum[:]), "fuzz****"); err != nil {
		f.Fatalf("create kobo device: %v", err)
	}

	cacheMgr, err := cache.New(store, filepath.Join(dir, "cache"))
	if err != nil {
		f.Fatalf("init cache: %v", err)
	}
	f.Cleanup(func() { _ = cacheMgr.Close() })

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	archSvc := archive.NewService(store, nil, cacheMgr, logger)
	f.Cleanup(archSvc.Close)
	koboSvc, err := kobo.NewService(ctx, dir, store, archSvc)
	if err != nil {
		f.Fatalf("init kobo service: %v", err)
	}
	f.Cleanup(koboSvc.Close)

	srv := httpserver.New(
		store, nil, nil, cacheMgr, archSvc, nil, nil, nil,
		httpserver.RuntimeInfo{DataDir: dir, Host: "127.0.0.1", Port: 25600},
		logger,
	).WithKobo(koboSvc)
	handler := srv.Handler()

	// Seed sync tokens, item IDs, and subpaths.
	f.Add("", "comic:book-1", "v1/initialization")
	f.Add(base64.StdEncoding.EncodeToString([]byte(`{"v":2,"cursor":"abc123"}`)), database.KoboAliasID("comic", "book-1"), "v1/library/sync")
	f.Add(base64.StdEncoding.EncodeToString([]byte(`{"v":1,"cursor":"legacy"}`)), "upload:up-1", "v1/books/abc/thumbnail/300/400/image.jpg")
	f.Add(base64.RawURLEncoding.EncodeToString([]byte(`{}`)), "%2e%2e%2fetc%2fpasswd", "v1/user/profile")
	f.Add(base64.StdEncoding.EncodeToString([]byte(`{"version":"1-1-0","data":{"raw":"foreign"}}`)), "comic:../../escape", "v1/unknown/../../path")
	f.Add(base64.StdEncoding.EncodeToString([]byte(`{"v":999,"cursor":"badver"}`)), "%ZZinvalid", "v1/library/tags")
	f.Add(base64.StdEncoding.EncodeToString([]byte(`{"cursor":12345}`)), "a:b:c:d", "v1/deals")
	f.Add(strings.Repeat("A", 3000), strings.Repeat("x", 256), "v1/books/1/download")
	f.Add("!!!not-base64!!!", "\x00null", "v1/analytics/gettests")
	// Regression seed: malformed percent-escape in fuzz subpath must be skipped
	// as an invalid HTTP request-target rather than panicking in httptest.NewRequest.
	f.Add("0", "0", "%0X000000000")

	f.Fuzz(func(t *testing.T, rawToken, itemID, subPath string) {
		if len(rawToken) > fuzzKoboMaxBytes || len(itemID) > 2048 || len(subPath) > 2048 {
			return
		}

		// 1. Fuzz SyncToken decode + sync endpoint.
		syncReq := httptest.NewRequest(http.MethodGet, "/kobo/"+fuzzKoboDeviceTok+"/v1/library/sync", nil)
		syncReq.Header["X-Kobo-Synctoken"] = []string{rawToken}
		syncRec := httptest.NewRecorder()
		handler.ServeHTTP(syncRec, syncReq)
		if syncRec.Code != http.StatusOK {
			t.Fatalf("koboSync returned unexpected status %d for token len=%d: %s", syncRec.Code, len(rawToken), syncRec.Body.String())
		}
		if syncRec.Header().Get("x-kobo-synctoken") == "" {
			t.Fatalf("koboSync omitted response x-kobo-synctoken header")
		}

		// 2. Fuzz itemID lookup across metadata, state, and HEAD download routes.
		escapedID := url.PathEscape(itemID)
		if escapedID == "" {
			escapedID = "empty"
		}
		for _, spec := range []struct {
			method string
			target string
		}{
			{http.MethodGet, "/kobo/" + fuzzKoboDeviceTok + "/v1/library/" + escapedID + "/metadata"},
			{http.MethodGet, "/kobo/" + fuzzKoboDeviceTok + "/v1/library/" + escapedID + "/state"},
			{http.MethodHead, "/kobo/" + fuzzKoboDeviceTok + "/v1/books/" + escapedID + "/download"},
		} {
			req, ok := newFuzzHTTPRequest(spec.method, spec.target, nil)
			if !ok {
				continue
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code >= 500 {
				t.Fatalf("%s %s returned 5xx status %d: %s", spec.method, spec.target, rec.Code, rec.Body.String())
			}
		}

		// 3. Fuzz arbitrary Kobo request paths under the authenticated token prefix.
		cleanSub := sanitizeHTTPPath(subPath)
		subTarget := "/kobo/" + fuzzKoboDeviceTok + "/" + cleanSub
		if pathReq, ok := newFuzzHTTPRequest(http.MethodGet, subTarget, nil); ok {
			pathRec := httptest.NewRecorder()
			handler.ServeHTTP(pathRec, pathReq)
			if pathRec.Code >= 500 {
				t.Fatalf("GET /kobo/<tok>/%s returned 5xx status %d", cleanSub, pathRec.Code)
			}
		}
	})
}

func FuzzKoboShortAliasAndDeviceProfile(f *testing.F) {
	f.Add("comic", "book_12345", "Kobo Libra Colour", 1264, 1680, 1.0)
	f.Add("upload", "upload_999", "Kobo Clara 2E", 0, 0, 0.0)
	f.Add("", "", "kobo_clara_color", -10, 999999, math.NaN())
	f.Add("comic:nested", "id/with\\colons:and spaces", "Unknown Device 123", 100, 200, math.Inf(1))
	f.Add("类型", "书籍\x00编号", "Kobo Aura H2O", 1080, 1430, -2.5)

	f.Fuzz(func(t *testing.T, itemType, itemID, modelHeader string, customW, customH int, gamma float64) {
		if len(itemType) > 1024 || len(itemID) > 2048 || len(modelHeader) > 1024 {
			return
		}
		alias := database.KoboAliasID(itemType, itemID)
		if internalid.IsCanonicalTSID(itemID) {
			if alias != itemID {
				t.Fatalf("KoboAliasID(%q, %q) = %q, want verbatim canonical TSID", itemType, itemID, alias)
			}
		} else {
			if len(alias) != 32 {
				t.Fatalf("KoboAliasID length = %d, want 32 (got %q)", len(alias), alias)
			}
			for i := 0; i < len(alias); i++ {
				c := alias[i]
				if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
					t.Fatalf("KoboAliasID produced non-lowercase-hex char %q in %q", c, alias)
				}
			}
		}
		if alias2 := database.KoboAliasID(itemType, itemID); alias2 != alias {
			t.Fatalf("KoboAliasID non-deterministic: %q vs %q", alias, alias2)
		}

		preset, ok := kobo.MatchDetectedModel(modelHeader)
		modelID := modelHeader
		if ok {
			modelID = preset.ID
		}
		dev := database.KoboDevice{
			ModelID:      modelID,
			CustomWidth:  customW,
			CustomHeight: customH,
			Gamma:        gamma,
		}
		_, _ = kobo.ResolveModel(dev)
		hash := kobo.ProfileHash(dev)
		if len(hash) != 64 {
			t.Fatalf("ProfileHash length = %d, want 64", len(hash))
		}
	})
}

func FuzzKoboUploadPathGuard(f *testing.F) {
	uploadsDir := f.TempDir()
	svc := &kobo.Service{UploadsDir: uploadsDir}

	f.Add("reader", "reader/upload-1/book.epub")
	f.Add("reader", "reader/../other/book.epub")
	f.Add("reader", "/old/kobo-uploads/reader/../other/book.epub")
	f.Add("reader", `C:\old\kobo-uploads\reader\u1\book.epub`)
	f.Add("reader", "reader/u1/book.epub:stream")
	f.Add("reader", "/etc/passwd")
	f.Add("../escape", "../escape/book.epub")
	f.Add("reader\x00", "reader\x00/book.epub")

	f.Fuzz(func(t *testing.T, userID, stored string) {
		if len(userID) > 512 || len(stored) > 4096 {
			return
		}
		// Empty uploads directory: no malformed or traversal path may ever resolve to an existing host file.
		if _, err := svc.StatUpload(userID, stored); err == nil {
			t.Fatalf("StatUpload unexpectedly succeeded in empty UploadsDir for user=%q stored=%q", userID, stored)
		}
		if file, err := svc.OpenUpload(userID, stored); err == nil {
			_ = file.Close()
			t.Fatalf("OpenUpload unexpectedly succeeded in empty UploadsDir for user=%q stored=%q", userID, stored)
		}
	})
}
