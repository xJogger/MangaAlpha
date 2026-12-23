package httpserver

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
)

func TestKomgaV2AuthorRoleOnlyFilterIsAndIsNot(t *testing.T) {
	srv, store := newKMReaderTestServer(t, true)
	handler := srv.Handler()
	ctx := t.Context()

	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib-author", Name: "Author Filter Lib", ProviderType: database.ProviderLocal, RootPath: t.TempDir(), Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, s := range []struct {
		id      string
		name    string
		authors [][2]string
	}{
		{"s-writer", "Writer Only", [][2]string{{"Alice", "writer"}}},
		{"s-artist", "Penciller Only", [][2]string{{"Bob", "penciller"}}},
		{"s-both", "Writer And Penciller", [][2]string{{"Carol", "writer"}, {"Dave", "penciller"}}},
		{"s-none", "No Authors", nil},
	} {
		if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES(?,'lib-author',?,?,?,1,?,?,'scan')`, s.id, s.id, s.name, s.name, now, now); err != nil {
			t.Fatal(err)
		}
		if _, err := store.DB().ExecContext(ctx, `
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id)
VALUES(?,?,'lib-author',?,?,'01.cbz',100,'',1,?,?,'scan')`, "b-"+s.id, s.id, s.id+"/01.cbz", s.id, now, now); err != nil {
			t.Fatal(err)
		}
		for _, a := range s.authors {
			if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series_authors(series_id,name,role) VALUES(?,?,?)`, s.id, a[0], a[1]); err != nil {
				t.Fatal(err)
			}
		}
	}

	postList := func(endpoint string, body any) []string {
		t.Helper()
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, endpoint+"?size=20", bytes.NewReader(raw))
		req.SetBasicAuth("admin", "AdminPass123!")
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("POST %s status=%d body=%s", endpoint, w.Code, w.Body.String())
		}
		var page struct {
			Content []struct {
				ID string `json:"id"`
			} `json:"content"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil {
			t.Fatal(err)
		}
		ids := make([]string, 0, len(page.Content))
		for _, item := range page.Content {
			ids = append(ids, item.ID)
		}
		slices.Sort(ids)
		return ids
	}

	// Series list: role-only is / isNot (case-insensitive) + empty name/role ConstFalse.
	cases := []struct {
		name     string
		endpoint string
		cond     map[string]any
		want     []string
	}{
		{
			name:     "series author is role-only penciller",
			endpoint: "/api/v1/series/list",
			cond:     map[string]any{"author": map[string]any{"operator": "is", "value": map[string]any{"role": "Penciller"}}},
			want:     []string{"s-artist", "s-both"},
		},
		{
			name:     "series author isNot role-only penciller",
			endpoint: "/api/v1/series/list",
			cond:     map[string]any{"author": map[string]any{"operator": "isNot", "value": map[string]any{"role": "penciller"}}},
			want:     []string{"s-none", "s-writer"},
		},
		{
			name:     "series author is empty-name with role writer",
			endpoint: "/api/v1/series/list",
			cond:     map[string]any{"author": map[string]any{"operator": "is", "value": map[string]any{"name": "", "role": "writer"}}},
			want:     []string{"s-both", "s-writer"},
		},
		{
			name:     "series author isNot empty-name with role writer",
			endpoint: "/api/v1/series/list",
			cond:     map[string]any{"author": map[string]any{"operator": "isNot", "value": map[string]any{"name": "", "role": "writer"}}},
			want:     []string{"s-artist", "s-none"},
		},
		{
			name:     "series author empty name and empty role yields empty",
			endpoint: "/api/v1/series/list",
			cond:     map[string]any{"author": map[string]any{"operator": "is", "value": map[string]any{"name": "", "role": ""}}},
			want:     []string{},
		},
		{
			name:     "books author is role-only penciller",
			endpoint: "/api/v1/books/list",
			cond:     map[string]any{"author": map[string]any{"operator": "is", "value": map[string]any{"role": "penciller"}}},
			want:     []string{"b-s-artist", "b-s-both"},
		},
		{
			name:     "books author isNot role-only penciller",
			endpoint: "/api/v1/books/list",
			cond:     map[string]any{"author": map[string]any{"operator": "isNot", "value": map[string]any{"role": "penciller"}}},
			want:     []string{"b-s-none", "b-s-writer"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := postList(tc.endpoint, map[string]any{"condition": tc.cond})
			if !slices.Equal(got, tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestKomgaPatchClientSettingsRejectsWhitespaceKeysAndTrimsRangeValues(t *testing.T) {
	val := func(s string) *string { return &s }
	for _, badKey := range []string{
		" webui.shelf.pageSize",
		"webui.shelf.pageSize ",
		" webui.shelf.pageSize ",
		"\twebui.reader.mode",
		"webui.reader.mode\n",
		"   ",
	} {
		if err := validateClientSetting(badKey, val("24")); err == nil {
			t.Fatalf("validateClientSetting(%q) = nil, want error", badKey)
		}
	}

	srv, _ := newKMReaderTestServer(t, true)
	handler := srv.Handler()

	doJSON := func(method, path string, body any) *httptest.ResponseRecorder {
		t.Helper()
		var rBody *bytes.Reader
		if body != nil {
			raw, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			rBody = bytes.NewReader(raw)
		} else {
			rBody = bytes.NewReader(nil)
		}
		req := httptest.NewRequest(method, path, rBody)
		req.SetBasicAuth("admin", "AdminPass123!")
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		return w
	}

	// Reject leading/trailing whitespace key over HTTP.
	badResp := doJSON(http.MethodPatch, "/api/v1/client-settings/user", map[string]any{
		" webui.shelf.pageSize ": map[string]any{"value": "24"},
	})
	if badResp.Code != http.StatusBadRequest || !strings.Contains(badResp.Body.String(), "INVALID_CLIENT_SETTING") {
		t.Fatalf("whitespace key status=%d body=%s, want 400 INVALID_CLIENT_SETTING", badResp.Code, badResp.Body.String())
	}

	// Range integer settings with surrounding whitespace are accepted and persisted trimmed.
	okResp := doJSON(http.MethodPatch, "/api/v1/client-settings/user", map[string]any{
		"webui.shelf.pageSize":    map[string]any{"value": " 48 "},
		"webui.home.continueSize": map[string]any{"value": "\t12\n"},
		"webui.home.updatedSize":  map[string]any{"value": " 0 "},
		"webui.home.addedSize":    map[string]any{"value": " 16"},
	})
	if okResp.Code != http.StatusNoContent {
		t.Fatalf("valid trimmed range patch status=%d body=%s", okResp.Code, okResp.Body.String())
	}

	listResp := doJSON(http.MethodGet, "/api/v1/client-settings/user/list", nil)
	if listResp.Code != http.StatusOK {
		t.Fatalf("GET client-settings status=%d body=%s", listResp.Code, listResp.Body.String())
	}
	var got map[string]struct {
		Value string `json:"value"`
	}
	if err := json.Unmarshal(listResp.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	wantValues := map[string]string{
		"webui.shelf.pageSize":    "48",
		"webui.home.continueSize": "12",
		"webui.home.updatedSize":  "0",
		"webui.home.addedSize":    "16",
	}
	for k, want := range wantValues {
		item, ok := got[k]
		if !ok || item.Value != want {
			t.Fatalf("setting %q = (%q, %v), want (%q, true)", k, item.Value, ok, want)
		}
	}
}

func TestKOReaderClientSettingsSync(t *testing.T) {
	srv, store, _, _ := setupV27TestServer(t, "")
	ctx := t.Context()
	const password = "KOReaderPass123!"
	if _, err := store.ClaimAdmin(ctx, "owner", password); err != nil {
		t.Fatal(err)
	}
	aliceUser, err := store.CreateUser(ctx, database.CreateUserInput{Username: "alice", Password: password, AllLibraries: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.CreateUser(ctx, database.CreateUserInput{Username: "bob", Password: password, AllLibraries: true}); err != nil {
		t.Fatal(err)
	}
	aliceKey, _, err := store.CreateAPIKeyForUser(ctx, aliceUser.ID, "koreader-alice")
	if err != nil {
		t.Fatal(err)
	}

	// Seed a library + series with a >260-char legacy ID containing "token" and "password" plus a 13-char TSID.
	if err := store.UpsertLibrary(ctx, database.Library{
		ID: "lib-ko", Name: "KO Lib", ProviderType: database.ProviderLocal, RootPath: t.TempDir(), Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	longLegacySID := "s_legacy_token_password_" + strings.Repeat("a", 260)
	const shortSID = "0A1B2C3D4E5F6"
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,short_id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
VALUES(?,?,'lib-ko',?,'KO Series','KO Series',1,?,?,'scan')`, longLegacySID, shortSID, longLegacySID, now, now); err != nil {
		t.Fatal(err)
	}

	handler := srv.Handler()
	const endpoint = "/api/v1/client-settings/user"

	doAPIKey := func(method, path, apiKey, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if apiKey != "" {
			req.Header.Set("X-API-Key", apiKey)
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		return w
	}
	doBasic := func(method, path, user, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if user != "" {
			req.SetBasicAuth(user, password)
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		return w
	}

	type setting struct {
		Value  string `json:"value"`
		Public bool   `json:"allowUnauthenticated"`
	}
	readAlice := func() map[string]setting {
		t.Helper()
		w := doAPIKey(http.MethodGet, endpoint+"/list", aliceKey, "")
		if w.Code != http.StatusOK {
			t.Fatalf("GET list status=%d body=%s", w.Code, w.Body.String())
		}
		var out map[string]setting
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	// Pre-seed legacy long series key to verify canonicalization + merge + residual cleanup.
	oldSeriesKey := "koreader.reader.series." + longLegacySID
	canonSeriesKey := "koreader.reader.series." + shortSID
	deviceKey := "koreader.device.kobo.libra_2-token"
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO client_settings(user_id,key,value,allow_unauthenticated,updated_at) VALUES(?,?,?,0,?)`,
		aliceUser.ID, oldSeriesKey, `{"legacyFlag":true,"direction":"ltr"}`, now); err != nil {
		t.Fatal(err)
	}

	// 1. PATCH valid 3-tier keys via X-API-Key (string JSON, native JSON object, atomic changes merge, allowUnauthenticated forced false).
	patchBody := `{
		"koreader.reader.global":{"value":"{\"auto_crop\":true,\"old_key\":1}","allowUnauthenticated":true},
		` + strconv.Quote(oldSeriesKey) + `:{"changes":{"direction":"rtl"}},
		` + strconv.Quote(deviceKey) + `:{"value":{"hardware_profile":{"w":1264,"h":1680},"server_offload":{"preset":"crisp_bw"}},"allowUnauthenticated":true}
	}`
	if w := doAPIKey(http.MethodPatch, endpoint, aliceKey, patchBody); w.Code != http.StatusNoContent {
		t.Fatalf("PATCH koreader keys status=%d body=%s", w.Code, w.Body.String())
	}

	// Atomic changes merge with null key deletion on global key.
	if w := doAPIKey(http.MethodPatch, endpoint, aliceKey, `{"koreader.reader.global":{"changes":{"auto_crop":false,"old_key":null,"dither":"floyd16"}}}`); w.Code != http.StatusNoContent {
		t.Fatalf("PATCH koreader changes status=%d body=%s", w.Code, w.Body.String())
	}

	aliceSettings := readAlice()
	if _, leakedLegacy := aliceSettings[oldSeriesKey]; leakedLegacy {
		t.Fatalf("legacy key %q was not cleaned up during canonicalization", oldSeriesKey)
	}
	for _, k := range []string{"koreader.reader.global", canonSeriesKey, deviceKey} {
		it, ok := aliceSettings[k]
		if !ok {
			t.Fatalf("missing expected key %q in %+v", k, aliceSettings)
		}
		if it.Public {
			t.Fatalf("key %q must force allowUnauthenticated=false", k)
		}
	}
	if aliceSettings["koreader.reader.global"].Value != `{"auto_crop":false,"dither":"floyd16"}` {
		t.Fatalf("global value = %s", aliceSettings["koreader.reader.global"].Value)
	}
	if aliceSettings[canonSeriesKey].Value != `{"direction":"rtl","legacyFlag":true}` {
		t.Fatalf("series value = %s", aliceSettings[canonSeriesKey].Value)
	}

	// 2. Per-user isolation: Bob sees zero of Alice's koreader.* settings.
	wBob := doBasic(http.MethodGet, endpoint+"/list", "bob", "")
	if wBob.Code != http.StatusOK || strings.TrimSpace(wBob.Body.String()) != "{}" {
		t.Fatalf("bob saw unexpected settings: status=%d body=%s", wBob.Code, wBob.Body.String())
	}

	// 3. Reject non-object JSON values, >8192B values, and all illegal koreader.* keys with 400 INVALID_CLIENT_SETTING.
	for _, badBody := range []string{
		`{"koreader.reader.global":{"value":"not-json"}}`,
		`{"koreader.reader.global":{"value":"[1,2,3]"}}`,
		`{"koreader.reader.global":{"value":{"big":"` + strings.Repeat("x", 8192) + `"}}}`,
		`{"koreader.device.kobo_1":{"changes":{"big":"` + strings.Repeat("x", 8192) + `"}}}`,
	} {
		w := doAPIKey(http.MethodPatch, endpoint, aliceKey, badBody)
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "INVALID_CLIENT_SETTING") {
			t.Fatalf("bad body %q: status=%d body=%s, want 400 INVALID_CLIENT_SETTING", badBody, w.Code, w.Body.String())
		}
	}

	for _, badKey := range []string{
		"koreader.other",
		"koreader.token",
		"koreader.reader.global.extra",
		"koreader.reader.series.",
		"koreader.reader.series.a/b",
		"koreader.reader.series.a..b",
		"koreader.reader.series.a b",
		"koreader.device.",
		"koreader.device..",
		"koreader.device..a",
		"koreader.device.a..b",
		"koreader.device.a/b",
		"koreader.device.Kobo Aura ONE",
		" koreader.device.kobo_1",
		"koreader.device.kobo_1\t",
		"koreader.device." + strings.Repeat("d", 250),
	} {
		w := doAPIKey(http.MethodPatch, endpoint, aliceKey, `{`+strconv.Quote(badKey)+`:{"value":{"a":1}}}`)
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "INVALID_CLIENT_SETTING") {
			t.Fatalf("bad key %q: status=%d body=%s, want 400 INVALID_CLIENT_SETTING", badKey, w.Code, w.Body.String())
		}
	}

	// 4. Delete via PATCH null AND DELETE string array both return 204 and clean canonical + legacy residual rows.
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO client_settings(user_id,key,value,allow_unauthenticated,updated_at) VALUES(?,?,?,0,?)`,
		aliceUser.ID, oldSeriesKey, `{"stale":true}`, now); err != nil {
		t.Fatal(err)
	}
	if w := doAPIKey(http.MethodDelete, endpoint, aliceKey, `[`+strconv.Quote(canonSeriesKey)+`]`); w.Code != http.StatusNoContent {
		t.Fatalf("DELETE array status=%d body=%s", w.Code, w.Body.String())
	}
	if w := doAPIKey(http.MethodPatch, endpoint, aliceKey, `{`+strconv.Quote(deviceKey)+`:{"value":null}}`); w.Code != http.StatusNoContent {
		t.Fatalf("PATCH null delete status=%d body=%s", w.Code, w.Body.String())
	}
	afterDel := readAlice()
	for _, gone := range []string{canonSeriesKey, oldSeriesKey, deviceKey} {
		if _, exists := afterDel[gone]; exists {
			t.Fatalf("deleted key %q still present", gone)
		}
	}
	if _, exists := afterDel["koreader.reader.global"]; !exists {
		t.Fatalf("global key should still exist")
	}
}
