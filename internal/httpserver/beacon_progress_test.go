package httpserver

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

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
	if stale := okRec.Header().Get("X-FK115-Progress-Stale"); stale != "" {
		t.Fatalf("applied beacon must not emit X-FK115-Progress-Stale, got %q", stale)
	}
	got, found, err := f.store.BookReadProgress(ownerCtx, "book-b")
	if err != nil || !found || got.Page == nil || *got.Page != 7 || got.Completed {
		t.Fatalf("after beacon seq=5: progress=%+v found=%v err=%v, want page=7 completed=false", got, found, err)
	}

	// 4. Lock 3 (Monotonic anti-regression): stale sequence (3 < 5) for same writerId returns 204 + X-FK115-Progress-Stale: 1 without overwriting page=7.
	staleRec := sendBeacon(
		"/api/v1/books/book-b/read-progress/beacon?u="+database.PrimaryAdminUserID,
		"application/json",
		`{"page":2,"completed":false,"writerId":"`+writerA+`","sequence":3}`,
		map[string]string{"Origin": "http://shelf.example.test"},
	)
	if staleRec.Code != http.StatusNoContent {
		t.Fatalf("stale beacon = %d %s, want 204", staleRec.Code, staleRec.Body.String())
	}
	if stale := staleRec.Header().Get("X-FK115-Progress-Stale"); stale != "1" {
		t.Fatalf("stale sequence beacon X-FK115-Progress-Stale = %q, want %q", stale, "1")
	}
	if updatedAt := staleRec.Header().Get("X-FK115-Progress-Updated-At"); updatedAt != "" {
		t.Fatalf("stale sequence beacon must not emit X-FK115-Progress-Updated-At, got %q", updatedAt)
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
	if stale := newerRec.Header().Get("X-FK115-Progress-Stale"); stale != "" {
		t.Fatalf("applied newer beacon must not emit X-FK115-Progress-Stale, got %q", stale)
	}
	got, found, err = f.store.BookReadProgress(ownerCtx, "book-b")
	if err != nil || !found || got.Page == nil || *got.Page != 10 || !got.Completed {
		t.Fatalf("after beacon seq=6: progress=%+v found=%v err=%v, want page=10 completed=true", got, found, err)
	}

	// 5. Lock 3 mandatory enforcement (Rev44-P2-3): missing/invalid writerId or sequence and oversized body (> 16 KiB) are rejected.
	for name, tc := range map[string]struct {
		body    string
		headers map[string]string
	}{
		"invalid writerId": {
			body:    `{"page":4,"writerId":"not-32-hex","sequence":7}`,
			headers: map[string]string{"Origin": "http://shelf.example.test"},
		},
		"uppercase writerId": {
			body:    `{"page":4,"writerId":"` + strings.Repeat("A", 32) + `","sequence":7}`,
			headers: map[string]string{"Origin": "http://shelf.example.test"},
		},
		"missing both even with header": {
			body: `{"page":4,"completed":false}`,
			headers: map[string]string{
				"Origin":                 "http://shelf.example.test",
				"X-FK115-Progress-Order": writerA + ":99",
			},
		},
		"missing sequence": {
			body:    `{"page":4,"writerId":"` + writerA + `"}`,
			headers: map[string]string{"Origin": "http://shelf.example.test"},
		},
		"zero sequence": {
			body:    `{"page":4,"writerId":"` + writerA + `","sequence":0}`,
			headers: map[string]string{"Origin": "http://shelf.example.test"},
		},
		"negative sequence": {
			body:    `{"page":4,"writerId":"` + writerA + `","sequence":-1}`,
			headers: map[string]string{"Origin": "http://shelf.example.test"},
		},
	} {
		rec := sendBeacon(
			"/api/v1/books/book-b/read-progress/beacon?u="+database.PrimaryAdminUserID,
			"application/json",
			tc.body,
			tc.headers,
		)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "INVALID_PROGRESS") {
			t.Fatalf("%s: status = %d %s, want 400 INVALID_PROGRESS", name, rec.Code, rec.Body.String())
		}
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

func TestProgressClientUpdatedAtPreventsCrossDeviceRollback(t *testing.T) {
	t.Parallel()
	f := newV33HTTPFixture(t, false, false)
	f.library(t, "lib-ts", "Timestamp Lib", true)
	f.book(t, "lib-ts", "ser-ts", "book-ts", false)

	ownerCtx := database.WithUserScope(t.Context(), database.UserScope{
		UserID: database.PrimaryAdminUserID, Username: "owner", IsAdmin: true, AllLibraries: true,
	})

	// Device B (mobile/Kobo) advances to page 18 at T0.
	serverTime := time.Now().UTC().Truncate(time.Second)
	if _, err := f.store.DB().ExecContext(t.Context(), `
INSERT INTO book_read_progress(user_id,book_id,series_id,completed,page,read_date,updated_at)
VALUES(?,'book-ts','ser-ts',0,18,?,?)`,
		database.PrimaryAdminUserID, serverTime.Format(time.RFC3339Nano), serverTime.Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}

	doReq := func(method, body string, headers map[string]string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "/api/v1/books/book-ts/read-progress", strings.NewReader(body))
		req.SetBasicAuth("owner", v33TestPassword)
		req.Header.Set("Content-Type", "application/json")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		f.handler.ServeHTTP(rec, req)
		return rec
	}

	writerB := strings.Repeat("b", 32)

	// 1. Stale draft replay (10s older than server) returns idempotent 204 WITHOUT overwriting page=18.
	staleRec := doReq(http.MethodPatch, `{"page":5,"completed":false}`, map[string]string{
		"X-FK115-Progress-Order":             writerB + ":1",
		"X-FK115-Progress-Client-Updated-At": serverTime.Add(-10 * time.Second).Format(time.RFC3339Nano),
	})
	if staleRec.Code != http.StatusNoContent {
		t.Fatalf("stale PATCH status = %d %s, want 204", staleRec.Code, staleRec.Body.String())
	}
	if stale := staleRec.Header().Get("X-FK115-Progress-Stale"); stale != "1" {
		t.Fatalf("stale PATCH X-FK115-Progress-Stale = %q, want %q", stale, "1")
	}
	if updatedAt := staleRec.Header().Get("X-FK115-Progress-Updated-At"); updatedAt != "" {
		t.Fatalf("stale PATCH must not emit X-FK115-Progress-Updated-At, got %q", updatedAt)
	}
	got, found, err := f.store.BookReadProgress(ownerCtx, "book-ts")
	if err != nil || !found || got.Page == nil || *got.Page != 18 {
		t.Fatalf("stale PATCH rolled back DB progress: %+v found=%v err=%v", got, found, err)
	}

	// 2. Stale DELETE replay also returns idempotent 204 + X-FK115-Progress-Stale: 1 WITHOUT deleting page=18.
	staleDel := doReq(http.MethodDelete, "", map[string]string{
		"X-FK115-Progress-Order":             writerB + ":2",
		"X-FK115-Progress-Client-Updated-At": serverTime.Add(-10 * time.Second).Format(time.RFC3339),
	})
	if staleDel.Code != http.StatusNoContent {
		t.Fatalf("stale DELETE status = %d %s, want 204", staleDel.Code, staleDel.Body.String())
	}
	if stale := staleDel.Header().Get("X-FK115-Progress-Stale"); stale != "1" {
		t.Fatalf("stale DELETE X-FK115-Progress-Stale = %q, want %q", stale, "1")
	}
	got, found, err = f.store.BookReadProgress(ownerCtx, "book-ts")
	if err != nil || !found || got.Page == nil || *got.Page != 18 {
		t.Fatalf("stale DELETE wiped DB progress: %+v found=%v err=%v", got, found, err)
	}

	// 3. Invalid X-FK115-Progress-Client-Updated-At returns 400 INVALID_PROGRESS.
	badTs := doReq(http.MethodPatch, `{"page":6,"completed":false}`, map[string]string{
		"X-FK115-Progress-Client-Updated-At": "not-a-timestamp",
	})
	if badTs.Code != http.StatusBadRequest || !strings.Contains(badTs.Body.String(), "INVALID_PROGRESS") {
		t.Fatalf("invalid timestamp header = %d %s, want 400 INVALID_PROGRESS", badTs.Code, badTs.Body.String())
	}

	// 4. Fresh client timestamp updates progress cleanly without X-FK115-Progress-Stale.
	freshRec := doReq(http.MethodPatch, `{"page":25,"completed":false}`, map[string]string{
		"X-FK115-Progress-Order":             writerB + ":3",
		"X-FK115-Progress-Client-Updated-At": serverTime.Add(5 * time.Second).Format(time.RFC3339Nano),
	})
	if freshRec.Code != http.StatusNoContent {
		t.Fatalf("fresh PATCH status = %d %s, want 204", freshRec.Code, freshRec.Body.String())
	}
	if stale := freshRec.Header().Get("X-FK115-Progress-Stale"); stale != "" {
		t.Fatalf("fresh PATCH must not emit X-FK115-Progress-Stale, got %q", stale)
	}
	got, found, err = f.store.BookReadProgress(ownerCtx, "book-ts")
	if err != nil || !found || got.Page == nil || *got.Page != 25 {
		t.Fatalf("fresh PATCH did not update progress: %+v found=%v err=%v", got, found, err)
	}
}

