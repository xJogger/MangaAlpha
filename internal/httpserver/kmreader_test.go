package httpserver

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/archive"
	"github.com/xJogger/fake-komga-115/internal/cache"
	"github.com/xJogger/fake-komga-115/internal/database"
)

func newKMReaderTestServer(t *testing.T, claim bool) (*Server, *database.Store) {
	t.Helper()
	store, err := database.OpenTestStore(t, t.TempDir()+"/kmreader.db")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	if claim {
		if _, err := store.ClaimAdmin(t.Context(), "admin", "AdminPass123!"); err != nil {
			t.Fatal(err)
		}
	}
	srv := New(store, nil, nil, nil, nil, nil, nil, nil, RuntimeInfo{}, nil)
	return srv, store
}

func TestKMReaderGlobalClientSettingsUnauthenticated(t *testing.T) {
	t.Parallel()
	srv, store := newKMReaderTestServer(t, false)
	handler := srv.Handler()

	readCatalogRev := func() int64 {
		var rev int64
		if err := store.DB().QueryRow(`SELECT catalog FROM shelf_revision WHERE id=1`).Scan(&rev); err != nil {
			t.Fatal(err)
		}
		return rev
	}
	beforeRev := readCatalogRev()

	// 1. Unclaimed state still returns 200 OK {}.
	req := httptest.NewRequest(http.MethodGet, "/api/v1/client-settings/global/list", nil)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != "{}" {
		t.Fatalf("unclaimed global client-settings: status=%d body=%q", w.Code, w.Body.String())
	}
	if cc := w.Header().Get("Cache-Control"); cc != "private, no-store" {
		t.Fatalf("expected private, no-store, got %q", cc)
	}

	// 2. Claimed state without any credentials still returns 200 OK {}.
	if _, err := store.ClaimAdmin(t.Context(), "admin", "AdminPass123!"); err != nil {
		t.Fatal(err)
	}
	req2 := httptest.NewRequest(http.MethodGet, "/api/v1/client-settings/global/list", nil)
	w2 := httptest.NewRecorder()
	handler.ServeHTTP(w2, req2)
	if w2.Code != http.StatusOK || strings.TrimSpace(w2.Body.String()) != "{}" {
		t.Fatalf("claimed unauth global client-settings: status=%d body=%q", w2.Code, w2.Body.String())
	}
	if afterRev := readCatalogRev(); afterRev != beforeRev {
		t.Fatalf("global client-settings bumped shelf_revision.catalog %d -> %d", beforeRev, afterRev)
	}
}

