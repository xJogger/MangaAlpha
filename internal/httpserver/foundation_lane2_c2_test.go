package httpserver

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/buildinfo"
	"github.com/xJogger/fake-komga-115/internal/database"
	internalid "github.com/xJogger/fake-komga-115/internal/id"
	"github.com/xJogger/fake-komga-115/internal/scanner"
)

type parsedSSEFrame struct {
	ID    uint64
	RawID string
	Event string
	Data  string
}

func parseSSEFrameID(raw string) (string, uint64) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", 0
	}
	if _, seqStr, hasColon := strings.Cut(raw, ":"); hasColon {
		if v, err := strconv.ParseUint(seqStr, 10, 64); err == nil {
			return raw, v
		}
		return raw, 0
	}
	if v, err := strconv.ParseUint(raw, 10, 64); err == nil {
		return raw, v
	}
	return raw, 0
}

func readSSEConnected(t *testing.T, rd *bufio.Reader) {
	t.Helper()
	line, err := rd.ReadString('\n')
	if err != nil || !strings.HasPrefix(line, ": connected") {
		t.Fatalf("expected ': connected', got %q err=%v", line, err)
	}
	if blank, err := rd.ReadString('\n'); err != nil || strings.TrimSpace(blank) != "" {
		t.Fatalf("expected blank line after connected, got %q err=%v", blank, err)
	}
}

func readSSEFrames(r io.Reader) []parsedSSEFrame {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	var (
		out []parsedSSEFrame
		cur parsedSSEFrame
		has bool
	)
	flush := func() {
		if has {
			out = append(out, cur)
			cur = parsedSSEFrame{}
			has = false
		}
	}
	for sc.Scan() {
		line := strings.TrimRight(sc.Text(), "\r")
		if line == "" {
			flush()
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		switch {
		case strings.HasPrefix(line, "event: "):
			cur.Event = strings.TrimSpace(strings.TrimPrefix(line, "event: "))
			has = true
		case strings.HasPrefix(line, "data: "):
			if cur.Data != "" {
				cur.Data += "\n"
			}
			cur.Data += strings.TrimSpace(strings.TrimPrefix(line, "data: "))
			has = true
		case strings.HasPrefix(line, "id: "):
			cur.RawID, cur.ID = parseSSEFrameID(strings.TrimPrefix(line, "id: "))
			has = true
		}
	}
	// Per W3C SSE spec, only frames terminated by a blank line are complete;
	// discard any partial trailing frame truncated by context timeout/EOF before its `id:` line.
	return out
}

func readNextSSEFrame(t *testing.T, rd *bufio.Reader) parsedSSEFrame {
	t.Helper()
	var (
		cur parsedSSEFrame
		has bool
	)
	for {
		line, err := rd.ReadString('\n')
		if err != nil {
			t.Fatalf("readNextSSEFrame: %v", err)
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			if has {
				return cur
			}
			continue
		}
		if strings.HasPrefix(trimmed, ":") {
			continue
		}
		switch {
		case strings.HasPrefix(trimmed, "event: "):
			cur.Event = strings.TrimSpace(strings.TrimPrefix(trimmed, "event: "))
			has = true
		case strings.HasPrefix(trimmed, "data: "):
			if cur.Data != "" {
				cur.Data += "\n"
			}
			cur.Data += strings.TrimSpace(strings.TrimPrefix(trimmed, "data: "))
			has = true
		case strings.HasPrefix(trimmed, "id: "):
			cur.RawID, cur.ID = parseSSEFrameID(strings.TrimPrefix(trimmed, "id: "))
			has = true
		}
	}
}

func setupLane2C2Fixture(t *testing.T) (
	srv *Server,
	store *database.Store,
	adminSess, adminKey string,
	subUser database.User, subSess, subKey string,
	subAllUser database.User, subAllSess string,
	subNSFWUser database.User, subNSFWSess string,
	tmpDir string,
) {
	t.Helper()
	ctx := context.Background()
	tmpDir = t.TempDir()
	store, err := database.OpenTestStore(t, filepath.Join(tmpDir, "lane2c2.db"))
	if err != nil {
		t.Fatalf("OpenTestStore: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	srv = New(store, nil, nil, nil, nil, nil, nil, nil, RuntimeInfo{
		DataDir: tmpDir,
		Host:    "127.0.0.1",
		Port:    25600,
	}, nil)
	t.Cleanup(srv.Close)

	if _, err := store.ClaimAdmin(ctx, "c2admin", "AdminPass12345!"); err != nil {
		t.Fatalf("ClaimAdmin: %v", err)
	}
	adminUser, err := store.UserByID(ctx, database.PrimaryAdminUserID)
	if err != nil {
		t.Fatalf("UserByID(admin): %v", err)
	}
	adminSess, _, err = store.CreateSessionForUser(ctx, adminUser.ID, adminUser.Username, true, "c2-admin")
	if err != nil {
		t.Fatalf("CreateSession(admin): %v", err)
	}
	adminKey, _, err = store.CreateAPIKeyForUser(ctx, adminUser.ID, "c2-admin-key")
	if err != nil {
		t.Fatalf("CreateAPIKey(admin): %v", err)
	}

	remoteAcc, err := store.UpsertRemoteAccount(ctx, database.RemoteAccount{
		Name:     "UpstreamRemoteC2",
		Kind:     database.RemoteAccountKindMangaAlpha,
		BaseURL:  "http://upstream-c2.example.test:25600",
		AuthMode: database.RemoteAuthModeAPIKey,
		Secret:   "secret-c2",
	}, false)
	if err != nil {
		t.Fatalf("UpsertRemoteAccount: %v", err)
	}

	for _, lib := range []database.Library{
		{ID: "lib_admin_c2", Name: "AdminOnlyC2", ProviderType: database.ProviderLocal, RootCID: "local:" + filepath.Join(tmpDir, "admin"), RootPath: filepath.Join(tmpDir, "admin"), Enabled: true},
		{ID: "lib_remote_c2", Name: "RemoteMAC2", ProviderType: database.ProviderRemoteMA, RemoteAccountID: remoteAcc.ID, RemoteTargetID: "up-1", RootCID: "remote_ma:" + remoteAcc.ID + ":up-1", Enabled: true},
		{ID: "lib_sub_c2", Name: "SubSharedC2", ProviderType: database.ProviderLocal, RootCID: "local:" + filepath.Join(tmpDir, "sub"), RootPath: filepath.Join(tmpDir, "sub"), Enabled: true},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatalf("UpsertLibrary(%s): %v", lib.ID, err)
		}
	}

	subUser, err = store.CreateUser(ctx, database.CreateUserInput{
		Username:            "c2sub",
		Password:            "SubPass12345!",
		AllLibraries:        false,
		AllowedLibraryIDs:   []string{"lib_sub_c2"},
		MountableLibraryIDs: []string{"lib_sub_c2"},
		AllowNSFW:           false,
	})
	if err != nil {
		t.Fatalf("CreateUser(c2sub): %v", err)
	}
	subSess, _, err = store.CreateSessionForUser(ctx, subUser.ID, subUser.Username, true, "c2-sub")
	if err != nil {
		t.Fatalf("CreateSession(c2sub): %v", err)
	}
	subKey, _, err = store.CreateAPIKeyForUser(ctx, subUser.ID, "c2-sub-key")
	if err != nil {
		t.Fatalf("CreateAPIKey(c2sub): %v", err)
	}

	subAllUser, err = store.CreateUser(ctx, database.CreateUserInput{
		Username:     "c2suball",
		Password:     "SubAllPass12345!",
		AllLibraries: true,
		AllowNSFW:    false,
	})
	if err != nil {
		t.Fatalf("CreateUser(c2suball): %v", err)
	}
	subAllSess, _, err = store.CreateSessionForUser(ctx, subAllUser.ID, subAllUser.Username, true, "c2-suball")
	if err != nil {
		t.Fatalf("CreateSession(c2suball): %v", err)
	}

	subNSFWUser, err = store.CreateUser(ctx, database.CreateUserInput{
		Username:          "c2subnsfw",
		Password:          "SubNSFWPass12345!",
		AllLibraries:      false,
		AllowedLibraryIDs: []string{"lib_sub_c2"},
		AllowNSFW:         true,
	})
	if err != nil {
		t.Fatalf("CreateUser(c2subnsfw): %v", err)
	}
	if _, err := store.DB().ExecContext(ctx, `UPDATE users SET show_nsfw=1 WHERE id=?`, subNSFWUser.ID); err != nil {
		t.Fatalf("enable show_nsfw for c2subnsfw: %v", err)
	}
	subNSFWSess, _, err = store.CreateSessionForUser(ctx, subNSFWUser.ID, subNSFWUser.Username, true, "c2-subnsfw")
	if err != nil {
		t.Fatalf("CreateSession(c2subnsfw): %v", err)
	}
	return
}