func TestProgressNASClockSkew60sSameDeviceAndBaselineHeader(t *testing.T) {
	t.Parallel()
	f := newV33HTTPFixture(t, false, false)
	f.library(t, "lib-skew", "Skew Lib", true)
	f.book(t, "lib-skew", "ser-skew", "book-skew", false)

	ownerCtx := database.WithUserScope(t.Context(), database.UserScope{
		UserID: database.PrimaryAdminUserID, Username: "owner", IsAdmin: true, AllLibraries: true,
	})
	doReq := func(method, body string, headers map[string]string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "/api/v1/books/book-skew/read-progress", strings.NewReader(body))
		req.SetBasicAuth("owner", v33TestPassword)
		req.Header.Set("Content-Type", "application/json")
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		f.handler.ServeHTTP(rec, req)
		return rec
	}

	writerA := strings.Repeat("a", 32)
	writerB := strings.Repeat("b", 32)

	// 1. Device A writes page 10 online; server returns X-FK115-Progress-Updated-At baseline.
	r1 := doReq(http.MethodPatch, `{"page":10,"completed":false}`, map[string]string{
		"X-FK115-Progress-Order": writerA + ":10",
	})
	if r1.Code != http.StatusNoContent {
		t.Fatalf("device A online page 10 = %d %s, want 204", r1.Code, r1.Body.String())
	}
	serverBaselineStr := strings.TrimSpace(r1.Header().Get("X-FK115-Progress-Updated-At"))
	serverBaseline, err := time.Parse(time.RFC3339Nano, serverBaselineStr)
	if err != nil {
		t.Fatalf("missing/invalid X-FK115-Progress-Updated-At header %q: %v", serverBaselineStr, err)
	}

	// 2. NAS clock is +60s ahead of browser: Device A replays offline page 11 draft with
	//    Client-Updated-At 59s behind server time -> same writerId passes through without drop!
	r2 := doReq(http.MethodPatch, `{"page":11,"completed":false}`, map[string]string{
		"X-FK115-Progress-Order":               writerA + ":11",
		"X-FK115-Progress-Client-Updated-At":   serverBaseline.Add(-59 * time.Second).Format(time.RFC3339Nano),
		"X-FK115-Progress-Baseline-Updated-At": serverBaselineStr,
	})
	if r2.Code != http.StatusNoContent {
		t.Fatalf("same-device skew replay = %d %s, want 204", r2.Code, r2.Body.String())
	}
	got, found, err := f.store.BookReadProgress(ownerCtx, "book-skew")
	if err != nil || !found || got.Page == nil || *got.Page != 11 {
		t.Fatalf("same-device +60s skew draft was dropped: %+v found=%v err=%v", got, found, err)
	}
	baselineAfter11 := strings.TrimSpace(r2.Header().Get("X-FK115-Progress-Updated-At"))
	if baselineAfter11 == "" {
		t.Fatal("expected updated X-FK115-Progress-Updated-At header after page 11")
	}

	// 3. Different device (Device B) with matching server baseline succeeds despite -60s client clock skew.
	r3 := doReq(http.MethodPatch, `{"page":15,"completed":false}`, map[string]string{
		"X-FK115-Progress-Order":               writerB + ":1",
		"X-FK115-Progress-Client-Updated-At":   serverBaseline.Add(-60 * time.Second).Format(time.RFC3339Nano),
		"X-FK115-Progress-Baseline-Updated-At": baselineAfter11,
	})
	if r3.Code != http.StatusNoContent {
		t.Fatalf("device B baseline CAS under skew = %d %s, want 204", r3.Code, r3.Body.String())
	}
	got, found, err = f.store.BookReadProgress(ownerCtx, "book-skew")
	if err != nil || !found || got.Page == nil || *got.Page != 15 {
		t.Fatalf("device B baseline CAS write failed: %+v found=%v err=%v", got, found, err)
	}

	// 4. Advance Device B timestamp +5s on server; Device A replays stale offline draft (page 12, old baseline)
	//    -> idempotent 204 and DB MUST stay at page 15 (no rollback)!
	futureTS := time.Now().UTC().Add(5 * time.Second).Format(time.RFC3339Nano)
	if _, err := f.store.DB().ExecContext(t.Context(), `
UPDATE book_read_progress SET updated_at=? WHERE user_id=? AND book_id='book-skew'`, futureTS, database.PrimaryAdminUserID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.DB().ExecContext(t.Context(), `
UPDATE book_progress_write_order SET updated_at=? WHERE user_id=? AND book_id='book-skew' AND writer_id=?`, futureTS, database.PrimaryAdminUserID, writerB); err != nil {
		t.Fatal(err)
	}
	rStale := doReq(http.MethodPatch, `{"page":12,"completed":false}`, map[string]string{
		"X-FK115-Progress-Order":               writerA + ":12",
		"X-FK115-Progress-Client-Updated-At":   serverBaseline.Add(-58 * time.Second).Format(time.RFC3339Nano),
		"X-FK115-Progress-Baseline-Updated-At": baselineAfter11,
	})
	if rStale.Code != http.StatusNoContent {
		t.Fatalf("stale cross-device replay status = %d %s, want 204", rStale.Code, rStale.Body.String())
	}
	if stale := rStale.Header().Get("X-FK115-Progress-Stale"); stale != "1" {
		t.Fatalf("stale cross-device PATCH X-FK115-Progress-Stale = %q, want %q", stale, "1")
	}
	if hdr := rStale.Header().Get("X-FK115-Progress-Updated-At"); hdr != "" {
		t.Fatalf("stale rejected replay must not emit X-FK115-Progress-Updated-At, got %q", hdr)
	}
	got, found, err = f.store.BookReadProgress(ownerCtx, "book-skew")
	if err != nil || !found || got.Page == nil || *got.Page != 15 {
		t.Fatalf("stale device A draft rolled back device B page 15: %+v found=%v err=%v", got, found, err)
	}

	// 5. Malformed X-FK115-Progress-Baseline-Updated-At returns 400 INVALID_PROGRESS.
	badBaseline := doReq(http.MethodPatch, `{"page":16,"completed":false}`, map[string]string{
		"X-FK115-Progress-Baseline-Updated-At": "not-a-timestamp",
	})
	if badBaseline.Code != http.StatusBadRequest || !strings.Contains(badBaseline.Body.String(), "INVALID_PROGRESS") {
		t.Fatalf("malformed baseline header = %d %s, want 400 INVALID_PROGRESS", badBaseline.Code, badBaseline.Body.String())
	}
}