func TestKMReaderUsersMeSessionMintAndNoDuplicateRows(t *testing.T) {
	t.Parallel()
	srv, store := newKMReaderTestServer(t, true)
	handler := srv.Handler()

	countSessions := func() int {
		var n int
		if err := store.DB().QueryRow(`SELECT count(*) FROM auth_sessions`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}

	// 1. Plain Basic Auth on /api/v2/users/me (2A) automatically mints 1 sliding (remember=0) session + X-Auth-Token + cookies.
	reqPlain := httptest.NewRequest(http.MethodGet, "/api/v2/users/me", nil)
	reqPlain.SetBasicAuth("admin", "AdminPass123!")
	reqPlain.Header.Set("User-Agent", "KMReader/2.0")
	wPlain := httptest.NewRecorder()
	handler.ServeHTTP(wPlain, reqPlain)
	if wPlain.Code != http.StatusOK {
		t.Fatalf("plain basic /users/me status=%d body=%s", wPlain.Code, wPlain.Body.String())
	}
	tok1 := wPlain.Header().Get("X-Auth-Token")
	if tok1 == "" {
		t.Fatal("expected X-Auth-Token response header on plain Basic Auth /users/me")
	}
	var gotFKCookie, gotKomgaCookie bool
	for _, c := range wPlain.Result().Cookies() {
		if c.Name == sessionCookieName && c.Value == tok1 {
			gotFKCookie = true
		}
		if c.Name == komgaSessionCookieName && c.Value == tok1 {
			gotKomgaCookie = true
		}
	}
	if !gotFKCookie || !gotKomgaCookie {
		t.Fatalf("expected both session cookies matching token, got %+v", wPlain.Result().Cookies())
	}
	if countSessions() != 1 {
		t.Fatalf("expected 1 session row after plain basic /users/me, got %d", countSessions())
	}
	var rememberVal int
	if err := store.DB().QueryRow(`SELECT remember FROM auth_sessions LIMIT 1`).Scan(&rememberVal); err != nil || rememberVal != 0 {
		t.Fatalf("implicit basic session remember=%d err=%v, want 0", rememberVal, err)
	}

	// 2. Repeated Basic Auth (including with empty X-Auth-Token header, KMReader style) from same client reuses cached token with 0 new rows.
	reqHdr := httptest.NewRequest(http.MethodGet, "/api/v2/users/me", nil)
	reqHdr.SetBasicAuth("admin", "AdminPass123!")
	reqHdr.Header.Set("User-Agent", "KMReader/2.0")
	reqHdr.Header.Set("X-Auth-Token", "")
	wHdr := httptest.NewRecorder()
	handler.ServeHTTP(wHdr, reqHdr)
	if wHdr.Code != http.StatusOK {
		t.Fatalf("basic + X-Auth-Token /users/me status=%d body=%s", wHdr.Code, wHdr.Body.String())
	}
	if got := wHdr.Header().Get("X-Auth-Token"); got != tok1 {
		t.Fatalf("repeat basic /users/me X-Auth-Token=%q, want cached %q", got, tok1)
	}
	if countSessions() != 1 {
		t.Fatalf("expected 1 session row on basic cache hit, got %d", countSessions())
	}

	// 3. Reusing that session via X-Auth-Token or Cookie + remember-me=true echoes exact token and inserts ZERO new rows.
	for i := range 5 {
		reqReuse := httptest.NewRequest(http.MethodGet, "/api/v2/users/me?remember-me=true", nil)
		if i%2 == 0 {
			reqReuse.Header.Set("X-Auth-Token", tok1)
		} else {
			reqReuse.AddCookie(&http.Cookie{Name: sessionCookieName, Value: tok1})
		}
		wReuse := httptest.NewRecorder()
		handler.ServeHTTP(wReuse, reqReuse)
		if wReuse.Code != http.StatusOK {
			t.Fatalf("reuse iter %d status=%d body=%s", i, wReuse.Code, wReuse.Body.String())
		}
		if got := wReuse.Header().Get("X-Auth-Token"); got != tok1 {
			t.Fatalf("reuse iter %d echoed X-Auth-Token=%q, want %q", i, got, tok1)
		}
	}
	if n := countSessions(); n != 1 {
		t.Fatalf("session-authenticated /users/me created duplicate rows: got %d, want 1", n)
	}

	// 4. Basic Auth with remember-me=true upgrades to a permanent (remember=1) session + Cookie + X-Auth-Token.
	reqRem := httptest.NewRequest(http.MethodGet, "/api/v2/users/me?remember-me=true", nil)
	reqRem.SetBasicAuth("admin", "AdminPass123!")
	reqRem.Header.Set("User-Agent", "KMReader/2.0")
	wRem := httptest.NewRecorder()
	handler.ServeHTTP(wRem, reqRem)
	tok2 := wRem.Header().Get("X-Auth-Token")
	if wRem.Code != http.StatusOK || tok2 == "" || tok2 == tok1 {
		t.Fatalf("remember-me=true basic /users/me: status=%d token=%q", wRem.Code, tok2)
	}
	if n := countSessions(); n != 2 {
		t.Fatalf("expected 2 sessions after remember-me basic login, got %d", n)
	}
	// Repeating remember-me=true reuses tok2 from cache with 0 new rows.
	reqRem2 := httptest.NewRequest(http.MethodGet, "/api/v2/users/me?remember-me=true", nil)
	reqRem2.SetBasicAuth("admin", "AdminPass123!")
	reqRem2.Header.Set("User-Agent", "KMReader/2.0")
	wRem2 := httptest.NewRecorder()
	handler.ServeHTTP(wRem2, reqRem2)
	if wRem2.Code != http.StatusOK || wRem2.Header().Get("X-Auth-Token") != tok2 || countSessions() != 2 {
		t.Fatalf("repeat remember-me basic: status=%d tok=%q count=%d", wRem2.Code, wRem2.Header().Get("X-Auth-Token"), countSessions())
	}

	// 5. API key auth with remember-me=true must NOT mint a session (prevents escalation).
	rawKey, _, err := store.CreateAPIKey(t.Context(), "NoSessionKey")
	if err != nil {
		t.Fatal(err)
	}
	reqKey := httptest.NewRequest(http.MethodGet, "/api/v2/users/me?remember-me=true", nil)
	reqKey.Header.Set("X-API-Key", rawKey)
	wKey := httptest.NewRecorder()
	handler.ServeHTTP(wKey, reqKey)
	if wKey.Code != http.StatusOK || wKey.Header().Get("X-Auth-Token") != "" {
		t.Fatalf("apikey /users/me: status=%d X-Auth-Token=%q", wKey.Code, wKey.Header().Get("X-Auth-Token"))
	}
	if n := countSessions(); n != 2 {
		t.Fatalf("apikey /users/me unexpectedly minted session: count=%d", n)
	}
}

func TestKMReaderV2APIKeysLifecycleAndSecurity(t *testing.T) {
	t.Parallel()
	srv, store := newKMReaderTestServer(t, true)
	handler := srv.Handler()
	ctx := t.Context()

	bob, err := store.CreateUser(ctx, database.CreateUserInput{
		Username: "bob", Password: "BobPass123!", AllLibraries: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	adminSess, _, err := store.CreateSessionForUser(ctx, database.PrimaryAdminUserID, "admin", true, "KMReader/1.0")
	if err != nil {
		t.Fatal(err)
	}

	type apiKeyDTO struct {
		ID               string `json:"id"`
		UserID           string `json:"userId"`
		Key              string `json:"key"`
		Comment          string `json:"comment"`
		CreatedDate      string `json:"createdDate"`
		LastModifiedDate string `json:"lastModifiedDate"`
	}

	// 1. Basic Auth can create a key -> 201 Created with full plaintext key.
	reqBasic := httptest.NewRequest(http.MethodPost, "/api/v2/users/me/api-keys", strings.NewReader(`{"comment":"KMReader iPhone"}`))
	reqBasic.SetBasicAuth("admin", "AdminPass123!")
	wBasic := httptest.NewRecorder()
	handler.ServeHTTP(wBasic, reqBasic)
	if wBasic.Code != http.StatusCreated {
		t.Fatalf("POST api-keys via basic: status=%d body=%s", wBasic.Code, wBasic.Body.String())
	}
	var createdBasic apiKeyDTO
	if err := json.Unmarshal(wBasic.Body.Bytes(), &createdBasic); err != nil {
		t.Fatal(err)
	}
	if createdBasic.ID == "" || createdBasic.UserID != database.PrimaryAdminUserID ||
		!strings.HasPrefix(createdBasic.Key, "fk115_") || createdBasic.Comment != "KMReader iPhone" {
		t.Fatalf("unexpected created ApiKeyDto: %+v", createdBasic)
	}
	if _, err := time.Parse(time.RFC3339, createdBasic.CreatedDate); err != nil {
		t.Fatalf("createdDate not RFC3339: %q (%v)", createdBasic.CreatedDate, err)
	}
	if createdBasic.LastModifiedDate != createdBasic.CreatedDate {
		t.Fatalf("lastModifiedDate=%q != createdDate=%q", createdBasic.LastModifiedDate, createdBasic.CreatedDate)
	}

	// 2. Session Auth can create a key -> 201 Created.
	reqSess := httptest.NewRequest(http.MethodPost, "/api/v2/users/me/api-keys", strings.NewReader(`{"comment":"KMReader Mac"}`))
	reqSess.Header.Set("X-Auth-Token", adminSess)
	wSess := httptest.NewRecorder()
	handler.ServeHTTP(wSess, reqSess)
	if wSess.Code != http.StatusCreated {
		t.Fatalf("POST api-keys via session: status=%d body=%s", wSess.Code, wSess.Body.String())
	}

	// 3. API Key CANNOT mint a new API Key -> 403 Forbidden!
	reqChain := httptest.NewRequest(http.MethodPost, "/api/v2/users/me/api-keys", strings.NewReader(`{"comment":"Nested Key"}`))
	reqChain.Header.Set("X-API-Key", createdBasic.Key)
	wChain := httptest.NewRecorder()
	handler.ServeHTTP(wChain, reqChain)
	if wChain.Code != http.StatusForbidden {
		t.Fatalf("POST api-keys via apikey status=%d body=%s, want 403", wChain.Code, wChain.Body.String())
	}

	// 4. Duplicate comment is allowed to coexist with distinct id/key; blank or >80-char comments still rejected with 400.
	reqDup := httptest.NewRequest(http.MethodPost, "/api/v2/users/me/api-keys", strings.NewReader(`{"comment":"kmreader iphone"}`))
	reqDup.SetBasicAuth("admin", "AdminPass123!")
	wDup := httptest.NewRecorder()
	handler.ServeHTTP(wDup, reqDup)
	if wDup.Code != http.StatusCreated {
		t.Fatalf("POST duplicate comment api-key status=%d body=%s, want 201", wDup.Code, wDup.Body.String())
	}
	var dupKey apiKeyDTO
	if err := json.Unmarshal(wDup.Body.Bytes(), &dupKey); err != nil {
		t.Fatal(err)
	}
	if dupKey.ID == "" || dupKey.ID == createdBasic.ID || dupKey.Key == "" || dupKey.Key == createdBasic.Key {
		t.Fatalf("duplicate comment key should have distinct id/key: dup=%+v orig=%+v", dupKey, createdBasic)
	}
	longComment := strings.Repeat("a", 81)
	for _, body := range []string{`{"comment":"   "}`, `{}`, `{"comment":"` + longComment + `"}`} {
		reqBad := httptest.NewRequest(http.MethodPost, "/api/v2/users/me/api-keys", strings.NewReader(body))
		reqBad.SetBasicAuth("admin", "AdminPass123!")
		wBad := httptest.NewRecorder()
		handler.ServeHTTP(wBad, reqBad)
		if wBad.Code != http.StatusBadRequest {
			t.Fatalf("POST api-keys body=%s status=%d body=%s, want 400", body, wBad.Code, wBad.Body.String())
		}
	}

	// 5. Bob can create a key with the same comment (per-user namespace).
	reqBob := httptest.NewRequest(http.MethodPost, "/api/v2/users/me/api-keys", strings.NewReader(`{"comment":"KMReader iPhone"}`))
	reqBob.SetBasicAuth("bob", "BobPass123!")
	wBob := httptest.NewRecorder()
	handler.ServeHTTP(wBob, reqBob)
	if wBob.Code != http.StatusCreated {
		t.Fatalf("bob POST api-keys status=%d body=%s", wBob.Code, wBob.Body.String())
	}
	var bobKey apiKeyDTO
	_ = json.Unmarshal(wBob.Body.Bytes(), &bobKey)

	// 6. GET /api/v2/users/me/api-keys lists only admin's keys and NEVER leaks plaintext key.
	reqList := httptest.NewRequest(http.MethodGet, "/api/v2/users/me/api-keys", nil)
	reqList.Header.Set("X-Auth-Token", adminSess)
	wList := httptest.NewRecorder()
	handler.ServeHTTP(wList, reqList)
	if wList.Code != http.StatusOK {
		t.Fatalf("GET api-keys status=%d body=%s", wList.Code, wList.Body.String())
	}
	var listed []apiKeyDTO
	if err := json.Unmarshal(wList.Body.Bytes(), &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed) != 3 {
		t.Fatalf("expected 3 admin api-keys, got %+v", listed)
	}
	for _, k := range listed {
		if k.Key == createdBasic.Key || strings.Contains(wList.Body.String(), createdBasic.Key) {
			t.Fatalf("GET api-keys leaked plaintext key: %+v", k)
		}
		if k.UserID != database.PrimaryAdminUserID {
			t.Fatalf("GET api-keys leaked another user's key: %+v", k)
		}
	}

	// 7. Cross-user DELETE returns 404; own DELETE returns 204 and revokes key.
	reqCrossDel := httptest.NewRequest(http.MethodDelete, "/api/v2/users/me/api-keys/"+bobKey.ID, nil)
	reqCrossDel.SetBasicAuth("admin", "AdminPass123!")
	wCrossDel := httptest.NewRecorder()
	handler.ServeHTTP(wCrossDel, reqCrossDel)
	if wCrossDel.Code != http.StatusNotFound {
		t.Fatalf("cross-user DELETE status=%d, want 404", wCrossDel.Code)
	}

	reqDel := httptest.NewRequest(http.MethodDelete, "/api/v2/users/me/api-keys/"+createdBasic.ID, nil)
	reqDel.SetBasicAuth("admin", "AdminPass123!")
	wDel := httptest.NewRecorder()
	handler.ServeHTTP(wDel, reqDel)
	if wDel.Code != http.StatusNoContent {
		t.Fatalf("own DELETE status=%d body=%s, want 204", wDel.Code, wDel.Body.String())
	}
	reqRevoked := httptest.NewRequest(http.MethodGet, "/api/v2/users/me", nil)
	reqRevoked.Header.Set("X-API-Key", createdBasic.Key)
	wRevoked := httptest.NewRecorder()
	handler.ServeHTTP(wRevoked, reqRevoked)
	if wRevoked.Code != http.StatusUnauthorized {
		t.Fatalf("deleted key still worked: status=%d", wRevoked.Code)
	}

	// 8. Disabled user rejected via HTTP Basic Auth too.
	disabled := false
	if _, err := store.UpdateUser(ctx, bob.ID, database.UpdateUserInput{Enabled: &disabled}); err != nil {
		t.Fatal(err)
	}
	reqDisabled := httptest.NewRequest(http.MethodPost, "/api/v2/users/me/api-keys", strings.NewReader(`{"comment":"Blocked"}`))
	reqDisabled.SetBasicAuth("bob", "BobPass123!")
	wDisabled := httptest.NewRecorder()
	handler.ServeHTTP(wDisabled, reqDisabled)
	if wDisabled.Code != http.StatusUnauthorized {
		t.Fatalf("disabled user POST api-keys status=%d, want 401", wDisabled.Code)
	}
}

func TestKMReaderLogoutAndGETCSRFProtection(t *testing.T) {
	t.Parallel()
	srv, store := newKMReaderTestServer(t, true)
	handler := srv.Handler()
	ctx := t.Context()

	mintSession := func() string {
		tok, _, err := store.CreateSessionForUser(ctx, database.PrimaryAdminUserID, "admin", true, "KMReader/1.0")
		if err != nil {
			t.Fatal(err)
		}
		return tok
	}

	// 1. Cross-site and same-site (sibling subdomain) GET /api/logout via browser Cookie MUST be rejected (403) and keep session alive!
	browserTok := mintSession()
	for _, sfs := range []string{"cross-site", "same-site"} {
		reqBlockedGet := httptest.NewRequest(http.MethodGet, "http://komga.local/api/logout", nil)
		reqBlockedGet.AddCookie(&http.Cookie{Name: sessionCookieName, Value: browserTok})
		reqBlockedGet.Header.Set("Sec-Fetch-Site", sfs)
		wBlockedGet := httptest.NewRecorder()
		handler.ServeHTTP(wBlockedGet, reqBlockedGet)
		if wBlockedGet.Code != http.StatusForbidden {
			t.Fatalf("Sec-Fetch-Site=%s GET /api/logout status=%d body=%s, want 403", sfs, wBlockedGet.Code, wBlockedGet.Body.String())
		}
		if _, ok, err := store.ValidateSession(ctx, browserTok); err != nil || !ok {
			t.Fatalf("session was revoked despite Sec-Fetch-Site=%s GET CSRF rejection: ok=%v err=%v", sfs, ok, err)
		}
	}
	reqSameSitePost := httptest.NewRequest(http.MethodPost, "http://komga.local/api/logout", nil)
	reqSameSitePost.AddCookie(&http.Cookie{Name: sessionCookieName, Value: browserTok})
	reqSameSitePost.Header.Set("Sec-Fetch-Site", "same-site")
	wSameSitePost := httptest.NewRecorder()
	handler.ServeHTTP(wSameSitePost, reqSameSitePost)
	if wSameSitePost.Code != http.StatusForbidden {
		t.Fatalf("Sec-Fetch-Site=same-site POST /api/logout status=%d body=%s, want 403", wSameSitePost.Code, wSameSitePost.Body.String())
	}
	if _, ok, err := store.ValidateSession(ctx, browserTok); err != nil || !ok {
		t.Fatalf("session was revoked despite Sec-Fetch-Site=same-site POST CSRF rejection: ok=%v err=%v", ok, err)
	}

	// 2. Cross-origin Referer GET /api/logout (plain LAN HTTP without Sec-Fetch-Site) MUST also be rejected (403).
	reqRefGet := httptest.NewRequest(http.MethodGet, "http://komga.local/api/logout", nil)
	reqRefGet.AddCookie(&http.Cookie{Name: komgaSessionCookieName, Value: browserTok})
	reqRefGet.Header.Set("Referer", "http://evil.example/page.html")
	wRefGet := httptest.NewRecorder()
	handler.ServeHTTP(wRefGet, reqRefGet)
	if wRefGet.Code != http.StatusForbidden {
		t.Fatalf("cross-origin Referer GET /api/logout status=%d, want 403", wRefGet.Code)
	}

	// 3. Cross-site POST /api/logout via browser Cookie MUST also be rejected (403).
	reqCrossPost := httptest.NewRequest(http.MethodPost, "http://komga.local/api/logout", nil)
	reqCrossPost.AddCookie(&http.Cookie{Name: sessionCookieName, Value: browserTok})
	reqCrossPost.Header.Set("Origin", "http://evil.example")
	wCrossPost := httptest.NewRecorder()
	handler.ServeHTTP(wCrossPost, reqCrossPost)
	if wCrossPost.Code != http.StatusForbidden {
		t.Fatalf("cross-origin POST /api/logout status=%d, want 403", wCrossPost.Code)
	}

	// 4. Same-origin browser GET /api/logout succeeds (204), clears cookies, revokes session.
	reqSameGet := httptest.NewRequest(http.MethodGet, "http://komga.local/api/logout", nil)
	reqSameGet.AddCookie(&http.Cookie{Name: sessionCookieName, Value: browserTok})
	reqSameGet.Header.Set("Sec-Fetch-Site", "same-origin")
	reqSameGet.Header.Set("Referer", "http://komga.local/account")
	wSameGet := httptest.NewRecorder()
	handler.ServeHTTP(wSameGet, reqSameGet)
	if wSameGet.Code != http.StatusNoContent {
		t.Fatalf("same-origin GET /api/logout status=%d body=%s, want 204", wSameGet.Code, wSameGet.Body.String())
	}
	if _, ok, _ := store.ValidateSession(ctx, browserTok); ok {
		t.Fatal("same-origin GET /api/logout failed to revoke session")
	}

	// 4b. Direct user-initiated navigation (Sec-Fetch-Site: none) is also allowed.
	directTok := mintSession()
	reqDirectGet := httptest.NewRequest(http.MethodGet, "http://komga.local/api/logout", nil)
	reqDirectGet.AddCookie(&http.Cookie{Name: sessionCookieName, Value: directTok})
	reqDirectGet.Header.Set("Sec-Fetch-Site", "none")
	wDirectGet := httptest.NewRecorder()
	handler.ServeHTTP(wDirectGet, reqDirectGet)
	if wDirectGet.Code != http.StatusNoContent {
		t.Fatalf("Sec-Fetch-Site=none GET /api/logout status=%d body=%s, want 204", wDirectGet.Code, wDirectGet.Body.String())
	}
	if _, ok, _ := store.ValidateSession(ctx, directTok); ok {
		t.Fatal("Sec-Fetch-Site=none GET /api/logout failed to revoke session")
	}

	// 5. Native KMReader POST /api/logout revokes BOTH Cookie and X-Auth-Token tokens simultaneously.
	tokCookie := mintSession()
	tokHeader := mintSession()
	reqNative := httptest.NewRequest(http.MethodPost, "http://komga.local/api/logout", nil)
	reqNative.AddCookie(&http.Cookie{Name: komgaSessionCookieName, Value: tokCookie})
	reqNative.Header.Set("X-Auth-Token", tokHeader)
	wNative := httptest.NewRecorder()
	handler.ServeHTTP(wNative, reqNative)
	if wNative.Code != http.StatusNoContent {
		t.Fatalf("native POST /api/logout status=%d, want 204", wNative.Code)
	}
	if _, ok, _ := store.ValidateSession(ctx, tokCookie); ok {
		t.Fatal("native logout failed to revoke Cookie session")
	}
	if _, ok, _ := store.ValidateSession(ctx, tokHeader); ok {
		t.Fatal("native logout failed to revoke X-Auth-Token session")
	}
	var clearedCount int
	for _, c := range wNative.Result().Cookies() {
		if (c.Name == sessionCookieName || c.Name == komgaSessionCookieName) && c.MaxAge < 0 {
			clearedCount++
		}
	}
	if clearedCount != 2 {
		t.Fatalf("expected 2 cleared session cookies, got %+v", wNative.Result().Cookies())
	}
}

func TestKMReaderDashboardSeriesNewUpdatedAndBooksOnDeck(t *testing.T) {
	t.Parallel()
	srv, store := newKMReaderTestServer(t, true)
	handler := srv.Handler()
	ctx := t.Context()

	for _, lib := range []database.Library{
		{ID: "lib1", Name: "Main", RootCID: "lib1", Enabled: true},
		{ID: "lib2", Name: "Second", RootCID: "lib2", Enabled: true},
		{ID: "layer-m", Name: "Member", RootCID: "layer-m", Enabled: true},
		{ID: "hidden", Name: "Hidden", RootCID: "hidden", Enabled: false},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}

	seedSeries := func(libID, sid, name string, oneShot bool, books []struct{ created, modified string }) {
		t.Helper()
		now := "2026-01-01T00:00:00Z"
		osInt := 0
		if oneShot {
			osInt = 1
		}
		if _, err := store.DB().Exec(`
INSERT INTO series(id,library_id,cid,name,relative_path,one_shot,created_at,updated_at,seen_scan_id)
VALUES(?,?,?,?,?,?,?,?,'scan')`, sid, libID, "cid-"+sid, name, name, osInt, now, now); err != nil {
			t.Fatal(err)
		}
		for i, b := range books {
			bid := fmt.Sprintf("%s-b%d", sid, i+1)
			if _, err := store.DB().Exec(`
INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,file_created_at,file_modified_at,number_sort,created_at,updated_at,seen_scan_id)
VALUES(?,?,?,?,?,?,1024,'',?,?,?,?,?,'scan')`,
				bid, sid, libID, "f-"+bid, "cid-"+sid, fmt.Sprintf("Vol %02d.cbz", i+1), b.created, b.modified, float64(i+1), now, now); err != nil {
				t.Fatal(err)
			}
		}
	}

	seedSeries("lib1", "s-cre-new", "Newest Created", false, []struct{ created, modified string }{
		{"2026-03-01T00:00:00Z", "2026-01-05T00:00:00Z"},
		{"2026-03-01T00:00:00Z", "2026-01-06T00:00:00Z"},
	})
	seedSeries("lib1", "s-mod-new", "Newest Modified", false, []struct{ created, modified string }{
		{"2025-01-01T00:00:00Z", "2026-04-01T00:00:00Z"},
		{"2025-01-02T00:00:00Z", "2026-04-02T00:00:00Z"},
	})
	seedSeries("lib2", "s-oneshot", "OneShot Work", true, []struct{ created, modified string }{
		{"2026-02-01T00:00:00Z", "2026-02-10T00:00:00Z"},
	})
	seedSeries("lib1", "s-nsfw", "NSFW Work", false, []struct{ created, modified string }{
		{"2026-05-01T00:00:00Z", "2026-05-01T00:00:00Z"},
		{"2026-05-02T00:00:00Z", "2026-05-02T00:00:00Z"},
	})
	seedSeries("hidden", "s-hidden", "Hidden Work", false, []struct{ created, modified string }{
		{"2026-06-01T00:00:00Z", "2026-06-01T00:00:00Z"},
		{"2026-06-02T00:00:00Z", "2026-06-02T00:00:00Z"},
	})
	seedSeries("layer-m", "s-member", "Union Member Work", false, []struct{ created, modified string }{
		{"2026-01-10T00:00:00Z", "2026-01-10T00:00:00Z"},
		{"2026-01-11T00:00:00Z", "2026-01-11T00:00:00Z"},
	})
	if _, err := store.DB().Exec(`INSERT INTO series_metadata(series_id,is_nsfw,updated_at) VALUES('s-nsfw',1,'2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	if _, _, err := store.CreateUnionLibrary(ctx, "Union", true, []string{"layer-m"}); err != nil {
		t.Fatal(err)
	}

	// Mark reading progress for admin:
	// - s-cre-new-b1 completed -> s-cre-new-b2 on deck
	// - s-mod-new-b1 completed & s-mod-new-b2 IN_PROGRESS -> NOT on deck!
	// - s-nsfw-b1 completed -> excluded while show_nsfw=0
	// - s-hidden-b1 completed -> excluded (hidden library)
	// - s-member-b1 completed -> excluded (union member physical library)
	for _, p := range []struct {
		bid, sid  string
		completed int
		ts        string
	}{
		{"s-cre-new-b1", "s-cre-new", 1, "2026-04-10T00:00:00Z"},
		{"s-mod-new-b1", "s-mod-new", 1, "2026-04-11T00:00:00Z"},
		{"s-mod-new-b2", "s-mod-new", 0, "2026-04-12T00:00:00Z"},
		{"s-nsfw-b1", "s-nsfw", 1, "2026-04-13T00:00:00Z"},
		{"s-hidden-b1", "s-hidden", 1, "2026-04-14T00:00:00Z"},
		{"s-member-b1", "s-member", 1, "2026-04-15T00:00:00Z"},
	} {
		if _, err := store.DB().Exec(`INSERT INTO book_read_progress(user_id,book_id,series_id,completed,page,updated_at) VALUES('admin',?,?,?,5,?)`,
			p.bid, p.sid, p.completed, p.ts); err != nil {
			t.Fatal(err)
		}
	}

	var catalogRevBefore int64
	if err := store.DB().QueryRow(`SELECT catalog FROM shelf_revision WHERE id=1`).Scan(&catalogRevBefore); err != nil {
		t.Fatal(err)
	}

	getIDs := func(path string) ([]string, int64, bool) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, path, nil)
		req.SetBasicAuth("admin", "AdminPass123!")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("GET %s status=%d body=%s", path, w.Code, w.Body.String())
		}
		var page struct {
			Content []struct {
				ID string `json:"id"`
			} `json:"content"`
			TotalElements int64 `json:"totalElements"`
			Pageable      struct {
				Unpaged bool `json:"unpaged"`
			} `json:"pageable"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil {
			t.Fatal(err)
		}
		ids := make([]string, len(page.Content))
		for i, c := range page.Content {
			ids[i] = c.ID
		}
		return ids, page.TotalElements, page.Pageable.Unpaged
	}

	// /api/v1/series/new (createdDate,desc)
	newIDs, newTotal, _ := getIDs("/api/v1/series/new?library_id=lib1,lib2")
	if newTotal != 3 || !slices.Equal(newIDs, []string{"s-cre-new", "s-oneshot", "s-mod-new"}) {
		t.Fatalf("/api/v1/series/new = %v total=%d", newIDs, newTotal)
	}
	osIDs, osTotal, osUnpaged := getIDs("/api/v1/series/new?oneshot=true&unpaged=true")
	if osTotal != 1 || !osUnpaged || !slices.Equal(osIDs, []string{"s-oneshot"}) {
		t.Fatalf("/api/v1/series/new oneshot+unpaged = %v total=%d unpaged=%v", osIDs, osTotal, osUnpaged)
	}
	if delIDs, delTotal, _ := getIDs("/api/v1/series/new?deleted=true"); delTotal != 0 || len(delIDs) != 0 {
		t.Fatalf("/api/v1/series/new?deleted=true = %v/%d", delIDs, delTotal)
	}

	// /api/v1/series/updated (lastModifiedDate,desc)
	updIDs, updTotal, _ := getIDs("/api/v1/series/updated?library_id=lib1,lib2")
	if updTotal != 3 || !slices.Equal(updIDs, []string{"s-mod-new", "s-oneshot", "s-cre-new"}) {
		t.Fatalf("/api/v1/series/updated = %v total=%d", updIDs, updTotal)
	}

	// /api/v1/books/ondeck
	odIDs, odTotal, _ := getIDs("/api/v1/books/ondeck")
	if odTotal != 1 || !slices.Equal(odIDs, []string{"s-cre-new-b2"}) {
		t.Fatalf("/api/v1/books/ondeck = %v total=%d, want [s-cre-new-b2]", odIDs, odTotal)
	}
	odLib2, odLib2Total, _ := getIDs("/api/v1/books/ondeck?library_id=lib2")
	if odLib2Total != 0 || len(odLib2) != 0 {
		t.Fatalf("/api/v1/books/ondeck?library_id=lib2 = %v/%d, want empty", odLib2, odLib2Total)
	}
	odUnpaged, odUnpagedTotal, isUnpaged := getIDs("/api/v1/books/ondeck?unpaged=true")
	if !isUnpaged || odUnpagedTotal != 1 || !slices.Equal(odUnpaged, []string{"s-cre-new-b2"}) {
		t.Fatalf("/api/v1/books/ondeck?unpaged=true = %v/%d unpaged=%v", odUnpaged, odUnpagedTotal, isUnpaged)
	}

	// None of these read-only endpoints may bump shelf_revision.catalog.
	var catalogRevAfter int64
	if err := store.DB().QueryRow(`SELECT catalog FROM shelf_revision WHERE id=1`).Scan(&catalogRevAfter); err != nil {
		t.Fatal(err)
	}
	if catalogRevAfter != catalogRevBefore {
		t.Fatalf("read-only dashboard endpoints bumped shelf_revision.catalog %d -> %d", catalogRevBefore, catalogRevAfter)
	}
}

func TestKMReaderRootSSEAuthAndStream(t *testing.T) {
	t.Parallel()
	srv, _ := newKMReaderTestServer(t, true)
	ts := httptest.NewServer(srv.Handler())
	defer ts.Close()

	// 1. Unauthenticated GET /sse/v1/events MUST return 401 Unauthorized (NOT 307 /login).
	noRedirectClient := &http.Client{
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	respUnauth, err := noRedirectClient.Get(ts.URL + "/sse/v1/events")
	if err != nil {
		t.Fatal(err)
	}
	respUnauth.Body.Close()
	if respUnauth.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauth GET /sse/v1/events status=%d location=%q, want 401", respUnauth.StatusCode, respUnauth.Header.Get("Location"))
	}
	if cc := respUnauth.Header.Get("Cache-Control"); cc != "private, no-store" {
		t.Fatalf("unauth /sse/v1/events Cache-Control=%q, want private, no-store", cc)
	}

	// 2. Authenticated GET /sse/v1/events subscribes and receives events.
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, ts.URL+"/sse/v1/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.SetBasicAuth("admin", "AdminPass123!")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("auth GET /sse/v1/events status=%d ct=%q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	reader := bufio.NewReader(resp.Body)
	line, err := reader.ReadString('\n')
	if err != nil || !strings.HasPrefix(line, ": connected") {
		t.Fatalf("expected : connected, got %q err=%v", line, err)
	}
	_, _ = reader.ReadString('\n')
	srv.sse.PublishForUser(database.PrimaryAdminUserID, "BookChanged", map[string]any{"bookId": "b1"})
	evLine, err := reader.ReadString('\n')
	if err != nil || strings.TrimSpace(evLine) != "event: BookChanged" {
		t.Fatalf("expected BookChanged event, got %q err=%v", evLine, err)
	}
}

func TestKMReaderSortAliasAndUnpagedListLimits(t *testing.T) {
	t.Parallel()
	srv, store := newKMReaderTestServer(t, true)
	handler := srv.Handler()
	ctx := t.Context()

	if err := store.UpsertLibrary(ctx, database.Library{ID: "lib1", Name: "Lib 1", RootCID: "lib1", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	now := "2026-01-01T00:00:00Z"
	for i, mod := range []string{"2026-01-03T00:00:00Z", "2026-01-01T00:00:00Z", "2026-01-04T00:00:00Z", "2026-01-02T00:00:00Z"} {
		sid := fmt.Sprintf("s%d", i+1)
		bid := fmt.Sprintf("b%d", i+1)
		if _, err := store.DB().Exec(`INSERT INTO series(id,library_id,cid,name,relative_path,created_at,updated_at,seen_scan_id) VALUES(?,'lib1',?,?, ?,?,?,'scan')`,
			sid, "c-"+sid, sid, sid, now, now); err != nil {
			t.Fatal(err)
		}
		if _, err := store.DB().Exec(`INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,file_created_at,file_modified_at,number_sort,created_at,updated_at,seen_scan_id) VALUES(?,?,'lib1',?,?,?,100,'',?,?,?, ?,?,'scan')`,
			bid, sid, "f-"+bid, "c-"+sid, bid+".cbz", mod, mod, float64(i+1), now, now); err != nil {
			t.Fatal(err)
		}
	}

	postList := func(path string, body any) (ids []string, total int64, size int, numElems int, unpaged bool) {
		t.Helper()
		raw, _ := json.Marshal(body)
		req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(raw))
		req.SetBasicAuth("admin", "AdminPass123!")
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("POST %s status=%d body=%s", path, w.Code, w.Body.String())
		}
		var page struct {
			Content []struct {
				ID string `json:"id"`
			} `json:"content"`
			TotalElements    int64 `json:"totalElements"`
			Size             int   `json:"size"`
			NumberOfElements int   `json:"numberOfElements"`
			Pageable         struct {
				Unpaged bool `json:"unpaged"`
			} `json:"pageable"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil {
			t.Fatal(err)
		}
		ids = make([]string, len(page.Content))
		for i, c := range page.Content {
			ids[i] = c.ID
		}
		return ids, page.TotalElements, page.Size, page.NumberOfElements, page.Pageable.Unpaged
	}

	// 1. sort=lastModified,desc and lastModified,asc on both series and books.
	sDesc, _, _, _, _ := postList("/api/v1/series/list?sort=lastModified,desc", map[string]any{})
	if !slices.Equal(sDesc, []string{"s3", "s1", "s4", "s2"}) {
		t.Fatalf("series sort=lastModified,desc = %v, want [s3 s1 s4 s2]", sDesc)
	}
	bDesc, _, _, _, _ := postList("/api/v1/books/list?sort=lastModified,desc", map[string]any{})
	if !slices.Equal(bDesc, []string{"b3", "b1", "b4", "b2"}) {
		t.Fatalf("books sort=lastModified,desc = %v, want [b3 b1 b4 b2]", bDesc)
	}
	bAsc, _, _, _, _ := postList("/api/v1/books/list?sort=lastModified,asc", map[string]any{})
	if !slices.Equal(bAsc, []string{"b2", "b4", "b1", "b3"}) {
		t.Fatalf("books sort=lastModified,asc = %v, want [b2 b4 b1 b3]", bAsc)
	}

	// 2. unpaged=true passes through and obeys hard limits with Spring Pageable contract.
	restore := database.SetUnpagedLimitsForTest(2, 2)
	defer restore()

	sUnp, sTotal, sSize, sNum, sIsUnp := postList("/api/v1/series/list?unpaged=true&sort=lastModified,desc", map[string]any{})
	if !sIsUnp || sTotal != 4 || len(sUnp) != 2 || sSize != 2 || sNum != 2 {
		t.Fatalf("capped series/list?unpaged=true: len=%d total=%d size=%d numElems=%d unpaged=%v", len(sUnp), sTotal, sSize, sNum, sIsUnp)
	}
	bUnp, bTotal, bSize, bNum, bIsUnp := postList("/api/v1/books/list?unpaged=true&sort=lastModified,desc", map[string]any{})
	if !bIsUnp || bTotal != 4 || len(bUnp) != 2 || bSize != 2 || bNum != 2 {
		t.Fatalf("capped books/list?unpaged=true: len=%d total=%d size=%d numElems=%d unpaged=%v", len(bUnp), bTotal, bSize, bNum, bIsUnp)
	}
}

func TestKMReaderRecursiveFilterTreeConditions(t *testing.T) {
	t.Parallel()
	srv, store := newKMReaderTestServer(t, true)
	handler := srv.Handler()
	ctx := t.Context()

	for _, lib := range []database.Library{
		{ID: "lib1", Name: "Lib 1", RootCID: "lib1", Enabled: true},
		{ID: "lib2", Name: "Lib 2", RootCID: "lib2", Enabled: true},
		{ID: "hidden", Name: "Hidden", RootCID: "hidden", Enabled: false},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}

	now := "2026-01-01T00:00:00Z"
	type seedSpec struct {
		id, lib, name, status, publisher, lang, seriesRelease, bookRelease string
		genres, tags                                                       []string
		author                                                             string
		nsfw                                                               bool
	}
	specs := []seedSpec{
		{"s1", "lib1", "Alpha Quest", "ENDED", "Shueisha", "ja", "2020-05-10", "2020-05-10", []string{"Action"}, []string{"Fav", "Shonen"}, "Oda", false},
		{"s2", "lib1", "Beta Chronicle", "ONGOING", "Kodansha", "en", "2023-08-15", "2023-08-15", []string{"Fantasy"}, []string{"Fav", "Drop"}, "Isayama", false},
		{"s3", "lib2", "Gamma Legends", "HIATUS", "Shogakukan", "ja", "2025-01-20", "", []string{"Action", "Fantasy"}, []string{"Classic"}, "Adachi", false},
		{"s4", "lib1", "Adult Secret", "ONGOING", "Shueisha", "ja", "2022-01-01", "2022-01-01", []string{"Action"}, []string{"Fav"}, "Oda", true},
		{"s5", "hidden", "Hidden Secret", "ONGOING", "Shueisha", "ja", "2022-01-01", "2022-01-01", []string{"Action"}, []string{"Fav"}, "Oda", false},
	}
	for _, sp := range specs {
		if _, err := store.DB().Exec(`INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id) VALUES(?,?,?,?,?,1,?,?,'scan')`,
			sp.id, sp.lib, "cid-"+sp.id, sp.name, sp.name, now, now); err != nil {
			t.Fatal(err)
		}
		bid := sp.id + "-b1"
		if _, err := store.DB().Exec(`INSERT INTO books(id,series_id,library_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id) VALUES(?,?,?,?,?,?,100,'',1,?,?,'scan')`,
			bid, sp.id, sp.lib, "f-"+bid, "cid-"+sp.id, sp.name+" Vol 1.cbz", now, now); err != nil {
			t.Fatal(err)
		}
		nsfwInt := 0
		if sp.nsfw {
			nsfwInt = 1
		}
		if _, err := store.DB().Exec(`INSERT INTO series_metadata(series_id,status,title,publisher,language,release_date,is_nsfw,updated_at) VALUES(?,?,?,?,?,?,?,?)`,
			sp.id, sp.status, sp.name, sp.publisher, sp.lang, sp.seriesRelease, nsfwInt, now); err != nil {
			t.Fatal(err)
		}
		if sp.bookRelease != "" {
			if _, err := store.DB().Exec(`INSERT INTO book_metadata(book_id,title,release_date,updated_at) VALUES(?,?,?,?)`,
				bid, sp.name+" Vol 1", sp.bookRelease, now); err != nil {
				t.Fatal(err)
			}
		}
		for _, g := range sp.genres {
			if _, err := store.DB().Exec(`INSERT INTO series_genres(series_id,genre) VALUES(?,?)`, sp.id, g); err != nil {
				t.Fatal(err)
			}
		}
		for _, tag := range sp.tags {
			if _, err := store.DB().Exec(`INSERT INTO series_tags(series_id,tag) VALUES(?,?)`, sp.id, tag); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := store.DB().Exec(`INSERT INTO series_authors(series_id,name,role) VALUES(?,?,'writer')`, sp.id, sp.author); err != nil {
			t.Fatal(err)
		}
	}

	// Read statuses: s1=READ, s2=IN_PROGRESS, s3=UNREAD.
	if _, err := store.DB().Exec(`INSERT INTO book_read_progress(user_id,book_id,series_id,completed,page,updated_at) VALUES
		('admin','s1-b1','s1',1,20,?),
		('admin','s2-b1','s2',0,5,?)`, now, now); err != nil {
		t.Fatal(err)
	}
	col, err := store.CreateCollection(ctx, "Curated", false, []string{"s1"})
	if err != nil {
		t.Fatal(err)
	}
	rl, err := store.CreateReadList(ctx, "Queue", "", true, []string{"s1-b1"})
	if err != nil {
		t.Fatal(err)
	}

	postIDs := func(endpoint string, condition any) []string {
		t.Helper()
		raw, _ := json.Marshal(map[string]any{"condition": condition})
		req := httptest.NewRequest(http.MethodPost, endpoint+"?sort=metadata.titleSort,asc", bytes.NewReader(raw))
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
		ids := make([]string, len(page.Content))
		for i, c := range page.Content {
			ids[i] = c.ID
		}
		return ids
	}

	// 1. readStatus isNot READ -> s2 (IN_PROGRESS), s3 (UNREAD); NEVER leaks NSFW s4 or hidden s5!
	if got := postIDs("/api/v1/series/list", map[string]any{
		"readStatus": map[string]any{"operator": "isNot", "value": "READ"},
	}); !slices.Equal(got, []string{"s2", "s3"}) {
		t.Fatalf("series readStatus isNot READ = %v, want [s2 s3]", got)
	}

	// 2. status isNot ONGOING (using both "status" and "seriesStatus") -> s1 (ENDED), s3 (HIATUS).
	for _, field := range []string{"status", "seriesStatus"} {
		if got := postIDs("/api/v1/series/list", map[string]any{
			field: map[string]any{"operator": "isNot", "value": "ONGOING"},
		}); !slices.Equal(got, []string{"s1", "s3"}) {
			t.Fatalf("series %s isNot ONGOING = %v, want [s1 s3]", field, got)
		}
	}

	// 3. Nested anyOf + allOf with isNot:
	// (genre=Fantasy AND tag isNot Drop) OR (publisher=Shueisha) -> s3 (Fantasy + no Drop) and s1 (Shueisha).
	if got := postIDs("/api/v1/series/list", map[string]any{
		"anyOf": []any{
			map[string]any{
				"allOf": []any{
					map[string]any{"genre": map[string]any{"operator": "is", "value": "Fantasy"}},
					map[string]any{"tag": map[string]any{"operator": "isNot", "value": "Drop"}},
				},
			},
			map[string]any{"publisher": map[string]any{"operator": "is", "value": "Shueisha"}},
		},
	}); !slices.Equal(got, []string{"s1", "s3"}) {
		t.Fatalf("nested anyOf/allOf/isNot = %v, want [s1 s3]", got)
	}

	// 4. allOf with two positive tags (AND intersection, NOT OR!): Fav AND Shonen -> only s1.
	if got := postIDs("/api/v1/series/list", map[string]any{
		"allOf": []any{
			map[string]any{"tag": map[string]any{"operator": "is", "value": "Fav"}},
			map[string]any{"tag": map[string]any{"operator": "is", "value": "Shonen"}},
		},
	}); !slices.Equal(got, []string{"s1"}) {
		t.Fatalf("allOf tag intersection = %v, want [s1]", got)
	}

	// 5. libraryId isNot lib1 -> only s3 (still excludes hidden s5 and NSFW s4!).
	if got := postIDs("/api/v1/series/list", map[string]any{
		"libraryId": map[string]any{"operator": "isNot", "value": "lib1"},
	}); !slices.Equal(got, []string{"s3"}) {
		t.Fatalf("libraryId isNot lib1 = %v, want [s3]", got)
	}

	// 6. collectionId isNot col.ID -> s2, s3.
	if got := postIDs("/api/v1/series/list", map[string]any{
		"collectionId": map[string]any{"operator": "isNot", "value": col.ID},
	}); !slices.Equal(got, []string{"s2", "s3"}) {
		t.Fatalf("collectionId isNot = %v, want [s2 s3]", got)
	}

	// 7. language isNot ja & author isNot Oda -> s2.
	if got := postIDs("/api/v1/series/list", map[string]any{
		"allOf": []any{
			map[string]any{"language": map[string]any{"operator": "isNot", "value": "ja"}},
			map[string]any{"author": map[string]any{"operator": "isNot", "value": map[string]any{"name": "Oda"}}},
		},
	}); !slices.Equal(got, []string{"s2"}) {
		t.Fatalf("language/author isNot = %v, want [s2]", got)
	}

	// 8. title contains / is / isNot.
	if got := postIDs("/api/v1/series/list", map[string]any{
		"allOf": []any{
			map[string]any{"title": map[string]any{"operator": "contains", "value": "a"}},
			map[string]any{"title": map[string]any{"operator": "isNot", "value": "Alpha Quest"}},
		},
	}); !slices.Equal(got, []string{"s2", "s3"}) {
		t.Fatalf("title contains + isNot = %v, want [s2 s3]", got)
	}

	// 9. releaseDate after / before on series (dateTime RFC3339 & bare YYYY-MM-DD value).
	if got := postIDs("/api/v1/series/list", map[string]any{
		"allOf": []any{
			map[string]any{"releaseDate": map[string]any{"operator": "after", "dateTime": "2021-01-01T00:00:00Z"}},
			map[string]any{"releaseDate": map[string]any{"operator": "before", "value": "2024-01-01"}},
		},
	}); !slices.Equal(got, []string{"s2"}) {
		t.Fatalf("series releaseDate window = %v, want [s2]", got)
	}
	// series_metadata fallback for s3 (2025-01-20, no book_metadata release_date).
	if got := postIDs("/api/v1/series/list", map[string]any{
		"releaseDate": map[string]any{"operator": "after", "dateTime": "2024-01-01T00:00:00Z"},
	}); !slices.Equal(got, []string{"s3"}) {
		t.Fatalf("series releaseDate after 2024 = %v, want [s3]", got)
	}

	// 10. Books: releaseDate after/before + readStatus isNot + readListId isNot.
	if got := postIDs("/api/v1/books/list", map[string]any{
		"allOf": []any{
			map[string]any{"releaseDate": map[string]any{"operator": "after", "dateTime": "2021-01-01T00:00:00Z"}},
			map[string]any{"releaseDate": map[string]any{"operator": "before", "dateTime": "2024-01-01T00:00:00Z"}},
			map[string]any{"readStatus": map[string]any{"operator": "isNot", "value": "READ"}},
			map[string]any{"readListId": map[string]any{"operator": "isNot", "value": rl.ID}},
		},
	}); !slices.Equal(got, []string{"s2-b1"}) {
		t.Fatalf("books releaseDate + isNot = %v, want [s2-b1]", got)
	}

	// 11. Invalid releaseDate returns 400 INVALID_SEARCH_CONDITION.
	reqBadDate := httptest.NewRequest(http.MethodPost, "/api/v1/series/list", strings.NewReader(`{"condition":{"releaseDate":{"operator":"after","dateTime":"not-a-date"}}}`))
	reqBadDate.SetBasicAuth("admin", "AdminPass123!")
	wBadDate := httptest.NewRecorder()
	handler.ServeHTTP(wBadDate, reqBadDate)
	if wBadDate.Code != http.StatusBadRequest {
		t.Fatalf("invalid releaseDate status=%d body=%s, want 400", wBadDate.Code, wBadDate.Body.String())
	}
}

func TestV451KMReaderEndpointsDTOsAndClientSettings(t *testing.T) {
	t.Parallel()
	// 1. /api/v1/oauth2/providers is publicly accessible in BOTH unclaimed and claimed states.
	srvUnclaimed, _ := newKMReaderTestServer(t, false)
	wOAuthUnclaimed := httptest.NewRecorder()
	srvUnclaimed.Handler().ServeHTTP(wOAuthUnclaimed, httptest.NewRequest(http.MethodGet, "/api/v1/oauth2/providers", nil))
	if wOAuthUnclaimed.Code != http.StatusOK || strings.TrimSpace(wOAuthUnclaimed.Body.String()) != "[]" {
		t.Fatalf("unclaimed oauth2/providers: status=%d body=%q", wOAuthUnclaimed.Code, wOAuthUnclaimed.Body.String())
	}

	srv, store := newKMReaderTestServer(t, true)
	handler := srv.Handler()
	ctx := t.Context()

	wOAuthClaimed := httptest.NewRecorder()
	handler.ServeHTTP(wOAuthClaimed, httptest.NewRequest(http.MethodGet, "/api/v1/oauth2/providers", nil))
	if wOAuthClaimed.Code != http.StatusOK || strings.TrimSpace(wOAuthClaimed.Body.String()) != "[]" {
		t.Fatalf("claimed unauth oauth2/providers: status=%d body=%q", wOAuthClaimed.Code, wOAuthClaimed.Body.String())
	}

	// Setup visible, hidden, union, and member libraries.
	for _, lib := range []database.Library{
		{ID: "lib1", Name: "Library 1", RootCID: "r1", Enabled: true},
		{ID: "lib2", Name: "Library 2", RootCID: "r2", Enabled: true},
		{ID: "lib-hidden", Name: "Hidden Lib", RootCID: "r3", Enabled: false},
		{ID: "lib-member", Name: "Member Lib", RootCID: "r4", Enabled: true},
		{ID: "lib-union", Name: "Union Lib", ProviderType: database.ProviderUnion, Enabled: true},
	} {
		if err := store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.DB().ExecContext(ctx, `INSERT INTO union_layers(union_library_id,member_library_id,priority,created_at) VALUES('lib-union','lib-member',1,'2026-01-01T00:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	bob, err := store.CreateUser(ctx, database.CreateUserInput{
		Username: "bob", Password: "BobPass123!", AllLibraries: false, AllowedLibraryIDs: []string{"lib1"}, AllowNSFW: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	alice, err := store.CreateUser(ctx, database.CreateUserInput{
		Username: "alice", Password: "AlicePass123!", AllLibraries: true, AllowNSFW: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, _ = store.SetUserShowNSFW(ctx, alice.ID, true)

	// Seed series & books (including PDF, partial/invalid releaseDate, complete/incomplete, age_rating).
	if _, err := store.DB().ExecContext(ctx, `
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id) VALUES
('s1','lib1','c1','Alpha','Alpha',2,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z','scan'),
('s2','lib1','c2','Beta','Beta',1,'2026-01-02T00:00:00Z','2026-01-02T00:00:00Z','scan'),
('s3','lib1','c3','ZeroZero','ZeroZero',0,'2026-01-03T00:00:00Z','2026-01-03T00:00:00Z','scan'),
('s4','lib2','c4','NSFW','NSFW',1,'2026-01-04T00:00:00Z','2026-01-04T00:00:00Z','scan');

INSERT INTO series_metadata(series_id,title,title_sort,age_rating,total_book_count,is_nsfw,updated_at) VALUES
('s1','Alpha','Alpha',12,2,0,'2026-01-01T00:00:00Z'),
('s2','Beta','Beta',16,3,0,'2026-01-02T00:00:00Z'),
('s3','ZeroZero','ZeroZero',NULL,0,0,'2026-01-03T00:00:00Z'),
('s4','NSFW','NSFW',18,1,1,'2026-01-04T00:00:00Z');

INSERT INTO books(id,library_id,series_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id) VALUES
('b1','lib1','s1','f1','c1','Vol 02.pdf',5000,'',2,'2026-02-01T00:00:00Z','2026-02-01T00:00:00Z','scan'),
('b2','lib1','s1','f2','c1','Vol 01.cbz',2000,'',1,'2026-02-03T00:00:00Z','2026-02-03T00:00:00Z','scan'),
('b3','lib1','s2','f3','c2','Vol 01.cbz',1000,'',1,'2026-02-02T00:00:00Z','2026-02-02T00:00:00Z','scan'),
('b4','lib2','s4','f4','c4','Vol 01.cbz',3000,'',1,'2026-02-05T00:00:00Z','2026-02-05T00:00:00Z','scan');

INSERT INTO book_metadata(book_id,release_date,updated_at) VALUES
('b1','2020-05','2026-02-01T00:00:00Z'),
('b2','not-a-date','2026-02-03T00:00:00Z'),
('b3','2021','2026-02-02T00:00:00Z');

INSERT INTO series_books_metadata(series_id,release_date,updated_at) VALUES
('s1','2020','2026-01-01T00:00:00Z'),
('s2','2020-02-30','2026-01-02T00:00:00Z')
ON CONFLICT(series_id) DO UPDATE SET release_date=excluded.release_date;

INSERT INTO book_read_progress(user_id,book_id,series_id,page,completed,read_date,updated_at) VALUES
(?,'b1','s1',10,1,'2026-03-10T10:00:00Z','2026-03-10T10:00:00Z'),
(?,'b3','s2',5,0,'2026-05-20T10:00:00Z','2026-05-20T10:00:00Z');
`, bob.ID, alice.ID); err != nil {
		t.Fatal(err)
	}

	reqAs := func(user, pass, method, target, body string) *httptest.ResponseRecorder {
		t.Helper()
		var bodyReader *strings.Reader
		if body != "" {
			bodyReader = strings.NewReader(body)
		} else {
			bodyReader = strings.NewReader("")
		}
		req := httptest.NewRequest(method, target, bodyReader)
		req.SetBasicAuth(user, pass)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		return w
	}

	// 2. GET /api/v1/libraries/{libraryId} honors UserScope, enabled=0, and union member hiding.
	if w := reqAs("bob", "BobPass123!", http.MethodGet, "/api/v1/libraries/lib1", ""); w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"Library 1"`) {
		t.Fatalf("bob GET /libraries/lib1: %d %s", w.Code, w.Body.String())
	}
	for _, forbiddenLib := range []string{"lib2", "lib-hidden", "lib-member", "does-not-exist"} {
		if w := reqAs("bob", "BobPass123!", http.MethodGet, "/api/v1/libraries/"+forbiddenLib, ""); w.Code != http.StatusNotFound {
			t.Fatalf("bob GET /libraries/%s = %d, want 404", forbiddenLib, w.Code)
		}
	}
	for _, hiddenForAdmin := range []string{"lib-hidden", "lib-member"} {
		if w := reqAs("admin", "AdminPass123!", http.MethodGet, "/api/v1/libraries/"+hiddenForAdmin, ""); w.Code != http.StatusNotFound {
			t.Fatalf("admin GET /libraries/%s = %d, want 404", hiddenForAdmin, w.Code)
		}
	}

	// 3. GET /api/v1/books/latest routes before /books/{bookID}, default createdDate,desc, supports deleted=true & library_id.
	wLatest := reqAs("bob", "BobPass123!", http.MethodGet, "/api/v1/books/latest?page=0&size=10&library_id=lib1", "")
	if wLatest.Code != http.StatusOK {
		t.Fatalf("GET /books/latest status=%d body=%s", wLatest.Code, wLatest.Body.String())
	}
	var latestPage struct {
		Content []struct {
			ID string `json:"id"`
		} `json:"content"`
	}
	if err := json.Unmarshal(wLatest.Body.Bytes(), &latestPage); err != nil {
		t.Fatal(err)
	}
	gotLatest := make([]string, len(latestPage.Content))
	for i, c := range latestPage.Content {
		gotLatest[i] = c.ID
	}
	if !slices.Equal(gotLatest, []string{"b2", "b3", "b1"}) {
		t.Fatalf("GET /books/latest order = %v, want [b2 b3 b1]", gotLatest)
	}
	wLatestDel := reqAs("bob", "BobPass123!", http.MethodGet, "/api/v1/books/latest?deleted=true", "")
	if wLatestDel.Code != http.StatusOK || !strings.Contains(wLatestDel.Body.String(), `"content":[]`) {
		t.Fatalf("GET /books/latest?deleted=true: %d %s", wLatestDel.Code, wLatestDel.Body.String())
	}

	// 4. GET /series/{id}/thumbnails & /books/{id}/thumbnails enforce scope (200 [] vs 404).
	for _, okPath := range []string{"/api/v1/series/s1/thumbnails", "/api/v1/books/b1/thumbnails"} {
		if w := reqAs("bob", "BobPass123!", http.MethodGet, okPath, ""); w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != "[]" {
			t.Fatalf("GET %s = %d %q, want 200 []", okPath, w.Code, w.Body.String())
		}
	}
	for _, missPath := range []string{"/api/v1/series/s4/thumbnails", "/api/v1/books/b4/thumbnails", "/api/v1/series/missing/thumbnails"} {
		if w := reqAs("bob", "BobPass123!", http.MethodGet, missPath, ""); w.Code != http.StatusNotFound {
			t.Fatalf("bob GET %s = %d, want 404", missPath, w.Code)
		}
	}

	// 5. GET /api/v1/age-ratings respects scope + NSFW.
	wAgeBob := reqAs("bob", "BobPass123!", http.MethodGet, "/api/v1/age-ratings", "")
	if wAgeBob.Code != http.StatusOK || strings.TrimSpace(wAgeBob.Body.String()) != `["12","16"]` {
		t.Fatalf("bob /age-ratings = %d %q, want [\"12\",\"16\"]", wAgeBob.Code, wAgeBob.Body.String())
	}
	wAgeAlice := reqAs("alice", "AlicePass123!", http.MethodGet, "/api/v1/age-ratings", "")
	if wAgeAlice.Code != http.StatusOK || strings.TrimSpace(wAgeAlice.Body.String()) != `["12","16","18"]` {
		t.Fatalf("alice /age-ratings = %d %q, want [\"12\",\"16\",\"18\"]", wAgeAlice.Code, wAgeAlice.Body.String())
	}

	// 6. PDF mediaProfile == "PDF", CBZ == "DIVINA", strict YYYY-MM-DD releaseDate normalization.
	checkBookDTO := func(id, wantProfile string, wantDate any) {
		t.Helper()
		w := reqAs("bob", "BobPass123!", http.MethodGet, "/api/v1/books/"+id, "")
		if w.Code != http.StatusOK {
			t.Fatalf("GET /books/%s = %d %s", id, w.Code, w.Body.String())
		}
		var dto struct {
			Media struct {
				MediaProfile string `json:"mediaProfile"`
			} `json:"media"`
			Metadata struct {
				ReleaseDate any `json:"releaseDate"`
			} `json:"metadata"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &dto); err != nil {
			t.Fatal(err)
		}
		if dto.Media.MediaProfile != wantProfile || dto.Metadata.ReleaseDate != wantDate {
			t.Fatalf("book %s: mediaProfile=%q (want %q), releaseDate=%#v (want %#v)", id, dto.Media.MediaProfile, wantProfile, dto.Metadata.ReleaseDate, wantDate)
		}
	}
	checkBookDTO("b1", "PDF", "2020-05-01")
	checkBookDTO("b2", "DIVINA", nil)
	checkBookDTO("b3", "DIVINA", "2021-01-01")

	checkSeriesRelease := func(id string, wantDate any) {
		t.Helper()
		w := reqAs("bob", "BobPass123!", http.MethodGet, "/api/v1/series/"+id, "")
		if w.Code != http.StatusOK {
			t.Fatalf("GET /series/%s = %d", id, w.Code)
		}
		var dto struct {
			BooksMetadata struct {
				ReleaseDate any `json:"releaseDate"`
			} `json:"booksMetadata"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &dto); err != nil {
			t.Fatal(err)
		}
		if dto.BooksMetadata.ReleaseDate != wantDate {
			t.Fatalf("series %s releaseDate=%#v, want %#v", id, dto.BooksMetadata.ReleaseDate, wantDate)
		}
	}
	checkSeriesRelease("s1", "2020-01-01")
	checkSeriesRelease("s2", nil) // "2020-02-30" invalid calendar date -> null

	// 7. kmreader.* settings allowed (sensitive markers still blocked) + DELETE /api/v1/client-settings/user batch delete.
	if w := reqAs("bob", "BobPass123!", http.MethodPatch, "/api/v1/client-settings/user", `{"kmreader.token":{"value":"bad"}}`); w.Code != http.StatusBadRequest {
		t.Fatalf("sensitive kmreader.token = %d, want 400", w.Code)
	}
	if w := reqAs("bob", "BobPass123!", http.MethodPatch, "/api/v1/client-settings/user", `{"kmreader.theme":{"value":"dark"},"kmreader.font":{"value":"serif"}}`); w.Code != http.StatusNoContent {
		t.Fatalf("patch kmreader.* = %d %s", w.Code, w.Body.String())
	}
	if w := reqAs("alice", "AlicePass123!", http.MethodPatch, "/api/v1/client-settings/user", `{"kmreader.theme":{"value":"light"}}`); w.Code != http.StatusNoContent {
		t.Fatalf("alice patch kmreader.* = %d %s", w.Code, w.Body.String())
	}
	var revBefore int64
	_ = store.DB().QueryRowContext(ctx, `SELECT catalog FROM shelf_revision WHERE id=1`).Scan(&revBefore)
	if w := reqAs("bob", "BobPass123!", http.MethodDelete, "/api/v1/client-settings/user", `["kmreader.theme","kmreader.missing"]`); w.Code != http.StatusNoContent {
		t.Fatalf("DELETE client-settings/user = %d %s", w.Code, w.Body.String())
	}
	var revAfter int64
	_ = store.DB().QueryRowContext(ctx, `SELECT catalog FROM shelf_revision WHERE id=1`).Scan(&revAfter)
	if revAfter != revBefore {
		t.Fatalf("DELETE client-settings bumped catalog revision %d -> %d", revBefore, revAfter)
	}
	wBobList := reqAs("bob", "BobPass123!", http.MethodGet, "/api/v1/client-settings/user/list", "")
	if strings.Contains(wBobList.Body.String(), "kmreader.theme") || !strings.Contains(wBobList.Body.String(), "kmreader.font") {
		t.Fatalf("bob settings after delete = %s", wBobList.Body.String())
	}
	wAliceList := reqAs("alice", "AlicePass123!", http.MethodGet, "/api/v1/client-settings/user/list", "")
	if !strings.Contains(wAliceList.Body.String(), "kmreader.theme") {
		t.Fatalf("alice settings affected by bob delete: %s", wAliceList.Body.String())
	}
	if wTooBig := reqAs("bob", "BobPass123!", http.MethodDelete, "/api/v1/client-settings/user", `["`+strings.Repeat("x", 70<<10)+`"]`); wTooBig.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized DELETE payload status=%d, want 413", wTooBig.Code)
	}

	// 8. Multi-field sort query slice on /api/v1/books.
	wMulti := reqAs("bob", "BobPass123!", http.MethodGet, "/api/v1/books?sort=series,asc&sort=metadata.numberSort,asc", "")
	if wMulti.Code != http.StatusOK {
		t.Fatalf("multi-sort /books status=%d body=%s", wMulti.Code, wMulti.Body.String())
	}
	var multiPage struct {
		Content []struct {
			ID string `json:"id"`
		} `json:"content"`
	}
	_ = json.Unmarshal(wMulti.Body.Bytes(), &multiPage)
	gotMulti := make([]string, len(multiPage.Content))
	for i, c := range multiPage.Content {
		gotMulti[i] = c.ID
	}
	if !slices.Equal(gotMulti, []string{"b2", "b1", "b3"}) {
		t.Fatalf("multi-sort /books = %v, want [b2 b1 b3]", gotMulti)
	}

	// 9. Advanced filters over HTTP: JSON null sibling keys, complete anti-0==0, readDate user isolation.
	postIDsAs := func(user, pass, endpoint, body string) []string {
		t.Helper()
		w := reqAs(user, pass, http.MethodPost, endpoint, body)
		if w.Code != http.StatusOK {
			t.Fatalf("POST %s body=%s status=%d resp=%s", endpoint, body, w.Code, w.Body.String())
		}
		var page struct {
			Content []struct {
				ID string `json:"id"`
			} `json:"content"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &page)
		ids := make([]string, len(page.Content))
		for i, c := range page.Content {
			ids[i] = c.ID
		}
		return ids
	}
	// Null sibling stripping: {"is":"12","isNot":null} MUST NOT collapse to ConstFalse!
	if got := postIDsAs("bob", "BobPass123!", "/api/v1/series/list", `{"condition":{"ageRating":{"is":"12","isNot":null},"genre":null}}`); !slices.Equal(got, []string{"s1"}) {
		t.Fatalf("null-sibling ageRating = %v, want [s1]", got)
	}
	// Two non-null operators in same condition MUST collapse to ConstFalse (empty).
	if got := postIDsAs("bob", "BobPass123!", "/api/v1/series/list", `{"condition":{"ageRating":{"is":"12","isNot":"16"}}}`); len(got) != 0 {
		t.Fatalf("multi-op ageRating should be empty, got %v", got)
	}
	// complete=isTrue excludes s3 (books_count=0, total_book_count=0).
	if got := postIDsAs("bob", "BobPass123!", "/api/v1/series/list", `{"condition":{"complete":{"isTrue":{},"isFalse":null}}}`); !slices.Equal(got, []string{"s1"}) {
		t.Fatalf("complete=isTrue = %v, want [s1]", got)
	}
	// readDate multi-user isolation: bob only sees s1 (2026-03-10), never alice's s2 (2026-05-20).
	if got := postIDsAs("bob", "BobPass123!", "/api/v1/series/list", `{"condition":{"readDate":{"after":"2026-05-01T00:00:00Z","before":null}}}`); len(got) != 0 {
		t.Fatalf("bob leaked alice's readDate on series: %v", got)
	}
	if got := postIDsAs("alice", "AlicePass123!", "/api/v1/series/list", `{"condition":{"readDate":{"after":"2026-05-01T00:00:00Z","before":null}}}`); !slices.Equal(got, []string{"s2"}) {
		t.Fatalf("alice readDate after 2026-05-01 = %v, want [s2]", got)
	}
}

func makeFakePNGHeaderBomb(width, height uint32) []byte {
	var buf bytes.Buffer
	buf.Write([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'})
	var ihdr [13]byte
	binary.BigEndian.PutUint32(ihdr[0:4], width)
	binary.BigEndian.PutUint32(ihdr[4:8], height)
	ihdr[8] = 8 // bit depth
	ihdr[9] = 2 // RGB
	var lenBuf [4]byte
	binary.BigEndian.PutUint32(lenBuf[:], 13)
	buf.Write(lenBuf[:])
	buf.WriteString("IHDR")
	buf.Write(ihdr[:])
	crc := crc32.NewIEEE()
	crc.Write([]byte("IHDR"))
	crc.Write(ihdr[:])
	var crcBuf [4]byte
	binary.BigEndian.PutUint32(crcBuf[:], crc.Sum32())
	buf.Write(crcBuf[:])
	return buf.Bytes()
}

func TestV451Thumbnails1AContractPageThumbAndHead(t *testing.T) {
	t.Parallel()
	f := newAdminV34Fixture(t)
	ctx := t.Context()
	f.library(t, "catalog", "Catalog", true)
	f.book(t, "catalog", "series", "volume", true)

	col, err := f.store.CreateCollection(ctx, "Col1", true, []string{"series"})
	if err != nil {
		t.Fatal(err)
	}
	rl, err := f.store.CreateReadList(ctx, "RL1", "", true, []string{"volume"})
	if err != nil {
		t.Fatal(err)
	}

	assertZeroUnpack := func(label string) {
		t.Helper()
		var cnt int
		if err := f.store.DB().QueryRowContext(ctx, `SELECT count(*) FROM zip_indexes`).Scan(&cnt); err != nil || cnt != 0 {
			t.Fatalf("%s unexpectedly unpacked archive: zip_indexes=%d err=%v", label, cnt, err)
		}
	}

	// 1. Cold archive: /pages/1/thumbnail returns 404 no-store without unpacking; HEAD on all 6 endpoints returns empty body and zero unpack/progress.
	for _, p := range []string{
		"/api/v1/series/series/thumbnail",
		"/api/v1/books/volume/thumbnail",
		"/api/v1/collections/" + col.ID + "/thumbnail",
		"/api/v1/readlists/" + rl.ID + "/thumbnail",
		"/api/v1/books/volume/pages/1/thumbnail",
	} {
		wHead := f.request(t, "owner", http.MethodHead, p, "", http.StatusNotFound)
		if wHead.Body.Len() != 0 || wHead.Header().Get("X-FK115-Cover-Status") != "missing" {
			t.Fatalf("HEAD %s: status=%d bodyLen=%d headers=%v", p, wHead.Code, wHead.Body.Len(), wHead.Header())
		}
	}
	// HEAD /books/volume/pages/1 on cold unindexed archive must NOT unpack or record read progress.
	wPageHead := f.request(t, "owner", http.MethodHead, "/api/v1/books/volume/pages/1", "", http.StatusOK)
	if wPageHead.Body.Len() != 0 {
		t.Fatalf("HEAD /pages/1 wrote body bytes: %d", wPageHead.Body.Len())
	}
	assertZeroUnpack("cold HEAD /pages/1 and missing thumbnails")
	var progCnt int
	if err := f.store.DB().QueryRowContext(ctx, `SELECT count(*) FROM book_read_progress`).Scan(&progCnt); err != nil || progCnt != 0 {
		t.Fatalf("HEAD /pages/1 unexpectedly wrote book_read_progress: %d (err=%v)", progCnt, err)
	}

	// 2. Cached page in cache.TypePage serves resized JPEG following active cover preset (default hd <= 600px) via GET & HEAD /pages/{n}/thumbnail (zero unpack).
	book, err := f.store.BookByID(ctx, "volume")
	if err != nil {
		t.Fatal(err)
	}
	var bigPNG bytes.Buffer
	bigImg := image.NewRGBA(image.Rect(0, 0, 800, 600))
	for y := range 600 {
		for x := range 800 {
			bigImg.SetRGBA(x, y, color.RGBA{R: 120, G: 80, B: 200, A: 255})
		}
	}
	if err := png.Encode(&bigPNG, bigImg); err != nil {
		t.Fatal(err)
	}
	cacheKey := fmt.Sprintf("%s:%s:%d", book.ID, archive.BookVersion(book), 2)
	if err := f.server.cache.Put(ctx, cache.TypePage, cacheKey, bigPNG.Bytes(), 10<<20); err != nil {
		t.Fatal(err)
	}
	wPageThumb := f.request(t, "owner", http.MethodGet, "/api/v1/books/volume/pages/2/thumbnail", "", http.StatusOK)
	cfg, fmtName, decErr := image.DecodeConfig(bytes.NewReader(wPageThumb.Body.Bytes()))
	if decErr != nil || fmtName != "jpeg" || cfg.Width != 600 || cfg.Height != 450 {
		t.Fatalf("cached /pages/2/thumbnail: fmt=%q %dx%d err=%v, want jpeg 600x450", fmtName, cfg.Width, cfg.Height, decErr)
	}
	wPageThumbHead := f.request(t, "owner", http.MethodHead, "/api/v1/books/volume/pages/2/thumbnail", "", http.StatusOK)
	if wPageThumbHead.Body.Len() != 0 || wPageThumbHead.Header().Get("Content-Type") != "image/jpeg" {
		t.Fatalf("HEAD /pages/2/thumbnail: bodyLen=%d headers=%v", wPageThumbHead.Body.Len(), wPageThumbHead.Header())
	}

	// 3. 40M pixel bomb in cache.TypePage is safely rejected (404, no OOM).
	bombKey := fmt.Sprintf("%s:%s:%d", book.ID, archive.BookVersion(book), 3)
	if err := f.server.cache.Put(ctx, cache.TypePage, bombKey, makeFakePNGHeaderBomb(10000, 5000), 10<<20); err != nil {
		t.Fatal(err)
	}
	f.request(t, "owner", http.MethodGet, "/api/v1/books/volume/pages/3/thumbnail", "", http.StatusNotFound)

	// 4. Book thumbnail MUST NOT borrow owning series' cached cover (Generate writes ONLY series_thumbnails, leaving book_thumbnails empty).
	var seriesJPG bytes.Buffer
	sImg := image.NewRGBA(image.Rect(0, 0, 64, 96))
	if err := jpeg.Encode(&seriesJPG, sImg, nil); err != nil {
		t.Fatal(err)
	}
	if err := f.thumbs.Generate(ctx, book, seriesJPG.Bytes()); err != nil {
		t.Fatal(err)
	}
	var bookThumbCnt int
	if err := f.store.DB().QueryRowContext(ctx, `SELECT count(*) FROM book_thumbnails`).Scan(&bookThumbCnt); err != nil || bookThumbCnt != 0 {
		t.Fatalf("expected 0 book_thumbnails to verify strict isolation, got %d (err=%v)", bookThumbCnt, err)
	}
	wBookMissing := f.request(t, "owner", http.MethodGet, "/api/v1/books/volume/thumbnail", "", http.StatusNotFound)
	if wBookMissing.Header().Get("X-FK115-Cover-Status") != "missing" {
		t.Fatalf("book without own cover must return 404 missing (never borrow series cover): headers=%v", wBookMissing.Header())
	}
	wBookPlaceholder := f.request(t, "owner", http.MethodGet, "/api/v1/books/volume/thumbnail?placeholder=1", "", http.StatusOK)
	if wBookPlaceholder.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("book without own cover ?placeholder=1 must return 1x1 transparent PNG: headers=%v", wBookPlaceholder.Header())
	}
	// Populate the book's own cached thumbnail and confirm GET & HEAD serve 200 JPEG with zero unpack.
	if err := f.thumbs.GenerateBookThumbnail(ctx, book, seriesJPG.Bytes()); err != nil {
		t.Fatal(err)
	}
	wBookOwn := f.request(t, "owner", http.MethodGet, "/api/v1/books/volume/thumbnail", "", http.StatusOK)
	if wBookOwn.Header().Get("Content-Type") != "image/jpeg" || wBookOwn.Body.Len() == 0 {
		t.Fatalf("book thumbnail with own cached cover failed: status=%d headers=%v", wBookOwn.Code, wBookOwn.Header())
	}
	// HEAD on populated thumbnails returns 200 with Content-Length > 0 and empty body.
	for _, p := range []string{
		"/api/v1/series/series/thumbnail",
		"/api/v1/books/volume/thumbnail",
		"/api/v1/collections/" + col.ID + "/thumbnail",
		"/api/v1/readlists/" + rl.ID + "/thumbnail",
	} {
		wH := f.request(t, "owner", http.MethodHead, p, "", http.StatusOK)
		if wH.Body.Len() != 0 || wH.Header().Get("Content-Type") != "image/jpeg" {
			t.Fatalf("HEAD %s populated: bodyLen=%d headers=%v", p, wH.Body.Len(), wH.Header())
		}
	}
	assertZeroUnpack("book cover isolation + own cached book cover + cached page thumb + HEAD")
}

func TestV451Basic2AMultiDeviceAndExpiredTokenSelfHeal(t *testing.T) {
	t.Parallel()
	srv, store := newKMReaderTestServer(t, true)
	handler := srv.Handler()
	ctx := t.Context()

	// 1. Device A and Device B calling Basic /api/v2/users/me get independent tokens and do NOT evict each other.
	callMe := func(devID, remoteIP, ua string) string {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/v2/users/me", nil)
		req.SetBasicAuth("admin", "AdminPass123!")
		if devID != "" {
			req.Header.Set("X-FK115-Device-Id", devID)
		}
		if remoteIP != "" {
			req.RemoteAddr = remoteIP
		}
		req.Header.Set("User-Agent", ua)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("/users/me status=%d body=%s", w.Code, w.Body.String())
		}
		tok := w.Header().Get("X-Auth-Token")
		if tok == "" {
			t.Fatal("missing X-Auth-Token on Basic /users/me")
		}
		return tok
	}

	tokA := callMe("device-iphone-1", "10.0.0.1:1234", "KMReader/2.0")
	tokB := callMe("device-ipad-2", "10.0.0.2:1234", "KMReader/2.0")
	if tokA == tokB {
		t.Fatalf("different devices got identical tokens: %q", tokA)
	}
	// Both tokens work simultaneously without mutual eviction!
	for name, tok := range map[string]string{"A": tokA, "B": tokB} {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/libraries", nil)
		req.Header.Set("X-Auth-Token", tok)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("device %s token rejected: status=%d body=%s", name, w.Code, w.Body.String())
		}
	}

	// 2. Expired X-Auth-Token + valid Authorization: Basic self-heals on Komga endpoints by issuing a fresh X-Auth-Token.
	past := time.Now().UTC().Add(-2 * time.Hour).Format(time.RFC3339Nano)
	if _, err := store.DB().ExecContext(ctx, `UPDATE auth_sessions SET expires_at=?`, past); err != nil {
		t.Fatal(err)
	}
	reqHeal := httptest.NewRequest(http.MethodGet, "/api/v1/libraries", nil)
	reqHeal.Header.Set("X-Auth-Token", tokA)
	reqHeal.Header.Set("X-FK115-Device-Id", "device-iphone-1")
	reqHeal.Header.Set("User-Agent", "KMReader/2.0")
	reqHeal.SetBasicAuth("admin", "AdminPass123!")
	wHeal := httptest.NewRecorder()
	handler.ServeHTTP(wHeal, reqHeal)
	if wHeal.Code != http.StatusOK {
		t.Fatalf("expired token + basic fallback status=%d body=%s", wHeal.Code, wHeal.Body.String())
	}
	healedTok := wHeal.Header().Get("X-Auth-Token")
	if healedTok == "" || healedTok == tokA {
		t.Fatalf("expected fresh healed X-Auth-Token != %q, got %q", tokA, healedTok)
	}
	// The healed token works on subsequent token-only requests!
	reqVerify := httptest.NewRequest(http.MethodGet, "/api/v1/libraries", nil)
	reqVerify.Header.Set("X-Auth-Token", healedTok)
	wVerify := httptest.NewRecorder()
	handler.ServeHTTP(wVerify, reqVerify)
	if wVerify.Code != http.StatusOK {
		t.Fatalf("healed X-Auth-Token rejected: status=%d body=%s", wVerify.Code, wVerify.Body.String())
	}
}
