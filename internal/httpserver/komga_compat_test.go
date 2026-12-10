package httpserver

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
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
