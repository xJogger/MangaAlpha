package remotemount

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/xJogger/fake-komga-115/internal/database"
)

const (
	compatNMinus1Dir     = "../../tests/contracts/compat_n_minus_1"
	compatKopluginAPIDir = "../../tests/contracts/koplugin_api"
	compatUpstreamInstID = "11111111-2222-4333-8444-555555555555"
	compatExpectedAPIKey = "compat-test-api-key-0001"
	compatExpectedLibID  = "0MLIB00000001"
	compatExpectedSeries = "0MSER00000001"
	compatExpectedBookID = "0MBOK00000001"
)

var reCompatLowerHex64 = regexp.MustCompile(`^[0-9a-f]{64}$`)

type compatNMinus1Manifest struct {
	ContractVersion    string `json:"contractVersion"`
	SchemaVersion      string `json:"schemaVersion"`
	FrozenFromBaseline string `json:"frozenFromBaseline"`
	Policy             struct {
		Responses string `json:"responses"`
		Requests  string `json:"requests"`
	} `json:"policy"`
	RequiredFields map[string][]string `json:"requiredFields"`
	Files          map[string]string   `json:"files"`
}

type compatRemoteMountErrorCase struct {
	Status int             `json:"status"`
	Body   json.RawMessage `json:"body"`
}

type compatRemoteMountVariant struct {
	InstanceID     string                                `json:"instanceId"`
	Libraries      json.RawMessage                       `json:"libraries"`
	Snapshot       json.RawMessage                       `json:"snapshot"`
	BookPages      json.RawMessage                       `json:"bookPages"`
	SSEEvents      []json.RawMessage                     `json:"sseEvents"`
	ErrorEnvelopes map[string]compatRemoteMountErrorCase `json:"errorEnvelopes"`
}

type compatRemoteMountGolden struct {
	Contract            string            `json:"contract"`
	Endpoints           map[string]string `json:"endpoints"`
	StrictRequestPolicy struct {
		MountChainHeader            string   `json:"mountChainHeader"`
		InstanceIDResponseHeader    string   `json:"instanceIdResponseHeader"`
		AllowedAuthHeaders          []string `json:"allowedAuthHeaders"`
		RequiredControlHeaders      []string `json:"requiredControlHeaders"`
		SnapshotAllowedQueryParams  []string `json:"snapshotAllowedQueryParams"`
		LibrariesAllowedQueryParams []string `json:"librariesAllowedQueryParams"`
		BookPagesAllowedQueryParams []string `json:"bookPagesAllowedQueryParams"`
	} `json:"strictRequestContract"`
	V410Baseline     compatRemoteMountVariant `json:"v4_10_baseline"`
	V49LegacyMinimal compatRemoteMountVariant `json:"v4_9_legacy_minimal"`
	V5FutureExtended compatRemoteMountVariant `json:"v5_future_extended"`
}

type compatBookManifestVariant struct {
	Headers  map[string]string `json:"headers"`
	Pages    json.RawMessage   `json:"pages"`
	Manifest json.RawMessage   `json:"manifest"`
}

type compatBookManifestGolden struct {
	Contract         string                    `json:"contract"`
	Endpoints        map[string]string         `json:"endpoints"`
	V410Baseline     compatBookManifestVariant `json:"v4_10_baseline"`
	V49LegacyMinimal compatBookManifestVariant `json:"v4_9_legacy_minimal"`
	V5FutureExtended compatBookManifestVariant `json:"v5_future_extended"`
}

func readCompatFixtureFile(t *testing.T, dir, name string) []byte {
	t.Helper()
	p := filepath.Join(dir, name)
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read contract file %s: %v", p, err)
	}
	if len(raw) == 0 || raw[len(raw)-1] != '\n' {
		t.Fatalf("contract file %s must end with trailing newline", p)
	}
	return raw
}

func decodeCompatStrictJSON(raw []byte, dst any) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return errors.New("unexpected trailing JSON content")
	}
	return nil
}

func assertCompatRequiredPaths(t *testing.T, fileName string, raw []byte, paths []string) {
	t.Helper()
	var doc any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("%s invalid JSON: %v", fileName, err)
	}
	for _, dotPath := range paths {
		cur := doc
		parts := strings.Split(dotPath, ".")
		for i, seg := range parts {
			obj, ok := cur.(map[string]any)
			if !ok {
				t.Fatalf("%s path %q: parent %q is %T, want object", fileName, dotPath, strings.Join(parts[:i], "."), cur)
			}
			val, exists := obj[seg]
			if !exists {
				t.Fatalf("%s missing required field path %q", fileName, dotPath)
			}
			cur = val
		}
	}
}

func assertCompatZeroPrivacy(t *testing.T, name string, raw []byte) {
	t.Helper()
	text := string(raw)
	for _, forbidden := range []string{"/home/", "/Users/", "192.168.", "MAFB-", "ghp_", "github_pat_"} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("%s must not contain sensitive literal %q", name, forbidden)
		}
	}
}

