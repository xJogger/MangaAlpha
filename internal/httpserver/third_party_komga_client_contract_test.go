package httpserver

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/xJogger/fake-komga-115/internal/database"
)

// ============================================================================
// Suite 1: KMReader Stateful Auth Singleflight, Session Slot Reuse & API Keys
// ============================================================================

func TestThirdPartyClientKMReaderAuthSingleflightAndAPIKeys(t *testing.T) {
	t.Parallel()
	f := newThirdPartyContractFixture(t, nil)
	handler := f.server.Handler()

	// 1. Cold-start concurrent Basic Auth from 16 goroutines with same account + device UA:
	//    password verification & implicit session mint coalesce via singleflight ->
	//    every goroutine gets 200 OK with the EXACT SAME X-Auth-Token, and auth_sessions has 1 row.
	const workers = 16
	const uaPad = "KMReader/2.1 (iPad; iPadOS 18.0)"
	const devPad = "kmreader-ipad-slot-1"

	tokens := make([]string, workers)
	errs := make([]error, workers)
	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(workers)
	for i := range workers {
		go func(idx int) {
			defer wg.Done()
			<-start
			req := httptest.NewRequest(http.MethodGet, "/api/v2/users/me", nil)
			req.RemoteAddr = "10.10.0.11:50000"
			req.SetBasicAuth("owner", thirdPartyContractPassword)
			req.Header.Set("User-Agent", uaPad)
			req.Header.Set("X-FK115-Device-Id", devPad)
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, req)
			if w.Code != http.StatusOK {
				errs[idx] = fmt.Errorf("worker %d status=%d body=%s", idx, w.Code, w.Body.String())
				return
			}
			tokens[idx] = w.Header().Get("X-Auth-Token")
		}(i)
	}
	close(start)
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
		if tokens[i] == "" {
			t.Fatalf("worker %d returned empty X-Auth-Token", i)
		}
		if tokens[i] != tokens[0] {
			t.Fatalf("concurrent Basic Auth minted divergent tokens: worker[0]=%q vs worker[%d]=%q", tokens[0], i, tokens[i])
		}
	}
	tokPad := tokens[0]
	if n := f.countTableWhere("auth_sessions", ""); n != 1 {
		t.Fatalf("expected strictly 1 auth_sessions row after %d concurrent cold Basic Auth calls, got %d", workers, n)
	}

	// 2. 20 sequential requests from the same device reuse the exact same slot (auth_sessions stays 1).
	for i := range 20 {
		var w *httptest.ResponseRecorder
		switch i % 3 {
		case 0:
			// Basic Auth with empty X-Auth-Token (KMReader polling style)
			w = f.serve(http.MethodGet, "/api/v2/users/me", "owner", thirdPartyContractPassword, nil, map[string]string{
				"User-Agent":        uaPad,
				"X-FK115-Device-Id": devPad,
				"X-Auth-Token":      "",
			})
		case 1:
			// X-Auth-Token reuse
			w = f.serve(http.MethodGet, "/api/v2/users/me", "", "", nil, map[string]string{
				"User-Agent":        uaPad,
				"X-FK115-Device-Id": devPad,
				"X-Auth-Token":      tokPad,
			})
		default:
			// Cookie reuse with remember-me echoes active session token without adding auth_sessions rows
			req := httptest.NewRequest(http.MethodGet, "/api/v2/users/me?remember-me=true", nil)
			req.Header.Set("User-Agent", uaPad)
			req.Header.Set("X-FK115-Device-Id", devPad)
			req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: tokPad})
			w = httptest.NewRecorder()
			handler.ServeHTTP(w, req)
		}
		if w.Code != http.StatusOK {
			t.Fatalf("sequential iter %d status=%d body=%s", i, w.Code, w.Body.String())
		}
		if got := w.Header().Get("X-Auth-Token"); got != tokPad {
			t.Fatalf("sequential iter %d X-Auth-Token=%q, want reused %q", i, got, tokPad)
		}
	}
	if n := f.countTableWhere("auth_sessions", ""); n != 1 {
		t.Fatalf("auth_sessions grew during 20 same-device requests: got %d, want strictly 1", n)
	}

	// 3. Another device UA gets an independent session slot without evicting the first device.
	const uaPhone = "KMReader/2.1 (iPhone; iOS 18.0)"
	wPhone := f.serve(http.MethodGet, "/api/v2/users/me", "owner", thirdPartyContractPassword, nil, map[string]string{
		"User-Agent":        uaPhone,
		"X-FK115-Device-Id": "kmreader-iphone-slot-2",
	})
	if wPhone.Code != http.StatusOK {
		t.Fatalf("second device /users/me status=%d body=%s", wPhone.Code, wPhone.Body.String())
	}
	tokPhone := wPhone.Header().Get("X-Auth-Token")
	if tokPhone == "" || tokPhone == tokPad {
		t.Fatalf("second device got invalid or colliding token: phone=%q pad=%q", tokPhone, tokPad)
	}
	if n := f.countTableWhere("auth_sessions", ""); n != 2 {
		t.Fatalf("expected 2 independent auth_sessions rows, got %d", n)
	}
	for label, tok := range map[string]string{"iPad": tokPad, "iPhone": tokPhone} {
		wCheck := f.serve(http.MethodGet, "/api/v1/libraries", "", "", nil, map[string]string{"X-Auth-Token": tok})
		if wCheck.Code != http.StatusOK {
			t.Fatalf("device %s token was unexpectedly evicted: status=%d body=%s", label, wCheck.Code, wCheck.Body.String())
		}
	}

	// 4. Apple re-login creates two API Keys with identical comment: both succeed (201 Created) and coexist.
	type apiKeyResp struct {
		ID      string `json:"id"`
		Key     string `json:"key"`
		Comment string `json:"comment"`
	}
	createSameCommentKey := func(attempt int) apiKeyResp {
		t.Helper()
		w := f.serve(http.MethodPost, "/api/v2/users/me/api-keys", "owner", thirdPartyContractPassword,
			strings.NewReader(`{"comment":"KMReader Apple ReLogin"}`),
			map[string]string{"Content-Type": "application/json", "User-Agent": uaPad},
		)
		if w.Code != http.StatusCreated {
			t.Fatalf("attempt %d POST /api/v2/users/me/api-keys status=%d body=%s, want 201", attempt, w.Code, w.Body.String())
		}
		var out apiKeyResp
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("unmarshal key %d: %v", attempt, err)
		}
		if out.ID == "" || !strings.HasPrefix(out.Key, "fk115_") || out.Comment != "KMReader Apple ReLogin" {
			t.Fatalf("unexpected api key payload #%d: %+v", attempt, out)
		}
		return out
	}
	key1 := createSameCommentKey(1)
	key2 := createSameCommentKey(2)
	if key1.ID == key2.ID || key1.Key == key2.Key {
		t.Fatalf("duplicate-comment API keys must have distinct IDs and keys: k1=%+v k2=%+v", key1, key2)
	}
	for label, rawKey := range map[string]string{"key1": key1.Key, "key2": key2.Key} {
		w := f.serve(http.MethodGet, "/api/v2/users/me", "", "", nil, map[string]string{"X-API-Key": rawKey})
		if w.Code != http.StatusOK {
			t.Fatalf("%s failed to authenticate after coexistence check: status=%d body=%s", label, w.Code, w.Body.String())
		}
	}
	wList := f.serve(http.MethodGet, "/api/v2/users/me/api-keys", "", "", nil, map[string]string{"X-Auth-Token": tokPad})
	if wList.Code != http.StatusOK {
		t.Fatalf("GET /api/v2/users/me/api-keys status=%d", wList.Code)
	}
	var listed []apiKeyResp
	if err := json.Unmarshal(wList.Body.Bytes(), &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed) != 2 {
		t.Fatalf("expected 2 coexisting API keys, got %d: %+v", len(listed), listed)
	}
	if strings.Contains(wList.Body.String(), key1.Key) || strings.Contains(wList.Body.String(), key2.Key) {
		t.Fatal("GET /api/v2/users/me/api-keys leaked plaintext API key")
	}
}

// ============================================================================
// Suite 3: KMReader Multi-Field Sort, Dual-User Filter Isolation (complete /
//          ageRating / readDate), PDF mediaProfile & releaseDate Sanitization
// ============================================================================