func TestServerInfo_CH13(t *testing.T) {
	// 1. Unclaimed instance rejects /api/v1/server/info with 401 SETUP_REQUIRED.
	t.Run("UnclaimedRejects401", func(t *testing.T) {
		tmpDir := t.TempDir()
		store, err := database.OpenTestStore(t, filepath.Join(tmpDir, "unclaimed.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer store.Close()
		srv := New(store, nil, nil, nil, nil, nil, nil, nil, RuntimeInfo{DataDir: tmpDir, Host: "127.0.0.1", Port: 25600}, nil)
		defer srv.Close()

		req := httptest.NewRequest(http.MethodGet, "/api/v1/server/info", nil)
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusUnauthorized {
			t.Fatalf("unclaimed GET /api/v1/server/info = %d, want 401", rec.Code)
		}
		if strings.Contains(rec.Body.String(), buildinfo.Version) {
			t.Fatalf("unclaimed response leaked version: %s", rec.Body.String())
		}
	})

	srv, store, adminSess, adminKey, _, subSess, subKey, _, _, _, _, tmpDir := setupLane2C2Fixture(t)

	// 2. Unauthenticated request on claimed instance returns 401 and zero version/feature info.
	unauthRec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(unauthRec, httptest.NewRequest(http.MethodGet, "/api/v1/server/info", nil))
	if unauthRec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated GET /api/v1/server/info = %d, want 401", unauthRec.Code)
	}
	if strings.Contains(unauthRec.Body.String(), buildinfo.Version) || strings.Contains(unauthRec.Body.String(), "sse_last_event_id") {
		t.Fatalf("unauthenticated response leaked metadata: %s", unauthRec.Body.String())
	}

	wantFeatures := []string{
		"admin_on_demand_pprof",
		"cross_device_progress_conflict",
		"eink_offload_v1",
		"fts5_cjk_fallback",
		"remote_mount",
		"signed_mirror_updates",
		"sse_last_event_id",
	}

	revBefore, err := store.CatalogRevision(context.Background())
	if err != nil {
		t.Fatalf("CatalogRevision before: %v", err)
	}

	// 3. Both admin and non-admin SubUser (via cookie, API key, Basic auth) receive exact sorted features with zero sensitive fields.
	authModes := []struct {
		name string
		prep func(*http.Request)
	}{
		{"admin_session", func(r *http.Request) { r.AddCookie(&http.Cookie{Name: sessionCookieName, Value: adminSess}) }},
		{"admin_apikey", func(r *http.Request) { r.Header.Set("X-API-Key", adminKey) }},
		{"subuser_session", func(r *http.Request) { r.AddCookie(&http.Cookie{Name: sessionCookieName, Value: subSess}) }},
		{"subuser_apikey", func(r *http.Request) { r.Header.Set("X-API-Key", subKey) }},
		{"subuser_basic", func(r *http.Request) { r.SetBasicAuth("c2sub", "SubPass12345!") }},
	}
	for _, tc := range authModes {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/server/info", nil)
			tc.prep(req)
			rec := httptest.NewRecorder()
			srv.Handler().ServeHTTP(rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s, want 200", rec.Code, rec.Body.String())
			}

			bodyStr := rec.Body.String()
			for _, forbidden := range []string{tmpDir, "127.0.0.1", "25600", "lane2c2.db", "dataDir", "host", "port", "database"} {
				if strings.Contains(bodyStr, forbidden) {
					t.Fatalf("server/info leaked forbidden token %q in %s", forbidden, bodyStr)
				}
			}

			var raw map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
				t.Fatalf("decode raw map: %v", err)
			}
			if len(raw) != 3 {
				t.Fatalf("unexpected top-level keys in server/info: %v", raw)
			}
			var got serverInfoResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
				t.Fatalf("decode serverInfoResponse: %v", err)
			}
			if got.Service != "mangaalpha" || got.Version != buildinfo.Version {
				t.Fatalf("got service=%q version=%q, want mangaalpha/%q", got.Service, got.Version, buildinfo.Version)
			}
			if !slices.IsSorted(got.Features) {
				t.Fatalf("features must be sorted: %v", got.Features)
			}
			if !slices.Equal(got.Features, wantFeatures) {
				t.Fatalf("features = %v, want %v", got.Features, wantFeatures)
			}
		})
	}

	revAfter, err := store.CatalogRevision(context.Background())
	if err != nil {
		t.Fatalf("CatalogRevision after: %v", err)
	}
	if revAfter != revBefore {
		t.Fatalf("read-only /api/v1/server/info bumped catalog revision from %d to %d", revBefore, revAfter)
	}
}