func TestCompatNMinus1ManifestIntegrity(t *testing.T) {
	t.Parallel()

	manifestRaw := readCompatFixtureFile(t, compatNMinus1Dir, "schema_manifest.json")
	assertCompatZeroPrivacy(t, "compat_n_minus_1/schema_manifest.json", manifestRaw)

	var manifest compatNMinus1Manifest
	if err := decodeCompatStrictJSON(manifestRaw, &manifest); err != nil {
		t.Fatalf("strict decode compat_n_minus_1/schema_manifest.json: %v", err)
	}
	if manifest.ContractVersion != "v1.0" || manifest.SchemaVersion != "1.0" {
		t.Fatalf("contract/schema version = %q / %q, want v1.0 / 1.0", manifest.ContractVersion, manifest.SchemaVersion)
	}
	if manifest.FrozenFromBaseline != "v4.10.0" {
		t.Fatalf("frozenFromBaseline = %q, want v4.10.0", manifest.FrozenFromBaseline)
	}
	if manifest.Policy.Responses != "tolerant_decode" || manifest.Policy.Requests != "strict_emit" {
		t.Fatalf("policy = %+v, want responses=tolerant_decode requests=strict_emit", manifest.Policy)
	}

	entries, err := os.ReadDir(compatNMinus1Dir)
	if err != nil {
		t.Fatalf("read dir %s: %v", compatNMinus1Dir, err)
	}
	var diskGolden []string
	for _, entry := range entries {
		if entry.IsDir() {
			t.Fatalf("unexpected subdirectory %q in %s", entry.Name(), compatNMinus1Dir)
		}
		if strings.HasSuffix(entry.Name(), ".golden.json") {
			diskGolden = append(diskGolden, entry.Name())
		}
	}
	sort.Strings(diskGolden)

	wantGolden := []string{
		"book_manifest.golden.json",
		"eink_offload_rev2.golden.json",
		"kobo_sync.golden.json",
		"read_progress.golden.json",
		"remotemount_snapshot.golden.json",
		"shelf_series_and_books_page.golden.json",
	}
	if !slices.Equal(diskGolden, wantGolden) {
		t.Fatalf("disk golden files = %v, want %v", diskGolden, wantGolden)
	}

	manifestFiles := make([]string, 0, len(manifest.Files))
	for name := range manifest.Files {
		manifestFiles = append(manifestFiles, name)
	}
	sort.Strings(manifestFiles)
	if !slices.Equal(manifestFiles, wantGolden) {
		t.Fatalf("manifest.files keys = %v, want %v", manifestFiles, wantGolden)
	}

	for _, name := range wantGolden {
		raw := readCompatFixtureFile(t, compatNMinus1Dir, name)
		assertCompatZeroPrivacy(t, name, raw)
		sum := sha256.Sum256(raw)
		gotSHA := hex.EncodeToString(sum[:])
		wantSHA := manifest.Files[name]
		if !reCompatLowerHex64.MatchString(wantSHA) {
			t.Fatalf("manifest.files[%q] digest %q must be 64 lowercase hex chars", name, wantSHA)
		}
		if gotSHA != wantSHA {
			t.Fatalf("SHA-256 mismatch for %s: actual=%s manifest=%s", name, gotSHA, wantSHA)
		}
		assertCompatRequiredPaths(t, name, raw, manifest.RequiredFields[name])
	}

	// Cross-check sibling koplugin_api manifest integrity to guarantee zero drift.
	kopluginRaw := readCompatFixtureFile(t, compatKopluginAPIDir, "schema_manifest.json")
	var kopluginManifest struct {
		Files map[string]string `json:"files"`
	}
	if err := json.Unmarshal(kopluginRaw, &kopluginManifest); err != nil {
		t.Fatalf("decode koplugin_api/schema_manifest.json: %v", err)
	}
	if len(kopluginManifest.Files) == 0 {
		t.Fatalf("koplugin_api/schema_manifest.json has empty files map")
	}
	for name, wantSHA := range kopluginManifest.Files {
		raw := readCompatFixtureFile(t, compatKopluginAPIDir, name)
		sum := sha256.Sum256(raw)
		gotSHA := hex.EncodeToString(sum[:])
		if gotSHA != wantSHA {
			t.Fatalf("koplugin_api drift detected for %s: actual=%s manifest=%s", name, gotSHA, wantSHA)
		}
	}
}