func TestBeaconReadProgressAntiRollbackBaselineAndClientTimestamp(t *testing.T) {
	t.Parallel()
	f := newV33HTTPFixture(t, false, false)
	f.library(t, "lib-beacon-cas", "Beacon CAS Lib", true)
	f.book(t, "lib-beacon-cas", "ser-beacon-cas", "book-beacon-cas", false)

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

	sendBeacon := func(body string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost,
			"/api/v1/books/book-beacon-cas/read-progress/beacon?u="+database.PrimaryAdminUserID,
			strings.NewReader(body))
		req.Host = "shelf.example.test"
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "http://shelf.example.test")
		req.Header.Set("Sec-Fetch-Site", "same-origin")
		for _, c := range cookies {
			req.AddCookie(c)
		}
		rec := httptest.NewRecorder()
		f.handler.ServeHTTP(rec, req)
		return rec
	}

	ownerCtx := database.WithUserScope(t.Context(), database.UserScope{
		UserID: database.PrimaryAdminUserID, Username: "owner", IsAdmin: true, AllLibraries: true,
	})
	writerA := strings.Repeat("a", 32)
	writerB := strings.Repeat("b", 32)

	// Device B advances to page 18 at serverTime.
	serverTime := time.Now().UTC().Truncate(time.Millisecond)
	serverTS := serverTime.Format(time.RFC3339Nano)
	if _, err := f.store.DB().ExecContext(t.Context(), `
INSERT INTO book_read_progress(user_id,book_id,series_id,completed,page,read_date,updated_at)
VALUES(?,'book-beacon-cas','ser-beacon-cas',0,18,?,?)`, database.PrimaryAdminUserID, serverTS, serverTS); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.DB().ExecContext(t.Context(), `
INSERT INTO book_progress_write_order(user_id,book_id,writer_id,sequence,updated_at)
VALUES(?,'book-beacon-cas',?,1,?)`, database.PrimaryAdminUserID, writerB, serverTS); err != nil {
		t.Fatal(err)
	}

	// 1. Stale beacon with older baselineUpdatedAt must return 204 and NOT roll back page=18.
	staleBaseRec := sendBeacon(`{"page":4,"completed":false,"writerId":"` + writerA + `","sequence":1,"baselineUpdatedAt":"` +
		serverTime.Add(-5*time.Second).Format(time.RFC3339Nano) + `","clientUpdatedAt":"` +
		serverTime.Add(-4*time.Second).Format(time.RFC3339Nano) + `"}`)
	if staleBaseRec.Code != http.StatusNoContent {
		t.Fatalf("stale baseline beacon = %d %s, want 204", staleBaseRec.Code, staleBaseRec.Body.String())
	}
	if stale := staleBaseRec.Header().Get("X-FK115-Progress-Stale"); stale != "1" {
		t.Fatalf("stale baseline beacon X-FK115-Progress-Stale = %q, want %q", stale, "1")
	}
	if hdr := staleBaseRec.Header().Get("X-FK115-Progress-Updated-At"); hdr != "" {
		t.Fatalf("stale baseline beacon must not emit X-FK115-Progress-Updated-At, got %q", hdr)
	}
	got, found, err := f.store.BookReadProgress(ownerCtx, "book-beacon-cas")
	if err != nil || !found || got.Page == nil || *got.Page != 18 {
		t.Fatalf("stale baseline beacon rolled back DB progress: %+v found=%v err=%v", got, found, err)
	}

	// 2. Stale beacon with older clientUpdatedAt (no baselineUpdatedAt) must return 204 + X-FK115-Progress-Stale: 1 and NOT roll back page=18.
	staleClientRec := sendBeacon(`{"page":5,"completed":false,"writerId":"` + writerA + `","sequence":2,"clientUpdatedAt":"` +
		serverTime.Add(-10*time.Second).Format(time.RFC3339Nano) + `"}`)
	if staleClientRec.Code != http.StatusNoContent {
		t.Fatalf("stale clientUpdatedAt beacon = %d %s, want 204", staleClientRec.Code, staleClientRec.Body.String())
	}
	if stale := staleClientRec.Header().Get("X-FK115-Progress-Stale"); stale != "1" {
		t.Fatalf("stale clientUpdatedAt beacon X-FK115-Progress-Stale = %q, want %q", stale, "1")
	}
	if hdr := staleClientRec.Header().Get("X-FK115-Progress-Updated-At"); hdr != "" {
		t.Fatalf("stale clientUpdatedAt beacon must not emit X-FK115-Progress-Updated-At, got %q", hdr)
	}
	got, found, err = f.store.BookReadProgress(ownerCtx, "book-beacon-cas")
	if err != nil || !found || got.Page == nil || *got.Page != 18 {
		t.Fatalf("stale clientUpdatedAt beacon rolled back DB progress: %+v found=%v err=%v", got, found, err)
	}

	// 3. Malformed baselineUpdatedAt or clientUpdatedAt returns 400 INVALID_PROGRESS.
	for name, body := range map[string]string{
		"bad baselineUpdatedAt": `{"page":6,"completed":false,"writerId":"` + writerA + `","sequence":3,"baselineUpdatedAt":"bad-ts"}`,
		"bad clientUpdatedAt":   `{"page":6,"completed":false,"writerId":"` + writerA + `","sequence":3,"clientUpdatedAt":"bad-ts"}`,
	} {
		rec := sendBeacon(body)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "INVALID_PROGRESS") {
			t.Fatalf("%s: status = %d %s, want 400 INVALID_PROGRESS", name, rec.Code, rec.Body.String())
		}
	}

	// 4. Matching baselineUpdatedAt succeeds cleanly without X-FK115-Progress-Stale.
	freshRec := sendBeacon(`{"page":21,"completed":false,"writerId":"` + writerA + `","sequence":4,"baselineUpdatedAt":"` +
		serverTS + `","clientUpdatedAt":"` + serverTime.Add(time.Second).Format(time.RFC3339Nano) + `"}`)
	if freshRec.Code != http.StatusNoContent {
		t.Fatalf("fresh baseline beacon = %d %s, want 204", freshRec.Code, freshRec.Body.String())
	}
	if stale := freshRec.Header().Get("X-FK115-Progress-Stale"); stale != "" {
		t.Fatalf("fresh baseline beacon must not emit X-FK115-Progress-Stale, got %q", stale)
	}
	if updatedAt := freshRec.Header().Get("X-FK115-Progress-Updated-At"); updatedAt == "" {
		t.Fatal("fresh baseline beacon expected X-FK115-Progress-Updated-At header")
	}
	got, found, err = f.store.BookReadProgress(ownerCtx, "book-beacon-cas")
	if err != nil || !found || got.Page == nil || *got.Page != 21 {
		t.Fatalf("fresh baseline beacon did not persist page=21: %+v found=%v err=%v", got, found, err)
	}
}