func TestAdminDiagnosticsPprof_CH20(t *testing.T) {
	srv, _, adminSess, _, _, subSess, _, _, _, _, _, _ := setupLane2C2Fixture(t)

	doReq := func(target, sess string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, target, nil)
		if sess != "" {
			req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: sess})
		}
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec
	}

	// 1. Unauthenticated -> 401.
	if rec := doReq("/admin/api/diagnostics/pprof", ""); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauth pprof status=%d, want 401", rec.Code)
	}

	// 2. Normal SubUser -> 403 for all variants.
	for _, target := range []string{
		"/admin/api/diagnostics/pprof",
		"/admin/api/diagnostics/pprof?profile=heap",
		"/admin/api/diagnostics/pprof?profile=goroutine",
		"/admin/api/diagnostics/pprof?profile=goroutine&debug=1",
	} {
		if rec := doReq(target, subSess); rec.Code != http.StatusForbidden {
			t.Fatalf("subuser %s status=%d, want 403", target, rec.Code)
		}
	}

	// 3. Public /debug/pprof/ routes MUST NOT be exposed (404 for both unauth and admin).
	for _, debugPath := range []string{"/debug/pprof/", "/debug/pprof/heap", "/debug/pprof/goroutine", "/debug/pprof/profile"} {
		if rec := doReq(debugPath, adminSess); rec.Code != http.StatusNotFound {
			t.Fatalf("admin %s status=%d, want 404 (net/http/pprof must never be registered)", debugPath, rec.Code)
		}
	}

	// 4. Invalid profile / debug query parameters -> 400.
	for _, bad := range []string{
		"/admin/api/diagnostics/pprof?profile=cpu",
		"/admin/api/diagnostics/pprof?profile=allocs",
		"/admin/api/diagnostics/pprof?profile=block",
		"/admin/api/diagnostics/pprof?profile=mutex",
		"/admin/api/diagnostics/pprof?profile=../etc",
		"/admin/api/diagnostics/pprof?profile=heap&debug=1",
		"/admin/api/diagnostics/pprof?profile=goroutine&debug=2",
		"/admin/api/diagnostics/pprof?profile=goroutine&debug=invalid",
	} {
		if rec := doReq(bad, adminSess); rec.Code != http.StatusBadRequest {
			t.Fatalf("invalid query %s status=%d body=%s, want 400", bad, rec.Code, rec.Body.String())
		}
	}

	// 5. Admin binary heap (default & explicit) and goroutine snapshots return valid gzip/pprof protobuf
	//    and strip all host filesystem paths (UD-08).
	hostSensitive := func() []string {
		var needles []string
		add := func(raw string) {
			raw = strings.TrimSpace(raw)
			if raw == "" || raw == "/" || raw == `\` {
				return
			}
			for _, existing := range needles {
				if existing == raw {
					return
				}
			}
			needles = append(needles, raw)
		}
		if exe, err := os.Executable(); err == nil {
			add(exe)
			if eval, err := filepath.EvalSymlinks(exe); err == nil {
				add(eval)
			}
		}
		if home, err := os.UserHomeDir(); err == nil {
			add(home)
		}
		if gr := strings.TrimSpace(os.Getenv("GOROOT")); gr != "" {
			add(gr)
		}
		if grSrc, _ := pprofPathHints(); grSrc != "" {
			add(strings.TrimSuffix(grSrc, "/src/"))
		}
		return needles
	}()

	extractPprofStringTable := func(t *testing.T, data []byte) []string {
		t.Helper()
		var table []string
		pos := 0
		for pos < len(data) {
			tag, nextPos, err := readProtoVarint(data, pos)
			if err != nil {
				t.Fatalf("parse sanitized pprof tag at %d: %v", pos, err)
			}
			pos = nextPos
			fieldNum := tag >> 3
			wireType := tag & 0x7
			switch wireType {
			case pprofWireVarint:
				_, nextPos, err = readProtoVarint(data, pos)
				if err != nil {
					t.Fatalf("parse sanitized pprof varint at %d: %v", pos, err)
				}
				pos = nextPos
			case pprofWireFixed64:
				pos += 8
			case pprofWireBytes:
				length, nextPos, err := readProtoVarint(data, pos)
				if err != nil {
					t.Fatalf("parse sanitized pprof len at %d: %v", pos, err)
				}
				pos = nextPos
				end := pos + int(length)
				if end > len(data) {
					t.Fatalf("sanitized pprof truncated field %d", fieldNum)
				}
				if fieldNum == pprofTagStringTable {
					table = append(table, string(data[pos:end]))
				}
				pos = end
			case pprofWireFixed32:
				pos += 4
			default:
				t.Fatalf("unexpected wire type %d", wireType)
			}
		}
		return table
	}

	assertValidBinaryPprof := func(t *testing.T, target, wantPrefix string) {
		t.Helper()
		rec := doReq(target, adminSess)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s status=%d body=%s, want 200", target, rec.Code, rec.Body.String())
		}
		if ct := rec.Header().Get("Content-Type"); ct != "application/octet-stream" {
			t.Fatalf("%s Content-Type=%q, want application/octet-stream", target, ct)
		}
		if cc := rec.Header().Get("Cache-Control"); cc != "no-store" {
			t.Fatalf("%s Cache-Control=%q, want no-store", target, cc)
		}
		disp := rec.Header().Get("Content-Disposition")
		if !strings.HasPrefix(disp, `attachment; filename="`+wantPrefix) || !strings.HasSuffix(disp, `.pprof"`) {
			t.Fatalf("%s Content-Disposition=%q, want attachment filename %s*.pprof", target, disp, wantPrefix)
		}
		raw := rec.Body.Bytes()
		if len(raw) < 16 || raw[0] != 0x1f || raw[1] != 0x8b {
			t.Fatalf("%s body len=%d does not start with gzip pprof magic 0x1f8b", target, len(raw))
		}
		gz, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			t.Fatalf("%s gzip.NewReader: %v", target, err)
		}
		unpacked, err := io.ReadAll(gz)
		_ = gz.Close()
		if err != nil || len(unpacked) == 0 {
			t.Fatalf("%s gunzip failed: len=%d err=%v", target, len(unpacked), err)
		}
		stringTable := extractPprofStringTable(t, unpacked)
		if len(stringTable) < 2 || stringTable[0] != "" {
			t.Fatalf("%s invalid string_table header: len=%d first=%q", target, len(stringTable), func() string {
				if len(stringTable) > 0 {
					return stringTable[0]
				}
				return "<empty>"
			}())
		}
		for _, entry := range stringTable {
			if isAbsHostPath(entry) {
				t.Fatalf("%s string_table leaked absolute host path entry %q", target, entry)
			}
		}
		unpackedStr := string(unpacked)
		for _, needle := range hostSensitive {
			if strings.Contains(unpackedStr, needle) {
				t.Fatalf("%s unpacked binary pprof leaked host path %q", target, needle)
			}
		}
	}
	assertValidBinaryPprof(t, "/admin/api/diagnostics/pprof", "mangaalpha-heap-")
	assertValidBinaryPprof(t, "/admin/api/diagnostics/pprof?profile=heap", "mangaalpha-heap-")
	assertValidBinaryPprof(t, "/admin/api/diagnostics/pprof?profile=goroutine", "mangaalpha-goroutine-")

	// 6. Admin readable goroutine text dump (?profile=goroutine&debug=1) with UD-08 path redaction.
	textRec := doReq("/admin/api/diagnostics/pprof?profile=goroutine&debug=1", adminSess)
	if textRec.Code != http.StatusOK {
		t.Fatalf("goroutine debug=1 status=%d body=%s", textRec.Code, textRec.Body.String())
	}
	if ct := textRec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
		t.Fatalf("goroutine debug=1 Content-Type=%q, want text/plain", ct)
	}
	if cc := textRec.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("goroutine debug=1 Cache-Control=%q, want no-store", cc)
	}
	debugBody := textRec.Body.String()
	if !strings.Contains(debugBody, "goroutine profile: total ") {
		t.Fatalf("goroutine debug=1 missing expected header, got prefix %q", debugBody[:min(120, len(debugBody))])
	}
	for _, needle := range hostSensitive {
		if strings.Contains(debugBody, needle) {
			t.Fatalf("goroutine debug=1 leaked host path %q", needle)
		}
	}

	// 7. Concurrency guard allows only 1 capture at a time (returns 429 when slot is busy).
	sem := srv.pprofCaptureSemaphore()
	sem <- struct{}{}
	busyRec := doReq("/admin/api/diagnostics/pprof?profile=heap", adminSess)
	<-sem
	if busyRec.Code != http.StatusTooManyRequests {
		t.Fatalf("concurrent pprof capture status=%d, want 429", busyRec.Code)
	}
	afterRec := doReq("/admin/api/diagnostics/pprof?profile=heap", adminSess)
	if afterRec.Code != http.StatusOK {
		t.Fatalf("pprof capture after slot release status=%d, want 200", afterRec.Code)
	}
}

func TestSearchFallback_CH16(t *testing.T) {
	srv, store, adminSess, _, subUser, subSess, _, _, _, _, _, _ := setupLane2C2Fixture(t)
	ctx := context.Background()
	now := time.Now().UTC().Format(time.RFC3339)

	// Seed CJK series & book in SubSharedC2 and an isolated CJK series in AdminOnlyC2.
	for _, stmt := range []string{
		`INSERT INTO series(id,short_id,library_id,cid,name,relative_path,books_count,one_shot,created_at,updated_at,seen_scan_id) VALUES
		 ('ser_aria','` + internalid.NewTSID() + `','lib_sub_c2','cid_aria','水星领航员','水星领航员',1,0,'` + now + `','` + now + `','scan_c2'),
		 ('ser_admin_cjk','` + internalid.NewTSID() + `','lib_admin_c2','cid_admin_cjk','机密管理员漫画','机密管理员漫画',1,0,'` + now + `','` + now + `','scan_c2')`,
		`INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,pick_code,sha1,name,size,number_sort,created_at,updated_at,seen_scan_id) VALUES
		 ('bk_aria_1','` + internalid.NewTSID() + `','ser_aria','lib_sub_c2','水星领航员/水星领航员 第1卷.cbz','cid_aria','pk1','sha1','水星领航员 第1卷.cbz',1024,1,'` + now + `','` + now + `','scan_c2'),
		 ('bk_admin_cjk_1','` + internalid.NewTSID() + `','ser_admin_cjk','lib_admin_c2','机密管理员漫画/第1卷.cbz','cid_admin_cjk','pk2','sha2','第1卷.cbz',1024,1,'` + now + `','` + now + `','scan_c2')`,
	} {
		if _, err := store.DB().ExecContext(ctx, stmt); err != nil {
			t.Fatalf("seed search fallback data: %v", err)
		}
	}
	if err := store.DrainSearchFTSDirty(ctx); err != nil {
		t.Fatalf("DrainSearchFTSDirty: %v", err)
	}

	subCtx := database.WithUserScope(ctx, subUser.Scope())
	col, err := store.CreateCollection(subCtx, "AriaCol", false, []string{"ser_aria"})
	if err != nil {
		t.Fatalf("CreateCollection: %v", err)
	}
	rl, err := store.CreateReadList(subCtx, "AriaRL", "desc", true, []string{"bk_aria_1"})
	if err != nil {
		t.Fatalf("CreateReadList: %v", err)
	}

	doJSON := func(method, target, body, sess string) *httptest.ResponseRecorder {
		var rdr io.Reader
		if body != "" {
			rdr = strings.NewReader(body)
		}
		req := httptest.NewRequest(method, target, rdr)
		req.Host = "c2.example.test"
		req.Header.Set("Origin", "http://c2.example.test")
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: sess})
		rec := httptest.NewRecorder()
		srv.Handler().ServeHTTP(rec, req)
		return rec
	}

	// 1. Exact hit: MUST omit "searchFallback" key and X-MA-Search-Fallback-* headers.
	for _, tc := range []struct {
		name   string
		method string
		target string
		body   string
		sess   string
	}{
		{"komga_series_exact", http.MethodGet, "/api/v1/series?search=" + url.QueryEscape("水星领航员"), "", subSess},
		{"bookshelf_series_exact", http.MethodGet, "/admin/api/bookshelf/series?search=" + url.QueryEscape("水星领航员"), "", subSess},
		{"komga_series_list_exact", http.MethodPost, "/api/v1/series/list", `{"fullTextSearch":"水星领航员"}`, subSess},
		{"komga_books_exact", http.MethodGet, "/api/v1/books?search=" + url.QueryEscape("水星领航员"), "", subSess},
		{"agent_series_exact", http.MethodGet, "/api/agent/v1/series?search=" + url.QueryEscape("水星领航员"), "", adminSess},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := doJSON(tc.method, tc.target, tc.body, tc.sess)
			if rec.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
			}
			if got := rec.Header().Get("X-MA-Search-Fallback-Applied"); got != "" {
				t.Fatalf("exact hit unexpectedly set X-MA-Search-Fallback-Applied=%q", got)
			}
			if got := rec.Header().Get("X-MA-Search-Fallback-Query"); got != "" {
				t.Fatalf("exact hit unexpectedly set X-MA-Search-Fallback-Query=%q", got)
			}
			var raw map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			if _, exists := raw["searchFallback"]; exists {
				t.Fatalf("exact hit must omit searchFallback field, got %v", raw["searchFallback"])
			}
			if total, _ := raw["totalElements"].(float64); total != 1 {
				t.Fatalf("totalElements=%v, want 1", raw["totalElements"])
			}
		})
	}

	// 2. 0-hit exact query with CJK trailing suffix -> strips suffix, sets headers & searchFallback JSON object.
	const origQuery = "水星领航员外传"
	const fallbackQuery = "水星领航员"
	for _, tc := range []struct {
		name   string
		method string
		target string
		body   string
		sess   string
	}{
		{"komga_series_fallback", http.MethodGet, "/api/v1/series?search=" + url.QueryEscape(origQuery), "", subSess},
		{"bookshelf_series_fallback", http.MethodGet, "/admin/api/bookshelf/series?search=" + url.QueryEscape(origQuery), "", subSess},
		{"komga_series_list_fallback", http.MethodPost, "/api/v1/series/list", fmt.Sprintf(`{"fullTextSearch":%q}`, origQuery), subSess},
		{"komga_books_fallback", http.MethodGet, "/api/v1/books?search=" + url.QueryEscape(origQuery), "", subSess},
		{"komga_books_list_fallback", http.MethodPost, "/api/v1/books/list", fmt.Sprintf(`{"fullTextSearch":%q}`, origQuery), subSess},
		{"collection_series_fallback", http.MethodGet, "/api/v1/collections/" + col.PublicID() + "/series?search=" + url.QueryEscape(origQuery), "", subSess},
		{"readlist_books_fallback", http.MethodGet, "/api/v1/readlists/" + rl.PublicID() + "/books?search=" + url.QueryEscape(origQuery), "", subSess},
		{"agent_series_fallback", http.MethodGet, "/api/agent/v1/series?search=" + url.QueryEscape(origQuery), "", adminSess},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := doJSON(tc.method, tc.target, tc.body, tc.sess)
			if rec.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
			}
			if got := rec.Header().Get("X-MA-Search-Fallback-Applied"); got != "1" {
				t.Fatalf("X-MA-Search-Fallback-Applied=%q, want 1", got)
			}
			if got := rec.Header().Get("X-MA-Search-Fallback-Query"); got != url.QueryEscape(fallbackQuery) {
				t.Fatalf("X-MA-Search-Fallback-Query=%q, want %q", got, url.QueryEscape(fallbackQuery))
			}
			var payload struct {
				TotalElements  int64              `json:"totalElements"`
				SearchFallback *searchFallbackDTO `json:"searchFallback"`
			}
			if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
				t.Fatalf("unmarshal: %v", err)
			}
			if payload.TotalElements != 1 {
				t.Fatalf("totalElements=%d, want 1", payload.TotalElements)
			}
			if payload.SearchFallback == nil || !payload.SearchFallback.Applied ||
				payload.SearchFallback.OriginalQuery != origQuery ||
				payload.SearchFallback.FallbackQuery != fallbackQuery ||
				payload.SearchFallback.StrippedSteps != 2 {
				t.Fatalf("unexpected searchFallback: %+v", payload.SearchFallback)
			}
		})
	}

	// 3. Special/decorative symbol queries return 200 with zero FTS5 syntax errors.
	for _, sym := range []string{`★★★`, `"(unclosed`, `a*b:c^d~e!@#$%`, `NOT OR AND ()`, `水星领航员 ★ ！！！`} {
		rec := doJSON(http.MethodGet, "/api/v1/series?search="+url.QueryEscape(sym), "", subSess)
		if rec.Code != http.StatusOK {
			t.Fatalf("symbol search %q returned %d body=%s, want 200", sym, rec.Code, rec.Body.String())
		}
		recBooks := doJSON(http.MethodGet, "/api/v1/books?search="+url.QueryEscape(sym), "", subSess)
		if recBooks.Code != http.StatusOK {
			t.Fatalf("symbol book search %q returned %d body=%s, want 200", sym, recBooks.Code, recBooks.Body.String())
		}
	}

	// 4. Tenant isolation holds across fallback attempts: SubUser searching AdminLib's CJK title gets 0 hits and no fallback.
	leakRec := doJSON(http.MethodGet, "/api/v1/series?search="+url.QueryEscape("机密管理员漫画外传"), "", subSess)
	if leakRec.Code != http.StatusOK {
		t.Fatalf("subuser fallback probe status=%d", leakRec.Code)
	}
	if leakRec.Header().Get("X-MA-Search-Fallback-Applied") != "" || strings.Contains(leakRec.Body.String(), "机密管理员漫画") {
		t.Fatalf("subuser fallback leaked admin series: hdr=%q body=%s", leakRec.Header().Get("X-MA-Search-Fallback-Applied"), leakRec.Body.String())
	}
}