func TestCompatNMinus1RemoteMountTolerantResponses(t *testing.T) {
	ctx := context.Background()
	store, cacheMgr := openTestEnv(t)
	mgr := New(store, cacheMgr, slog.Default(), WithAllowLoopbackForTest(true))
	t.Cleanup(func() { _ = mgr.Close() })

	var rmGolden compatRemoteMountGolden
	if err := json.Unmarshal(readCompatFixtureFile(t, compatNMinus1Dir, "remotemount_snapshot.golden.json"), &rmGolden); err != nil {
		t.Fatalf("decode remotemount_snapshot.golden.json: %v", err)
	}
	var manifestGolden compatBookManifestGolden
	if err := json.Unmarshal(readCompatFixtureFile(t, compatNMinus1Dir, "book_manifest.golden.json"), &manifestGolden); err != nil {
		t.Fatalf("decode book_manifest.golden.json: %v", err)
	}

	type variantSpec struct {
		name              string
		rm                compatRemoteMountVariant
		bm                compatBookManifestVariant
		wantSeriesName    string
		wantBookSize      int64
		wantFirstPageMime string
		wantHasMeta       bool
		wantDeletedCount  int
	}
	variants := []variantSpec{
		{
			name:              "v4_10_baseline",
			rm:                rmGolden.V410Baseline,
			bm:                manifestGolden.V410Baseline,
			wantSeriesName:    "Starlight Chronicles",
			wantBookSize:      31457280,
			wantFirstPageMime: "image/png",
			wantHasMeta:       true,
			wantDeletedCount:  0,
		},
		{
			name:              "v4_9_legacy_minimal",
			rm:                rmGolden.V49LegacyMinimal,
			bm:                manifestGolden.V49LegacyMinimal,
			wantSeriesName:    "Legacy Remote Series",
			wantBookSize:      1024000,
			wantFirstPageMime: "image/webp",
			wantHasMeta:       false,
			wantDeletedCount:  0,
		},
		{
			name:              "v5_future_extended",
			rm:                rmGolden.V5FutureExtended,
			bm:                manifestGolden.V5FutureExtended,
			wantSeriesName:    "Starlight Chronicles V5",
			wantBookSize:      62914560,
			wantFirstPageMime: "image/future-jxl2",
			wantHasMeta:       true,
			wantDeletedCount:  1,
		},
	}

	wantErrorSentinel := map[string]error{
		"cycle":            ErrMountCycleDetected,
		"selfLoop":         ErrSelfMountLoop,
		"passwordRequired": ErrUpstreamPasswordRequired,
		"passwordInvalid":  ErrUpstreamPasswordInvalid,
		"epubUnsupported":  ErrUpstreamEPUBUnsupported,
		"epubReflow":       ErrUpstreamEPUBUnsupported,
	}

	for _, tc := range variants {
		t.Run(tc.name, func(t *testing.T) {
			// 1. Direct decodeMASnapshotJSON
			snap, err := decodeMASnapshotJSON(tc.rm.Snapshot)
			if err != nil {
				t.Fatalf("decodeMASnapshotJSON(%s) error: %v", tc.name, err)
			}
			if snap.InstanceID != compatUpstreamInstID {
				t.Fatalf("snapshot.InstanceID = %q, want %q", snap.InstanceID, compatUpstreamInstID)
			}
			if snap.LibraryID != compatExpectedLibID {
				t.Fatalf("snapshot.LibraryID = %q, want %q", snap.LibraryID, compatExpectedLibID)
			}
			if len(snap.Series) != 1 {
				t.Fatalf("len(snapshot.Series) = %d, want 1", len(snap.Series))
			}
			series := snap.Series[0]
			if series.ID != compatExpectedSeries || series.Name != tc.wantSeriesName {
				t.Fatalf("series = (%q, %q), want (%q, %q)", series.ID, series.Name, compatExpectedSeries, tc.wantSeriesName)
			}
			if tc.wantHasMeta && series.Metadata == nil {
				t.Fatalf("expected metadata present for %s", tc.name)
			}
			if !tc.wantHasMeta && series.Metadata != nil {
				t.Fatalf("expected nil metadata for legacy minimal variant, got %+v", series.Metadata)
			}
			if len(series.Books) != 1 {
				t.Fatalf("len(series.Books) = %d, want 1", len(series.Books))
			}
			if series.Books[0].ID != compatExpectedBookID || series.Books[0].Size != tc.wantBookSize {
				t.Fatalf("book = (%q, %d), want (%q, %d)", series.Books[0].ID, series.Books[0].Size, compatExpectedBookID, tc.wantBookSize)
			}
			if len(snap.DeletedSeriesIDs) != tc.wantDeletedCount {
				t.Fatalf("len(deletedSeriesIds) = %d, want %d", len(snap.DeletedSeriesIDs), tc.wantDeletedCount)
			}

			// 2. Direct parseMAPagesOrManifestJSON on remotemount bookPages and book_manifest pages & manifest
			rmPages, err := parseMAPagesOrManifestJSON(tc.rm.BookPages)
			if err != nil {
				t.Fatalf("parseMAPagesOrManifestJSON(rm.bookPages %s): %v", tc.name, err)
			}
			if len(rmPages) == 0 || rmPages[0].Index != 1 || rmPages[0].MediaType != tc.wantFirstPageMime {
				t.Fatalf("rmPages[0] = %+v, want index=1 mediaType=%q", rmPages, tc.wantFirstPageMime)
			}

			bmPages, err := parseMAPagesOrManifestJSON(tc.bm.Pages)
			if err != nil {
				t.Fatalf("parseMAPagesOrManifestJSON(book_manifest.pages %s): %v", tc.name, err)
			}
			if len(bmPages) != 2 || bmPages[0].Index != 1 || bmPages[1].Index != 2 {
				t.Fatalf("book_manifest.pages = %+v, want 2 ordered pages", bmPages)
			}
			if bmPages[0].MediaType != tc.wantFirstPageMime {
				t.Fatalf("book_manifest.pages[0].MediaType = %q, want %q", bmPages[0].MediaType, tc.wantFirstPageMime)
			}

			bmManifestPages, err := parseMAPagesOrManifestJSON(tc.bm.Manifest)
			if err != nil {
				t.Fatalf("parseMAPagesOrManifestJSON(book_manifest.manifest %s): %v", tc.name, err)
			}
			if len(bmManifestPages) != 2 || bmManifestPages[0].Index != 1 || bmManifestPages[1].Index != 2 {
				t.Fatalf("book_manifest.manifest pages = %+v, want 2 ordered pages", bmManifestPages)
			}
			if bmManifestPages[0].MediaType != tc.wantFirstPageMime {
				t.Fatalf("book_manifest.manifest[0].MediaType = %q, want %q", bmManifestPages[0].MediaType, tc.wantFirstPageMime)
			}

			// 3. Direct classifyMAHTTPError on errorEnvelopes (including v5 unknown extra keys)
			for errKey, errCase := range tc.rm.ErrorEnvelopes {
				wantErr, ok := wantErrorSentinel[errKey]
				if !ok {
					t.Fatalf("unmapped errorEnvelope key %q in %s", errKey, tc.name)
				}
				gotErr := classifyMAHTTPError(errCase.Status, errCase.Body)
				if !errors.Is(gotErr, wantErr) {
					t.Fatalf("classifyMAHTTPError(%s/%s) = %v, want errors.Is(%v)", tc.name, errKey, gotErr, wantErr)
				}
			}

			// 4. End-to-end HTTP tolerant decoding through real maListLibraries, maFetchSnapshotPage, maFetchBookPages
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set(HeaderMAInstanceID, tc.rm.InstanceID)
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/api/v1/mount/libraries":
					_, _ = w.Write(tc.rm.Libraries)
				case "/api/v1/mount/libraries/" + compatExpectedLibID + "/snapshot":
					_, _ = w.Write(tc.rm.Snapshot)
				case "/api/v1/books/" + compatExpectedBookID + "/pages":
					_, _ = w.Write(tc.rm.BookPages)
				case "/api/v1/books/0MBOK_MANIFEST/pages":
					w.WriteHeader(http.StatusNotFound)
					_, _ = w.Write([]byte(`{"error":"NOT_FOUND"}`))
				case "/api/v1/books/0MBOK_MANIFEST/manifest":
					_, _ = w.Write(tc.bm.Manifest)
				default:
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			defer srv.Close()

			acct := database.RemoteAccount{
				Kind:          database.RemoteAccountKindMangaAlpha,
				BaseURL:       srv.URL,
				AuthMode:      database.RemoteAuthModeAPIKey,
				Secret:        compatExpectedAPIKey,
				RatePerSecond: 100,
			}
			rt, err := mgr.runtimeForAccount(acct)
			if err != nil {
				t.Fatalf("runtimeForAccount: %v", err)
			}
			defer rt.closeIdle()

			targets, err := mgr.maListLibraries(ctx, acct, rt)
			if err != nil {
				t.Fatalf("maListLibraries(%s): %v", tc.name, err)
			}
			if len(targets) != 1 || targets[0].ID != compatExpectedLibID || targets[0].Kind != database.RemoteAccountKindMangaAlpha {
				t.Fatalf("maListLibraries(%s) = %+v", tc.name, targets)
			}

			httpSnap, upstreamID, err := mgr.maFetchSnapshotPage(ctx, acct, rt, compatExpectedLibID, "", 500)
			if err != nil {
				t.Fatalf("maFetchSnapshotPage(%s): %v", tc.name, err)
			}
			if upstreamID != compatUpstreamInstID {
				t.Fatalf("maFetchSnapshotPage(%s) upstreamID = %q, want %q", tc.name, upstreamID, compatUpstreamInstID)
			}
			if len(httpSnap.Series) != 1 || httpSnap.Series[0].ID != compatExpectedSeries {
				t.Fatalf("maFetchSnapshotPage(%s) series = %+v", tc.name, httpSnap.Series)
			}

			httpPages, err := mgr.maFetchBookPages(ctx, acct, rt, compatExpectedBookID)
			if err != nil {
				t.Fatalf("maFetchBookPages(%s /pages): %v", tc.name, err)
			}
			if len(httpPages) == 0 || httpPages[0].MediaType != tc.wantFirstPageMime {
				t.Fatalf("maFetchBookPages(%s /pages) = %+v", tc.name, httpPages)
			}

			fallbackPages, err := mgr.maFetchBookPages(ctx, acct, rt, "0MBOK_MANIFEST")
			if err != nil {
				t.Fatalf("maFetchBookPages(%s /manifest fallback): %v", tc.name, err)
			}
			if len(fallbackPages) != 2 || fallbackPages[0].MediaType != tc.wantFirstPageMime {
				t.Fatalf("maFetchBookPages(%s /manifest fallback) = %+v", tc.name, fallbackPages)
			}
		})
	}
}