func TestBookReadProgressDTORetainsNanosecondPrecision(t *testing.T) {
	t.Parallel()
	f := newV33HTTPFixture(t, false, false)
	f.library(t, "lib-nano", "Nano Lib", true)
	f.book(t, "lib-nano", "ser-nano", "book-nano", false)

	getBookProgress := func() map[string]any {
		t.Helper()
		rec := f.request(t, "owner", http.MethodGet, "/api/v1/books/book-nano", "", http.StatusOK)
		var dto map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &dto); err != nil {
			t.Fatalf("decode book dto: %v", err)
		}
		rp, ok := dto["readProgress"].(map[string]any)
		if !ok || rp == nil {
			t.Fatalf("expected non-nil readProgress, got %#v", dto["readProgress"])
		}
		return rp
	}

	// 1. Seed two sub-second timestamps within the exact same second and verify
	//    GET /api/v1/books/{id} and GET /api/v1/books/{id}/read-progress retain RFC3339Nano precision.
	t1 := "2026-12-27T10:00:00.123456789Z"
	t2 := "2026-12-27T10:00:00.654321987Z"
	if _, err := f.store.DB().ExecContext(t.Context(), `
INSERT INTO book_read_progress(user_id,book_id,series_id,completed,page,read_date,updated_at)
VALUES(?,'book-nano','ser-nano',0,4,?,?)`, database.PrimaryAdminUserID, t1, t1); err != nil {
		t.Fatal(err)
	}
	rp1 := getBookProgress()
	if rp1["lastModified"] != t1 || rp1["readDate"] != t1 || rp1["created"] != t1 {
		t.Fatalf("GET /api/v1/books/{id} truncated sub-second progress timestamps: got %#v, want %q", rp1, t1)
	}
	recRP := f.request(t, "owner", http.MethodGet, "/api/v1/books/book-nano/read-progress", "", http.StatusOK)
	var directRP map[string]any
	if err := json.Unmarshal(recRP.Body.Bytes(), &directRP); err != nil {
		t.Fatalf("decode read-progress dto: %v", err)
	}
	if directRP["lastModified"] != t1 || directRP["readDate"] != t1 || directRP["created"] != t1 {
		t.Fatalf("GET /api/v1/books/{id}/read-progress truncated timestamps: got %#v, want %q", directRP, t1)
	}

	// Advance within the same second to t2: GET /api/v1/books/{id} must reflect the distinct sub-second timestamp.
	if _, err := f.store.DB().ExecContext(t.Context(), `
UPDATE book_read_progress SET page=9, read_date=?, updated_at=? WHERE user_id=? AND book_id='book-nano'`,
		t2, t2, database.PrimaryAdminUserID); err != nil {
		t.Fatal(err)
	}
	rp2 := getBookProgress()
	if rp2["lastModified"] != t2 {
		t.Fatalf("same-second advance lastModified = %v, want %q", rp2["lastModified"], t2)
	}
	if rp2["lastModified"] == rp1["lastModified"] {
		t.Fatalf("same-second updates collapsed to identical lastModified %v", rp2["lastModified"])
	}

	// 2. Live PATCH /read-progress header X-FK115-Progress-Updated-At must match
	//    GET /api/v1/books/{id} readProgress.lastModified bit-for-bit.
	patchReq := httptest.NewRequest(http.MethodPatch, "/api/v1/books/book-nano/read-progress",
		strings.NewReader(`{"page":12,"completed":false}`))
	patchReq.SetBasicAuth("owner", v33TestPassword)
	patchReq.Header.Set("Content-Type", "application/json")
	patchRec := httptest.NewRecorder()
	f.handler.ServeHTTP(patchRec, patchReq)
	if patchRec.Code != http.StatusNoContent {
		t.Fatalf("PATCH read-progress = %d %s, want 204", patchRec.Code, patchRec.Body.String())
	}
	patchUpdatedAt := strings.TrimSpace(patchRec.Header().Get("X-FK115-Progress-Updated-At"))
	if patchUpdatedAt == "" {
		t.Fatal("PATCH missing X-FK115-Progress-Updated-At header")
	}
	rpAfterPatch := getBookProgress()
	if rpAfterPatch["lastModified"] != patchUpdatedAt {
		t.Fatalf("GET /api/v1/books/{id} lastModified=%v != PATCH X-FK115-Progress-Updated-At=%q", rpAfterPatch["lastModified"], patchUpdatedAt)
	}
}