func TestSSE_LastEventID_CH17(t *testing.T) {
	srv, store, adminSess, adminKey, subUser, subSess, subKey, _, subAllSess, subNSFWUser, subNSFWSess, _ := setupLane2C2Fixture(t)
	ctx := context.Background()
	now := time.Now().UTC().Format(time.RFC3339)

	if err := store.SetSetting(ctx, "allow_downstream_mount", "true"); err != nil {
		t.Fatalf("enable allow_downstream_mount: %v", err)
	}
	for _, stmt := range []string{
		`INSERT INTO series(id,short_id,library_id,cid,name,relative_path,books_count,one_shot,created_at,updated_at,seen_scan_id) VALUES
		 ('ser_sub_safe','0SRSUBSAFE001','lib_sub_c2','cid_ss','SubSafeSeries','SubSafeSeries',1,0,'` + now + `','` + now + `','s1'),
		 ('ser_sub_nsfw','0SRSUBNSFW001','lib_sub_c2','cid_sn','SubNSFWSeries','SubNSFWSeries',1,0,'` + now + `','` + now + `','s1')`,
		`INSERT INTO series_metadata(series_id,title,is_nsfw,updated_at) VALUES
		 ('ser_sub_safe','SubSafeSeries',0,'` + now + `'),
		 ('ser_sub_nsfw','SubNSFWSeries',1,'` + now + `')`,
		`INSERT INTO books(id,short_id,series_id,library_id,file_id,parent_cid,pick_code,sha1,name,size,number_sort,created_at,updated_at,seen_scan_id) VALUES
		 ('bk_sub_nsfw','0BKSUBNSFW001','ser_sub_nsfw','lib_sub_c2','SubNSFWSeries/01.cbz','cid_sn','pk','sha','01.cbz',1024,1,'` + now + `','` + now + `','s1')`,
		`INSERT INTO book_metadata(book_id,title,bgm_is_nsfw,updated_at) VALUES
		 ('bk_sub_nsfw','NSFW Vol 1',1,'` + now + `')`,
	} {
		if _, err := store.DB().ExecContext(ctx, stmt); err != nil {
			t.Fatalf("seed SSE test data: %v", err)
		}
	}

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	openSSE := func(t *testing.T, path, sess, apiKey, lastEventID string, timeout time.Duration) (*http.Response, *bufio.Reader, context.CancelFunc) {
		t.Helper()
		reqCtx, cancel := context.WithTimeout(context.Background(), timeout)
		req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, ts.URL+path, nil)
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		if sess != "" {
			req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: sess})
		}
		if apiKey != "" {
			req.Header.Set("X-API-Key", apiKey)
		}
		if lastEventID != "" {
			req.Header.Set("Last-Event-ID", lastEventID)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			cancel()
			t.Fatalf("GET %s: %v", path, err)
		}
		if resp.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			cancel()
			t.Fatalf("GET %s status=%d body=%s", path, resp.StatusCode, string(body))
		}
		rd := bufio.NewReader(resp.Body)
		readSSEConnected(t, rd)
		return resp, rd, cancel
	}

	// 1. Server restart (Last-Event-ID > currentSeq=0) and malformed Last-Event-ID immediately emit resync.
	t.Run("ResyncOnRestartAndMalformedID", func(t *testing.T) {
		resp, rd, cancel := openSSE(t, "/sse/v1/events", adminSess, "", "99999", 3*time.Second)
		f := readNextSSEFrame(t, rd)
		resp.Body.Close()
		cancel()
		if f.Event != "resync" || !strings.Contains(f.Data, `"server_restarted"`) {
			t.Fatalf("restart resync frame = %+v, want event=resync reason=server_restarted", f)
		}

		for _, bad := range []struct {
			path string
			hdr  string
		}{
			{"/sse/v1/events", "not-a-number"},
			{"/sse/v1/events", "-5"},
			{"/sse/v1/events?lastEventId=0", ""},
		} {
			r2, rd2, c2 := openSSE(t, bad.path, adminSess, "", bad.hdr, 3*time.Second)
			f2 := readNextSSEFrame(t, rd2)
			r2.Body.Close()
			c2()
			if f2.Event != "resync" || !strings.Contains(f2.Data, `"invalid_last_event_id"`) {
				t.Fatalf("malformed (%s hdr=%q) frame = %+v, want resync invalid_last_event_id", bad.path, bad.hdr, f2)
			}
		}
	})

	// 2. Normal disconnect -> publish missed events -> reconnect with Last-Event-ID (header & query param)
	//    replays exact missed events in order, then seamlessly delivers live events without duplicates.
	t.Run("ReplayExactMissedThenLive", func(t *testing.T) {
		resp1, rd1, cancel1 := openSSE(t, "/sse/v1/events", adminSess, "", "", 3*time.Second)
		srv.sse.PublishForUser(database.PrimaryAdminUserID, "ReadProgressChanged", map[string]any{"bookId": "b-init"})
		first := readNextSSEFrame(t, rd1)
		resp1.Body.Close()
		cancel1()
		if first.Event != "ReadProgressChanged" || first.ID == 0 {
			t.Fatalf("first frame = %+v, want non-zero id", first)
		}

		// Publish 3 events while disconnected.
		srv.sse.PublishForUser(database.PrimaryAdminUserID, "ReadProgressChanged", map[string]any{"bookId": "b-miss-1"})
		srv.sse.PublishForUser(database.PrimaryAdminUserID, "ReadProgressChanged", map[string]any{"bookId": "b-miss-2"})
		srv.sse.PublishForUser(database.PrimaryAdminUserID, "ReadProgressChanged", map[string]any{"bookId": "b-miss-3"})

		// Reconnect using Last-Event-ID header.
		resp2, rd2, cancel2 := openSSE(t, "/sse/v1/events", adminSess, "", first.RawID, 3*time.Second)
		defer resp2.Body.Close()
		defer cancel2()

		var gotIDs []uint64
		var gotRawIDs []string
		for idx, wantBook := range []string{"b-miss-1", "b-miss-2", "b-miss-3"} {
			fr := readNextSSEFrame(t, rd2)
			if fr.Event != "ReadProgressChanged" || !strings.Contains(fr.Data, wantBook) {
				t.Fatalf("replay[%d] = %+v, want %s", idx, fr, wantBook)
			}
			if idx > 0 && fr.ID <= gotIDs[idx-1] {
				t.Fatalf("non-monotonic replay id %d <= %d", fr.ID, gotIDs[idx-1])
			}
			gotIDs = append(gotIDs, fr.ID)
			gotRawIDs = append(gotRawIDs, fr.RawID)
		}

		// Live event arrives cleanly right after replay with strictly greater ID.
		srv.sse.PublishForUser(database.PrimaryAdminUserID, "ReadProgressChanged", map[string]any{"bookId": "b-live-4"})
		live := readNextSSEFrame(t, rd2)
		if live.Event != "ReadProgressChanged" || !strings.Contains(live.Data, "b-live-4") || live.ID <= gotIDs[len(gotIDs)-1] {
			t.Fatalf("live frame after replay = %+v (prev id %d)", live, gotIDs[len(gotIDs)-1])
		}

		// Also verify ?lastEventId= query parameter compatibility.
		respQ, rdQ, cancelQ := openSSE(t, "/sse/v1/events?lastEventId="+url.QueryEscape(gotRawIDs[1]), adminSess, "", "", 3*time.Second)
		defer respQ.Body.Close()
		defer cancelQ()
		q1 := readNextSSEFrame(t, rdQ)
		q2 := readNextSSEFrame(t, rdQ)
		if !strings.Contains(q1.Data, "b-miss-3") || !strings.Contains(q2.Data, "b-live-4") {
			t.Fatalf("query param lastEventId replay got %+v, %+v", q1, q2)
		}
	})

	// 3. Cross-tenant, remote_ma, NSFW, and admin-only isolation on replay.
	t.Run("ReplayStrictTenantRemoteMAAndNSWFIsolation", func(t *testing.T) {
		// Record baseline event ID via a live marker frame before publishing mixed-visibility events.
		baseResp, baseRd, baseCancel := openSSE(t, "/sse/v1/events", subSess, "", "", 3*time.Second)
		srv.sse.PublishForUser(subUser.ID, "ReadProgressChanged", map[string]any{"bookId": "marker-base"})
		baseFrame := readNextSSEFrame(t, baseRd)
		baseResp.Body.Close()
		baseCancel()
		baseRawID := baseFrame.RawID

		// Publish sensitive events while everyone is disconnected:
		srv.NotifyRemoteLibrarySynced("lib_admin_c2")
		srv.NotifyRemoteLibrarySynced("lib_remote_c2")
		srv.publishMetadataChangedEvent(ctx, "lib_sub_c2", "ser_sub_nsfw", "", true)
		adminNSFWCtx := database.WithUserScope(ctx, database.UserScope{
			UserID: database.PrimaryAdminUserID, IsAdmin: true, AllLibraries: true, AllowNSFW: true, ShowNSFW: true,
		})
		nsfwBook, err := store.BookByID(adminNSFWCtx, "bk_sub_nsfw")
		if err != nil {
			t.Fatalf("BookByID(bk_sub_nsfw): %v", err)
		}
		srv.publishBookChangedForBook(adminNSFWCtx, nsfwBook)
		srv.publishMetadataChangedEvent(ctx, "lib_sub_c2", "ser_sub_safe", "", false)
		srv.sse.PublishForUser(database.PrimaryAdminUserID, "ReadProgressChanged", map[string]any{"bookId": "admin-private-bk"})
		srv.sse.PublishForUser(subUser.ID, "ReadProgressChanged", map[string]any{"bookId": "sub-own-bk"})
		srv.PublishAdminProgressSSE(ctx, "scan:secret-run", "ScanProgress", map[string]any{"runId": "secret-run", "libraryId": "lib_admin_c2"}, true)

		collectReplay := func(sess, apiKey, path string) []parsedSSEFrame {
			reqCtx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
			defer cancel()
			req, _ := http.NewRequestWithContext(reqCtx, http.MethodGet, ts.URL+path, nil)
			if sess != "" {
				req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: sess})
			}
			if apiKey != "" {
				req.Header.Set("X-API-Key", apiKey)
			}
			req.Header.Set("Last-Event-ID", baseRawID)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatalf("replay request %s: %v", path, err)
			}
			defer resp.Body.Close()
			return readSSEFrames(resp.Body)
		}

		// Restricted SubUser (lib_sub_c2 only, AllowNSFW=false):
		// ONLY sees safe SubLib MetadataChanged + own ReadProgressChanged.
		subFrames := collectReplay(subSess, "", "/sse/v1/events")
		if len(subFrames) != 2 {
			t.Fatalf("restricted SubUser replayed %d frames (%+v), want exactly 2 (safe SubLib + own progress)", len(subFrames), subFrames)
		}
		for _, fr := range subFrames {
			for _, forbidden := range []string{"lib_admin_c2", "lib_remote_c2", "0SRSUBNSFW001", "0BKSUBNSFW001", "admin-private-bk", "secret-run", "isNsfw"} {
				if strings.Contains(fr.Data, forbidden) {
					t.Fatalf("SubUser replay leaked %q in %+v", forbidden, fr)
				}
			}
		}

		// AllLibraries=true SubUser (AllowNSFW=false):
		// NEVER sees remote_ma (AdminOnlyVisibility), NSFW, ScanProgress, or other users' ReadProgress!
		subAllFrames := collectReplay(subAllSess, "", "/sse/v1/events")
		remotePub := srv.publicLibraryID(ctx, "lib_remote_c2")
		for _, fr := range subAllFrames {
			if fr.Event == "ScanProgress" {
				t.Fatalf("SubAllUser replay leaked admin-only ScanProgress: %+v", fr)
			}
			for _, forbidden := range []string{"lib_remote_c2", remotePub, "0SRSUBNSFW001", "0BKSUBNSFW001", "admin-private-bk", "sub-own-bk", "secret-run", "isNsfw"} {
				if strings.Contains(fr.Data, forbidden) {
					t.Fatalf("SubAllUser replay leaked %q in %+v", forbidden, fr)
				}
			}
		}

		// SubNSFWUser disables show_nsfw BEFORE reconnect:
		// Replay MUST re-evaluate live UserScope and suppress historical NSFW events!
		if _, err := store.DB().ExecContext(ctx, `UPDATE users SET show_nsfw=0 WHERE id=?`, subNSFWUser.ID); err != nil {
			t.Fatalf("disable show_nsfw: %v", err)
		}
		nsfwDisabledFrames := collectReplay(subNSFWSess, "", "/sse/v1/events")
		for _, fr := range nsfwDisabledFrames {
			if strings.Contains(fr.Data, "0SRSUBNSFW001") || strings.Contains(fr.Data, "0BKSUBNSFW001") {
				t.Fatalf("user with newly disabled show_nsfw received NSFW replay: %+v", fr)
			}
		}
		if len(nsfwDisabledFrames) != 1 || !strings.Contains(nsfwDisabledFrames[0].Data, "0SRSUBSAFE001") {
			t.Fatalf("expected only safe SubLib replay after disabling show_nsfw, got %+v", nsfwDisabledFrames)
		}

		// Mount SSE (/api/v1/mount/libraries/{id}/events) with Last-Event-ID:
		// SubUser (can_mount=1, AllowNSFW=false) receives only safe SubLib catalog event, zero NSFW, zero other libs.
		libSubPub := srv.publicLibraryID(ctx, "lib_sub_c2")
		mountFrames := collectReplay("", subKey, "/api/v1/mount/libraries/"+libSubPub+"/events")
		if len(mountFrames) != 1 || mountFrames[0].Event != "MetadataChanged" || !strings.Contains(mountFrames[0].Data, "0SRSUBSAFE001") {
			t.Fatalf("mount SSE replay for safe mounter = %+v, want only safe MetadataChanged", mountFrames)
		}
		// Admin mounter (AllowNSFW=true) receives both safe and NSFW catalog events on mount SSE replay.
		adminMountFrames := collectReplay("", adminKey, "/api/v1/mount/libraries/"+libSubPub+"/events")
		if len(adminMountFrames) != 3 {
			t.Fatalf("admin mount SSE replay = %d frames (%+v), want 3 (safe meta + nsfw meta + nsfw book)", len(adminMountFrames), adminMountFrames)
		}
	})

	// 4. Exact 1024-entry window boundary and >1024 window_exceeded resync.
	t.Run("Window1024BoundaryAndExceededResync", func(t *testing.T) {
		// Use a fresh hub server to test exact 1..1025 vs 1..1026 sequence numbers cleanly.
		storeW, err := database.OpenTestStore(t, filepath.Join(t.TempDir(), "window.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer storeW.Close()
		srvW := New(storeW, nil, nil, nil, nil, nil, nil, nil, RuntimeInfo{}, nil)
		defer srvW.Close()
		if _, err := storeW.ClaimAdmin(ctx, "wadmin", "WindowPass123!"); err != nil {
			t.Fatal(err)
		}
		wSess, _, err := storeW.CreateSessionForUser(ctx, database.PrimaryAdminUserID, "wadmin", true, "win")
		if err != nil {
			t.Fatal(err)
		}
		tsW := httptest.NewServer(srvW.Handler())
		defer tsW.Close()

		// Publish event 1 and capture its wire Last-Event-ID, then publish 2..1025 (1024 events) still in ring -> full lossless replay!
		initCtx, initCancel := context.WithTimeout(context.Background(), 2*time.Second)
		initReq, _ := http.NewRequestWithContext(initCtx, http.MethodGet, tsW.URL+"/sse/v1/events", nil)
		initReq.AddCookie(&http.Cookie{Name: sessionCookieName, Value: wSess})
		initResp, err := http.DefaultClient.Do(initReq)
		if err != nil {
			initCancel()
			t.Fatal(err)
		}
		initRd := bufio.NewReader(initResp.Body)
		readSSEConnected(t, initRd)
		srvW.sse.PublishForUser(database.PrimaryAdminUserID, "ReadProgressChanged", map[string]any{"n": 1})
		firstFrame := readNextSSEFrame(t, initRd)
		initResp.Body.Close()
		initCancel()
		if firstFrame.ID != 1 || firstFrame.RawID == "" {
			t.Fatalf("first event frame = %+v, want id=1 with non-empty RawID", firstFrame)
		}
		for i := 2; i <= sseReplayBufferSize+1; i++ {
			srvW.sse.PublishForUser(database.PrimaryAdminUserID, "ReadProgressChanged", map[string]any{"n": i})
		}
		reqCtx1, cancel1 := context.WithTimeout(context.Background(), 2*time.Second)
		req1, _ := http.NewRequestWithContext(reqCtx1, http.MethodGet, tsW.URL+"/sse/v1/events", nil)
		req1.AddCookie(&http.Cookie{Name: sessionCookieName, Value: wSess})
		req1.Header.Set("Last-Event-ID", firstFrame.RawID)
		resp1, err := http.DefaultClient.Do(req1)
		if err != nil {
			cancel1()
			t.Fatal(err)
		}
		rd1 := bufio.NewReader(resp1.Body)
		readSSEConnected(t, rd1)
		firstReplayed := readNextSSEFrame(t, rd1)
		resp1.Body.Close()
		cancel1()
		if firstReplayed.Event != "ReadProgressChanged" || firstReplayed.ID != 2 {
			t.Fatalf("at exact 1024-missed boundary: first replayed = %+v, want ReadProgressChanged id=2", firstReplayed)
		}

		// Publish 1 more event (seq=1026 -> evicts seq=2): Last-Event-ID=1 now exceeds 1024 window -> MUST emit resync!
		srvW.sse.PublishForUser(database.PrimaryAdminUserID, "ReadProgressChanged", map[string]any{"n": sseReplayBufferSize + 2})
		reqCtx2, cancel2 := context.WithTimeout(context.Background(), 2*time.Second)
		req2, _ := http.NewRequestWithContext(reqCtx2, http.MethodGet, tsW.URL+"/sse/v1/events", nil)
		req2.AddCookie(&http.Cookie{Name: sessionCookieName, Value: wSess})
		req2.Header.Set("Last-Event-ID", firstFrame.RawID)
		resp2, err := http.DefaultClient.Do(req2)
		if err != nil {
			cancel2()
			t.Fatal(err)
		}
		rd2 := bufio.NewReader(resp2.Body)
		readSSEConnected(t, rd2)
		resyncFrame := readNextSSEFrame(t, rd2)
		resp2.Body.Close()
		cancel2()
		if resyncFrame.Event != "resync" || !strings.Contains(resyncFrame.Data, `"window_exceeded"`) || resyncFrame.ID != uint64(sseReplayBufferSize+2) {
			t.Fatalf("over-1024 window frame = %+v, want event=resync reason=window_exceeded id=%d", resyncFrame, sseReplayBufferSize+2)
		}
	})

	// 5. Concurrent publish + reconnect race stress (zero race, zero deadlock, strictly increasing IDs).
	t.Run("ConcurrentPublishAndReconnectRace", func(t *testing.T) {
		seedResp, seedRd, seedCancel := openSSE(t, "/sse/v1/events", adminSess, "", "", 3*time.Second)
		srv.sse.PublishForUser(database.PrimaryAdminUserID, "ReadProgressChanged", map[string]any{"seed": true})
		seedFrame := readNextSSEFrame(t, seedRd)
		seedResp.Body.Close()
		seedCancel()
		epochPrefix := ""
		if ep, _, hasColon := strings.Cut(seedFrame.RawID, ":"); hasColon {
			epochPrefix = ep + ":"
		}

		var wg sync.WaitGroup
		stopPub := make(chan struct{})
		for p := 0; p < 3; p++ {
			wg.Add(1)
			go func(worker int) {
				defer wg.Done()
				for i := 0; i < 60; i++ {
					select {
					case <-stopPub:
						return
					default:
					}
					srv.sse.PublishForUser(database.PrimaryAdminUserID, "ReadProgressChanged", map[string]any{"w": worker, "i": i})
					srv.publishMetadataChangedEvent(ctx, "lib_sub_c2", "ser_sub_safe", "", false)
				}
			}(p)
		}

		for c := 0; c < 4; c++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for round := 0; round < 4; round++ {
					srv.sse.mu.Lock()
					cur := srv.sse.nextSeq
					srv.sse.mu.Unlock()
					var startID uint64
					if cur > 10 {
						startID = cur - 10
					} else if cur > 1 {
						startID = 1
					}
					reqCtx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
					req, _ := http.NewRequestWithContext(reqCtx, http.MethodGet, ts.URL+"/sse/v1/events", nil)
					req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: adminSess})
					if startID > 0 {
						req.Header.Set("Last-Event-ID", epochPrefix+strconv.FormatUint(startID, 10))
					}
					resp, err := http.DefaultClient.Do(req)
					if err == nil {
						frames := readSSEFrames(resp.Body)
						resp.Body.Close()
						var prev uint64
						for _, fr := range frames {
							if fr.Event == "resync" {
								prev = fr.ID
								continue
							}
							if fr.ID <= prev {
								t.Errorf("concurrent SSE duplicate/out-of-order id %d <= %d", fr.ID, prev)
							}
							prev = fr.ID
						}
					}
					cancel()
				}
			}()
		}
		wg.Wait()
		close(stopPub)
	})
}