func TestCompatNMinus1StrictOutgoingRequests(t *testing.T) {
	ctx := context.Background()
	store, cacheMgr := openTestEnv(t)
	localID, err := store.InstanceIdentityID(ctx)
	if err != nil || strings.TrimSpace(localID) == "" {
		t.Fatalf("InstanceIdentityID: id=%q err=%v", localID, err)
	}
	mgr := New(store, cacheMgr, slog.Default(), WithAllowLoopbackForTest(true))
	t.Cleanup(func() { _ = mgr.Close() })

	var rmGolden compatRemoteMountGolden
	if err := json.Unmarshal(readCompatFixtureFile(t, compatNMinus1Dir, "remotemount_snapshot.golden.json"), &rmGolden); err != nil {
		t.Fatalf("decode remotemount_snapshot.golden.json: %v", err)
	}

	// 1. Direct verification of applyMAAuthHeaders across auth modes & mount-chain propagation.
	t.Run("applyMAAuthHeaders_strict_emit", func(t *testing.T) {
		reqAPIKey := httptest.NewRequest(http.MethodGet, "https://compat-test.example.com/api/v1/mount/libraries", nil)
		applyMAAuthHeaders(reqAPIKey, database.RemoteAccount{
			AuthMode: database.RemoteAuthModeAPIKey,
			Secret:   compatExpectedAPIKey,
		}, localID)
		if got := reqAPIKey.Header.Get("X-API-Key"); got != compatExpectedAPIKey {
			t.Fatalf("X-API-Key = %q, want %q", got, compatExpectedAPIKey)
		}
		if got := reqAPIKey.Header.Get(HeaderMAMountChain); got != localID {
			t.Fatalf("%s = %q, want %q", HeaderMAMountChain, got, localID)
		}
		if got := reqAPIKey.Header.Get("Authorization"); got != "" {
			t.Fatalf("APIKey mode must not emit Authorization header, got %q", got)
		}

		reqChained := httptest.NewRequest(http.MethodGet, "https://compat-test.example.com/api/v1/mount/libraries", nil)
		reqChained = reqChained.WithContext(WithIncomingMountChain(reqChained.Context(), "hop-origin-001"))
		applyMAAuthHeaders(reqChained, database.RemoteAccount{
			AuthMode: database.RemoteAuthModeBearer,
			Secret:   "bearer-compat-token",
		}, localID)
		if got := reqChained.Header.Get("Authorization"); got != "Bearer bearer-compat-token" {
			t.Fatalf("Authorization = %q, want Bearer token", got)
		}
		if got := reqChained.Header.Get("X-API-Key"); got != "" {
			t.Fatalf("Bearer mode must not emit X-API-Key, got %q", got)
		}
		if got := reqChained.Header.Get(HeaderMAMountChain); got != "hop-origin-001,"+localID {
			t.Fatalf("%s = %q, want hop-origin-001,%s", HeaderMAMountChain, got, localID)
		}

		reqBasic := httptest.NewRequest(http.MethodGet, "https://compat-test.example.com/api/v1/mount/libraries", nil)
		applyMAAuthHeaders(reqBasic, database.RemoteAccount{
			AuthMode: database.RemoteAuthModeBasic,
			Username: "compat-user",
			Secret:   "compat-pass",
		}, localID)
		u, p, ok := reqBasic.BasicAuth()
		if !ok || u != "compat-user" || p != "compat-pass" {
			t.Fatalf("BasicAuth = (%q, %q, %v), want (compat-user, compat-pass, true)", u, p, ok)
		}
		if got := reqBasic.Header.Get("X-API-Key"); got != "" {
			t.Fatalf("Basic mode must not emit X-API-Key, got %q", got)
		}
	})

	// 2. Live HTTP interception verifying strict outgoing requests from maListLibraries, maFetchSnapshotPage, maFetchBookPages.
	type capturedReq struct {
		Method  string
		Path    string
		Query   map[string][]string
		Headers http.Header
	}
	var (
		mu       sync.Mutex
		captured []capturedReq
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		captured = append(captured, capturedReq{
			Method:  r.Method,
			Path:    r.URL.Path,
			Query:   r.URL.Query(),
			Headers: r.Header.Clone(),
		})
		mu.Unlock()

		w.Header().Set(HeaderMAInstanceID, compatUpstreamInstID)
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/mount/libraries":
			_, _ = w.Write(rmGolden.V410Baseline.Libraries)
		case "/api/v1/mount/libraries/" + compatExpectedLibID + "/snapshot":
			_, _ = w.Write(rmGolden.V410Baseline.Snapshot)
		case "/api/v1/books/" + compatExpectedBookID + "/pages":
			_, _ = w.Write(rmGolden.V410Baseline.BookPages)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	acct := database.RemoteAccount{
		Kind:          database.RemoteAccountKindMangaAlpha,
		BaseURL:       srv.URL,
		AuthMode:      database.RemoteAuthModeAPIKey,
		Secret:        compatExpectedAPIKey,
		RatePerSecond: 100,
	}
	rt, err := mgr.runtimeForAccount(acct)
	if err != nil {
		t.Fatalf("runtimeForAccount: %v", err)
	}
	defer rt.closeIdle()

	if _, err := mgr.maListLibraries(ctx, acct, rt); err != nil {
		t.Fatalf("maListLibraries: %v", err)
	}
	if _, _, err := mgr.maFetchSnapshotPage(ctx, acct, rt, compatExpectedLibID, "", 250); err != nil {
		t.Fatalf("maFetchSnapshotPage(empty cursor): %v", err)
	}
	if _, _, err := mgr.maFetchSnapshotPage(ctx, acct, rt, compatExpectedLibID, "rev:108", 250); err != nil {
		t.Fatalf("maFetchSnapshotPage(with cursor): %v", err)
	}
	if _, err := mgr.maFetchBookPages(ctx, acct, rt, compatExpectedBookID); err != nil {
		t.Fatalf("maFetchBookPages: %v", err)
	}

	mu.Lock()
	reqs := slices.Clone(captured)
	mu.Unlock()
	if len(reqs) != 4 {
		t.Fatalf("captured %d requests, want 4", len(reqs))
	}

	assertStrictControlHeaders := func(label string, h http.Header) {
		t.Helper()
		if got := h.Get("Accept"); got != "application/json" {
			t.Fatalf("%s: Accept = %q, want application/json", label, got)
		}
		if got := h.Get("X-API-Key"); got != compatExpectedAPIKey {
			t.Fatalf("%s: X-API-Key = %q, want %q", label, got, compatExpectedAPIKey)
		}
		if got := h.Get(rmGolden.StrictRequestPolicy.MountChainHeader); got != localID {
			t.Fatalf("%s: %s = %q, want %q", label, rmGolden.StrictRequestPolicy.MountChainHeader, got, localID)
		}
		if got := h.Get("Authorization"); got != "" {
			t.Fatalf("%s: unexpected Authorization header %q", label, got)
		}
		if got := h.Get("Cookie"); got != "" {
			t.Fatalf("%s: unexpected Cookie header %q", label, got)
		}
	}

	// Req 0: GET /api/v1/mount/libraries (zero query params)
	if reqs[0].Method != http.MethodGet || reqs[0].Path != "/api/v1/mount/libraries" || len(reqs[0].Query) != 0 {
		t.Fatalf("libraries req = %s %s query=%v", reqs[0].Method, reqs[0].Path, reqs[0].Query)
	}
	assertStrictControlHeaders("maListLibraries", reqs[0].Headers)

	// Req 1: GET /api/v1/mount/libraries/{id}/snapshot?limit=250 (no empty cursor param)
	if reqs[1].Method != http.MethodGet || reqs[1].Path != "/api/v1/mount/libraries/"+compatExpectedLibID+"/snapshot" {
		t.Fatalf("snapshot(1) req = %s %s", reqs[1].Method, reqs[1].Path)
	}
	if len(reqs[1].Query) != 1 || reqs[1].Query["limit"][0] != "250" {
		t.Fatalf("snapshot(1) query = %v, want only limit=250", reqs[1].Query)
	}
	assertStrictControlHeaders("maFetchSnapshotPage(initial)", reqs[1].Headers)

	// Req 2: GET /api/v1/mount/libraries/{id}/snapshot?cursor=rev:108&limit=250 (strict allowlist)
	for k := range reqs[2].Query {
		if !slices.Contains(rmGolden.StrictRequestPolicy.SnapshotAllowedQueryParams, k) {
			t.Fatalf("snapshot(2) emitted undocumented query param %q", k)
		}
	}
	if len(reqs[2].Query) != 2 || reqs[2].Query["cursor"][0] != "rev:108" || reqs[2].Query["limit"][0] != "250" {
		t.Fatalf("snapshot(2) query = %v, want cursor=rev:108 & limit=250", reqs[2].Query)
	}
	assertStrictControlHeaders("maFetchSnapshotPage(cursor)", reqs[2].Headers)

	// Req 3: GET /api/v1/books/{id}/pages (zero query params)
	if reqs[3].Method != http.MethodGet || reqs[3].Path != "/api/v1/books/"+compatExpectedBookID+"/pages" || len(reqs[3].Query) != 0 {
		t.Fatalf("bookPages req = %s %s query=%v", reqs[3].Method, reqs[3].Path, reqs[3].Query)
	}
	assertStrictControlHeaders("maFetchBookPages", reqs[3].Headers)

	// 3. Validate structural completeness of the remaining 4 generational time-capsule fixtures.
	t.Run("sibling_time_capsule_variants_integrity", func(t *testing.T) {
		// 3a. read_progress.golden.json
		var rp struct {
			Headers struct {
				OrderHeader  string `json:"orderHeader"`
				OrderPattern string `json:"orderPattern"`
			} `json:"headers"`
			StrictRequestContract struct {
				PatchReadProgress struct {
					Method                string            `json:"method"`
					DisallowUnknownFields bool              `json:"disallowUnknownFields"`
					AllowedBodyFields     []string          `json:"allowedBodyFields"`
					SampleHeaders         map[string]string `json:"sampleHeaders"`
					SampleBody            map[string]any    `json:"sampleBody"`
				} `json:"patchReadProgress"`
				BeaconReadProgress struct {
					Method                string         `json:"method"`
					DisallowUnknownFields bool           `json:"disallowUnknownFields"`
					MaxBodyBytes          int            `json:"maxBodyBytes"`
					AllowedBodyFields     []string       `json:"allowedBodyFields"`
					SampleBody            map[string]any `json:"sampleBody"`
				} `json:"beaconReadProgress"`
			} `json:"strictRequestContract"`
			V410Baseline     map[string]any `json:"v4_10_baseline"`
			V49LegacyMinimal map[string]any `json:"v4_9_legacy_minimal"`
			V5FutureExtended map[string]any `json:"v5_future_extended"`
		}
		if err := json.Unmarshal(readCompatFixtureFile(t, compatNMinus1Dir, "read_progress.golden.json"), &rp); err != nil {
			t.Fatalf("decode read_progress.golden.json: %v", err)
		}
		orderRe, err := regexp.Compile(rp.Headers.OrderPattern)
		if err != nil {
			t.Fatalf("compile orderPattern: %v", err)
		}
		if !orderRe.MatchString(rp.StrictRequestContract.PatchReadProgress.SampleHeaders[rp.Headers.OrderHeader]) {
			t.Fatalf("sample %s header does not match orderPattern", rp.Headers.OrderHeader)
		}
		if !rp.StrictRequestContract.PatchReadProgress.DisallowUnknownFields || !rp.StrictRequestContract.BeaconReadProgress.DisallowUnknownFields {
			t.Fatalf("read_progress strict requests must require disallowUnknownFields=true")
		}
		for k := range rp.StrictRequestContract.PatchReadProgress.SampleBody {
			if !slices.Contains(rp.StrictRequestContract.PatchReadProgress.AllowedBodyFields, k) {
				t.Fatalf("patchReadProgress sampleBody has disallowed key %q", k)
			}
		}
		for k := range rp.StrictRequestContract.BeaconReadProgress.SampleBody {
			if !slices.Contains(rp.StrictRequestContract.BeaconReadProgress.AllowedBodyFields, k) {
				t.Fatalf("beaconReadProgress sampleBody has disallowed key %q", k)
			}
		}
		if len(rp.V410Baseline) == 0 || len(rp.V49LegacyMinimal) == 0 || len(rp.V5FutureExtended) == 0 {
			t.Fatalf("read_progress.golden.json missing generational variant")
		}

		// 3b. eink_offload_rev2.golden.json
		var eo struct {
			V410Baseline struct {
				AuthStatus struct {
					Capabilities struct {
						EinkOffloadV1 struct {
							Version     int      `json:"version"`
							PipelineRev int      `json:"pipeline_rev"`
							Presets     []string `json:"presets"`
						} `json:"eink_offload_v1"`
					} `json:"capabilities"`
				} `json:"authStatus"`
				FallbackHeaders map[string]string `json:"fallbackHeaders"`
			} `json:"v4_10_baseline"`
			V49LegacyRev1 struct {
				AuthStatus struct {
					Capabilities struct {
						EinkOffloadV1 struct {
							Version     int  `json:"version"`
							PipelineRev *int `json:"pipeline_rev"`
						} `json:"eink_offload_v1"`
					} `json:"capabilities"`
				} `json:"authStatus"`
			} `json:"v4_9_legacy_rev1"`
			V5FutureRev3Extended struct {
				AuthStatus struct {
					Capabilities struct {
						EinkOffloadV1 struct {
							Version     int      `json:"version"`
							PipelineRev int      `json:"pipeline_rev"`
							Presets     []string `json:"presets"`
							Formats     []string `json:"formats"`
						} `json:"eink_offload_v1"`
					} `json:"capabilities"`
				} `json:"authStatus"`
			} `json:"v5_future_rev3_extended"`
		}
		if err := json.Unmarshal(readCompatFixtureFile(t, compatNMinus1Dir, "eink_offload_rev2.golden.json"), &eo); err != nil {
			t.Fatalf("decode eink_offload_rev2.golden.json: %v", err)
		}
		if eo.V410Baseline.AuthStatus.Capabilities.EinkOffloadV1.PipelineRev != 2 {
			t.Fatalf("v4_10_baseline pipeline_rev = %d, want 2", eo.V410Baseline.AuthStatus.Capabilities.EinkOffloadV1.PipelineRev)
		}
		if eo.V410Baseline.FallbackHeaders["X-MA-Offload-Fallback"] != "1" || eo.V410Baseline.FallbackHeaders["Cache-Control"] != "private, no-store" {
			t.Fatalf("unexpected fallbackHeaders: %+v", eo.V410Baseline.FallbackHeaders)
		}
		if eo.V49LegacyRev1.AuthStatus.Capabilities.EinkOffloadV1.Version != 1 || eo.V49LegacyRev1.AuthStatus.Capabilities.EinkOffloadV1.PipelineRev != nil {
			t.Fatalf("v4_9_legacy_rev1 must omit pipeline_rev and carry version=1")
		}
		v5Caps := eo.V5FutureRev3Extended.AuthStatus.Capabilities.EinkOffloadV1
		if v5Caps.PipelineRev != 3 || !slices.Contains(v5Caps.Presets, "future_hdr_eink") || !slices.Contains(v5Caps.Formats, "jxl") {
			t.Fatalf("v5_future_rev3_extended missing expected future rev3 fields: %+v", v5Caps)
		}

		// 3c. kobo_sync.golden.json
		var ks struct {
			V410Baseline struct {
				SyncEntries []map[string]any `json:"syncEntries"`
			} `json:"v4_10_baseline"`
			V49LegacyMinimal struct {
				SyncEntries []map[string]any `json:"syncEntries"`
			} `json:"v4_9_legacy_minimal"`
			V5FutureExtended struct {
				SyncEntries []map[string]any `json:"syncEntries"`
			} `json:"v5_future_extended"`
		}
		if err := json.Unmarshal(readCompatFixtureFile(t, compatNMinus1Dir, "kobo_sync.golden.json"), &ks); err != nil {
			t.Fatalf("decode kobo_sync.golden.json: %v", err)
		}
		if len(ks.V410Baseline.SyncEntries) < 3 || len(ks.V49LegacyMinimal.SyncEntries) < 1 || len(ks.V5FutureExtended.SyncEntries) < 1 {
			t.Fatalf("kobo_sync.golden.json syncEntries incomplete: baseline=%d legacy=%d future=%d",
				len(ks.V410Baseline.SyncEntries), len(ks.V49LegacyMinimal.SyncEntries), len(ks.V5FutureExtended.SyncEntries))
		}

		// 3d. shelf_series_and_books_page.golden.json
		var shelf struct {
			V410Baseline struct {
				SeriesPage struct {
					Content []map[string]any `json:"content"`
				} `json:"seriesPage"`
				BooksPage struct {
					Content []map[string]any `json:"content"`
				} `json:"booksPage"`
			} `json:"v4_10_baseline"`
			V49LegacyMinimal struct {
				SeriesPage struct {
					Content []map[string]any `json:"content"`
				} `json:"seriesPage"`
				BooksPage struct {
					Content []map[string]any `json:"content"`
				} `json:"booksPage"`
			} `json:"v4_9_legacy_minimal"`
			V5FutureExtended struct {
				FutureSortParam string `json:"futureSortParam"`
				SeriesPage      struct {
					Content []map[string]any `json:"content"`
				} `json:"seriesPage"`
				BooksPage struct {
					Content []map[string]any `json:"content"`
				} `json:"booksPage"`
			} `json:"v5_future_extended"`
		}
		if err := json.Unmarshal(readCompatFixtureFile(t, compatNMinus1Dir, "shelf_series_and_books_page.golden.json"), &shelf); err != nil {
			t.Fatalf("decode shelf_series_and_books_page.golden.json: %v", err)
		}
		if len(shelf.V410Baseline.SeriesPage.Content) == 0 || len(shelf.V410Baseline.BooksPage.Content) == 0 ||
			len(shelf.V49LegacyMinimal.SeriesPage.Content) == 0 || len(shelf.V49LegacyMinimal.BooksPage.Content) == 0 ||
			len(shelf.V5FutureExtended.SeriesPage.Content) == 0 || len(shelf.V5FutureExtended.BooksPage.Content) == 0 ||
			shelf.V5FutureExtended.FutureSortParam == "" {
			t.Fatalf("shelf_series_and_books_page.golden.json missing expected generational content")
		}
	})
}
