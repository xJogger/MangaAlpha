package httpserver

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/kobo"
)

func TestKoboInitializationTemplateModesAndUnknownRoutes(t *testing.T) {
	t.Parallel()
	f := newKoboHTTPFixture(t)
	const owner = "fixture-owner"
	devicePath, _ := f.createDevice(owner, map[string]any{"name": "Init Test Device"})

	getInit := func() map[string]string {
		t.Helper()
		rec := f.request("GET", devicePath+"/v1/initialization", "", nil, nil, 200)
		return koboTestDecode[map[string]map[string]string](t, rec)["Resources"]
	}

	assertCoreAndKeys := func(t *testing.T, res map[string]string, wantOrigin, wantBase string) {
		t.Helper()
		if len(res) < 120 {
			t.Fatalf("initialization Resources has %d keys, want >= 120", len(res))
		}
		for _, oldWrong := range []string{"device_auth_refresh", "get_tests", "analytics_event", "loyalty_benefits"} {
			if _, exists := res[oldWrong]; exists {
				t.Fatalf("old misspelled resource key %q must not exist", oldWrong)
			}
		}
		for _, required := range []string{"library_metadata", "library_items", "device_refresh", "get_tests_request", "post_analytics_event", "user_loyalty_benefits"} {
			if res[required] == "" {
				t.Fatalf("required resource key %q missing or empty", required)
			}
		}
		if res["image_host"] != wantOrigin {
			t.Fatalf("image_host = %q, want pure origin %q", res["image_host"], wantOrigin)
		}
		if strings.Contains(res["image_host"], "/kobo/") {
			t.Fatalf("image_host must not include /kobo/{token}: %q", res["image_host"])
		}
		wantCore := map[string]string{
			"image_url_template":         wantBase + "/v1/books/{ImageId}/thumbnail/{Width}/{Height}/{IsGreyscale}/image.jpg",
			"image_url_quality_template": wantBase + "/v1/books/{ImageId}/thumbnail/{Width}/{Height}/{Quality}/{IsGreyscale}/image.jpg",
			"library_sync":               wantBase + "/v1/library/sync",
			"delete_entitlement":         wantBase + "/v1/library/{RevisionId}",
			"library_metadata":           wantBase + "/v1/library/{Ids}/metadata",
			"reading_state":              wantBase + "/v1/library/{Ids}/state",
			"book_download":              wantBase + "/v1/books/{RevisionId}/download",
			"user_wishlist":              wantBase + "/v1/user/wishlist",
			"user_recommendations":       wantBase + "/v1/user/recommendations",
		}
		for k, want := range wantCore {
			if res[k] != want {
				t.Fatalf("core resource %q = %q, want %q", k, res[k], want)
			}
		}
	}

	// Default mode: offline_compat_enabled=true, kobo_compat_host="" -> auxiliary endpoints point to local device base.
	wantOrigin := "http://kobo.example.test"
	wantBase := wantOrigin + devicePath
	res := getInit()
	assertCoreAndKeys(t, res, wantOrigin, wantBase)
	if res["device_auth"] != wantBase+"/v1/auth/device" ||
		res["device_refresh"] != wantBase+"/v1/auth/refresh" ||
		res["user_profile"] != wantBase+"/v1/user/profile" ||
		res["get_tests_request"] != wantBase+"/v1/analytics/gettests" ||
		res["post_analytics_event"] != wantBase+"/v1/analytics/event" ||
		res["user_loyalty_benefits"] != wantBase+"/v1/user/loyalty/benefits" ||
		res["deals"] != wantBase+"/v1/deals" ||
		res["tags"] != wantBase+"/v1/library/tags" ||
		res["library_items"] != wantBase+"/v1/user/library" ||
		res["dictionary_host"] != wantBase ||
		res["userguide_host"] != wantBase ||
		res["reading_services_host"] != wantOrigin {
		t.Fatalf("offline self-hosted mode did not rewrite auxiliary endpoints properly: device_refresh=%q get_tests_request=%q post_analytics_event=%q library_items=%q dictionary_host=%q userguide_host=%q reading_services_host=%q",
			res["device_refresh"], res["get_tests_request"], res["post_analytics_event"], res["library_items"], res["dictionary_host"], res["userguide_host"], res["reading_services_host"])
	}

	// Reject invalid kobo_compat_host values.
	f.jsonRequest("PUT", "/admin/api/settings", owner, map[string]any{"kobo_compat_host": "ftp://bad.example.test"}, 400)
	f.jsonRequest("PUT", "/admin/api/settings", owner, map[string]any{"kobo_compat_host": "https://kb.malpha.cc?q=1"}, 400)

	// Compat host mode: offline_compat_enabled=true, kobo_compat_host="https://kb.malpha.cc/" (trailing slash trimmed).
	f.jsonRequest("PUT", "/admin/api/settings", owner, map[string]any{
		"kobo_offline_compat_enabled": true,
		"kobo_compat_host":            "https://kb.malpha.cc/",
		"kobo_base_url":               "https://reader.example.test/subpath/",
	}, 200)
	settings := koboTestDecode[map[string]string](t, f.request("GET", "/admin/api/settings", owner, nil, nil, 200))
	if settings["kobo_compat_host"] != "https://kb.malpha.cc" {
		t.Fatalf("normalized kobo_compat_host = %q, want https://kb.malpha.cc", settings["kobo_compat_host"])
	}
	res = getInit()
	assertCoreAndKeys(t, res, "https://reader.example.test", "https://reader.example.test/subpath"+devicePath)
	if res["device_auth"] != "https://kb.malpha.cc/v1/auth/device" ||
		res["device_refresh"] != "https://kb.malpha.cc/v1/auth/refresh" ||
		res["get_tests_request"] != "https://kb.malpha.cc/v1/analytics/gettests" ||
		res["post_analytics_event"] != "https://kb.malpha.cc/v1/analytics/event" ||
		res["tags"] != "https://kb.malpha.cc/v1/library/tags" ||
		res["dictionary_host"] != "https://kb.malpha.cc" ||
		res["userguide_host"] != "https://kb.malpha.cc" ||
		res["reading_services_host"] != "https://kb.malpha.cc" {
		t.Fatalf("compat host mode did not rewrite auxiliary endpoints: device_refresh=%q tags=%q dictionary_host=%q userguide_host=%q reading_services_host=%q",
			res["device_refresh"], res["tags"], res["dictionary_host"], res["userguide_host"], res["reading_services_host"])
	}

	// Offline compat disabled mode: keeps official Kobo domains for auxiliary endpoints, still returns 120+ keys + core local endpoints.
	f.jsonRequest("PUT", "/admin/api/settings", owner, map[string]any{
		"kobo_offline_compat_enabled": false,
		"kobo_base_url":               "",
	}, 200)
	res = getInit()
	assertCoreAndKeys(t, res, wantOrigin, wantBase)
	if res["device_auth"] != "https://storeapi.kobo.com/v1/auth/device" ||
		res["device_refresh"] != "https://storeapi.kobo.com/v1/auth/refresh" ||
		res["get_tests_request"] != "https://storeapi.kobo.com/v1/analytics/gettests" ||
		res["post_analytics_event"] != "https://storeapi.kobo.com/v1/analytics/event" ||
		res["library_items"] != "https://storeapi.kobo.com/v1/user/library" ||
		res["dictionary_host"] != "https://ereaderfiles.kobo.com" ||
		res["userguide_host"] != "https://ereaderfiles.kobo.com" ||
		res["reading_services_host"] != "https://readingservices.kobo.com" {
		t.Fatalf("offline disabled mode did not preserve official Kobo domains: device_refresh=%q library_items=%q dictionary_host=%q userguide_host=%q reading_services_host=%q",
			res["device_refresh"], res["library_items"], res["dictionary_host"], res["userguide_host"], res["reading_services_host"])
	}

	// Unknown routes & stub routes always return 200 OK for valid tokens, and 401 for invalid tokens.
	for _, listEP := range []string{"/v1/user/loyalty/benefits", "/v1/deals", "/v1/library/tags", "/v1/user/wishlist", "/v1/user/recommendations"} {
		rec := f.request("GET", devicePath+listEP, "", nil, nil, 200)
		if strings.TrimSpace(rec.Body.String()) != "[]" {
			t.Fatalf("GET %s body = %q, want []", listEP, rec.Body.String())
		}
		f.request("GET", "/kobo/invalid-token"+listEP, "", nil, nil, 401)
	}
	for _, unknown := range []struct{ method, ep string }{
		{"GET", "/v1/unknown/endpoint"},
		{"POST", "/v1/custom/telemetry"},
		{"DELETE", "/v1/library/tags/arbitrary-tag"},
		{"POST", "/v1/library/tags"},
		{"POST", "/v1/analytics/event"},
		{"POST", "/v1/auth/device"},
		{"POST", "/v1/auth/refresh"},
		{"GET", "/v1/user/profile"},
	} {
		rec := f.request(unknown.method, devicePath+unknown.ep, "", nil, nil, 200)
		if !json.Valid(rec.Body.Bytes()) {
			t.Fatalf("%s %s returned invalid JSON: %q", unknown.method, unknown.ep, rec.Body.String())
		}
		f.request(unknown.method, "/kobo/invalid-token"+unknown.ep, "", nil, nil, 401)
	}
	// DELETE /v1/library/{itemID} is a dedicated endpoint that returns 204 even for unknown IDs.
	f.request("DELETE", devicePath+"/v1/library/arbitrary-rev", "", nil, nil, 204)
	f.request("DELETE", "/kobo/invalid-token/v1/library/arbitrary-rev", "", nil, nil, 401)
}
func TestKoboBaseURLPortRestorationAndProxySafety(t *testing.T) {
	t.Parallel()
	f := newKoboHTTPFixture(t)
	devicePath, _ := f.createDevice("fixture-owner", map[string]any{"name": "Port Test Device"})

	runInit := func(host string, localAddr net.Addr, headers map[string]string) string {
		t.Helper()
		r := httptest.NewRequest(http.MethodGet, devicePath+"/v1/initialization", nil)
		r.Host = host
		r.RemoteAddr = "127.0.0.1:45678"
		if localAddr != nil {
			r = r.WithContext(context.WithValue(r.Context(), http.LocalAddrContextKey, localAddr))
		}
		for k, v := range headers {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		f.server.Handler().ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			t.Fatalf("host=%q status=%d body=%s", host, w.Code, w.Body.String())
		}
		res := koboTestDecode[map[string]map[string]string](t, w)["Resources"]
		return res["image_host"]
	}

	lan25600 := &net.TCPAddr{IP: net.ParseIP("10.0.0.10"), Port: 25600}
	v6Local := &net.TCPAddr{IP: net.ParseIP("::1"), Port: 25600}
	directPublic := &net.TCPAddr{IP: net.ParseIP("203.0.113.10"), Port: 25600}
	http80 := &net.TCPAddr{IP: net.ParseIP("10.0.0.10"), Port: 80}

	cases := []struct {
		name      string
		host      string
		localAddr net.Addr
		headers   map[string]string
		want      string
	}{
		{"private IPv4 10.x restores port", "10.0.0.10", lan25600, nil, "http://10.0.0.10:25600"},
		{"private IPv4 172.16.x restores port", "172.16.0.5", lan25600, nil, "http://172.16.0.5:25600"},
		{"loopback IPv4 restores port", "127.0.0.1", lan25600, nil, "http://127.0.0.1:25600"},
		{"localhost restores port", "localhost", lan25600, nil, "http://localhost:25600"},
		{"link-local IPv4 restores port", "169.254.1.9", lan25600, nil, "http://169.254.1.9:25600"},
		{"loopback IPv6 restores port", "[::1]", v6Local, nil, "http://[::1]:25600"},
		{"direct local IP match restores port", "203.0.113.10", directPublic, nil, "http://203.0.113.10:25600"},
		{"standard port 80 not appended", "10.0.0.10", http80, nil, "http://10.0.0.10"},
		{"explicit port preserved", "10.0.0.10:8080", lan25600, nil, "http://10.0.0.10:8080"},
		{"public domain NEVER gets port appended", "manga.example.com", lan25600, nil, "http://manga.example.com"},
		{"unrelated public IP NEVER gets port appended", "203.0.113.99", lan25600, nil, "http://203.0.113.99"},
		{"Forwarded header suppresses port append", "10.0.0.10", lan25600, map[string]string{"Forwarded": "proto=http"}, "http://10.0.0.10"},
		{"X-Forwarded-Host suppresses port append", "10.0.0.10", lan25600, map[string]string{"X-Forwarded-Host": "10.0.0.10"}, "http://10.0.0.10"},
		{"X-Forwarded-Port suppresses port append", "10.0.0.10", lan25600, map[string]string{"X-Forwarded-Port": "80"}, "http://10.0.0.10"},
		{"X-Forwarded-Proto suppresses port append", "10.0.0.10", lan25600, map[string]string{"X-Forwarded-Proto": "https"}, "https://10.0.0.10"},
		{"X-Forwarded-For suppresses port append", "10.0.0.10", lan25600, map[string]string{"X-Forwarded-For": "203.0.113.5"}, "http://10.0.0.10"},
		{"X-Real-IP suppresses port append", "10.0.0.10", lan25600, map[string]string{"X-Real-IP": "203.0.113.5"}, "http://10.0.0.10"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := runInit(tc.host, tc.localAddr, tc.headers); got != tc.want {
				t.Fatalf("image_host = %q, want %q", got, tc.want)
			}
		})
	}
}
func TestKoboOfflineCompatEreader404ReadingServicesAndOIDC(t *testing.T) {
	f := newKoboHTTPFixture(t)
	const owner = "fixture-owner"
	devicePath, deviceID := f.createDevice(owner, map[string]any{"name": "Offline Compat Device"})
	wantOrigin := "http://kobo.example.test"
	wantBase := wantOrigin + devicePath

	// 1. Static font/userguide/dictionary paths MUST return 404 both inside /kobo/{token}
	// (never falling into koboFallbackOK 200 {}) and at root when offline compat is enabled
	// (never redirecting 302/307 to /login).
	static404Paths := []string{
		"/ereader",
		"/ereader/",
		"/ereader/fonts/kobo-serif.ttf",
		"/userguide",
		"/userguide/en/guide.pdf",
		"/dictionaries",
		"/dictionaries/dicthtml-en.zip",
	}
	for _, p := range static404Paths {
		for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodPost} {
			recKobo := f.request(method, devicePath+p, "", nil, nil, http.StatusNotFound)
			if strings.TrimSpace(recKobo.Body.String()) == "{}" {
				t.Fatalf("%s %s%s unexpectedly returned koboFallbackOK JSON", method, devicePath, p)
			}
			f.request(method, "/kobo/invalid-token"+p, "", nil, nil, http.StatusUnauthorized)

			recRoot := f.request(method, p, "", nil, nil, http.StatusNotFound)
			if recRoot.Header().Get("Location") != "" {
				t.Fatalf("root %s %s redirected to %q instead of 404", method, p, recRoot.Header().Get("Location"))
			}
			if recRoot.Header().Get("Cache-Control") != "private, no-store" || recRoot.Header().Get("Referrer-Policy") != "no-referrer" {
				t.Fatalf("root %s %s missing no-store/no-referrer headers: cc=%q rp=%q",
					method, p, recRoot.Header().Get("Cache-Control"), recRoot.Header().Get("Referrer-Policy"))
			}
		}
	}

	// 2. Reading Services stateless compatibility endpoints work both at root (no auth) and under /kobo/{token},
	// discard oversized bodies safely, and NEVER relax auth on Komga /api/v1/* or /api/v2/* routes.
	rsCases := []struct {
		method string
		path   string
		body   string
		want   string
	}{
		{http.MethodGet, "/api/v3/content/checkforchanges", "", `[]`},
		{http.MethodPost, "/api/v3/content/checkforchanges", `{"syncToken":"x"}`, `[]`},
		{http.MethodGet, "/api/v3/content/book-123/annotations", "", `{"annotations":[]}`},
		{http.MethodPatch, "/api/v3/content/book-123/annotations", `{"updatedAnnotations":[]}`, `{"annotations":[]}`},
		{http.MethodGet, "/api/v3/content/book-123/annotations/ann-9/attachments", "", `{}`},
		{http.MethodPost, "/api/v3/content/book-123/annotations/ann-9/attachments/blob.png", strings.Repeat("A", 128<<10), `{}`},
		{http.MethodPost, "/api/v1/ReadingSessions", `{"ReadingSessions":[{"Id":"s1"}]}`, `{"result":"Success"}`},
		{http.MethodGet, "/api/v1/ReadingSessions", "", `{"result":"Success"}`},
		{http.MethodGet, "/api/UserStorage/Metadata", "", `[]`},
		{http.MethodGet, "/api/UserStorage/Metadata/sync/items", "", `[]`},
	}
	for _, tc := range rsCases {
		for _, target := range []string{tc.path, devicePath + tc.path} {
			var body io.Reader
			if tc.body != "" {
				body = strings.NewReader(tc.body)
			}
			rec := f.request(tc.method, target, "", body, nil, http.StatusOK)
			if strings.TrimSpace(rec.Body.String()) != tc.want {
				t.Fatalf("%s %s body = %q, want %q", tc.method, target, rec.Body.String(), tc.want)
			}
			if rec.Header().Get("Cache-Control") != "private, no-store" || rec.Header().Get("Referrer-Policy") != "no-referrer" {
				t.Fatalf("%s %s missing security headers: cc=%q rp=%q",
					tc.method, target, rec.Header().Get("Cache-Control"), rec.Header().Get("Referrer-Policy"))
			}
		}
		f.request(tc.method, "/kobo/invalid-token"+tc.path, "", nil, nil, http.StatusUnauthorized)
	}

	// Non-matching root Reading Services variants and adjacent Komga API endpoints MUST stay 401.
	for _, protected := range []string{
		"/api/v3/content//annotations",
		"/api/v3/content/book-123/annotations/extra",
		"/api/v3/content/book-123/sub/annotations",
		"/api/v3/content/book-123/annotations//attachments",
		"/api/UserStorage/MetadataOther",
		"/api/v1/books",
		"/api/v1/series",
		"/api/v1/libraries",
		"/api/v1/readlists",
		"/api/v2/users/me",
	} {
		f.request(http.MethodGet, protected, "", nil, nil, http.StatusUnauthorized)
	}

	// 3. OIDC offline stubs under /kobo/{token}.
	oidcRec := f.request(http.MethodGet, devicePath+"/.well-known/openid-configuration", "", nil, nil, http.StatusOK)
	oidc := koboTestDecode[map[string]string](t, oidcRec)
	if oidc["authorization_endpoint"] != wantBase+"/oauth/authorize" ||
		oidc["token_endpoint"] != wantBase+"/oauth/token" ||
		oidc["userinfo_endpoint"] != wantBase+"/oauth/userinfo" {
		t.Fatalf("unexpected OIDC configuration: %+v", oidc)
	}
	f.request(http.MethodGet, "/kobo/invalid-token/.well-known/openid-configuration", "", nil, nil, http.StatusUnauthorized)

	authOK := f.request(http.MethodGet, devicePath+"/oauth/authorize?state=abc-123_XYZ", "", nil, nil, http.StatusFound)
	if got := authOK.Header().Get("Location"); got != "kobo://UserAuthenticated?code=offline&state=abc-123_XYZ" {
		t.Fatalf("oauth authorize Location = %q, want kobo://UserAuthenticated?code=offline&state=abc-123_XYZ", got)
	}
	authCRLF := f.request(http.MethodGet, devicePath+"/oauth/authorize?state=ok%0d%0aSet-Cookie:%20evil=1%20%E4%B8%AD%E6%96%87", "", nil, nil, http.StatusFound)
	loc := authCRLF.Header().Get("Location")
	if !strings.HasPrefix(loc, "kobo://UserAuthenticated?code=offline&state=") {
		t.Fatalf("unexpected sanitized redirect Location: %q", loc)
	}
	if strings.ContainsAny(loc, "\r\n ") || authCRLF.Header().Get("Set-Cookie") != "" {
		t.Fatalf("CRLF/space header injection leaked in Location=%q Set-Cookie=%q", loc, authCRLF.Header().Get("Set-Cookie"))
	}
	if strings.Contains(loc, "中文") || !strings.Contains(loc, "%E4%B8%AD%E6%96%87") {
		t.Fatalf("non-ASCII state was not QueryEscaped: %q", loc)
	}
	f.request(http.MethodGet, "/kobo/invalid-token/oauth/authorize?state=ok", "", nil, nil, http.StatusUnauthorized)

	for _, method := range []string{http.MethodGet, http.MethodPost} {
		tokRec := f.request(method, devicePath+"/oauth/token", "", strings.NewReader("grant_type=authorization_code"), nil, http.StatusOK)
		tok := koboTestDecode[map[string]any](t, tokRec)
		if tok["access_token"] != "offline" || tok["refresh_token"] != "offline" ||
			tok["expires_in"].(float64) != 31536000 || tok["token_type"] != "Bearer" {
			t.Fatalf("%s /oauth/token unexpected payload: %+v", method, tok)
		}
		f.request(method, "/kobo/invalid-token/oauth/token", "", nil, nil, http.StatusUnauthorized)
	}

	userInfoRec := f.request(http.MethodGet, devicePath+"/oauth/userinfo", "", nil, nil, http.StatusOK)
	userInfo := koboTestDecode[map[string]string](t, userInfoRec)
	if userInfo["sub"] != deviceID {
		t.Fatalf("/oauth/userinfo sub = %q, want %q", userInfo["sub"], deviceID)
	}
	f.request(http.MethodGet, "/kobo/invalid-token/oauth/userinfo", "", nil, nil, http.StatusUnauthorized)

	// 4. Disabling kobo_offline_compat_enabled stops intercepting root compat paths:
	// Reading Services API paths return 401 and /ereader|/userguide|/dictionaries redirect to /login.
	f.jsonRequest(http.MethodPut, "/admin/api/settings", owner, map[string]any{"kobo_offline_compat_enabled": false}, http.StatusOK)
	for _, tc := range rsCases {
		f.request(tc.method, tc.path, "", nil, nil, http.StatusUnauthorized)
	}
	for _, p := range []string{"/ereader/fonts/kobo-serif.ttf", "/userguide/en/guide.pdf", "/dictionaries/dicthtml-en.zip"} {
		rec := f.request(http.MethodGet, p, "", nil, nil, http.StatusTemporaryRedirect)
		if !strings.HasPrefix(rec.Header().Get("Location"), "/login") {
			t.Fatalf("disabled compat root %s redirected to %q, want /login", p, rec.Header().Get("Location"))
		}
		// Inside /kobo/{token}, font/userguide/dictionary paths still return 404 (never 200 {}).
		f.request(http.MethodGet, devicePath+p, "", nil, nil, http.StatusNotFound)
	}
}
func TestKoboDeleteEntitlementAntiZombieRestoreAndCatalogRevision(t *testing.T) {
	t.Parallel()
	f := newKoboHTTPFixture(t)
	ctx := t.Context()
	const owner = "fixture-owner"

	other, err := f.store.CreateUser(ctx, database.CreateUserInput{Username: "kobo-dismiss-foreign", Password: koboFixturePassword})
	if err != nil {
		t.Fatal(err)
	}

	root := t.TempDir()
	if err := f.store.UpsertLibrary(ctx, database.Library{
		ID: "klib-dm", Name: "Dismiss Lib", ProviderType: database.ProviderLocal, RootPath: root, Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	rawZip := koboFixtureZip(t, map[string][]byte{"1.png": koboFixturePNG(t)})
	for _, fn := range []string{"s1-v1.cbz", "s1-v2.cbz", "s2-v1.cbz"} {
		if err := os.WriteFile(filepath.Join(root, fn), rawZip, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	f.sql(`INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id) VALUES
('ser-dm-1','klib-dm','dm1','Dismiss Series 1','s1',2,?,?,'scan'),
('ser-dm-2','klib-dm','dm2','Dismiss Series 2','s2',1,?,?,'scan')`, now, now, now, now)
	f.sql(`INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id) VALUES
('book-dm-1a','ser-dm-1','klib-dm','s1-v1.cbz','','Vol 1.cbz',?,'',1,?,?,'scan'),
('book-dm-1b','ser-dm-1','klib-dm','s1-v2.cbz','','Vol 2.cbz',?,'',2,?,?,'scan'),
('book-dm-2a','ser-dm-2','klib-dm','s2-v1.cbz','','Vol 1.cbz',?,'',1,?,?,'scan')`,
		len(rawZip), now, now, len(rawZip), now, now, len(rawZip), now, now)

	col := koboTestDecode[map[string]any](t, f.jsonRequest("POST", "/api/v1/collections", owner,
		map[string]any{"name": "Dismiss Col", "seriesIds": []string{"ser-dm-1", "ser-dm-2"}}, 200))
	colID := col["id"].(string)
	f.jsonRequest("PATCH", "/api/v1/collections/"+colID, owner, map[string]bool{"koboSync": true}, 204)

	uploadRes := koboTestDecode[map[string]any](t, f.upload(owner, bytes.NewReader(koboFixtureEPUB(t)), "", 201))
	uploadID := uploadRes["id"].(string)

	devAPath, devAID := f.createDevice(owner, map[string]any{"name": "Kobo Device A"})
	devBPath, devBID := f.createDevice(owner, map[string]any{"name": "Kobo Device B"})

	// 1. Verify /v1/initialization always overrides delete_entitlement in both offline compat modes.
	for _, compatOn := range []bool{true, false} {
		f.jsonRequest("PUT", "/admin/api/settings", owner, map[string]any{"kobo_offline_compat_enabled": compatOn}, 200)
		initBody := koboTestDecode[map[string]map[string]string](t, f.request("GET", devAPath+"/v1/initialization", "", nil, nil, 200))
		wantDel := "http://kobo.example.test" + devAPath + "/v1/library/{RevisionId}"
		if got := initBody["Resources"]["delete_entitlement"]; got != wantDel {
			t.Fatalf("compat=%v delete_entitlement = %q, want %q", compatOn, got, wantDel)
		}
	}

	type syncEntry struct {
		NewEntitlement *struct {
			BookEntitlement struct {
				ID        string `json:"Id"`
				IsRemoved bool   `json:"IsRemoved"`
			} `json:"BookEntitlement"`
		} `json:"NewEntitlement"`
		ChangedEntitlement *struct {
			BookEntitlement struct {
				ID        string `json:"Id"`
				IsRemoved bool   `json:"IsRemoved"`
			} `json:"BookEntitlement"`
		} `json:"ChangedEntitlement"`
		ChangedReadingState *struct {
			ReadingState struct {
				EntitlementID string `json:"EntitlementId"`
			} `json:"ReadingState"`
		} `json:"ChangedReadingState"`
	}
	syncAll := func(path, cursor string) ([]syncEntry, string) {
		t.Helper()
		w := f.request("GET", path+"/v1/library/sync", "", nil, map[string]string{"x-kobo-synctoken": cursor}, 200)
		return koboTestDecode[[]syncEntry](t, w), w.Header().Get("x-kobo-synctoken")
	}
	catalogRev := func() int64 {
		t.Helper()
		var rev int64
		if err := f.store.DB().QueryRowContext(ctx, `SELECT catalog FROM shelf_revision WHERE id=1`).Scan(&rev); err != nil {
			t.Fatal(err)
		}
		return rev
	}

	alias1A := database.KoboAliasID("comic", "book-dm-1a")
	aliasUpload := database.KoboAliasID("upload", uploadID)

	// 2. Initial sync on both devices delivers 3 comics + 1 upload = 4 items.
	initEntriesA, tokA := syncAll(devAPath, "")
	if len(initEntriesA) != 4 {
		t.Fatalf("devA initial sync = %d items, want 4", len(initEntriesA))
	}
	initEntriesB, tokB := syncAll(devBPath, "")
	if len(initEntriesB) != 4 {
		t.Fatalf("devB initial sync = %d items, want 4", len(initEntriesB))
	}

	// 3. Batch DELETE comic + upload on devA returns 204 and does NOT bump shelf_revision.catalog.
	revBefore := catalogRev()
	f.request("DELETE", devAPath+"/v1/library/"+alias1A+","+aliasUpload, "", nil, nil, 204)
	// Backdate dismissed_at and verify duplicate DELETE keeps original timestamp (DO NOTHING, written == 0).
	f.sql(`UPDATE kobo_device_dismissed_items SET dismissed_at=10000 WHERE device_id=? AND item_type='comic' AND item_id='book-dm-1a'`, devAID)
	// Unknown, duplicate, legacy wire ID, and bad double-escaped segment on DELETE must idempotently return 204 (never 404).
	f.request("DELETE", devAPath+"/v1/library/"+alias1A+",unknown-id,%25ZZ,"+url.PathEscape("comic:book-dm-1a"), "", nil, nil, 204)
	var dupKeptTS int64
	if err := f.store.DB().QueryRowContext(ctx, `SELECT dismissed_at FROM kobo_device_dismissed_items WHERE device_id=? AND item_type='comic' AND item_id='book-dm-1a'`, devAID).Scan(&dupKeptTS); err != nil || dupKeptTS != 10000 {
		t.Fatalf("duplicate DELETE refreshed dismissed_at = %d (err=%v), want 10000", dupKeptTS, err)
	}
	if catalogRev() != revBefore {
		t.Fatalf("DELETE /v1/library bumped shelf_revision.catalog: %d -> %d", revBefore, catalogRev())
	}

	// Trailing metadata & state PUT still work for dismissed items.
	f.request("GET", devAPath+"/v1/library/"+alias1A+"/metadata", "", nil, nil, 200)
	f.jsonRequest("PUT", devAPath+"/v1/library/"+alias1A+"/state", "", map[string]any{
		"EntitlementId":   alias1A,
		"LastModified":    time.Now().UTC().Format(time.RFC3339),
		"StatusInfo":      map[string]any{"Status": "Reading"},
		"CurrentBookmark": map[string]any{"ProgressPercent": 50},
	}, 200)

	// 4. Subsequent sync on devA returns 2 ChangedEntitlement(IsRemoved=true); devB is completely unaffected.
	remEntriesA, tokA := syncAll(devAPath, tokA)
	if len(remEntriesA) != 2 {
		t.Fatalf("devA post-DELETE sync = %d items, want 2 removals", len(remEntriesA))
	}
	removedIDs := map[string]bool{}
	for _, e := range remEntriesA {
		if e.ChangedEntitlement == nil || !e.ChangedEntitlement.BookEntitlement.IsRemoved {
			t.Fatalf("expected ChangedEntitlement(IsRemoved=true), got %+v", e)
		}
		removedIDs[e.ChangedEntitlement.BookEntitlement.ID] = true
	}
	if !removedIDs[alias1A] || !removedIDs[aliasUpload] {
		t.Fatalf("unexpected removed IDs: %+v", removedIDs)
	}
	// Device B still keeps all books; it only receives the trailing ChangedReadingState from devA's PUT /state (zero removals!).
	deltaB, tokB := syncAll(devBPath, tokB)
	if len(deltaB) != 1 || deltaB[0].ChangedReadingState == nil || deltaB[0].ChangedReadingState.ReadingState.EntitlementID != alias1A {
		t.Fatalf("devB must not receive removals from devA dismissal (only trailing ChangedReadingState), got %+v", deltaB)
	}
	if deltaB2, _ := syncAll(devBPath, tokB); len(deltaB2) != 0 {
		t.Fatalf("devB second incremental sync must be empty, got %d entries", len(deltaB2))
	}

	// 5. Anti-zombie checks:
	//    (a) Change device conversion profile (ProfileHash change) -> dismissed items must NOT resurrect!
	f.jsonRequest("PATCH", "/admin/api/me/kobo/devices/"+devAID, owner, map[string]any{"gamma": 1.4}, 200)
	profileEntriesA, _ := syncAll(devAPath, tokA)
	for _, e := range profileEntriesA {
		if e.NewEntitlement != nil && (e.NewEntitlement.BookEntitlement.ID == alias1A || e.NewEntitlement.BookEntitlement.ID == aliasUpload) {
			t.Fatalf("dismissed item resurrected after ProfileHash change: %+v", e.NewEntitlement.BookEntitlement)
		}
	}
	//    (b) Foreign/unknown cursor triggering degrade_full_sync -> dismissed items must NOT resurrect!
	foreignTok := base64.StdEncoding.EncodeToString([]byte(`{"version":"1-1-0","data":{"rawKoboStoreToken":"foreign"}}`))
	fullEntriesA, tokA := syncAll(devAPath, foreignTok)
	if len(fullEntriesA) != 2 {
		t.Fatalf("degrade_full_sync returned %d items, want only 2 non-dismissed items", len(fullEntriesA))
	}
	for _, e := range fullEntriesA {
		if e.NewEntitlement != nil && (e.NewEntitlement.BookEntitlement.ID == alias1A || e.NewEntitlement.BookEntitlement.ID == aliasUpload) {
			t.Fatalf("dismissed item resurrected after degrade_full_sync: %+v", e.NewEntitlement.BookEntitlement)
		}
	}

	// 6. Account API: devices list dismissedCount, dismissed list, auth isolation, invalid restore, zero catalog bump.
	revBefore = catalogRev()
	devList := koboTestDecode[map[string]any](t, f.request("GET", "/admin/api/me/kobo/devices", owner, nil, nil, 200))
	devCounts := map[string]int{}
	for _, rawDev := range devList["devices"].([]any) {
		d := rawDev.(map[string]any)
		devCounts[d["id"].(string)] = int(d["dismissedCount"].(float64))
	}
	if devCounts[devAID] != 2 || devCounts[devBID] != 0 {
		t.Fatalf("devices dismissedCount = %+v, want devA=2 devB=0", devCounts)
	}
	dismissedResp := koboTestDecode[map[string][]map[string]any](t, f.request("GET", "/admin/api/me/kobo/devices/"+devAID+"/dismissed", owner, nil, nil, 200))
	if len(dismissedResp["items"]) != 2 {
		t.Fatalf("GET dismissed items = %+v, want 2", dismissedResp["items"])
	}
	// Foreign user cannot list or restore owner's device.
	f.request("GET", "/admin/api/me/kobo/devices/"+devAID+"/dismissed", other.Username, nil, nil, 404)
	f.jsonRequest("POST", "/admin/api/me/kobo/devices/"+devAID+"/dismissed/restore", other.Username, map[string]any{"all": true}, 404)
	// Invalid restore body returns 400.
	f.jsonRequest("POST", "/admin/api/me/kobo/devices/"+devAID+"/dismissed/restore", owner, map[string]any{}, 400)
	f.jsonRequest("POST", "/admin/api/me/kobo/devices/"+devAID+"/dismissed/restore", owner, map[string]any{
		"items": []map[string]string{{"itemType": "invalid", "itemId": "x"}},
	}, 400)
	if catalogRev() != revBefore {
		t.Fatalf("dismissed list/device list bumped shelf_revision.catalog: %d -> %d", revBefore, catalogRev())
	}

	// Restore both items via all=true so we can test the weak-network boundary cleanly.
	restoreAllRes := koboTestDecode[map[string]int](t, f.jsonRequest("POST", "/admin/api/me/kobo/devices/"+devAID+"/dismissed/restore", owner, map[string]any{"all": true}, 200))
	if restoreAllRes["restoredCount"] != 2 {
		t.Fatalf("restore all restoredCount = %d, want 2", restoreAllRes["restoredCount"])
	}
	if catalogRev() != revBefore {
		t.Fatalf("restore all bumped shelf_revision.catalog: %d -> %d", revBefore, catalogRev())
	}
	restoredSyncA, tokA := syncAll(devAPath, tokA)
	if len(restoredSyncA) != 2 {
		t.Fatalf("sync after restore-all = %d items, want 2 NewEntitlements", len(restoredSyncA))
	}

	// 7. Weak-network boundary: DELETE without calling GET /v1/library/sync, then restore via API,
	//    then incremental sync with the original cursor MUST deliver NewEntitlement!
	f.request("DELETE", devAPath+"/v1/library/"+alias1A, "", nil, nil, 204)
	restoreOneRes := koboTestDecode[map[string]int](t, f.jsonRequest("POST", "/admin/api/me/kobo/devices/"+devAID+"/dismissed/restore", owner, map[string]any{
		"items": []map[string]string{{"itemType": "comic", "itemId": "book-dm-1a"}},
	}, 200))
	if restoreOneRes["restoredCount"] != 1 {
		t.Fatalf("weak-network single restoreCount = %d, want 1", restoreOneRes["restoredCount"])
	}
	weakSyncA, tokA := syncAll(devAPath, tokA)
	if len(weakSyncA) != 1 || weakSyncA[0].NewEntitlement == nil || weakSyncA[0].NewEntitlement.BookEntitlement.ID != alias1A {
		t.Fatalf("weak-network restore incremental sync = %+v, want 1 NewEntitlement for %s", weakSyncA, alias1A)
	}

	// 8. Re-adding to synced list auto-unblocks ONLY newly added items (removing S2 must NOT unblock S1 vol 1).
	f.request("DELETE", devAPath+"/v1/library/"+alias1A, "", nil, nil, 204)
	_, tokA = syncAll(devAPath, tokA) // commit removal of book-dm-1a
	// Remove ser-dm-2 from collection (ser-dm-1 stays in collection).
	f.jsonRequest("PATCH", "/api/v1/collections/"+colID, owner, map[string]any{"seriesIds": []string{"ser-dm-1"}}, 204)
	afterRemoveS2, tokA := syncAll(devAPath, tokA)
	for _, e := range afterRemoveS2 {
		if e.NewEntitlement != nil && e.NewEntitlement.BookEntitlement.ID == alias1A {
			t.Fatalf("removing ser-dm-2 must not resurrect dismissed book-dm-1a")
		}
	}
	// Remove ser-dm-1 then re-add ser-dm-1 -> auto-unblocks book-dm-1a and emits NewEntitlement!
	f.jsonRequest("PATCH", "/api/v1/collections/"+colID, owner, map[string]any{"seriesIds": []string{}}, 204)
	_, tokA = syncAll(devAPath, tokA)
	f.jsonRequest("PATCH", "/api/v1/collections/"+colID, owner, map[string]any{"seriesIds": []string{"ser-dm-1"}}, 204)
	afterReaddS1, tokA := syncAll(devAPath, tokA)
	found1A := false
	for _, e := range afterReaddS1 {
		if e.NewEntitlement != nil && e.NewEntitlement.BookEntitlement.ID == alias1A {
			found1A = true
		}
	}
	if !found1A {
		t.Fatalf("re-adding ser-dm-1 must auto-unblock book-dm-1a and emit NewEntitlement, got %+v", afterReaddS1)
	}

	// 9. Batch-appending into a koboSync=true readlist auto-unblocks book-dm-1a even under weak-network (no intermediate sync).
	rl := koboTestDecode[map[string]any](t, f.jsonRequest("POST", "/api/v1/readlists", owner,
		map[string]any{"name": "Dismiss Sync RL", "bookIds": []string{}}, 200))
	rlID := rl["id"].(string)
	f.jsonRequest("PATCH", "/api/v1/readlists/"+rlID, owner, map[string]bool{"koboSync": true}, 204)
	f.request("DELETE", devAPath+"/v1/library/"+alias1A, "", nil, nil, 204)
	f.jsonRequest("POST", "/api/v1/readlists/batch-append", owner, map[string]any{
		"readlistIds": []string{rlID},
		"bookIds":     []string{"book-dm-1a"},
	}, 200)
	afterRLAppend, tokA := syncAll(devAPath, tokA)
	if len(afterRLAppend) != 1 || afterRLAppend[0].NewEntitlement == nil || afterRLAppend[0].NewEntitlement.BookEntitlement.ID != alias1A {
		t.Fatalf("batch-append to koboSync readlist must auto-unblock book-dm-1a, got %+v", afterRLAppend)
	}

	// 10. Toggling another collection koboSync 0 -> 1 auto-unblocks book-dm-1a.
	col2 := koboTestDecode[map[string]any](t, f.jsonRequest("POST", "/api/v1/collections", owner,
		map[string]any{"name": "Secondary Off Col", "seriesIds": []string{"ser-dm-1"}}, 200))
	col2ID := col2["id"].(string)
	f.request("DELETE", devAPath+"/v1/library/"+alias1A, "", nil, nil, 204)
	_, tokA = syncAll(devAPath, tokA)
	f.jsonRequest("PATCH", "/api/v1/collections/"+col2ID, owner, map[string]bool{"koboSync": true}, 204)
	afterToggle, _ := syncAll(devAPath, tokA)
	if len(afterToggle) != 1 || afterToggle[0].NewEntitlement == nil || afterToggle[0].NewEntitlement.BookEntitlement.ID != alias1A {
		t.Fatalf("toggling col2 koboSync 0->1 must auto-unblock book-dm-1a, got %+v", afterToggle)
	}
}
func TestKoboDeleteEntitlementAntiZombieAndBatchLimit500(t *testing.T) {
	t.Parallel()
	f := newKoboHTTPFixture(t)
	ctx := t.Context()
	const owner = "fixture-owner"
	f.jsonRequest(http.MethodPut, "/admin/api/settings", owner, map[string]any{
		kobo.SettingAutoPreconvertEnabled: false,
	}, http.StatusOK)

	root := t.TempDir()
	cbzRaw := koboFixtureZip(t, map[string][]byte{"001.png": koboFixturePNG(t)})
	for _, lib := range []database.Library{
		{ID: "lib-kz-dis", Name: "DisabledLib", ProviderType: database.ProviderLocal, RootCID: "local:/kz-dis", RootPath: filepath.Join(root, "dis"), Enabled: true},
		{ID: "lib-kz-hid", Name: "HiddenLib", ProviderType: database.ProviderLocal, RootCID: "local:/kz-hid", RootPath: filepath.Join(root, "hid"), Enabled: true},
		{ID: "lib-kz-nsfw", Name: "NSFWLib", ProviderType: database.ProviderLocal, RootCID: "local:/kz-nsfw", RootPath: filepath.Join(root, "nsfw"), Enabled: true},
		{ID: "lib-kz-unauth", Name: "UnauthLib", ProviderType: database.ProviderLocal, RootCID: "local:/kz-unauth", RootPath: filepath.Join(root, "unauth"), Enabled: true},
	} {
		if err := os.MkdirAll(lib.RootPath, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := f.store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	seed := []struct{ lib, dir, ser, book, file string }{
		{"lib-kz-dis", "dis", "ser-kz-dis", "book-kz-dis", "dis.cbz"},
		{"lib-kz-hid", "hid", "ser-kz-hid", "book-kz-hid", "hid.cbz"},
		{"lib-kz-nsfw", "nsfw", "ser-kz-nsfw", "book-kz-nsfw", "nsfw.cbz"},
		{"lib-kz-unauth", "unauth", "ser-kz-unauth", "book-kz-unauth", "unauth.cbz"},
	}
	for _, s := range seed {
		if err := os.WriteFile(filepath.Join(root, s.dir, s.file), cbzRaw, 0o600); err != nil {
			t.Fatal(err)
		}
		f.sql(`INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id) VALUES(?,?,?,?,?,1,?,?,'scan')`,
			s.ser, s.lib, s.ser, s.ser, s.ser, now, now)
		f.sql(`INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id) VALUES(?,?,?,?,?,?,?,'',1,?,?,'scan')`,
			s.book, s.ser, s.lib, s.file, "", s.file, len(cbzRaw), now, now)
	}
	f.sql(`INSERT INTO series_metadata(series_id,is_nsfw,updated_at) VALUES('ser-kz-nsfw',1,?)`, now)

	// Create restricted user allowed lib-kz-dis, lib-kz-hid, lib-kz-nsfw (with allow_nsfw=true, show_nsfw=true), NOT lib-kz-unauth.
	reader, err := f.store.CreateUser(ctx, database.CreateUserInput{
		Username:          "kz-reader",
		Password:          koboFixturePassword,
		AllLibraries:      false,
		AllowedLibraryIDs: []string{"lib-kz-dis", "lib-kz-hid", "lib-kz-nsfw"},
		AllowNSFW:         true,
	})
	if err != nil {
		t.Fatal(err)
	}
	f.sql(`UPDATE users SET show_nsfw=1 WHERE id=?`, reader.ID)

	col := koboTestDecode[map[string]any](t, f.jsonRequest(http.MethodPost, "/api/v1/collections", "kz-reader", map[string]any{
		"name":      "KZ Sync",
		"seriesIds": []string{"ser-kz-dis", "ser-kz-hid", "ser-kz-nsfw"},
	}, http.StatusOK))
	f.jsonRequest(http.MethodPatch, "/api/v1/collections/"+col["id"].(string), "kz-reader", map[string]any{"koboSync": true}, http.StatusNoContent)

	devPath, devID := f.createDevice("kz-reader", map[string]any{"name": "KZ Kobo"})
	type syncEntry struct {
		NewEntitlement *struct {
			BookEntitlement struct {
				ID string `json:"Id"`
			} `json:"BookEntitlement"`
		} `json:"NewEntitlement"`
	}
	syncItems := func(tok string) ([]syncEntry, string) {
		t.Helper()
		hdrs := map[string]string{}
		if tok != "" {
			hdrs["x-kobo-synctoken"] = tok
		}
		res := f.request(http.MethodGet, devPath+"/v1/library/sync", "", nil, hdrs, http.StatusOK)
		return koboTestDecode[[]syncEntry](t, res), res.Header().Get("x-kobo-synctoken")
	}

	initial, tok := syncItems("")
	if len(initial) != 3 {
		t.Fatalf("expected 3 synced items initially, got %d", len(initial))
	}
	aliasDis := database.KoboAliasID("comic", "book-kz-dis")
	aliasHid := database.KoboAliasID("comic", "book-kz-hid")
	aliasNSFW := database.KoboAliasID("comic", "book-kz-nsfw")
	aliasUnauth := database.KoboAliasID("comic", "book-kz-unauth")

	// Soft-hide all three: disable lib-kz-dis, hide lib-kz-hid in user HiddenLibraries, toggle show_nsfw=0.
	f.sql(`UPDATE libraries SET enabled=0 WHERE id='lib-kz-dis'`)
	if _, err := f.store.SetUserHiddenLibraries(ctx, reader.ID, []string{"lib-kz-hid"}); err != nil {
		t.Fatal(err)
	}
	f.sql(`UPDATE users SET show_nsfw=0 WHERE id=?`, reader.ID)

	// Deleting on Kobo while soft-hidden MUST record dismissals (204) AND unauthorized book must be silently ignored (204, zero write).
	f.request(http.MethodDelete, devPath+"/v1/library/"+strings.Join([]string{aliasDis, aliasHid, aliasNSFW, aliasUnauth}, ","), "", nil, nil, http.StatusNoContent)

	var dismissedCount int
	if err := f.store.DB().QueryRowContext(ctx, `SELECT count(*) FROM kobo_device_dismissed_items WHERE device_id=?`, devID).Scan(&dismissedCount); err != nil {
		t.Fatal(err)
	}
	if dismissedCount != 3 {
		t.Fatalf("dismissed count = %d, want 3 (dis/hid/nsfw dismissed, unauth ignored)", dismissedCount)
	}
	var unauthRows int
	if err := f.store.DB().QueryRowContext(ctx, `SELECT count(*) FROM kobo_device_dismissed_items WHERE device_id=? AND item_id='book-kz-unauth'`, devID).Scan(&unauthRows); err != nil {
		t.Fatal(err)
	}
	if unauthRows != 0 {
		t.Fatalf("unauthorized comic unexpectedly dismissed: rows=%d", unauthRows)
	}

	// Re-enable library, unhide personal library, and re-enable show_nsfw=1 -> NONE of the 3 may resurrect as zombies!
	f.sql(`UPDATE libraries SET enabled=1 WHERE id='lib-kz-dis'`)
	if _, err := f.store.SetUserHiddenLibraries(ctx, reader.ID, nil); err != nil {
		t.Fatal(err)
	}
	f.sql(`UPDATE users SET show_nsfw=1 WHERE id=?`, reader.ID)
	afterRestoreVisibility, _ := syncItems(tok)
	for _, ent := range afterRestoreVisibility {
		if ent.NewEntitlement != nil {
			t.Fatalf("zombie resurrection detected after restoring visibility: %+v", ent.NewEntitlement)
		}
	}

	// Batch limit cap: 501 items -> 400 Bad Request (TOO_MANY_ITEMS) with ZERO DB writes!
	f.sql(`DELETE FROM kobo_device_dismissed_items WHERE device_id=?`, devID)
	ids501 := make([]string, 501)
	for i := range ids501 {
		ids501[i] = aliasDis
	}
	w501 := f.request(http.MethodDelete, devPath+"/v1/library/"+strings.Join(ids501, ","), "", nil, nil, http.StatusBadRequest)
	var errResp map[string]string
	if err := json.Unmarshal(w501.Body.Bytes(), &errResp); err != nil || errResp["error"] != "TOO_MANY_ITEMS" {
		t.Fatalf("501-item DELETE body = %s, want error=TOO_MANY_ITEMS", w501.Body.String())
	}
	if err := f.store.DB().QueryRowContext(ctx, `SELECT count(*) FROM kobo_device_dismissed_items WHERE device_id=?`, devID).Scan(&dismissedCount); err != nil {
		t.Fatal(err)
	}
	if dismissedCount != 0 {
		t.Fatalf("501-item DELETE must perform zero DB writes, got %d rows", dismissedCount)
	}

	// Escaped %2C comma batch with 501 items also rejected early with 400 TOO_MANY_ITEMS.
	wEsc := f.request(http.MethodDelete, devPath+"/v1/library/"+strings.Join(ids501, "%2C"), "", nil, nil, http.StatusBadRequest)
	if !strings.Contains(wEsc.Body.String(), "TOO_MANY_ITEMS") {
		t.Fatalf("escaped 501-item DELETE body = %s, want TOO_MANY_ITEMS", wEsc.Body.String())
	}

	// Exact cap 500 items is accepted (204 No Content).
	f.request(http.MethodDelete, devPath+"/v1/library/"+strings.Join(ids501[:500], ","), "", nil, nil, http.StatusNoContent)
	if err := f.store.DB().QueryRowContext(ctx, `SELECT count(*) FROM kobo_device_dismissed_items WHERE device_id=?`, devID).Scan(&dismissedCount); err != nil {
		t.Fatal(err)
	}
	if dismissedCount != 1 {
		t.Fatalf("500-item DELETE should succeed and record deduplicated item, got %d rows", dismissedCount)
	}
}