func TestProgressThrottle_HTTPServer_KM8_7(t *testing.T) {
	srv, _, adminSess, _, _, subSess, _, _, _, _, _, _ := setupLane2C2Fixture(t)

	base := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)
	var curNanos atomic.Int64
	curNanos.Store(base.UnixNano())
	nowFn := func() time.Time { return time.Unix(0, curNanos.Load()).UTC() }

	srv.progressThrottler = newSSEProgressThrottler(scanner.DefaultProgressThrottleInterval, nowFn)

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// Subscribe admin and SubUser to /sse/v1/events simultaneously.
	adminCtx, adminCancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer adminCancel()
	adminReq, _ := http.NewRequestWithContext(adminCtx, http.MethodGet, ts.URL+"/sse/v1/events", nil)
	adminReq.AddCookie(&http.Cookie{Name: sessionCookieName, Value: adminSess})
	adminResp, err := http.DefaultClient.Do(adminReq)
	if err != nil {
		t.Fatal(err)
	}
	defer adminResp.Body.Close()
	adminRd := bufio.NewReader(adminResp.Body)
	readSSEConnected(t, adminRd)

	subCtx, subCancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer subCancel()
	subReq, _ := http.NewRequestWithContext(subCtx, http.MethodGet, ts.URL+"/sse/v1/events", nil)
	subReq.AddCookie(&http.Cookie{Name: sessionCookieName, Value: subSess})
	subResp, err := http.DefaultClient.Do(subReq)
	if err != nil {
		t.Fatal(err)
	}
	defer subResp.Body.Close()
	subDone := make(chan []parsedSSEFrame, 1)
	go func(r io.Reader) {
		subDone <- readSSEFrames(r)
	}(subResp.Body)

	ctx := context.Background()
	emittedCount := 0
	// Push 500 progress updates within < 100ms virtual time (199us apart -> 99.3ms total).
	for i := 1; i <= 500; i++ {
		curNanos.Store(base.Add(time.Duration(i-1) * 199 * time.Microsecond).UnixNano())
		if srv.PublishAdminProgressSSE(ctx, "download:job-1", "ScanProgress", map[string]any{
			"runId":     "job-1",
			"processed": i,
			"total":     500,
			"terminal":  false,
		}, false) {
			emittedCount++
		}
	}
	if emittedCount != 1 {
		t.Fatalf("source emitted %d SSE frames within <100ms, want exactly 1 (<= 10 Hz, first frame immediate)", emittedCount)
	}
	if got := srv.progressThrottler.ActiveStreams(); got != 1 {
		t.Fatalf("ActiveStreams during run = %d, want 1", got)
	}

	// Emit terminal frame only 1ms later (99.8ms): MUST be delivered immediately with final count=500.
	curNanos.Store(base.Add(99800 * time.Microsecond).UnixNano())
	if !srv.PublishAdminProgressSSE(ctx, "download:job-1", "ScanProgress", map[string]any{
		"runId":     "job-1",
		"processed": 500,
		"total":     500,
		"terminal":  true,
	}, true) {
		t.Fatal("terminal progress frame was unexpectedly suppressed")
	}
	if got := srv.progressThrottler.ActiveStreams(); got != 0 {
		t.Fatalf("ActiveStreams after terminal frame = %d, want 0 (zero leak)", got)
	}

	// Verify admin SSE received exactly 2 frames: first frame (processed=1) and terminal frame (processed=500, terminal=true).
	f1 := readNextSSEFrame(t, adminRd)
	f2 := readNextSSEFrame(t, adminRd)
	if f1.Event != "ScanProgress" || !strings.Contains(f1.Data, `"processed":1`) || !strings.Contains(f1.Data, `"terminal":false`) {
		t.Fatalf("first SSE progress frame = %+v, want processed=1 terminal=false", f1)
	}
	if f2.Event != "ScanProgress" || !strings.Contains(f2.Data, `"processed":500`) || !strings.Contains(f2.Data, `"terminal":true`) {
		t.Fatalf("terminal SSE progress frame = %+v, want processed=500 terminal=true", f2)
	}
	if f2.ID <= f1.ID {
		t.Fatalf("SSE progress frame IDs not strictly increasing: %d -> %d", f1.ID, f2.ID)
	}

	// Verify SubUser received ZERO admin progress SSE frames.
	subFrames := <-subDone
	if len(subFrames) != 0 {
		t.Fatalf("SubUser received admin progress SSE frames: %+v", subFrames)
	}

	// Verify bounded map cap under non-terminating stream keys (zero unbounded memory growth).
	for i := 0; i < maxTrackedProgressStreams+50; i++ {
		curNanos.Store(base.Add(time.Duration(i) * time.Millisecond).UnixNano())
		srv.progressThrottler.Emit(fmt.Sprintf("abandoned-%d", i), "ScanProgress", map[string]any{"i": i}, false, func(string, any) {})
	}
	if active := srv.progressThrottler.ActiveStreams(); active > maxTrackedProgressStreams {
		t.Fatalf("ActiveStreams=%d exceeded cap %d", active, maxTrackedProgressStreams)
	}
}