func TestThirdPartyClientKMReaderMultiSortUserFiltersPDFAndReleaseDate(t *testing.T) {
	t.Parallel()
	cbzBytes := makeContractCBZ(t, 2)
	f := newThirdPartyContractFixture(t, map[string][]byte{
		"/shelf/Alpha/Vol02.pdf": cbzBytes,
		"/shelf/Alpha/Vol01.cbz": cbzBytes,
		"/shelf/Beta/Vol01.cbz":  cbzBytes,
	})
	ctx := t.Context()

	f.seedTrapWebDAVLibrary("lib-a", "AllAges Shelf A", "/shelf")
	if err := f.store.UpsertLibrary(ctx, database.Library{
		ID: "lib-b", Name: "AllAges Shelf B", ProviderType: database.ProviderLocal, RootPath: filepath.Join(f.dir, "lib-b"), Enabled: true,
	}); err != nil {
		t.Fatal(err)
	}

	userA, err := f.store.CreateUser(ctx, database.CreateUserInput{
		Username: "alice", Password: thirdPartyContractPassword, AllLibraries: false, AllowedLibraryIDs: []string{"lib-a"}, AllowNSFW: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	userB, err := f.store.CreateUser(ctx, database.CreateUserInput{
		Username: "bob", Password: thirdPartyContractPassword, AllLibraries: true, AllowNSFW: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.SetUserShowNSFW(ctx, userB.ID, true); err != nil {
		t.Fatal(err)
	}

	now := "2026-01-10T00:00:00Z"
	f.execSQL(`
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id) VALUES
('s-alpha','lib-a','c1','Alpha Tales','Alpha',2,?,?,'scan'),
('s-beta','lib-a','c2','Beta Sketches','Beta',1,?,?,'scan'),
('s-zero','lib-a','c3','Empty Archive','Empty',0,?,?,'scan'),
('s-restricted','lib-b','c4','Restricted Anthology','Restricted',1,?,?,'scan')`,
		now, now, now, now, now, now, now, now)

	f.execSQL(`
INSERT INTO series_metadata(series_id,title,title_sort,age_rating,total_book_count,is_nsfw,updated_at) VALUES
('s-alpha','Alpha Tales','Alpha Tales',12,2,0,?),
('s-beta','Beta Sketches','Beta Sketches',16,3,0,?),
('s-zero','Empty Archive','Empty Archive',NULL,0,0,?),
('s-restricted','Restricted Anthology','Restricted Anthology',18,1,1,?)`,
		now, now, now, now)

	f.execSQL(`
INSERT INTO books(id,library_id,series_id,file_id,parent_cid,name,size,pick_code,number_sort,created_at,updated_at,seen_scan_id) VALUES
('b-alpha-pdf','lib-a','s-alpha','/Alpha/Vol02.pdf','c1','Vol 02.pdf',?,'',2,'2026-02-01T00:00:00Z','2026-02-01T00:00:00Z','scan'),
('b-alpha-cbz','lib-a','s-alpha','/Alpha/Vol01.cbz','c1','Vol 01.cbz',?,'',1,'2026-02-03T00:00:00Z','2026-02-03T00:00:00Z','scan'),
('b-beta-cbz','lib-a','s-beta','/Beta/Vol01.cbz','c2','Vol 01.cbz',?,'',1,'2026-02-02T00:00:00Z','2026-02-02T00:00:00Z','scan'),
('b-rest-cbz','lib-b','s-restricted','Restricted/Vol01.cbz','c4','Vol 01.cbz',?,'',1,'2026-02-04T00:00:00Z','2026-02-04T00:00:00Z','scan')`,
		len(cbzBytes), len(cbzBytes), len(cbzBytes), len(cbzBytes))

	// Non-canonical release dates to test strict YYYY-MM-DD / null normalization.
	f.execSQL(`
INSERT INTO book_metadata(book_id,release_date,updated_at) VALUES
('b-alpha-pdf','2021-07',?),
('b-alpha-cbz','2020/02/30',?),
('b-beta-cbz','2023',?)`, now, now, now)
	f.execSQL(`
INSERT INTO series_books_metadata(series_id,release_date,updated_at) VALUES
('s-alpha','2021',?),
('s-beta','not-a-valid-date',?)
ON CONFLICT(series_id) DO UPDATE SET release_date=excluded.release_date`, now, now)

	// Dual-user read progress:
	// - Alice (userA) read s-alpha (b-alpha-pdf) in March 2026 (in-progress).
	// - Bob (userB) completed s-beta (b-beta-cbz) in June 2026 AND s-alpha in July 2026.
	f.execSQL(`
INSERT INTO book_read_progress(user_id,book_id,series_id,page,completed,read_date,updated_at) VALUES
(?,'b-alpha-pdf','s-alpha',4,0,'2026-03-10T08:00:00Z','2026-03-10T08:00:00Z'),
(?,'b-beta-cbz','s-beta',20,1,'2026-06-15T12:00:00Z','2026-06-15T12:00:00Z'),
(?,'b-alpha-cbz','s-alpha',18,1,'2026-07-20T12:00:00Z','2026-07-20T12:00:00Z')`,
		userA.ID, userB.ID, userB.ID)

	postIDsAs := func(user, endpoint, body string) []string {
		t.Helper()
		w := f.serve(http.MethodPost, endpoint, user, thirdPartyContractPassword, strings.NewReader(body), map[string]string{
			"Content-Type": "application/json",
		})
		if w.Code != http.StatusOK {
			t.Fatalf("%s POST %s status=%d body=%s", user, endpoint, w.Code, w.Body.String())
		}
		var page struct {
			Content []struct {
				ID string `json:"id"`
			} `json:"content"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil {
			t.Fatal(err)
		}
		out := make([]string, len(page.Content))
		for i, c := range page.Content {
			out[i] = c.ID
		}
		return out
	}

	// 1. Multi-field sort on /api/v1/books and /api/v1/series.
	wMultiBooks := f.serve(http.MethodGet, "/api/v1/books?sort=series,asc&sort=metadata.numberSort,asc", "alice", thirdPartyContractPassword, nil, nil)
	if wMultiBooks.Code != http.StatusOK {
		t.Fatalf("multi-sort /books status=%d body=%s", wMultiBooks.Code, wMultiBooks.Body.String())
	}
	var bookPage struct {
		Content []struct {
			ID string `json:"id"`
		} `json:"content"`
	}
	if err := json.Unmarshal(wMultiBooks.Body.Bytes(), &bookPage); err != nil {
		t.Fatal(err)
	}
	gotBooks := make([]string, len(bookPage.Content))
	for i, c := range bookPage.Content {
		gotBooks[i] = c.ID
	}
	if !slices.Equal(gotBooks, []string{"b-alpha-cbz", "b-alpha-pdf", "b-beta-cbz"}) {
		t.Fatalf("multi-sort books = %v, want [b-alpha-cbz b-alpha-pdf b-beta-cbz]", gotBooks)
	}

	wMultiSeries := f.serve(http.MethodGet, "/api/v1/series?sort=booksCount,desc&sort=metadata.titleSort,asc", "alice", thirdPartyContractPassword, nil, nil)
	if wMultiSeries.Code != http.StatusOK {
		t.Fatalf("multi-sort /series status=%d body=%s", wMultiSeries.Code, wMultiSeries.Body.String())
	}
	var serPage struct {
		Content []struct {
			ID string `json:"id"`
		} `json:"content"`
	}
	if err := json.Unmarshal(wMultiSeries.Body.Bytes(), &serPage); err != nil {
		t.Fatal(err)
	}
	gotSeries := make([]string, len(serPage.Content))
	for i, c := range serPage.Content {
		gotSeries[i] = c.ID
	}
	if !slices.Equal(gotSeries, []string{"s-alpha", "s-beta", "s-zero"}) {
		t.Fatalf("multi-sort series = %v, want [s-alpha s-beta s-zero]", gotSeries)
	}

	// 2. complete filter (anti-0==0 + per-user library/NSFW scope).
	if got := postIDsAs("alice", "/api/v1/series/list", `{"condition":{"complete":{"isTrue":{},"isFalse":null}}}`); !slices.Equal(got, []string{"s-alpha"}) {
		t.Fatalf("alice complete=true = %v, want [s-alpha] (excludes 0==0 s-zero and unauthorized s-restricted)", got)
	}
	if got := postIDsAs("bob", "/api/v1/series/list?sort=metadata.titleSort,asc", `{"condition":{"complete":{"isTrue":{}}}}`); !slices.Equal(got, []string{"s-alpha", "s-restricted"}) {
		t.Fatalf("bob complete=true = %v, want [s-alpha s-restricted]", got)
	}

	// 3. ageRating filter + null sibling stripping + NSFW isolation.
	if got := postIDsAs("alice", "/api/v1/series/list", `{"condition":{"ageRating":{"is":"12","isNot":null}}}`); !slices.Equal(got, []string{"s-alpha"}) {
		t.Fatalf("alice ageRating=12 = %v, want [s-alpha]", got)
	}
	if got := postIDsAs("alice", "/api/v1/series/list", `{"condition":{"ageRating":{"is":"18"}}}`); len(got) != 0 {
		t.Fatalf("alice leaked restricted ageRating=18 series: %v", got)
	}
	if got := postIDsAs("bob", "/api/v1/series/list", `{"condition":{"ageRating":{"is":"18"}}}`); !slices.Equal(got, []string{"s-restricted"}) {
		t.Fatalf("bob ageRating=18 = %v, want [s-restricted]", got)
	}

	// 4. Strict dual-user isolation for readDate & readStatus on both series and books:
	//    Bob's June/July read dates and READ completion MUST NEVER pollute Alice's queries!
	if got := postIDsAs("alice", "/api/v1/series/list", `{"condition":{"readDate":{"after":"2026-05-01T00:00:00Z"}}}`); len(got) != 0 {
		t.Fatalf("alice series readDate polluted by bob's progress: %v", got)
	}
	if got := postIDsAs("alice", "/api/v1/books/list", `{"condition":{"readDate":{"after":"2026-05-01T00:00:00Z"}}}`); len(got) != 0 {
		t.Fatalf("alice books readDate polluted by bob's progress: %v", got)
	}
	if got := postIDsAs("alice", "/api/v1/books/list", `{"condition":{"readStatus":{"operator":"is","value":"READ"}}}`); len(got) != 0 {
		t.Fatalf("alice READ books polluted by bob's completed books: %v", got)
	}
	if got := postIDsAs("bob", "/api/v1/series/list?sort=metadata.titleSort,asc", `{"condition":{"readDate":{"after":"2026-05-01T00:00:00Z"}}}`); !slices.Equal(got, []string{"s-alpha", "s-beta"}) {
		t.Fatalf("bob series readDate after May 2026 = %v, want [s-alpha s-beta]", got)
	}
	if got := postIDsAs("alice", "/api/v1/series/list", `{"condition":{"readDate":{"before":"2026-05-01T00:00:00Z"}}}`); !slices.Equal(got, []string{"s-alpha"}) {
		t.Fatalf("alice series readDate before May 2026 = %v, want [s-alpha]", got)
	}
	if got := postIDsAs("bob", "/api/v1/series/list", `{"condition":{"readDate":{"before":"2026-05-01T00:00:00Z"}}}`); len(got) != 0 {
		t.Fatalf("bob series readDate polluted by alice's March progress: %v", got)
	}

	// 5. PDF mediaProfile == "PDF", CBZ == "DIVINA", and strict releaseDate sanitization.
	checkBook := func(bookID, wantProfile string, wantDate any) {
		t.Helper()
		w := f.serve(http.MethodGet, "/api/v1/books/"+bookID, "alice", thirdPartyContractPassword, nil, nil)
		if w.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/books/%s status=%d", bookID, w.Code)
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
			t.Fatalf("book %s: mediaProfile=%q (want %q), releaseDate=%#v (want %#v)",
				bookID, dto.Media.MediaProfile, wantProfile, dto.Metadata.ReleaseDate, wantDate)
		}
	}
	checkBook("b-alpha-pdf", "PDF", "2021-07-01")
	checkBook("b-alpha-cbz", "DIVINA", nil) // "2020/02/30" invalid calendar date -> null
	checkBook("b-beta-cbz", "DIVINA", "2023-01-01")

	checkSeriesRelease := func(seriesID string, wantDate any) {
		t.Helper()
		w := f.serve(http.MethodGet, "/api/v1/series/"+seriesID, "alice", thirdPartyContractPassword, nil, nil)
		if w.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/series/%s status=%d", seriesID, w.Code)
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
			t.Fatalf("series %s booksMetadata.releaseDate=%#v, want %#v", seriesID, dto.BooksMetadata.ReleaseDate, wantDate)
		}
	}
	checkSeriesRelease("s-alpha", "2021-01-01")
	checkSeriesRelease("s-beta", nil)

	f.trap.assertZeroReads(t, "KMReader multi-sort, filters, PDF profile, and releaseDate sanitization")
}
func TestThirdPartyClientCSRFAndAuthThreeStageContracts(t *testing.T) {
	t.Parallel()

	t.Run("csrf_ipv6_default_ports_trusted_xfh_and_readonly_search_boundary", func(t *testing.T) {
		f := newThirdPartyContractFixture(t, nil)
		ctx := t.Context()
		f.server.trustedProxies = newTrustedProxyChecker("127.0.0.1/32")
		if err := f.store.UpsertLibrary(ctx, database.Library{
			ID: "csrf-lib", Name: "CSRFLib", ProviderType: database.ProviderLocal, RootCID: "local:/csrf", RootPath: t.TempDir(), Enabled: true,
		}); err != nil {
			t.Fatal(err)
		}
		f.seedSeriesBook("csrf-lib", "csrf-ser", "CSRFWork", "csrf-book", "Vol01.cbz", "/CSRFWork/Vol01.cbz", 128)

		sessionTok, _, err := f.store.CreateSessionForUser(ctx, database.PrimaryAdminUserID, "owner", true, "Browser/1")
		if err != nil {
			t.Fatal(err)
		}
		handler := f.server.Handler()

		send := func(method, target, remoteAddr, host, body string, headers map[string]string) *httptest.ResponseRecorder {
			t.Helper()
			var rdr io.Reader
			if body != "" {
				rdr = strings.NewReader(body)
			}
			req := httptest.NewRequest(method, target, rdr)
			if remoteAddr != "" {
				req.RemoteAddr = remoteAddr
			}
			if host != "" {
				req.Host = host
			}
			req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: sessionTok})
			for k, v := range headers {
				req.Header.Set(k, v)
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			return rec
		}

		// 1. IPv6 RFC 5952 normalization on write endpoint: [2001:0db8::1]:8080 matches [2001:db8::1]:8080.
		wIPv6 := send(http.MethodPatch, "/api/v1/books/csrf-book/read-progress", "198.51.100.9:4000", "[2001:db8::1]:8080", `{"page":1,"completed":false}`, map[string]string{
			"Origin":       "http://[2001:0db8::1]:8080",
			"Content-Type": "application/json",
		})
		if wIPv6.Code != http.StatusNoContent {
			t.Fatalf("IPv6 RFC 5952 Origin write status=%d body=%s, want 204", wIPv6.Code, wIPv6.Body.String())
		}

		// 2. Scheme-aware default port stripping + trusted X-Forwarded-Host first-hop matching.
		wTrustedXFH := send(http.MethodPatch, "/api/v1/books/csrf-book/read-progress", "127.0.0.1:4001", "internal-upstream:8080", `{"page":2,"completed":false}`, map[string]string{
			"Origin":            "https://[2001:0db8::1]:443",
			"X-Forwarded-Proto": "https",
			"X-Forwarded-Host":  "[2001:db8::1], internal-upstream:8080",
			"Content-Type":      "application/json",
		})
		if wTrustedXFH.Code != http.StatusNoContent {
			t.Fatalf("trusted X-Forwarded-Host + default :443 strip status=%d body=%s, want 204", wTrustedXFH.Code, wTrustedXFH.Body.String())
		}

		// 3. Untrusted peer spoofing X-Forwarded-Host MUST be rejected (403).
		wUntrustedXFH := send(http.MethodPatch, "/api/v1/books/csrf-book/read-progress", "198.51.100.9:4002", "internal-upstream:8080", `{"page":2,"completed":false}`, map[string]string{
			"Origin":            "https://pub.example",
			"X-Forwarded-Proto": "https",
			"X-Forwarded-Host":  "pub.example",
			"Content-Type":      "application/json",
		})
		if wUntrustedXFH.Code != http.StatusForbidden {
			t.Fatalf("untrusted X-Forwarded-Host status=%d body=%s, want 403", wUntrustedXFH.Code, wUntrustedXFH.Body.String())
		}

		// 4. Default port mismatch by scheme: Origin http://comics.example:443 vs Host comics.example (https) -> 403.
		wSchemePortMismatch := send(http.MethodPatch, "/api/v1/books/csrf-book/read-progress", "127.0.0.1:4003", "comics.example", `{"page":2,"completed":false}`, map[string]string{
			"Origin":            "http://comics.example:443",
			"X-Forwarded-Proto": "https",
			"Content-Type":      "application/json",
		})
		if wSchemePortMismatch.Code != http.StatusForbidden {
			t.Fatalf("http:443 vs https default host status=%d body=%s, want 403", wSchemePortMismatch.Code, wSchemePortMismatch.Body.String())
		}

		// 5. Read-only Komga search paths: POST /api/v1/series/list and /api/v1/books/list.
		for _, searchPath := range []string{"/api/v1/series/list", "/api/v1/books/list"} {
			// 5a. Origin-less pure-Referer JSON client behind unconfigured reverse proxy (host mismatch) -> ALLOWED (200).
			wOK := send(http.MethodPost, searchPath, "198.51.100.9:4010", "internal.local:8080", `{}`, map[string]string{
				"Referer":      "https://comics.example/browse",
				"Content-Type": "application/json; charset=utf-8",
			})
			if wOK.Code != http.StatusOK {
				t.Fatalf("POST %s pure-Referer JSON status=%d body=%s, want 200", searchPath, wOK.Code, wOK.Body.String())
			}

			// 5b. Sec-Fetch-Site: cross-site -> REJECTED (403).
			wCrossSite := send(http.MethodPost, searchPath, "198.51.100.9:4011", "internal.local:8080", `{}`, map[string]string{
				"Sec-Fetch-Site": "cross-site",
				"Content-Type":   "application/json",
			})
			if wCrossSite.Code != http.StatusForbidden {
				t.Fatalf("POST %s Sec-Fetch-Site: cross-site status=%d, want 403", searchPath, wCrossSite.Code)
			}

			// 5c. Origin: null -> REJECTED (403).
			wNullOrigin := send(http.MethodPost, searchPath, "198.51.100.9:4012", "internal.local:8080", `{}`, map[string]string{
				"Origin":       "null",
				"Content-Type": "application/json",
			})
			if wNullOrigin.Code != http.StatusForbidden {
				t.Fatalf("POST %s Origin: null status=%d, want 403", searchPath, wNullOrigin.Code)
			}

			// 5d. Cross-origin Origin -> REJECTED (403).
			wEvilOrigin := send(http.MethodPost, searchPath, "198.51.100.9:4013", "internal.local:8080", `{}`, map[string]string{
				"Origin":       "https://evil.example",
				"Content-Type": "application/json",
			})
			if wEvilOrigin.Code != http.StatusForbidden {
				t.Fatalf("POST %s cross-origin Origin status=%d, want 403", searchPath, wEvilOrigin.Code)
			}

			// 5e. Simple HTML form content types (anti-CSRF slow-query amplification) -> REJECTED (403).
			for _, badCT := range []string{
				"application/x-www-form-urlencoded",
				"multipart/form-data; boundary=xyz",
				"text/plain",
			} {
				wForm := send(http.MethodPost, searchPath, "198.51.100.9:4014", "internal.local:8080", `{}`, map[string]string{
					"Referer":      "https://comics.example/browse",
					"Content-Type": badCT,
				})
				if wForm.Code != http.StatusForbidden {
					t.Fatalf("POST %s simple form Content-Type=%q status=%d, want 403", searchPath, badCT, wForm.Code)
				}
			}
		}

		// 6. State-changing write endpoints remain STRICTLY zero-relaxed against mismatched Referer.
		for _, tc := range []struct {
			method, path, body string
		}{
			{http.MethodPost, "/api/v1/collections", `{"name":"Sneaky","ordered":false,"seriesIds":["csrf-ser"]}`},
			{http.MethodPatch, "/api/v1/books/csrf-book/read-progress", `{"page":1,"completed":true}`},
		} {
			wWrite := send(tc.method, tc.path, "198.51.100.9:4020", "internal.local:8080", tc.body, map[string]string{
				"Referer":      "https://comics.example/browse",
				"Content-Type": "application/json",
			})
			if wWrite.Code != http.StatusForbidden {
				t.Fatalf("state-changing %s %s with mismatched Referer status=%d, want 403", tc.method, tc.path, wWrite.Code)
			}
		}
	})

	t.Run("three_stage_auth_api_key_same_account_fast_path_and_cross_account_override", func(t *testing.T) {
		f := newThirdPartyContractFixture(t, nil)
		ctx := t.Context()
		root := t.TempDir()
		cbzBytes := makeContractCBZ(t, 2)
		if err := os.MkdirAll(filepath.Join(root, "AuthWork"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, "AuthWork", "Vol01.cbz"), cbzBytes, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := f.store.UpsertLibrary(ctx, database.Library{
			ID: "auth-lib", Name: "AuthLib", ProviderType: database.ProviderLocal, RootCID: "local:" + root, RootPath: root, Enabled: true,
		}); err != nil {
			t.Fatal(err)
		}
		f.seedSeriesBook("auth-lib", "auth-ser", "AuthWork", "auth-book", "Vol01.cbz", "AuthWork/Vol01.cbz", len(cbzBytes))

		userB, err := f.store.CreateUser(ctx, database.CreateUserInput{
			Username: "readerB", Password: thirdPartyContractPassword, AllLibraries: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		ownerSess, _, err := f.store.CreateSessionForUser(ctx, database.PrimaryAdminUserID, "owner", true, "Browser/1")
		if err != nil {
			t.Fatal(err)
		}
		apiKeyRaw, _, err := f.store.CreateAPIKeyForUser(ctx, userB.ID, "client-key")
		if err != nil {
			t.Fatal(err)
		}
		handler := f.server.Handler()

		// Stage 1a: Invalid X-API-Key / Bearer MUST fail closed (401) even when a valid owner session cookie is attached.
		for _, hdr := range []map[string]string{
			{"X-API-Key": "definitely-invalid-key"},
			{"Authorization": "Bearer definitely-invalid-bearer"},
		} {
			req := httptest.NewRequest(http.MethodGet, "/api/v2/users/me", nil)
			req.AddCookie(&http.Cookie{Name: sessionCookieName, Value: ownerSess})
			for k, v := range hdr {
				req.Header.Set(k, v)
			}
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != http.StatusUnauthorized {
				t.Fatalf("invalid API key %v with valid cookie status=%d body=%s, want 401 fail-closed", hdr, rec.Code, rec.Body.String())
			}
		}

		// Stage 1b: Valid X-API-Key takes precedence over owner cookie, returns userB, emits ZERO Set-Cookie, and login/set-cookie rejects with 403.
		reqAPIKey := httptest.NewRequest(http.MethodGet, "/api/v2/users/me", nil)
		reqAPIKey.AddCookie(&http.Cookie{Name: sessionCookieName, Value: ownerSess})
		reqAPIKey.Header.Set("X-API-Key", apiKeyRaw)
		recAPIKey := httptest.NewRecorder()
		handler.ServeHTTP(recAPIKey, reqAPIKey)
		if recAPIKey.Code != http.StatusOK || !strings.Contains(recAPIKey.Body.String(), `"readerB"`) {
			t.Fatalf("valid X-API-Key status=%d body=%s, want 200 readerB", recAPIKey.Code, recAPIKey.Body.String())
		}
		if len(recAPIKey.Header().Values("Set-Cookie")) != 0 {
			t.Fatalf("API key auth must never emit Set-Cookie: %v", recAPIKey.Header().Values("Set-Cookie"))
		}
		reqSetCookieAPIKey := httptest.NewRequest(http.MethodGet, "/api/v1/login/set-cookie", nil)
		reqSetCookieAPIKey.Header.Set("X-API-Key", apiKeyRaw)
		recSetCookieAPIKey := httptest.NewRecorder()
		handler.ServeHTTP(recSetCookieAPIKey, reqSetCookieAPIKey)
		if recSetCookieAPIKey.Code != http.StatusForbidden {
			t.Fatalf("GET /api/v1/login/set-cookie via API key status=%d, want 403", recSetCookieAPIKey.Code)
		}

		// Stage 2: Same-account Session fast path (case-insensitive username match with Basic header).
		// Sending a bogus Basic password proves Stage 2 returns O(1) without hashing or touching authLimiter,
		// without emitting Set-Cookie, and without downgrading remember_me=1!
		reqFast := httptest.NewRequest(http.MethodGet, "/api/v1/libraries", nil)
		reqFast.AddCookie(&http.Cookie{Name: komgaSessionCookieName, Value: ownerSess})
		reqFast.SetBasicAuth("OWNER", "wrong-password-skipped-by-fast-path")
		recFast := httptest.NewRecorder()
		handler.ServeHTTP(recFast, reqFast)
		if recFast.Code != http.StatusOK {
			t.Fatalf("same-account Session+Basic fast path status=%d body=%s, want 200", recFast.Code, recFast.Body.String())
		}
		if len(recFast.Header().Values("Set-Cookie")) != 0 {
			t.Fatalf("same-account Session fast path must not rewrite Set-Cookie: %v", recFast.Header().Values("Set-Cookie"))
		}
		var rememberFlag int
		if err := f.store.DB().QueryRowContext(ctx, `SELECT remember FROM auth_sessions WHERE user_id=?`, database.PrimaryAdminUserID).Scan(&rememberFlag); err != nil || rememberFlag != 1 {
			t.Fatalf("owner remember session downgraded: flag=%d err=%v", rememberFlag, err)
		}

		// Stage 3a: Cross-account Basic with wrong password skips stale owner cookie and fails closed (401).
		reqCrossBad := httptest.NewRequest(http.MethodGet, "/api/v1/libraries", nil)
		reqCrossBad.AddCookie(&http.Cookie{Name: sessionCookieName, Value: ownerSess})
		reqCrossBad.SetBasicAuth("readerB", "wrong-password")
		recCrossBad := httptest.NewRecorder()
		handler.ServeHTTP(recCrossBad, reqCrossBad)
		if recCrossBad.Code != http.StatusUnauthorized {
			t.Fatalf("cross-account Basic bad password with valid owner cookie status=%d, want 401 fail-closed", recCrossBad.Code)
		}

		// Stage 3b: Cross-account Basic with valid credentials on non-media Komga API skips owner cookie,
		// executes as readerB, and auto-issues remember=0 KOMGA-SESSION + fk115_session cookies overwriting stale cookie.
		reqCrossOK := httptest.NewRequest(http.MethodGet, "/api/v1/libraries", nil)
		reqCrossOK.AddCookie(&http.Cookie{Name: sessionCookieName, Value: ownerSess})
		reqCrossOK.AddCookie(&http.Cookie{Name: komgaSessionCookieName, Value: ownerSess})
		reqCrossOK.SetBasicAuth("readerB", thirdPartyContractPassword)
		recCrossOK := httptest.NewRecorder()
		handler.ServeHTTP(recCrossOK, reqCrossOK)
		if recCrossOK.Code != http.StatusOK {
			t.Fatalf("cross-account Basic valid status=%d body=%s, want 200", recCrossOK.Code, recCrossOK.Body.String())
		}
		newTok := recCrossOK.Header().Get("X-Auth-Token")
		if newTok == "" || newTok == ownerSess {
			t.Fatalf("expected auto-issued X-Auth-Token for readerB, got %q", newTok)
		}
		var hasKomgaCookie, hasFKCookie bool
		for _, c := range recCrossOK.Result().Cookies() {
			if c.Name == komgaSessionCookieName && c.Value == newTok {
				hasKomgaCookie = true
			}
			if c.Name == sessionCookieName && c.Value == newTok {
				hasFKCookie = true
			}
		}
		if !hasKomgaCookie || !hasFKCookie {
			t.Fatalf("expected both KOMGA-SESSION and fk115_session cookies overwriting stale cookie, got %v", recCrossOK.Header().Values("Set-Cookie"))
		}
		var userBRemember int
		if err := f.store.DB().QueryRowContext(ctx, `SELECT remember FROM auth_sessions WHERE user_id=?`, userB.ID).Scan(&userBRemember); err != nil || userBRemember != 0 {
			t.Fatalf("auto-issued Basic session must land in remember=0 pool, got remember=%d err=%v", userBRemember, err)
		}
		// Verify the newly minted cookie authenticates as readerB (NOT owner).
		reqMeB := httptest.NewRequest(http.MethodGet, "/api/v2/users/me", nil)
		reqMeB.AddCookie(&http.Cookie{Name: komgaSessionCookieName, Value: newTok})
		recMeB := httptest.NewRecorder()
		handler.ServeHTTP(recMeB, reqMeB)
		if recMeB.Code != http.StatusOK || !strings.Contains(recMeB.Body.String(), `"readerB"`) {
			t.Fatalf("auto-issued cookie /api/v2/users/me status=%d body=%s, want readerB", recMeB.Code, recMeB.Body.String())
		}

		// Stage 3c: Media endpoints with Basic Auth NEVER emit Set-Cookie (preserving 24h caching contract).
		userC, err := f.store.CreateUser(ctx, database.CreateUserInput{
			Username: "mediaBasicUser", Password: thirdPartyContractPassword, AllLibraries: true,
		})
		if err != nil {
			t.Fatal(err)
		}
		_ = userC
		for _, mediaPath := range []string{
			"/api/v1/books/auth-book/thumbnail",
			"/api/v1/books/auth-book/pages/1",
			"/api/v1/books/auth-book/file",
		} {
			wMedia := f.serve(http.MethodGet, mediaPath, "mediaBasicUser", thirdPartyContractPassword, nil, nil)
			if wMedia.Code != http.StatusOK && wMedia.Code != http.StatusNotFound {
				t.Fatalf("GET %s Basic status=%d body=%s", mediaPath, wMedia.Code, wMedia.Body.String())
			}
			if len(wMedia.Header().Values("Set-Cookie")) != 0 {
				t.Fatalf("media endpoint %s emitted Set-Cookie on Basic auth: %v", mediaPath, wMedia.Header().Values("Set-Cookie"))
			}
		}
	})
}
func TestThirdPartyClientTaxonomyAndBookTagsContracts(t *testing.T) {
	t.Parallel()
	f := newThirdPartyContractFixture(t, nil)
	ctx := t.Context()

	for _, lib := range []database.Library{
		{ID: "tax-a", Name: "TaxA", ProviderType: database.ProviderLocal, RootCID: "local:/taxa", RootPath: t.TempDir(), Enabled: true},
		{ID: "tax-b", Name: "TaxB", ProviderType: database.ProviderLocal, RootCID: "local:/taxb", RootPath: t.TempDir(), Enabled: true},
		{ID: "tax-hidden-personal", Name: "TaxPersonalHidden", ProviderType: database.ProviderLocal, RootCID: "local:/taxph", RootPath: t.TempDir(), Enabled: true},
		{ID: "tax-disabled", Name: "TaxDisabled", ProviderType: database.ProviderLocal, RootCID: "local:/taxdis", RootPath: t.TempDir(), Enabled: false},
	} {
		if err := f.store.UpsertLibrary(ctx, lib); err != nil {
			t.Fatal(err)
		}
	}

	f.seedSeriesBook("tax-a", "s-a1", "WorkA", "b-a1", "Vol01.cbz", "/WorkA/Vol01.cbz", 100)
	f.seedSeriesBook("tax-b", "s-b1", "WorkB", "b-b1", "Vol01.cbz", "/WorkB/Vol01.cbz", 100)
	f.seedSeriesBook("tax-b", "s-nsfw", "WorkNSFW", "b-nsfw", "Vol01.cbz", "/WorkNSFW/Vol01.cbz", 100)
	f.seedSeriesBook("tax-hidden-personal", "s-ph", "WorkPH", "b-ph", "Vol01.cbz", "/WorkPH/Vol01.cbz", 100)
	f.seedSeriesBook("tax-disabled", "s-dis", "WorkDis", "b-dis", "Vol01.cbz", "/WorkDis/Vol01.cbz", 100)

	// Series tags vs book tags (including ASCII case-fold duplicate "Action"/"action" and Unicode Kelvin sign U+212A vs "k").
	f.execSQL(`INSERT INTO series_metadata(series_id,is_nsfw,publisher,tags_json,genres_json,updated_at) VALUES
('s-a1',0,'PubA','["Action","Beta","k-tag"]','["SciFi"]','2026-01-01T00:00:00Z'),
('s-b1',0,'PubB','["Drama"]','["Slice"]','2026-01-01T00:00:00Z'),
('s-nsfw',1,'PubNSFW','["nsfw-series-tag"]','["AdultGenre"]','2026-01-01T00:00:00Z'),
('s-ph',0,'PubPH','["ph-series-tag"]','[]','2026-01-01T00:00:00Z'),
('s-dis',0,'PubDis','["dis-series-tag"]','[]','2026-01-01T00:00:00Z')`)
	f.execSQL(`INSERT INTO series_tags SELECT series_id,value FROM series_metadata,json_each(tags_json)`)
	f.execSQL(`INSERT INTO series_genres SELECT series_id,value FROM series_metadata,json_each(genres_json)`)
	f.execSQL(`INSERT INTO series_authors(series_id,name,role) VALUES
('s-a1','Alice Writer','writer'),
('s-b1','Bob Artist','penciller'),
('s-nsfw','NSFW Author','writer')`)

	// Book tags populate series_book_tags via book_metadata trigger.
	kelvinTag := "\u212A-tag"
	f.execSQL(`INSERT INTO book_metadata(book_id,title,tags_json) VALUES
('b-a1','Vol 1',?),
('b-b1','Vol 1','["b-only-tag","ReadListShared"]'),
('b-nsfw','Vol 1','["nsfw-book-tag"]'),
('b-ph','Vol 1','["ph-book-tag"]'),
('b-dis','Vol 1','["dis-book-tag"]')`, fmt.Sprintf(`["action","alpha",%q]`, kelvinTag))

	// Create SFW user with tax-hidden-personal hidden in personal preferences, and an NSFW-enabled admin.
	sfwUser, err := f.store.CreateUser(ctx, database.CreateUserInput{
		Username: "sfwTaxUser", Password: thirdPartyContractPassword, AllLibraries: true, AllowNSFW: false,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.SetUserPreferences(ctx, sfwUser.ID, nil, &[]string{"tax-hidden-personal"}); err != nil {
		t.Fatal(err)
	}
	// Owner readlist containing both SFW and NSFW books + sfwUser private readlist.
	f.execSQL(`INSERT INTO readlists(id,user_id,name,summary,ordered,kobo_sync,created_at,updated_at) VALUES
('rl-sfw',?,'SFW List','',1,0,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z'),
('rl-owner',?,'Owner List','',1,0,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`, sfwUser.ID, database.PrimaryAdminUserID)
	f.execSQL(`INSERT INTO readlist_books(readlist_id,book_id,position) VALUES
('rl-sfw','b-a1',0),('rl-sfw','b-b1',1),('rl-sfw','b-nsfw',2),
('rl-owner','b-b1',0),('rl-owner','b-nsfw',1)`)

	decodeList := func(t *testing.T, w *httptest.ResponseRecorder) []string {
		t.Helper()
		if w.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s, want 200", w.Code, w.Body.String())
		}
		var out []string
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("decode string list: %v body=%s", err, w.Body.String())
		}
		return out
	}

	// 1. GET /api/v1/tags: splits series_tags + series_book_tags, ASCII-folds "Action"/"action" together,
	//    preserves BOTH "k-tag" and U+212A "K-tag" (NOT strings.EqualFold!), and filters NSFW & personal-hidden libs.
	gotTags := decodeList(t, f.serve(http.MethodGet, "/api/v1/tags", "sfwTaxUser", thirdPartyContractPassword, nil, nil))
	actionMatches := 0
	for _, tg := range gotTags {
		if strings.EqualFold(tg, "action") {
			actionMatches++
		}
	}
	if actionMatches != 1 {
		t.Fatalf("GET /api/v1/tags expected 1 ASCII-deduped Action/action entry, got %v", gotTags)
	}
	if !slices.Contains(gotTags, "k-tag") || !slices.Contains(gotTags, kelvinTag) {
		t.Fatalf("GET /api/v1/tags must use pure ASCII folding (keeping both k-tag and U+212A), got %v", gotTags)
	}
	if !slices.Contains(gotTags, "alpha") || !slices.Contains(gotTags, "Beta") || !slices.Contains(gotTags, "b-only-tag") {
		t.Fatalf("GET /api/v1/tags missing merged tags: %v", gotTags)
	}
	for _, forbidden := range []string{"nsfw-series-tag", "nsfw-book-tag", "ph-series-tag", "ph-book-tag", "dis-series-tag", "dis-book-tag"} {
		if slices.Contains(gotTags, forbidden) {
			t.Fatalf("GET /api/v1/tags leaked %q to SFW/hidden user: %v", forbidden, gotTags)
		}
	}

	// 2. GET /api/v1/tags/book: global, library_id (normalized order cache reuse), series_id (DirectSeriesAccess), readlist_id.
	bookTagsGlobal := decodeList(t, f.serve(http.MethodGet, "/api/v1/tags/book", "sfwTaxUser", thirdPartyContractPassword, nil, nil))
	if !slices.Contains(bookTagsGlobal, "action") || !slices.Contains(bookTagsGlobal, "b-only-tag") || slices.Contains(bookTagsGlobal, "nsfw-book-tag") {
		t.Fatalf("GET /api/v1/tags/book (SFW global) = %v", bookTagsGlobal)
	}
	bookTagsLibA := decodeList(t, f.serve(http.MethodGet, "/api/v1/tags/book?library_id=tax-a", "sfwTaxUser", thirdPartyContractPassword, nil, nil))
	if !slices.Contains(bookTagsLibA, "action") || slices.Contains(bookTagsLibA, "b-only-tag") {
		t.Fatalf("GET /api/v1/tags/book?library_id=tax-a = %v", bookTagsLibA)
	}
	// Multi-library parameter order normalization hits identical results & pinned cache.
	btAB := decodeList(t, f.serve(http.MethodGet, "/api/v1/tags/book?library_id=tax-a&library_id=tax-b", "sfwTaxUser", thirdPartyContractPassword, nil, nil))
	btBA := decodeList(t, f.serve(http.MethodGet, "/api/v1/tags/book?library_id=tax-b&library_id=tax-a", "sfwTaxUser", thirdPartyContractPassword, nil, nil))
	if !slices.Equal(btAB, btBA) {
		t.Fatalf("library_id order changed book tags: %v vs %v", btAB, btBA)
	}
	// ?series_id= direct access on personally hidden library succeeds, while NSFW / disabled series fail closed empty.
	btSeriesPH := decodeList(t, f.serve(http.MethodGet, "/api/v1/tags/book?series_id=s-ph", "sfwTaxUser", thirdPartyContractPassword, nil, nil))
	if !slices.Equal(btSeriesPH, []string{"ph-book-tag"}) {
		t.Fatalf("GET /api/v1/tags/book?series_id=s-ph = %v, want [ph-book-tag]", btSeriesPH)
	}
	btSeriesNSFW := decodeList(t, f.serve(http.MethodGet, "/api/v1/tags/book?series_id=s-nsfw", "sfwTaxUser", thirdPartyContractPassword, nil, nil))
	if len(btSeriesNSFW) != 0 {
		t.Fatalf("SFW user saw NSFW series book tags: %v", btSeriesNSFW)
	}
	btSeriesDis := decodeList(t, f.serve(http.MethodGet, "/api/v1/tags/book?series_id=s-dis", "sfwTaxUser", thirdPartyContractPassword, nil, nil))
	if len(btSeriesDis) != 0 {
		t.Fatalf("disabled series leaked book tags: %v", btSeriesDis)
	}
	// ?readlist_id= returns only visible books' tags (hiding NSFW book for SFW user; other user's readlist returns []).
	btRL := decodeList(t, f.serve(http.MethodGet, "/api/v1/tags/book?readlist_id=rl-sfw", "sfwTaxUser", thirdPartyContractPassword, nil, nil))
	if !slices.Contains(btRL, "ReadListShared") || !slices.Contains(btRL, "alpha") || slices.Contains(btRL, "nsfw-book-tag") {
		t.Fatalf("GET /api/v1/tags/book?readlist_id=rl-sfw = %v", btRL)
	}
	btOtherRL := decodeList(t, f.serve(http.MethodGet, "/api/v1/tags/book?readlist_id=rl-owner", "sfwTaxUser", thirdPartyContractPassword, nil, nil))
	if len(btOtherRL) != 0 {
		t.Fatalf("other user's readlist leaked book tags: %v", btOtherRL)
	}
	// Owner with show_nsfw=1 sees NSFW book tags in own readlist.
	f.execSQL(`UPDATE users SET show_nsfw=1 WHERE id=?`, database.PrimaryAdminUserID)
	btOwnerRL := decodeList(t, f.serve(http.MethodGet, "/api/v1/tags/book?readlist_id=rl-owner", "owner", thirdPartyContractPassword, nil, nil))
	if !slices.Contains(btOwnerRL, "nsfw-book-tag") || !slices.Contains(btOwnerRL, "ReadListShared") {
		t.Fatalf("owner NSFW readlist book tags = %v", btOwnerRL)
	}

	// 3. Negative and overflow page parameters MUST NEVER panic (including /api/v1/authors).
	for _, target := range []string{
		"/api/v1/authors?page=-1&size=10",
		"/api/v1/authors?page=-999999&size=0",
		"/api/v1/authors?page=999999999999999999&size=50",
		"/api/v1/authors?unpaged=FALSE&page=-2&size=-5",
		"/api/v1/series?page=-5&size=0",
		"/api/v1/books?page=-5&size=0",
		"/api/v1/collections?page=-2&size=0",
		"/api/v1/readlists?page=-2&size=0",
	} {
		w := f.serve(http.MethodGet, target, "owner", thirdPartyContractPassword, nil, nil)
		if w.Code != http.StatusOK {
			t.Fatalf("GET %s status=%d body=%s, want 200", target, w.Code, w.Body.String())
		}
	}

	// 4. Safety caps: genres<=500, tags<=1000, publishers<=1000, v2/authors?unpaged=true<=2000.
	f.execSQL(`WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<510)
INSERT OR IGNORE INTO series_genres(series_id,genre) SELECT 's-a1',printf('cap-genre-%04d',i) FROM n`)
	f.execSQL(`WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<1010)
INSERT OR IGNORE INTO series_tags(series_id,tag) SELECT 's-a1',printf('cap-tag-%04d',i) FROM n`)
	f.execSQL(`WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<1010)
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
SELECT printf('pub-cap-%04d',i),'tax-a',printf('pc-%04d',i),printf('PubCap %04d',i),printf('PubCap %04d',i),0,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z','scan' FROM n`)
	f.execSQL(`WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<1010)
INSERT INTO series_metadata(series_id,is_nsfw,publisher,updated_at)
SELECT printf('pub-cap-%04d',i),0,printf('CapPub-%04d',i),'2026-01-01T00:00:00Z' FROM n`)
	f.execSQL(`WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<2010)
INSERT OR IGNORE INTO series_authors(series_id,name,role) SELECT 's-a1',printf('CapAuthor-%04d',i),'writer' FROM n`)
	f.execSQL(`UPDATE shelf_revision SET catalog=catalog+1 WHERE id=1`)

	if got := decodeList(t, f.serve(http.MethodGet, "/api/v1/genres", "owner", thirdPartyContractPassword, nil, nil)); len(got) != 500 {
		t.Fatalf("GET /api/v1/genres len=%d, want cap 500", len(got))
	}
	if got := decodeList(t, f.serve(http.MethodGet, "/api/v1/tags", "owner", thirdPartyContractPassword, nil, nil)); len(got) != 1000 {
		t.Fatalf("GET /api/v1/tags len=%d, want cap 1000", len(got))
	}
	if got := decodeList(t, f.serve(http.MethodGet, "/api/v1/publishers", "owner", thirdPartyContractPassword, nil, nil)); len(got) != 1000 {
		t.Fatalf("GET /api/v1/publishers len=%d, want cap 1000", len(got))
	}
	wAuthorsV2 := f.serve(http.MethodGet, "/api/v2/authors?unpaged=TRUE", "owner", thirdPartyContractPassword, nil, nil)
	if wAuthorsV2.Code != http.StatusOK {
		t.Fatalf("GET /api/v2/authors?unpaged=TRUE status=%d body=%s", wAuthorsV2.Code, wAuthorsV2.Body.String())
	}
	var authorsV2Page struct {
		Content       []map[string]any `json:"content"`
		TotalElements int              `json:"totalElements"`
	}
	if err := json.Unmarshal(wAuthorsV2.Body.Bytes(), &authorsV2Page); err != nil {
		t.Fatal(err)
	}
	if len(authorsV2Page.Content) != 2000 || authorsV2Page.TotalElements != 2000 {
		t.Fatalf("GET /api/v2/authors?unpaged=TRUE len=%d total=%d, want 2000/2000", len(authorsV2Page.Content), authorsV2Page.TotalElements)
	}
}
func TestThirdPartyClientLibraryDTOPaginationV2FilterAndColdPagesSSE(t *testing.T) {
	t.Parallel()

	t.Run("komga_library_dto_20_official_fields", func(t *testing.T) {
		f := newThirdPartyContractFixture(t, nil)
		ctx := t.Context()
		if err := f.store.UpsertLibrary(ctx, database.Library{
			ID: "dto-lib", Name: "DTOLib", ProviderType: database.ProviderLocal, RootCID: "local:/dto", RootPath: t.TempDir(), Enabled: true,
		}); err != nil {
			t.Fatal(err)
		}

		checkDTO := func(t *testing.T, dto map[string]any) {
			t.Helper()
			boolExpect := map[string]bool{
				"unavailable":                       false,
				"scanForceModifiedTime":             false,
				"scanOnStartup":                     false,
				"scanCbx":                           true,
				"scanPdf":                           true,
				"scanEpub":                          true,
				"repairExtensions":                  false,
				"convertToCbz":                      false,
				"emptyTrashAfterScan":               false,
				"hashFiles":                         false,
				"hashPages":                         false,
				"hashKoreader":                      false,
				"analyzeDimensions":                 false,
				"importComicInfoSeriesAppendVolume": false,
				"importMylarSeries":                 false,
				"importLocalArtwork":                false,
				"importBarcodeIsbn":                 false,
			}
			for field, want := range boolExpect {
				got, ok := dto[field].(bool)
				if !ok || got != want {
					t.Fatalf("komgaLibraryDTO[%q] = %#v (ok=%v), want %v", field, dto[field], ok, want)
				}
			}
			if dto["scanInterval"] != "DISABLED" {
				t.Fatalf("komgaLibraryDTO[scanInterval] = %#v, want DISABLED", dto["scanInterval"])
			}
			if dto["seriesCover"] != "FIRST" {
				t.Fatalf("komgaLibraryDTO[seriesCover] = %#v, want FIRST", dto["seriesCover"])
			}
			excl, ok := dto["scanDirectoryExclusions"].([]any)
			if !ok || len(excl) != 0 {
				t.Fatalf("komgaLibraryDTO[scanDirectoryExclusions] = %#v, want []", dto["scanDirectoryExclusions"])
			}
		}

		wList := f.serve(http.MethodGet, "/api/v1/libraries", "owner", thirdPartyContractPassword, nil, nil)
		if wList.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/libraries status=%d", wList.Code)
		}
		var libs []map[string]any
		if err := json.Unmarshal(wList.Body.Bytes(), &libs); err != nil || len(libs) != 1 {
			t.Fatalf("decode libraries len=%d err=%v", len(libs), err)
		}
		checkDTO(t, libs[0])

		wOne := f.serve(http.MethodGet, "/api/v1/libraries/dto-lib", "owner", thirdPartyContractPassword, nil, nil)
		if wOne.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/libraries/dto-lib status=%d", wOne.Code)
		}
		var one map[string]any
		if err := json.Unmarshal(wOne.Body.Bytes(), &one); err != nil {
			t.Fatal(err)
		}
		checkDTO(t, one)
	})

	t.Run("unified_page_size_clamping_size_2000_no_truncation_and_unpaged_case", func(t *testing.T) {
		f := newThirdPartyContractFixture(t, nil)
		ctx := t.Context()
		if err := f.store.UpsertLibrary(ctx, database.Library{
			ID: "pg-lib", Name: "PageLib", ProviderType: database.ProviderLocal, RootCID: "local:/pg", RootPath: t.TempDir(), Enabled: true,
		}); err != nil {
			t.Fatal(err)
		}
		f.execSQL(`WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<505)
INSERT INTO series(id,library_id,cid,name,relative_path,books_count,created_at,updated_at,seen_scan_id)
SELECT printf('pg-s-%03d',i),'pg-lib',printf('c-%03d',i),printf('Series %03d',i),printf('Series %03d',i),0,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z','scan' FROM n`)
		f.execSQL(`WITH RECURSIVE n(i) AS (VALUES(1) UNION ALL SELECT i+1 FROM n WHERE i<502)
INSERT INTO collections(id,user_id,name,ordered,kobo_sync,created_at,updated_at)
SELECT printf('pg-c-%03d',i),?,printf('Col %03d',i),0,0,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z' FROM n`, database.PrimaryAdminUserID)
		f.execSQL(`INSERT INTO readlists(id,user_id,name,summary,ordered,kobo_sync,created_at,updated_at) VALUES
('pg-rl-1',?,'RL 1','',0,0,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z'),
('pg-rl-2',?,'RL 2','',0,0,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`, database.PrimaryAdminUserID, database.PrimaryAdminUserID)

		// Series size=2000 must clamp to 500 in BOTH DB and DTO makePage -> last MUST be false, totalPages==2!
		wSer := f.serve(http.MethodGet, "/api/v1/series?size=2000", "owner", thirdPartyContractPassword, nil, nil)
		if wSer.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/series?size=2000 status=%d", wSer.Code)
		}
		var serPage struct {
			Content       []map[string]any `json:"content"`
			Size          int              `json:"size"`
			TotalElements int              `json:"totalElements"`
			TotalPages    int              `json:"totalPages"`
			Last          bool             `json:"last"`
		}
		if err := json.Unmarshal(wSer.Body.Bytes(), &serPage); err != nil {
			t.Fatal(err)
		}
		if len(serPage.Content) != 500 || serPage.Size != 500 || serPage.TotalElements != 505 || serPage.TotalPages != 2 || serPage.Last {
			t.Fatalf("GET /api/v1/series?size=2000 = len:%d size:%d total:%d pages:%d last:%v, want 500/500/505/2/false",
				len(serPage.Content), serPage.Size, serPage.TotalElements, serPage.TotalPages, serPage.Last)
		}

		// Books size=2000 clamps DTO size to 1000.
		wBooks := f.serve(http.MethodGet, "/api/v1/books?size=2000", "owner", thirdPartyContractPassword, nil, nil)
		if wBooks.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/books?size=2000 status=%d", wBooks.Code)
		}
		var bookPage struct {
			Size int `json:"size"`
		}
		if err := json.Unmarshal(wBooks.Body.Bytes(), &bookPage); err != nil || bookPage.Size != 1000 {
			t.Fatalf("GET /api/v1/books?size=2000 size=%d err=%v, want 1000", bookPage.Size, err)
		}

		// Collections size=2000 clamps to 500 (last: false), and unpaged=TRUE returns all 502.
		wCol := f.serve(http.MethodGet, "/api/v1/collections?size=2000", "owner", thirdPartyContractPassword, nil, nil)
		if wCol.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/collections?size=2000 status=%d", wCol.Code)
		}
		var colPage struct {
			Content       []map[string]any `json:"content"`
			Size          int              `json:"size"`
			TotalElements int              `json:"totalElements"`
			Last          bool             `json:"last"`
		}
		if err := json.Unmarshal(wCol.Body.Bytes(), &colPage); err != nil {
			t.Fatal(err)
		}
		if len(colPage.Content) != 500 || colPage.Size != 500 || colPage.TotalElements != 502 || colPage.Last {
			t.Fatalf("GET /api/v1/collections?size=2000 = len:%d size:%d total:%d last:%v, want 500/500/502/false",
				len(colPage.Content), colPage.Size, colPage.TotalElements, colPage.Last)
		}
		wColUnpaged := f.serve(http.MethodGet, "/api/v1/collections?unpaged=TRUE", "owner", thirdPartyContractPassword, nil, nil)
		if wColUnpaged.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/collections?unpaged=TRUE status=%d", wColUnpaged.Code)
		}
		var colUnpaged struct {
			Content []map[string]any `json:"content"`
		}
		if err := json.Unmarshal(wColUnpaged.Body.Bytes(), &colUnpaged); err != nil || len(colUnpaged.Content) != 502 {
			t.Fatalf("GET /api/v1/collections?unpaged=TRUE len=%d err=%v, want 502", len(colUnpaged.Content), err)
		}
		wRLUnpaged := f.serve(http.MethodGet, "/api/v1/readlists?unpaged=TrUe", "owner", thirdPartyContractPassword, nil, nil)
		if wRLUnpaged.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/readlists?unpaged=TrUe status=%d", wRLUnpaged.Code)
		}
		var rlUnpaged struct {
			Content []map[string]any `json:"content"`
		}
		if err := json.Unmarshal(wRLUnpaged.Body.Bytes(), &rlUnpaged); err != nil || len(rlUnpaged.Content) != 2 {
			t.Fatalf("GET /api/v1/readlists?unpaged=TrUe len=%d err=%v, want 2", len(rlUnpaged.Content), err)
		}
	})

	t.Run("books_list_direct_series_access_and_komga_v2_filter_tolerance", func(t *testing.T) {
		f := newThirdPartyContractFixture(t, nil)
		ctx := t.Context()
		for _, lib := range []database.Library{
			{ID: "v2-a", Name: "V2A", ProviderType: database.ProviderLocal, RootCID: "local:/v2a", RootPath: t.TempDir(), Enabled: true},
			{ID: "v2-b", Name: "V2B", ProviderType: database.ProviderLocal, RootCID: "local:/v2b", RootPath: t.TempDir(), Enabled: true},
			{ID: "v2-ph", Name: "V2PH", ProviderType: database.ProviderLocal, RootCID: "local:/v2ph", RootPath: t.TempDir(), Enabled: true},
			{ID: "v2-dis", Name: "V2Dis", ProviderType: database.ProviderLocal, RootCID: "local:/v2dis", RootPath: t.TempDir(), Enabled: false},
		} {
			if err := f.store.UpsertLibrary(ctx, lib); err != nil {
				t.Fatal(err)
			}
		}
		f.seedSeriesBook("v2-a", "v2-sa", "WorkA", "v2-ba", "Vol01.cbz", "/WorkA/Vol01.cbz", 128)
		f.seedSeriesBook("v2-b", "v2-sb", "WorkB", "v2-bb", "Vol01.cbz", "/WorkB/Vol01.cbz", 128)
		f.seedSeriesBook("v2-ph", "v2-sph", "WorkPH", "v2-bph", "Vol01.cbz", "/WorkPH/Vol01.cbz", 128)
		f.seedSeriesBook("v2-dis", "v2-sdis", "WorkDis", "v2-bdis", "Vol01.cbz", "/WorkDis/Vol01.cbz", 128)
		f.execSQL(`INSERT INTO series_metadata(series_id,is_nsfw,sharing_labels_json,updated_at) VALUES
('v2-sa',0,'["vip"]','2026-01-01T00:00:00Z'),
('v2-sb',1,'[]','2026-01-01T00:00:00Z')`)

		reader, err := f.store.CreateUser(ctx, database.CreateUserInput{
			Username: "v2Reader", Password: thirdPartyContractPassword, AllLibraries: true, AllowNSFW: false,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.store.SetUserPreferences(ctx, reader.ID, nil, &[]string{"v2-ph"}); err != nil {
			t.Fatal(err)
		}

		postList := func(t *testing.T, path, user, body string) []string {
			t.Helper()
			w := f.serve(http.MethodPost, path, user, thirdPartyContractPassword, strings.NewReader(body), map[string]string{
				"Content-Type": "application/json",
			})
			if w.Code != http.StatusOK {
				t.Fatalf("POST %s body=%s status=%d resp=%s", path, body, w.Code, w.Body.String())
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
			for i, item := range page.Content {
				ids[i] = item.ID
			}
			return ids
		}

		// 1. POST /api/v1/books/list hides personally hidden library globally, but returns it via DirectSeriesAccess when seriesId is set.
		if ids := postList(t, "/api/v1/books/list", "v2Reader", `{}`); !slices.Equal(ids, []string{"v2-ba"}) {
			t.Fatalf("global POST /books/list for v2Reader = %v, want [v2-ba]", ids)
		}
		if ids := postList(t, "/api/v1/books/list", "v2Reader", `{"condition":{"seriesId":{"operator":"is","value":"v2-sph"}}}`); !slices.Equal(ids, []string{"v2-bph"}) {
			t.Fatalf("DirectSeriesAccess POST /books/list for personally hidden series = %v, want [v2-bph]", ids)
		}
		// Disabled & NSFW series remain fail-closed even with explicit seriesId.
		if ids := postList(t, "/api/v1/books/list", "v2Reader", `{"condition":{"seriesId":{"operator":"is","value":"v2-sdis"}}}`); len(ids) != 0 {
			t.Fatalf("disabled library leaked via POST /books/list: %v", ids)
		}
		if ids := postList(t, "/api/v1/books/list", "v2Reader", `{"condition":{"seriesId":{"operator":"is","value":"v2-sb"}}}`); len(ids) != 0 {
			t.Fatalf("NSFW series leaked via POST /books/list to SFW user: %v", ids)
		}

		// 2. Komga v2 anyOf / allOf empty libraryId stripping + union vs intersection.
		if ids := postList(t, "/api/v1/series/list", "owner", `{"condition":{"anyOf":[{"libraryId":{"operator":"is","value":""}},{"libraryId":{"operator":"is","value":"v2-a"}}]}}`); !slices.Equal(ids, []string{"v2-sa"}) {
			t.Fatalf("anyOf empty libraryId strip = %v, want [v2-sa]", ids)
		}
		if ids := postList(t, "/api/v1/series/list", "owner", `{"condition":{"allOf":[{"libraryId":{"operator":"is","value":""}},{"libraryId":{"operator":"is","value":"v2-a"}}]}}`); !slices.Equal(ids, []string{"v2-sa"}) {
			t.Fatalf("allOf empty libraryId strip = %v, want [v2-sa]", ids)
		}
		if ids := postList(t, "/api/v1/series/list", "owner", `{"condition":{"allOf":[{"libraryId":{"operator":"is","value":"v2-a"}},{"libraryId":{"operator":"is","value":"v2-b"}}]}}`); len(ids) != 0 {
			t.Fatalf("disjoint allOf libraryId should be empty, got %v", ids)
		}

		// 3. deleted / oneShot with {"operator":"is","value":false|true} and extended fields (sharingLabel, poster, mediaProfile) in allOf.
		if ids := postList(t, "/api/v1/series/list", "owner", `{"condition":{"allOf":[
			{"libraryId":{"operator":"is","value":"v2-a"}},
			{"deleted":{"operator":"is","value":false}},
			{"oneShot":{"operator":"is","value":false}},
			{"sharingLabel":{"operator":"is","value":"vip"}},
			{"poster":{"operator":"is","value":"GENERATED"}}
		]}}`); !slices.Equal(ids, []string{"v2-sa"}) {
			t.Fatalf("allOf deleted/oneShot/sharingLabel/poster = %v, want [v2-sa]", ids)
		}
		if ids := postList(t, "/api/v1/series/list", "owner", `{"condition":{"deleted":{"operator":"is","value":true}}}`); len(ids) != 0 {
			t.Fatalf("deleted is true should be empty, got %v", ids)
		}
		if ids := postList(t, "/api/v1/books/list", "owner", `{"condition":{"allOf":[
			{"seriesId":{"operator":"is","value":"v2-sa"}},
			{"deleted":{"operator":"is","value":false}},
			{"mediaProfile":{"operator":"is","value":"DIVINA"}}
		]}}`); !slices.Equal(ids, []string{"v2-ba"}) {
			t.Fatalf("books/list allOf deleted/mediaProfile = %v, want [v2-ba]", ids)
		}
	})

	t.Run("cold_book_pages_emits_book_changed_sse_once_with_user_scope_isolation", func(t *testing.T) {
		cbzBytes := makeContractCBZ(t, 3)
		f := newThirdPartyContractFixture(t, map[string][]byte{
			"/ColdWork/Vol01.cbz": cbzBytes,
		})
		ctx := t.Context()

		if err := f.store.UpsertLibrary(ctx, database.Library{
			ID: "sse-lib", Name: "SSELib", ProviderType: database.ProviderWebDAV, RootCID: "webdav:/", RootPath: "/", WebDAVAccountID: f.wdAcct.ID, Enabled: true,
		}); err != nil {
			t.Fatal(err)
		}
		f.seedSeriesBook("sse-lib", "sse-ser", "ColdWork", "sse-book", "Vol01.cbz", "/ColdWork/Vol01.cbz", len(cbzBytes))

		// Restricted user has NO access to sse-lib.
		restricted, err := f.store.CreateUser(ctx, database.CreateUserInput{
			Username: "sseRestricted", Password: thirdPartyContractPassword, AllLibraries: false,
		})
		if err != nil {
			t.Fatal(err)
		}

		ownerCh, unsubOwner, ok := f.server.sse.subscribe(database.PrimaryAdminUserID)
		if !ok {
			t.Fatal("failed to subscribe owner SSE")
		}
		defer unsubOwner()
		restrictedCh, unsubRestricted, ok := f.server.sse.subscribe(restricted.ID)
		if !ok {
			t.Fatal("failed to subscribe restricted SSE")
		}
		defer unsubRestricted()

		// 1. Cold browse MUST do zero archive reads and emit zero BookChanged events.
		wBrowse := f.serve(http.MethodGet, "/api/v1/books/sse-book", "owner", thirdPartyContractPassword, nil, nil)
		if wBrowse.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/books/sse-book status=%d", wBrowse.Code)
		}
		f.trap.assertZeroReads(t, "cold book detail browse")
		select {
		case ev := <-ownerCh:
			t.Fatalf("unexpected SSE event during cold browse: %+v", ev)
		default:
		}

		// 2. First explicit /pages call indexes the cold book and emits BookChanged to owner ONLY.
		f.trap.disarm()
		wPages1 := f.serve(http.MethodGet, "/api/v1/books/sse-book/pages", "owner", thirdPartyContractPassword, nil, nil)
		if wPages1.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/books/sse-book/pages status=%d body=%s", wPages1.Code, wPages1.Body.String())
		}
		select {
		case ev := <-ownerCh:
			if ev.Event != "BookChanged" {
				t.Fatalf("SSE event type = %q, want BookChanged", ev.Event)
			}
			var payload map[string]string
			if err := json.Unmarshal([]byte(ev.Data), &payload); err != nil {
				t.Fatal(err)
			}
			sseLibPub, err := f.store.PublicLibraryID(ctx, "sse-lib")
			if err != nil {
				t.Fatal(err)
			}
			if payload["bookId"] != "sse-book" || payload["seriesId"] != "sse-ser" || payload["libraryId"] != sseLibPub {
				t.Fatalf("BookChanged payload = %+v, want sse-book/sse-ser/%s", payload, sseLibPub)
			}
		case <-time.After(time.Second):
			t.Fatal("expected BookChanged SSE event after cold book /pages indexing")
		}
		select {
		case ev := <-restrictedCh:
			t.Fatalf("unauthorized user received BookChanged SSE event: %+v", ev)
		default:
		}

		// 3. Second /pages call on now-warm book MUST NOT duplicate BookChanged SSE.
		wPages2 := f.serve(http.MethodGet, "/api/v1/books/sse-book/pages", "owner", thirdPartyContractPassword, nil, nil)
		if wPages2.Code != http.StatusOK {
			t.Fatalf("second GET /api/v1/books/sse-book/pages status=%d", wPages2.Code)
		}
		select {
		case ev := <-ownerCh:
			t.Fatalf("warm book /pages must not emit duplicate BookChanged SSE: %+v", ev)
		default:
		}
	})
}
