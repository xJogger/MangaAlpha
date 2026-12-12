package httpserver

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/xJogger/fake-komga-115/internal/database"
)

func TestBeaconReadProgressTripleLocks(t *testing.T) {
	t.Parallel()
	f := newV33HTTPFixture(t, false, false)
	f.library(t, "lib-b", "Beacon Lib", true)
	f.book(t, "lib-b", "ser-b", "book-b", false)

	// Create a second user with no access to lib-b to verify cross-user & permission checks.
	otherUser, err := f.store.CreateUser(t.Context(), database.CreateUserInput{
		Username: "beacon-other", Password: v33TestPassword, AllLibraries: false,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Login as owner to obtain a real browser session cookie (matching navigator.sendBeacon).
	loginReq := httptest.NewRequest(http.MethodPost, "/admin/api/auth/login",
		strings.NewReader(`{"username":"owner","password":"`+v33TestPassword+`"}`))
	loginReq.Host = "shelf.example.test"
	loginReq.Header.Set("Content-Type", "application/json")
	loginRec := httptest.NewRecorder()
	f.handler.ServeHTTP(loginRec, loginReq)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("login returned %d: %s", loginRec.Code, loginRec.Body.String())
	}
	cookies := loginRec.Result().Cookies()
	if len(cookies) == 0 {
		t.Fatal("expected session cookie from login")
	}

	ownerCtx := database.WithUserScope(t.Context(), database.UserScope{
		UserID: database.PrimaryAdminUserID, Username: "owner", IsAdmin: true, AllLibraries: true,
	})
	sendBeacon := func(path, contentType, body string, headers map[string]string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Host = "shelf.example.test"
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		for _, c := range cookies {
			req.AddCookie(c)
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		f.handler.ServeHTTP(rec, req)
		return rec
	}

	writerA := strings.Repeat("a", 32)

	// 1. Lock 1 (CSRF): Cross-origin Origin or Sec-Fetch-Site must be rejected with 403 CSRF_REJECTED.
	csrfRec := sendBeacon(
		"/api/v1/books/book-b/read-progress/beacon?u="+database.PrimaryAdminUserID,
		"text/plain;charset=UTF-8",
		`{"page":3,"completed":false,"writerId":"`+writerA+`","sequence":1}`,
		map[string]string{"Origin": "https://evil.example.test"},
	)
	if csrfRec.Code != http.StatusForbidden || !strings.Contains(csrfRec.Body.String(), "CSRF_REJECTED") {
		t.Fatalf("cross-origin beacon = %d %s, want 403 CSRF_REJECTED", csrfRec.Code, csrfRec.Body.String())
	}
	csrfFetchSiteRec := sendBeacon(
		"/api/v1/books/book-b/read-progress/beacon?u="+database.PrimaryAdminUserID,
		"application/json",
		`{"page":3,"completed":false,"writerId":"`+writerA+`","sequence":1}`,
		map[string]string{"Sec-Fetch-Site": "cross-site"},
	)
	if csrfFetchSiteRec.Code != http.StatusForbidden || !strings.Contains(csrfFetchSiteRec.Body.String(), "CSRF_REJECTED") {
		t.Fatalf("cross-site Sec-Fetch-Site beacon = %d %s, want 403 CSRF_REJECTED", csrfFetchSiteRec.Code, csrfFetchSiteRec.Body.String())
	}

	// 2. Lock 2 (?u=<uid>): Missing ?u or mismatched ?u must return 409 USER_CONTEXT_MISMATCH.
	for name, target := range map[string]string{
		"missing u":    "/api/v1/books/book-b/read-progress/beacon",
		"empty u":      "/api/v1/books/book-b/read-progress/beacon?u=",
		"mismatched u": "/api/v1/books/book-b/read-progress/beacon?u=" + otherUser.ID,
	} {
		rec := sendBeacon(
			target,
			"text/plain;charset=UTF-8",
			`{"page":3,"completed":false,"writerId":"`+writerA+`","sequence":1}`,
			map[string]string{"Origin": "http://shelf.example.test", "Sec-Fetch-Site": "same-origin"},
		)
		if rec.Code != http.StatusConflict {
			t.Fatalf("%s: status = %d %s, want 409", name, rec.Code, rec.Body.String())
		}
		var errBody map[string]string
		if err := json.Unmarshal(rec.Body.Bytes(), &errBody); err != nil || errBody["error"] != "USER_CONTEXT_MISMATCH" {
			t.Fatalf("%s: error payload = %s, want USER_CONTEXT_MISMATCH", name, rec.Body.String())
		}
	}

	// 3. Valid POST with text/plain;charset=UTF-8 (real navigator.sendBeacon Content-Type) persists progress and returns 204.
	okRec := sendBeacon(
		"/api/v1/books/book-b/read-progress/beacon?u="+database.PrimaryAdminUserID,
		"text/plain;charset=UTF-8",
		`{"page":7,"completed":false,"writerId":"`+writerA+`","sequence":5}`,
		map[string]string{"Origin": "http://shelf.example.test", "Sec-Fetch-Site": "same-origin"},
	)
	if okRec.Code != http.StatusNoContent {
		t.Fatalf("valid text/plain beacon = %d %s, want 204", okRec.Code, okRec.Body.String())
	}
	got, found, err := f.store.BookReadProgress(ownerCtx, "book-b")
	if err != nil || !found || got.Page == nil || *got.Page != 7 || got.Completed {
		t.Fatalf("after beacon seq=5: progress=%+v found=%v err=%v, want page=7 completed=false", got, found, err)
	}

	// 4. Lock 3 (Monotonic anti-regression): stale sequence (3 < 5) for same writerId returns 204 without overwriting page=7.
	staleRec := sendBeacon(
		"/api/v1/books/book-b/read-progress/beacon?u="+database.PrimaryAdminUserID,
		"application/json",
		`{"page":2,"completed":false,"writerId":"`+writerA+`","sequence":3}`,
		map[string]string{"Origin": "http://shelf.example.test"},
	)
	if staleRec.Code != http.StatusNoContent {
		t.Fatalf("stale beacon = %d %s, want 204", staleRec.Code, staleRec.Body.String())
	}
	got, found, err = f.store.BookReadProgress(ownerCtx, "book-b")
	if err != nil || !found || got.Page == nil || *got.Page != 7 || got.Completed {
		t.Fatalf("stale beacon regressed progress: %+v found=%v err=%v", got, found, err)
	}

	// Newer sequence (6 > 5) with application/json updates progress cleanly.
	newerRec := sendBeacon(
		"/api/v1/books/book-b/read-progress/beacon?u="+database.PrimaryAdminUserID,
		"application/json",
		`{"page":10,"completed":true,"writerId":"`+writerA+`","sequence":6}`,
		map[string]string{"Origin": "http://shelf.example.test"},
	)
	if newerRec.Code != http.StatusNoContent {
		t.Fatalf("newer beacon = %d %s, want 204", newerRec.Code, newerRec.Body.String())
	}
	got, found, err = f.store.BookReadProgress(ownerCtx, "book-b")
	if err != nil || !found || got.Page == nil || *got.Page != 10 || !got.Completed {
		t.Fatalf("after beacon seq=6: progress=%+v found=%v err=%v, want page=10 completed=true", got, found, err)
	}

	// 5. Invalid writerId/sequence and oversized body (> 16 KiB) are rejected.
	badOrder := sendBeacon(
		"/api/v1/books/book-b/read-progress/beacon?u="+database.PrimaryAdminUserID,
		"application/json",
		`{"page":4,"writerId":"not-32-hex","sequence":7}`,
		map[string]string{"Origin": "http://shelf.example.test"},
	)
	if badOrder.Code != http.StatusBadRequest {
		t.Fatalf("invalid writerId beacon = %d %s, want 400", badOrder.Code, badOrder.Body.String())
	}
	oversized := sendBeacon(
		"/api/v1/books/book-b/read-progress/beacon?u="+database.PrimaryAdminUserID,
		"application/json",
		`{"page":4,"writerId":"`+strings.Repeat("a", 20<<10)+`","sequence":8}`,
		map[string]string{"Origin": "http://shelf.example.test"},
	)
	if oversized.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized beacon = %d %s, want 413", oversized.Code, oversized.Body.String())
	}

	// 6. Unauthorized library isolation: user without access to lib-b receives 404.
	unauthReq := httptest.NewRequest(http.MethodPost,
		"/api/v1/books/book-b/read-progress/beacon?u="+otherUser.ID,
		strings.NewReader(`{"page":2,"writerId":"`+writerA+`","sequence":10}`))
	unauthReq.Host = "shelf.example.test"
	unauthReq.SetBasicAuth("beacon-other", v33TestPassword)
	unauthReq.Header.Set("Origin", "http://shelf.example.test")
	unauthRec := httptest.NewRecorder()
	f.handler.ServeHTTP(unauthRec, unauthReq)
	if unauthRec.Code != http.StatusNotFound {
		t.Fatalf("unauthorized library beacon = %d %s, want 404", unauthRec.Code, unauthRec.Body.String())
	}
}