func TestAdminDiagnosticsPprof_SyntheticSanitization_UD08(t *testing.T) {
	// Build a minimal synthetic Profile protobuf containing non-string fields
	// (time_nanos varint, sample bytes) plus string_table entries with Unix,
	// Windows, UNC, binary, Go stdlib, and module paths.
	var protoBuf []byte
	// Field 9 (time_nanos, wire type 0) = 1700000000000000000
	protoBuf = appendProtoVarint(protoBuf, (9<<3)|pprofWireVarint)
	protoBuf = appendProtoVarint(protoBuf, 1700000000000000000)
	// Field 1 (sample_type, wire type 2) = arbitrary nested payload
	sampleTypePayload := []byte{0x08, 0x01, 0x10, 0x02}
	protoBuf = appendProtoVarint(protoBuf, (1<<3)|pprofWireBytes)
	protoBuf = appendProtoVarint(protoBuf, uint64(len(sampleTypePayload)))
	protoBuf = append(protoBuf, sampleTypePayload...)

	stringsIn := []string{
		"",
		"/home/alice/workspace/fake-komga-115/internal/httpserver/diagnostics.go",
		"/home/alice/bin/mangaalpha",
		"/usr/local/go/src/runtime/proc.go",
		"/home/alice/go/pkg/mod/modernc.org/sqlite@v1.34.5/sqlite.go",
		`C:\Users\alice\work\mangaalpha.exe`,
		`C:\Users\alice\work\internal\httpserver\diagnostics.go`,
		`\\nas-host\share\bin\mangaalpha.exe`,
		"github.com/xJogger/fake-komga-115/internal/httpserver.(*Server).exportDiagnosticsPprof",
	}
	for _, s := range stringsIn {
		protoBuf = appendProtoVarint(protoBuf, (pprofTagStringTable<<3)|pprofWireBytes)
		protoBuf = appendProtoVarint(protoBuf, uint64(len(s)))
		protoBuf = append(protoBuf, s...)
	}

	var gzBuf bytes.Buffer
	gw := gzip.NewWriter(&gzBuf)
	if _, err := gw.Write(protoBuf); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}

	sanitizedGZ, err := sanitizePprofGzippedProtobuf(gzBuf.Bytes())
	if err != nil {
		t.Fatalf("sanitizePprofGzippedProtobuf: %v", err)
	}
	gr, err := gzip.NewReader(bytes.NewReader(sanitizedGZ))
	if err != nil {
		t.Fatalf("gzip.NewReader: %v", err)
	}
	unpacked, err := io.ReadAll(gr)
	_ = gr.Close()
	if err != nil {
		t.Fatal(err)
	}

	unpackedStr := string(unpacked)
	for _, forbidden := range []string{"/home/alice", "/usr/local/go", `C:\Users\alice`, `\\nas-host\share`} {
		if strings.Contains(unpackedStr, forbidden) {
			t.Fatalf("sanitized protobuf leaked %q", forbidden)
		}
	}
	for _, want := range []string{
		"internal/httpserver/diagnostics.go",
		"mangaalpha",
		"runtime/proc.go",
		"modernc.org/sqlite@v1.34.5/sqlite.go",
		"mangaalpha.exe",
		"github.com/xJogger/fake-komga-115/internal/httpserver.(*Server).exportDiagnosticsPprof",
	} {
		if !strings.Contains(unpackedStr, want) {
			t.Fatalf("sanitized protobuf missing expected safe symbol/path %q", want)
		}
	}

	rawDebug := strings.Join([]string{
		"goroutine profile: total 2",
		"1 @ 0x471234 0x912345",
		"#\t0x912344\tgithub.com/xJogger/fake-komga-115/internal/httpserver.(*Server).exportDiagnosticsPprof+0x1a\t/home/alice/repo/internal/httpserver/diagnostics.go:205",
		"#\t0x471233\truntime.gopark+0x10\t/usr/local/go/src/runtime/proc.go:424",
		`#	0x471234	main.run+0x20	C:\Users\alice\repo\cmd\server\main.go:88`,
		"",
	}, "\n")
	sanitizedDebug := string(sanitizePprofDebugText([]byte(rawDebug)))
	for _, forbidden := range []string{"/home/alice", "/usr/local/go", `C:\Users\alice`} {
		if strings.Contains(sanitizedDebug, forbidden) {
			t.Fatalf("sanitized debug=1 leaked %q in:\n%s", forbidden, sanitizedDebug)
		}
	}
	for _, want := range []string{
		"goroutine profile: total 2",
		"internal/httpserver/diagnostics.go:205",
		"runtime/proc.go:424",
		"cmd/server/main.go:88",
	} {
		if !strings.Contains(sanitizedDebug, want) {
			t.Fatalf("sanitized debug=1 missing %q in:\n%s", want, sanitizedDebug)
		}
	}
}

func TestSSE_FailClosedAndUnionMemberIsolation_R1P1_2(t *testing.T) {
	srv, store, adminSess, _, _, _, _, subAllUser, subAllSess, _, _, _ := setupLane2C2Fixture(t)
	ctx := context.Background()
	now := time.Now().UTC().Format(time.RFC3339)

	remoteSeed, err := store.LibraryBasic(ctx, "lib_remote_c2")
	if err != nil {
		t.Fatalf("LibraryBasic(lib_remote_c2): %v", err)
	}
	// Create a remote_ma library and a local library that will be deleted after events are buffered,
	// plus a physical library that will be enrolled into a union library.
	for _, lib := range []database.Library{
		{ID: "lib_del_rma", Name: "DelRemoteMA", ProviderType: database.ProviderRemoteMA, RemoteAccountID: remoteSeed.RemoteAccountID, RemoteTargetID: "up_del", RootCID: "remote_ma:" + remoteSeed.RemoteAccountID + ":up_del", Enabled: true},
		{ID: "lib_del_loc", Name: "DelLocal", ProviderType: database.ProviderLocal, RootCID: "local:/del", RootPath: "/del", Enabled: true},
		{ID: "lib_phys_mem", Name: "PhysMember", ProviderType: database.ProviderLocal, RootCID: "local:/phys", RootPath: "/phys", Enabled: true},
		{ID: "lib_union_top", Name: "UnionTop", ProviderType: database.ProviderUnion, Enabled: true},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatalf("UpsertLibrary(%s): %v", lib.ID, err)
		}
	}

	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	captureMarkerID := func(t *testing.T, sess, bookID string) string {
		t.Helper()
		reqCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		req, _ := http.NewRequestWithContext(reqCtx, http.MethodGet, ts.URL+"/sse/v1/events", nil)
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: sess})
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("open marker SSE: %v", err)
		}
		defer resp.Body.Close()
		rd := bufio.NewReader(resp.Body)
		readSSEConnected(t, rd)
		srv.sse.PublishForUser(subAllUser.ID, "ReadProgressChanged", map[string]any{"bookId": bookID})
		fr := readNextSSEFrame(t, rd)
		return fr.RawID
	}

	collectReplay := func(sess, afterRawID string) []parsedSSEFrame {
		reqCtx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
		defer cancel()
		req, _ := http.NewRequestWithContext(reqCtx, http.MethodGet, ts.URL+"/sse/v1/events", nil)
		req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: sess})
		req.Header.Set("Last-Event-ID", afterRawID)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("replay request: %v", err)
		}
		defer resp.Body.Close()
		return readSSEFrames(resp.Body)
	}

	// 1. Deleted libraries (!found) MUST fail closed on Last-Event-ID replay (especially deleted remote_ma).
	t.Run("DeletedLibraryFailsClosedOnReplay", func(t *testing.T) {
		baseRawID := captureMarkerID(t, subAllSess, "marker-del-base")

		delRMAPub := srv.publicLibraryID(ctx, "lib_del_rma")
		delLocPub := srv.publicLibraryID(ctx, "lib_del_loc")

		srv.NotifyRemoteLibrarySynced("lib_del_rma")
		srv.NotifyRemoteLibrarySynced("lib_del_loc")
		srv.publishMetadataChangedEvent(ctx, "lib_del_rma", "ser_del_rma", "", false)
		srv.publishMetadataChangedEvent(ctx, "lib_del_loc", "ser_del_loc", "", false)
		srv.sse.PublishForUser(subAllUser.ID, "ReadProgressChanged", map[string]any{"bookId": "suball-sentinel-1"})

		// Physically delete both libraries before reconnect.
		if _, err := store.DB().ExecContext(ctx, `DELETE FROM libraries WHERE id IN ('lib_del_rma', 'lib_del_loc')`); err != nil {
			t.Fatalf("delete libraries: %v", err)
		}

		// AllLibraries=true SubUser MUST NOT receive any buffered events from deleted libraries.
		subAllFrames := collectReplay(subAllSess, baseRawID)
		if len(subAllFrames) != 1 || !strings.Contains(subAllFrames[0].Data, "suball-sentinel-1") {
			t.Fatalf("SubAllUser replay after library deletion = %+v, want only sentinel", subAllFrames)
		}
		for _, fr := range subAllFrames {
			for _, forbidden := range []string{"lib_del_rma", delRMAPub, "lib_del_loc", delLocPub, "ser_del_rma", "ser_del_loc"} {
				if strings.Contains(fr.Data, forbidden) {
					t.Fatalf("SubAllUser leaked deleted library %q in %+v", forbidden, fr)
				}
			}
		}

		// Admin also fails closed on deleted libraries (no stale/ghost library replay).
		adminFrames := collectReplay(adminSess, baseRawID)
		for _, fr := range adminFrames {
			for _, forbidden := range []string{"lib_del_rma", delRMAPub, "lib_del_loc", delLocPub, "ser_del_rma", "ser_del_loc"} {
				if strings.Contains(fr.Data, forbidden) {
					t.Fatalf("Admin leaked deleted library %q in %+v", forbidden, fr)
				}
			}
		}
	})

	// 2. Physical library enrolled into union_layers MUST be hidden from non-admin AllLibraries=true
	//    on BOTH live delivery and Last-Event-ID replay.
	t.Run("UnionMemberHiddenOnLiveAndReplay", func(t *testing.T) {
		baseRawID := captureMarkerID(t, subAllSess, "marker-union-base")

		physPub := srv.publicLibraryID(ctx, "lib_phys_mem")
		unionPub := srv.publicLibraryID(ctx, "lib_union_top")

		// Publish catalog events while lib_phys_mem is still standalone so they enter the replay ring.
		srv.NotifyRemoteLibrarySynced("lib_phys_mem")
		srv.publishMetadataChangedEvent(ctx, "lib_phys_mem", "ser_phys_mem", "", false)
		srv.NotifyRemoteLibrarySynced("lib_union_top")

		// Enroll lib_phys_mem into lib_union_top via union_layers.
		if _, err := store.DB().ExecContext(ctx,
			`INSERT INTO union_layers(union_library_id, member_library_id, priority, created_at) VALUES('lib_union_top', 'lib_phys_mem', 0, ?)`,
			now,
		); err != nil {
			t.Fatalf("insert union_layers: %v", err)
		}

		// Replay check: SubAllUser sees union_top event, ZERO events for hidden member lib_phys_mem.
		replayFrames := collectReplay(subAllSess, baseRawID)
		sawUnion := false
		for _, fr := range replayFrames {
			for _, forbidden := range []string{"lib_phys_mem", physPub, "ser_phys_mem"} {
				if strings.Contains(fr.Data, forbidden) {
					t.Fatalf("SubAllUser replay leaked hidden union member %q in %+v", forbidden, fr)
				}
			}
			if strings.Contains(fr.Data, unionPub) {
				sawUnion = true
			}
		}
		if !sawUnion {
			t.Fatalf("SubAllUser replay missed visible union library %q; got %+v", unionPub, replayFrames)
		}

		// Live check: connect live stream as SubAllUser, publish events for enrolled union member
		// (both via publishers and directly via publishCatalogSSEEvent to exercise allowCatalogSSEEvent).
		liveCtx, liveCancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer liveCancel()
		liveReq, _ := http.NewRequestWithContext(liveCtx, http.MethodGet, ts.URL+"/sse/v1/events", nil)
		liveReq.AddCookie(&http.Cookie{Name: sessionCookieName, Value: subAllSess})
		liveResp, err := http.DefaultClient.Do(liveReq)
		if err != nil {
			t.Fatalf("open live SSE: %v", err)
		}
		defer liveResp.Body.Close()
		rd := bufio.NewReader(liveResp.Body)
		readSSEConnected(t, rd)

		srv.NotifyRemoteLibrarySynced("lib_phys_mem")
		srv.publishMetadataChangedEvent(ctx, "lib_phys_mem", "ser_phys_live", "", false)
		srv.publishCatalogSSEEvent(ctx, "LibraryChanged", map[string]any{"libraryId": physPub}, "lib_phys_mem", database.ProviderLocal, false)
		srv.sse.PublishForUser(subAllUser.ID, "ReadProgressChanged", map[string]any{"bookId": "live-sentinel-union"})

		next := readNextSSEFrame(t, rd)
		if next.Event != "ReadProgressChanged" || !strings.Contains(next.Data, "live-sentinel-union") {
			t.Fatalf("SubAllUser live stream leaked hidden union member event before sentinel: %+v", next)
		}
	})
}

func TestSSE_BootEpochAndZeroSeqResyncID(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	store, err := database.OpenTestStore(t, filepath.Join(tmpDir, "sse-epoch.db"))
	if err != nil {
		t.Fatalf("OpenTestStore: %v", err)
	}
	defer store.Close()

	if _, err := store.ClaimAdmin(ctx, "epochadmin", "EpochPass12345!"); err != nil {
		t.Fatalf("ClaimAdmin: %v", err)
	}
	adminSess, _, err := store.CreateSessionForUser(ctx, database.PrimaryAdminUserID, "epochadmin", true, "epoch-admin")
	if err != nil {
		t.Fatalf("CreateSessionForUser: %v", err)
	}
	adminKey, _, err := store.CreateAPIKeyForUser(ctx, database.PrimaryAdminUserID, "epoch-admin-key")
	if err != nil {
		t.Fatalf("CreateAPIKeyForUser: %v", err)
	}
	if err := store.SetSetting(ctx, "allow_downstream_mount", "true"); err != nil {
		t.Fatalf("enable allow_downstream_mount: %v", err)
	}
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib_epoch_mount", Name: "EpochMountLib", ProviderType: database.ProviderLocal,
		RootCID: "local:" + filepath.Join(tmpDir, "mount"), RootPath: filepath.Join(tmpDir, "mount"), Enabled: true,
	}); err != nil {
		t.Fatalf("UpsertLibrary: %v", err)
	}

	openStream := func(t *testing.T, baseURL, path, sess, apiKey, lastEventID string) (*http.Response, *bufio.Reader, context.CancelFunc) {
		t.Helper()
		reqCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, baseURL+path, nil)
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		if sess != "" {
			req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: sess})
		}
		if apiKey != "" {
			req.Header.Set("X-API-Key", apiKey)
		}
		if lastEventID != "" {
			req.Header.Set("Last-Event-ID", lastEventID)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			cancel()
			t.Fatalf("GET %s: %v", path, err)
		}
		if resp.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			cancel()
			t.Fatalf("GET %s status=%d body=%s", path, resp.StatusCode, string(body))
		}
		rd := bufio.NewReader(resp.Body)
		readSSEConnected(t, rd)
		return resp, rd, cancel
	}

	// Process 1: capture the wire Last-Event-ID of event #5.
	srv1 := New(store, nil, nil, nil, nil, nil, nil, nil, RuntimeInfo{DataDir: tmpDir}, nil)
	ts1 := httptest.NewServer(srv1.Handler())
	resp1, rd1, cancel1 := openStream(t, ts1.URL, "/sse/v1/events", adminSess, "", "")
	var oldFrame parsedSSEFrame
	for i := 1; i <= 5; i++ {
		srv1.sse.PublishForUser(database.PrimaryAdminUserID, "ReadProgressChanged", map[string]any{"proc": 1, "n": i})
		oldFrame = readNextSSEFrame(t, rd1)
	}
	resp1.Body.Close()
	cancel1()
	ts1.Close()
	srv1.Close()
	if oldFrame.ID != 5 || oldFrame.RawID == "" {
		t.Fatalf("proc1 5th frame = %+v, want ID=5 with non-empty RawID", oldFrame)
	}

	// 1. Simulated server restart (new Server / sseHub with new bootEpoch):
	//    Even when the new process has already advanced to nextSeq=6 >= oldSeq=5,
	//    reconnecting with proc1's Last-Event-ID MUST emit event=resync (never silent replay).
	t.Run("RestartedHubWithHigherSeqEmitsResync", func(t *testing.T) {
		srv2 := New(store, nil, nil, nil, nil, nil, nil, nil, RuntimeInfo{DataDir: tmpDir}, nil)
		defer srv2.Close()
		ts2 := httptest.NewServer(srv2.Handler())
		defer ts2.Close()

		for i := 1; i <= 6; i++ {
			srv2.sse.PublishForUser(database.PrimaryAdminUserID, "ReadProgressChanged", map[string]any{"proc": 2, "n": i})
		}
		resp2, rd2, cancel2 := openStream(t, ts2.URL, "/sse/v1/events", adminSess, "", oldFrame.RawID)
		defer resp2.Body.Close()
		defer cancel2()

		fr := readNextSSEFrame(t, rd2)
		if fr.Event != "resync" || !strings.Contains(fr.Data, `"server_restarted"`) {
			t.Fatalf("restarted hub frame = %+v, want event=resync reason=server_restarted", fr)
		}
		if fr.ID != 6 || fr.RawID == "" || fr.RawID == oldFrame.RawID || !strings.HasSuffix(fr.RawID, ":6") {
			t.Fatalf("restarted hub resync id = %q (seq=%d), want <newEpoch>:6", fr.RawID, fr.ID)
		}
	})

	// 2. Fresh hub at currentSeq == 0:
	//    resync MUST emit id: <bootEpoch>:0 so browsers overwrite stale lastEventId
	//    and subsequent reconnects with that ID do NOT loop back into resync.
	t.Run("ZeroSeqResyncEmitsEpochZeroIDAndResetsClient", func(t *testing.T) {
		srv3 := New(store, nil, nil, nil, nil, nil, nil, nil, RuntimeInfo{DataDir: tmpDir}, nil)
		defer srv3.Close()
		ts3 := httptest.NewServer(srv3.Handler())
		defer ts3.Close()

		resp3, rd3, cancel3 := openStream(t, ts3.URL, "/sse/v1/events", adminSess, "", oldFrame.RawID)
		resyncFr := readNextSSEFrame(t, rd3)
		resp3.Body.Close()
		cancel3()

		if resyncFr.Event != "resync" || !strings.Contains(resyncFr.Data, `"server_restarted"`) {
			t.Fatalf("zero-seq resync frame = %+v, want event=resync reason=server_restarted", resyncFr)
		}
		epoch3, seqStr, hasColon := strings.Cut(resyncFr.RawID, ":")
		if !hasColon || epoch3 == "" || seqStr != "0" {
			t.Fatalf("zero-seq resync MUST emit id: <bootEpoch>:0, got RawID=%q (frame=%+v)", resyncFr.RawID, resyncFr)
		}

		// Reconnect immediately using the received <bootEpoch>:0 while currentSeq is still 0:
		// MUST NOT trigger another resync; next live event arrives cleanly as <bootEpoch>:1.
		resp4, rd4, cancel4 := openStream(t, ts3.URL, "/sse/v1/events", adminSess, "", resyncFr.RawID)
		defer resp4.Body.Close()
		defer cancel4()

		srv3.sse.PublishForUser(database.PrimaryAdminUserID, "ReadProgressChanged", map[string]any{"bookId": "after-zero-resync"})
		liveFr := readNextSSEFrame(t, rd4)
		if liveFr.Event != "ReadProgressChanged" || !strings.Contains(liveFr.Data, "after-zero-resync") {
			t.Fatalf("reconnect with <bootEpoch>:0 got %+v, want live ReadProgressChanged (not repeated resync)", liveFr)
		}
		if liveFr.RawID != epoch3+":1" || liveFr.ID != 1 {
			t.Fatalf("live frame after zero-resync = %+v, want id=%s:1", liveFr, epoch3)
		}

		// Mount SSE at currentSeq == 0 on a brand-new hub MUST also emit id: <bootEpoch>:0.
		srv4 := New(store, nil, nil, nil, nil, nil, nil, nil, RuntimeInfo{DataDir: tmpDir}, nil)
		defer srv4.Close()
		ts4 := httptest.NewServer(srv4.Handler())
		defer ts4.Close()

		libPub := srv4.publicLibraryID(ctx, "lib_epoch_mount")
		mResp, mRd, mCancel := openStream(t, ts4.URL, "/api/v1/mount/libraries/"+libPub+"/events", "", adminKey, oldFrame.RawID)
		mResync := readNextSSEFrame(t, mRd)
		mResp.Body.Close()
		mCancel()
		mEpoch, mSeqStr, mHasColon := strings.Cut(mResync.RawID, ":")
		if mResync.Event != "resync" || !mHasColon || mEpoch == "" || mSeqStr != "0" {
			t.Fatalf("mount zero-seq resync = %+v, want event=resync id=<bootEpoch>:0", mResync)
		}
	})
}
