// In-process mock Suwayomi GraphQL/REST server with zero-fetch trap enforcement.
// INVARIANT(§5.1)

package remotemountmock

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// SuwayomiCategory configures a category node returned by MockSuwayomiServer's GraphQL API.
type SuwayomiCategory struct {
	ID      int
	Name    string
	Default bool
}

// SuwayomiChapter configures a chapter node inside a SuwayomiManga.
type SuwayomiChapter struct {
	ID              int
	Name            string
	ChapterNumber   float64
	Scanlator       string
	UploadDate      int64
	PageCount       int
	ActualPageCount int
	SourceOrder     int
	IsRead          bool
	LastPageRead    int
	PagePaths       []string
}

// SuwayomiManga configures a manga node exposed by MockSuwayomiServer.
type SuwayomiManga struct {
	ID           int
	CategoryIDs  []int
	Title        string
	Artist       string
	Author       string
	Description  string
	Genre        []string
	Status       string
	ThumbnailURL string
	InLibrary    bool
	Chapters     []SuwayomiChapter
}

type suwCoverAsset struct {
	etag string
	data []byte
}

type suwCustomPageRef struct {
	mangaID   int
	chapterID int
	pageIdx   int
}

// MockSuwayomiServer is an in-process httptest-backed Suwayomi GraphQL and REST mock server
// supporting none/basic/api_key/simple_login/bearer auth, multi-scanlator chapters, lazy
// fetchChapterPages mutation trapping, image fault injection, and off-origin 302 redirects.
type MockSuwayomiServer struct {
	trap            *RemotePageFetchTrapGuard
	server          *httptest.Server
	offOriginServer *httptest.Server

	closeOnce        sync.Once
	loginHits        atomic.Int64
	refreshTokenHits atomic.Int64

	mu                    sync.Mutex
	authMode              string
	authUsername          string
	authCredential        string
	activeSessionVal      string
	activeBearerVal       string
	activeRefreshVal      string
	authSeq               int64
	lastUpdateTS          int64
	emptyCatalogFault     bool
	pageFaultMode         string
	offOriginPageRedirect bool
	pageWidth             int
	pageHeight            int

	catOrder         []int
	categories       map[int]SuwayomiCategory
	mangaOrder       []int
	mangas           map[int]*SuwayomiManga
	covers           map[int]suwCoverAsset
	customThumbToID  map[string]int
	customPagePaths  map[string]suwCustomPageRef
	lastHeaders      http.Header
	offOriginHeaders []http.Header
}

// NewMockSuwayomiServer creates and starts an in-process Suwayomi mock server along with
// a companion off-origin media server for cross-origin 302 redirect verification.
func NewMockSuwayomiServer(t testing.TB, trap *RemotePageFetchTrapGuard) *MockSuwayomiServer {
	if trap == nil {
		trap = NewRemotePageFetchTrapGuard()
	}
	m := &MockSuwayomiServer{
		trap:            trap,
		authMode:        "none",
		lastUpdateTS:    1700001000,
		pageWidth:       64,
		pageHeight:      96,
		categories:      make(map[int]SuwayomiCategory),
		mangas:          make(map[int]*SuwayomiManga),
		covers:          make(map[int]suwCoverAsset),
		customThumbToID: make(map[string]int),
		customPagePaths: make(map[string]suwCustomPageRef),
	}

	m.offOriginServer = httptest.NewServer(http.HandlerFunc(m.handleOffOriginMedia))
	m.server = httptest.NewServer(http.HandlerFunc(m.handleOrigin))

	if t != nil {
		t.Cleanup(m.Close)
	}
	return m
}

// URL returns the base URL of the primary Suwayomi mock server.
func (m *MockSuwayomiServer) URL() string {
	return m.server.URL
}

// OffOriginURL returns the base URL of the companion off-origin media server.
func (m *MockSuwayomiServer) OffOriginURL() string {
	return m.offOriginServer.URL
}

// Trap returns the associated RemotePageFetchTrapGuard.
func (m *MockSuwayomiServer) Trap() *RemotePageFetchTrapGuard {
	return m.trap
}

// Close shuts down both httptest servers cleanly.
func (m *MockSuwayomiServer) Close() {
	m.closeOnce.Do(func() {
		m.server.Close()
		m.offOriginServer.Close()
	})
}

// SetAuthMode configures Suwayomi authentication: "none", "basic", "api_key", "simple_login", or "bearer".
func (m *MockSuwayomiServer) SetAuthMode(mode, username, credential string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.authMode = strings.ToLower(strings.TrimSpace(mode))
	if m.authMode == "" {
		m.authMode = "none"
	}
	m.authUsername = username
	m.authCredential = credential
	m.activeSessionVal = ""
	m.activeBearerVal = ""
	m.activeRefreshVal = ""
}

// InvalidateSimpleLoginSession expires the active simple_login cookie so the next request returns 401.
func (m *MockSuwayomiServer) InvalidateSimpleLoginSession() {
	m.mu.Lock()
	m.activeSessionVal = ""
	m.mu.Unlock()
}

// ExpireBearerAccessToken invalidates the current JWT access token while preserving the refresh token.
func (m *MockSuwayomiServer) ExpireBearerAccessToken() {
	m.mu.Lock()
	m.authSeq++
	m.activeBearerVal = mintSyntheticJWT(m.authSeq, time.Now().UTC().Add(time.Hour))
	m.mu.Unlock()
}

// LoginHits returns the total count of GraphQL login mutations or simple_login form posts.
func (m *MockSuwayomiServer) LoginHits() int64 {
	return m.loginHits.Load()
}

// RefreshTokenHits returns the total count of GraphQL refreshToken mutations handled.
func (m *MockSuwayomiServer) RefreshTokenHits() int64 {
	return m.refreshTokenHits.Load()
}

// AddCategory inserts or updates a Suwayomi category.
func (m *MockSuwayomiServer) AddCategory(cat SuwayomiCategory) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, exists := m.categories[cat.ID]; !exists {
		m.catOrder = append(m.catOrder, cat.ID)
	}
	m.categories[cat.ID] = cat
}

// AddManga inserts or replaces a manga in the mock library (marking InLibrary=true;
// call SetMangaInLibrary(id, false) if a test specifically wants an out-of-library entry).
func (m *MockSuwayomiServer) AddManga(manga SuwayomiManga) {
	if manga.ID <= 0 {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	cp := cloneSuwayomiManga(manga)
	cp.InLibrary = true
	if strings.TrimSpace(cp.Status) == "" {
		cp.Status = "ONGOING"
	}
	if strings.TrimSpace(cp.ThumbnailURL) == "" {
		cp.ThumbnailURL = fmt.Sprintf("/api/v1/manga/%d/thumbnail", cp.ID)
	} else if strings.HasPrefix(cp.ThumbnailURL, "/") {
		thumbPath, _, _ := strings.Cut(cp.ThumbnailURL, "?")
		m.customThumbToID[thumbPath] = cp.ID
	}
	for i := range cp.Chapters {
		if cp.Chapters[i].SourceOrder <= 0 {
			cp.Chapters[i].SourceOrder = i + 1
		}
		if cp.Chapters[i].UploadDate == 0 {
			cp.Chapters[i].UploadDate = 1700000000000 + int64(i)*60000
		}
		m.registerCustomPagePathsLocked(cp.ID, cp.Chapters[i])
	}
	if _, exists := m.mangas[cp.ID]; !exists {
		m.mangaOrder = append(m.mangaOrder, cp.ID)
	}
	m.mangas[cp.ID] = &cp
}

// SetMangaInLibrary toggles the inLibrary flag on a registered manga.
func (m *MockSuwayomiServer) SetMangaInLibrary(mangaID int, inLibrary bool) {
	m.mu.Lock()
	if mg, ok := m.mangas[mangaID]; ok {
		mg.InLibrary = inLibrary
	}
	m.mu.Unlock()
}

// AddChapter inserts or replaces a chapter on an existing manga.
func (m *MockSuwayomiServer) AddChapter(mangaID int, ch SuwayomiChapter) {
	if mangaID <= 0 || ch.ID <= 0 {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	mg, ok := m.mangas[mangaID]
	if !ok {
		return
	}
	cp := ch
	cp.PagePaths = slices.Clone(ch.PagePaths)
	if cp.SourceOrder <= 0 {
		cp.SourceOrder = len(mg.Chapters) + 1
	}
	if cp.UploadDate == 0 {
		cp.UploadDate = 1700000000000 + int64(cp.SourceOrder)*60000
	}
	m.registerCustomPagePathsLocked(mangaID, cp)

	for i := range mg.Chapters {
		if mg.Chapters[i].ID == cp.ID {
			mg.Chapters[i] = cp
			return
		}
	}
	mg.Chapters = append(mg.Chapters, cp)
}

// SetMangaCover sets custom ETag and PNG bytes for a manga's thumbnail endpoint.
func (m *MockSuwayomiServer) SetMangaCover(mangaID int, etag string, pngData []byte) {
	m.mu.Lock()
	m.covers[mangaID] = suwCoverAsset{
		etag: etag,
		data: slices.Clone(pngData),
	}
	m.mu.Unlock()
}

// BumpLastUpdateTimestamp increments lastUpdateTimestamp and returns the new value.
func (m *MockSuwayomiServer) BumpLastUpdateTimestamp() int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.lastUpdateTS++
	return m.lastUpdateTS
}

// SetLastUpdateTimestamp explicitly sets the timestamp returned by lastUpdateTimestamp.
func (m *MockSuwayomiServer) SetLastUpdateTimestamp(ts int64) {
	m.mu.Lock()
	m.lastUpdateTS = ts
	m.mu.Unlock()
}

// SetEmptyCatalogFault toggles empty manga list responses for UD-01 empty-root protection tests.
func (m *MockSuwayomiServer) SetEmptyCatalogFault(enabled bool) {
	m.mu.Lock()
	m.emptyCatalogFault = enabled
	m.mu.Unlock()
}

// SetPageFault injects REST page failures ("", "truncated_png", "html_error", "http_424", "http_429", "http_503").
func (m *MockSuwayomiServer) SetPageFault(mode string) {
	m.mu.Lock()
	m.pageFaultMode = strings.TrimSpace(mode)
	m.mu.Unlock()
}

// SetOffOriginPageRedirect toggles 302 cross-origin redirect from chapter page images to OffOriginMediaServer.
func (m *MockSuwayomiServer) SetOffOriginPageRedirect(enabled bool) {
	m.mu.Lock()
	m.offOriginPageRedirect = enabled
	m.mu.Unlock()
}

// SetPageDimensions configures the width and height of generated PNG images.
func (m *MockSuwayomiServer) SetPageDimensions(width, height int) {
	m.mu.Lock()
	if width > 0 {
		m.pageWidth = width
	}
	if height > 0 {
		m.pageHeight = height
	}
	m.mu.Unlock()
}

// LastRequestHeaders returns a copy of headers from the most recent origin request.
func (m *MockSuwayomiServer) LastRequestHeaders() http.Header {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.lastHeaders == nil {
		return http.Header{}
	}
	return m.lastHeaders.Clone()
}

// OffOriginReceivedHeaders returns cloned copies of headers observed by OffOriginMediaServer.
func (m *MockSuwayomiServer) OffOriginReceivedHeaders() []http.Header {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]http.Header, len(m.offOriginHeaders))
	for i, h := range m.offOriginHeaders {
		out[i] = h.Clone()
	}
	return out
}

func (m *MockSuwayomiServer) registerCustomPagePathsLocked(mangaID int, ch SuwayomiChapter) {
	for idx, p := range ch.PagePaths {
		trimmed := strings.TrimSpace(p)
		if strings.HasPrefix(trimmed, "/") {
			pathOnly, _, _ := strings.Cut(trimmed, "?")
			m.customPagePaths[pathOnly] = suwCustomPageRef{
				mangaID:   mangaID,
				chapterID: ch.ID,
				pageIdx:   idx,
			}
		}
	}
}

func (m *MockSuwayomiServer) checkAuthLocked(r *http.Request) bool {
	switch m.authMode {
	case "", "none":
		return true
	case "basic":
		u, p, ok := r.BasicAuth()
		return ok && u == m.authUsername && p == m.authCredential
	case "api_key":
		return r.Header.Get("X-API-Key") == m.authCredential
	case "simple_login":
		if m.activeSessionVal == "" {
			return false
		}
		for _, c := range r.Cookies() {
			if c.Name == "JSESSIONID" && c.Value == m.activeSessionVal {
				return true
			}
		}
		return false
	case "bearer":
		if strings.TrimSpace(m.authUsername) == "" {
			return r.Header.Get("Authorization") == "Bearer "+m.authCredential
		}
		if m.activeBearerVal == "" {
			return false
		}
		return r.Header.Get("Authorization") == "Bearer "+m.activeBearerVal
	default:
		return false
	}
}

func (m *MockSuwayomiServer) handleOrigin(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	m.lastHeaders = r.Header.Clone()
	m.mu.Unlock()

	if r.URL.Path == "/login.html" {
		m.handleSimpleLogin(w, r)
		return
	}
	if r.URL.Path == "/api/graphql" {
		m.handleGraphQL(w, r)
		return
	}

	m.mu.Lock()
	authOK := m.checkAuthLocked(r)
	customThumbMangaID, isCustomThumb := m.customThumbToID[r.URL.Path]
	customPageRef, isCustomPage := m.customPagePaths[r.URL.Path]
	m.mu.Unlock()

	if !authOK {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}

	if isCustomThumb {
		m.handleMangaThumbnail(w, r, customThumbMangaID)
		return
	}
	if isCustomPage {
		m.handleChapterPageImage(w, r, customPageRef.mangaID, strconv.Itoa(customPageRef.chapterID), customPageRef.pageIdx, true)
		return
	}

	if strings.HasPrefix(r.URL.Path, "/api/v1/manga/") {
		m.handleMangaREST(w, r)
		return
	}
	http.NotFound(w, r)
}

func (m *MockSuwayomiServer) handleSimpleLogin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "invalid form", http.StatusBadRequest)
		return
	}
	user := r.FormValue("user")
	pass := r.FormValue("pass")

	m.mu.Lock()
	valid := user == m.authUsername && pass == m.authCredential
	if !valid {
		m.mu.Unlock()
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	m.authSeq++
	sessionVal := fmt.Sprintf("suw-sess-%d", m.authSeq)
	m.activeSessionVal = sessionVal
	m.mu.Unlock()

	m.loginHits.Add(1)
	http.SetCookie(w, &http.Cookie{
		Name:  "JSESSIONID",
		Value: sessionVal,
		Path:  "/",
	})
	w.WriteHeader(http.StatusOK)
}

type suwGraphQLRequest struct {
	Query     string         `json:"query"`
	Variables map[string]any `json:"variables"`
}

func (m *MockSuwayomiServer) handleGraphQL(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var gqlReq suwGraphQLRequest
	if err := json.NewDecoder(r.Body).Decode(&gqlReq); err != nil {
		http.Error(w, "invalid graphql json", http.StatusBadRequest)
		return
	}
	q := gqlReq.Query

	if strings.Contains(q, "login(") || strings.Contains(q, "mutation Login") {
		m.handleGraphQLLogin(w, gqlReq.Variables)
		return
	}
	if strings.Contains(q, "refreshToken(") || strings.Contains(q, "mutation RefreshToken") {
		m.handleGraphQLRefresh(w, gqlReq.Variables)
		return
	}

	m.mu.Lock()
	authOK := m.checkAuthLocked(r)
	m.mu.Unlock()
	if !authOK {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	switch {
	case strings.Contains(q, "fetchChapterPages"):
		m.handleGraphQLFetchChapterPages(w, gqlReq.Variables)
	case strings.Contains(q, "categories"):
		m.handleGraphQLCategories(w)
	case strings.Contains(q, "lastUpdateTimestamp"):
		m.mu.Lock()
		ts := m.lastUpdateTS
		m.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{
				"lastUpdateTimestamp": map[string]any{
					"timestamp": ts,
				},
			},
		})
	case strings.Contains(q, "category("):
		m.handleGraphQLCategoryCatalog(w, gqlReq.Variables)
	case strings.Contains(q, "mangas("):
		m.handleGraphQLAllMangasCatalog(w)
	case strings.Contains(q, "__typename"):
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{
				"__typename": "Query",
			},
		})
	default:
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"errors": []map[string]any{{"message": "unsupported mock GraphQL query"}},
		})
	}
}

func (m *MockSuwayomiServer) handleGraphQLLogin(w http.ResponseWriter, vars map[string]any) {
	input, _ := vars["input"].(map[string]any)
	user, _ := input["username"].(string)
	pass, _ := input["password"].(string)

	m.mu.Lock()
	if user != m.authUsername || pass != m.authCredential {
		m.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"errors": []map[string]any{{"message": "invalid credentials"}},
		})
		return
	}
	m.authSeq++
	issuedAccess := mintSyntheticJWT(m.authSeq, time.Now().UTC().Add(time.Hour))
	issuedRefresh := fmt.Sprintf("suw-ref-%d", m.authSeq)
	m.activeBearerVal = issuedAccess
	m.activeRefreshVal = issuedRefresh
	m.mu.Unlock()

	m.loginHits.Add(1)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"data": map[string]any{
			"login": map[string]any{
				"accessToken":  issuedAccess,
				"refreshToken": issuedRefresh,
			},
		},
	})
}

func (m *MockSuwayomiServer) handleGraphQLRefresh(w http.ResponseWriter, vars map[string]any) {
	input, _ := vars["input"].(map[string]any)
	providedRef, _ := input["refreshToken"].(string)

	m.mu.Lock()
	if m.activeRefreshVal == "" || providedRef != m.activeRefreshVal {
		m.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"errors": []map[string]any{{"message": "invalid refresh token"}},
		})
		return
	}
	m.authSeq++
	issuedAccess := mintSyntheticJWT(m.authSeq, time.Now().UTC().Add(time.Hour))
	m.activeBearerVal = issuedAccess
	m.mu.Unlock()

	m.refreshTokenHits.Add(1)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"data": map[string]any{
			"refreshToken": map[string]any{
				"accessToken": issuedAccess,
			},
		},
	})
}

func (m *MockSuwayomiServer) handleGraphQLCategories(w http.ResponseWriter) {
	m.mu.Lock()
	nodes := make([]map[string]any, 0, len(m.catOrder))
	for _, id := range m.catOrder {
		cat := m.categories[id]
		count := 0
		for _, mid := range m.mangaOrder {
			mg := m.mangas[mid]
			if mg != nil && mg.InLibrary && slices.Contains(mg.CategoryIDs, id) {
				count++
			}
		}
		nodes = append(nodes, map[string]any{
			"id":      cat.ID,
			"name":    cat.Name,
			"default": cat.Default,
			"mangas": map[string]any{
				"totalCount": count,
			},
		})
	}
	m.mu.Unlock()

	_ = json.NewEncoder(w).Encode(map[string]any{
		"data": map[string]any{
			"categories": map[string]any{
				"nodes": nodes,
			},
		},
	})
}

func (m *MockSuwayomiServer) handleGraphQLCategoryCatalog(w http.ResponseWriter, vars map[string]any) {
	catID, ok := extractJSONInt(vars["categoryId"])
	if !ok {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{"category": nil},
		})
		return
	}

	m.mu.Lock()
	cat, exists := m.categories[catID]
	if !exists {
		m.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{"category": nil},
		})
		return
	}
	nodes := make([]map[string]any, 0)
	if !m.emptyCatalogFault {
		for _, mid := range m.mangaOrder {
			mg := m.mangas[mid]
			if mg != nil && mg.InLibrary && slices.Contains(mg.CategoryIDs, catID) {
				nodes = append(nodes, serializeSuwayomiMangaNode(mg))
			}
		}
	}
	m.mu.Unlock()

	_ = json.NewEncoder(w).Encode(map[string]any{
		"data": map[string]any{
			"category": map[string]any{
				"id":   cat.ID,
				"name": cat.Name,
				"mangas": map[string]any{
					"nodes": nodes,
				},
			},
		},
	})
}

func (m *MockSuwayomiServer) handleGraphQLAllMangasCatalog(w http.ResponseWriter) {
	m.mu.Lock()
	nodes := make([]map[string]any, 0)
	if !m.emptyCatalogFault {
		for _, mid := range m.mangaOrder {
			mg := m.mangas[mid]
			if mg != nil && mg.InLibrary {
				nodes = append(nodes, serializeSuwayomiMangaNode(mg))
			}
		}
	}
	m.mu.Unlock()

	_ = json.NewEncoder(w).Encode(map[string]any{
		"data": map[string]any{
			"mangas": map[string]any{
				"nodes": nodes,
			},
		},
	})
}

func (m *MockSuwayomiServer) handleGraphQLFetchChapterPages(w http.ResponseWriter, vars map[string]any) {
	input, _ := vars["input"].(map[string]any)
	chID, _ := extractJSONInt(input["chapterId"])
	if m.trap.interceptSuwayomiFetchChapterPages(w, fmt.Sprintf("POST /api/graphql fetchChapterPages(chapterId=%d)", chID)) {
		return
	}

	m.mu.Lock()
	var pages []string
	found := false
	for _, mid := range m.mangaOrder {
		mg := m.mangas[mid]
		if mg == nil {
			continue
		}
		for i := range mg.Chapters {
			if mg.Chapters[i].ID == chID {
				found = true
				ch := &mg.Chapters[i]
				if len(ch.PagePaths) > 0 {
					pages = slices.Clone(ch.PagePaths)
				} else {
					cnt := ch.ActualPageCount
					if cnt <= 0 {
						cnt = ch.PageCount
					}
					if cnt <= 0 {
						cnt = 3
					}
					pages = make([]string, cnt)
					for pIdx := range cnt {
						pages[pIdx] = fmt.Sprintf("/api/v1/manga/%d/chapter/%d/page/%d", mg.ID, ch.SourceOrder, pIdx)
					}
				}
				ch.PageCount = len(pages)
				break
			}
		}
		if found {
			break
		}
	}
	m.mu.Unlock()

	if !found {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"errors": []map[string]any{{"message": fmt.Sprintf("chapter %d not found", chID)}},
		})
		return
	}

	_ = json.NewEncoder(w).Encode(map[string]any{
		"data": map[string]any{
			"fetchChapterPages": map[string]any{
				"pages": pages,
			},
		},
	})
}

func (m *MockSuwayomiServer) handleMangaREST(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.Path, "/api/v1/manga/")
	parts := strings.Split(rest, "/")
	if len(parts) < 2 {
		http.NotFound(w, r)
		return
	}
	mangaID, err := strconv.Atoi(parts[0])
	if err != nil || mangaID <= 0 {
		http.NotFound(w, r)
		return
	}
	if len(parts) == 2 && parts[1] == "thumbnail" {
		m.handleMangaThumbnail(w, r, mangaID)
		return
	}
	if len(parts) == 5 && parts[1] == "chapter" && parts[3] == "page" {
		pageIdx, pErr := strconv.Atoi(parts[4])
		if pErr != nil || pageIdx < 0 {
			http.NotFound(w, r)
			return
		}
		m.handleChapterPageImage(w, r, mangaID, parts[2], pageIdx, false)
		return
	}
	http.NotFound(w, r)
}

func (m *MockSuwayomiServer) handleMangaThumbnail(w http.ResponseWriter, r *http.Request, mangaID int) {
	m.trap.recordCoverFetch()

	m.mu.Lock()
	_, exists := m.mangas[mangaID]
	asset, hasCustom := m.covers[mangaID]
	m.mu.Unlock()

	if !exists && !hasCustom {
		http.NotFound(w, r)
		return
	}
	etag := asset.etag
	if etag == "" {
		etag = fmt.Sprintf(`"suw-cover-%d"`, mangaID)
	}
	w.Header().Set("ETag", etag)
	if strings.TrimSpace(r.Header.Get("If-None-Match")) == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	data := asset.data
	if len(data) == 0 {
		data = MakeValidPNG(64, 96, byte(mangaID&0xFF))
	}
	w.Header().Set("Content-Type", "image/png")
	_, _ = w.Write(data)
}

func (m *MockSuwayomiServer) handleChapterPageImage(
	w http.ResponseWriter,
	r *http.Request,
	mangaID int,
	chapterKey string,
	pageIdx int,
	matchByChapterID bool,
) {
	if m.trap.interceptSuwayomiPageImage(w, r) {
		return
	}

	m.mu.Lock()
	mg, ok := m.mangas[mangaID]
	fault := m.pageFaultMode
	redirect := m.offOriginPageRedirect
	pw, ph := m.pageWidth, m.pageHeight
	offOriginURL := m.offOriginServer.URL

	pageCount := 0
	foundChapter := false
	if ok && mg != nil {
		chKeyNum, convErr := strconv.Atoi(chapterKey)
		if convErr == nil {
			for _, ch := range mg.Chapters {
				matched := (matchByChapterID && ch.ID == chKeyNum) || (!matchByChapterID && ch.SourceOrder == chKeyNum)
				if matched {
					foundChapter = true
					pageCount = len(ch.PagePaths)
					if pageCount <= 0 {
						pageCount = ch.ActualPageCount
					}
					if pageCount <= 0 {
						pageCount = ch.PageCount
					}
					if pageCount <= 0 {
						pageCount = 3
					}
					break
				}
			}
		}
	}
	m.mu.Unlock()

	if !foundChapter || pageIdx < 0 || pageIdx >= pageCount {
		http.NotFound(w, r)
		return
	}

	switch fault {
	case "truncated_png":
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(MakeTruncatedPNG(pw, ph))
		return
	case "html_error":
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = io.WriteString(w, "<html><body>suwayomi upstream error</body></html>")
		return
	case "http_424":
		w.WriteHeader(http.StatusFailedDependency)
		return
	case "http_429":
		w.WriteHeader(http.StatusTooManyRequests)
		return
	case "http_503":
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}

	if redirect {
		dest := fmt.Sprintf("%s/suwayomi-media/manga/%d/chapter/%s/page/%d",
			offOriginURL, mangaID, url.PathEscape(chapterKey), pageIdx)
		http.Redirect(w, r, dest, http.StatusFound)
		return
	}

	seed := byte((mangaID*11 + pageIdx*7 + len(chapterKey)) & 0xFF)
	w.Header().Set("Content-Type", "image/png")
	_, _ = w.Write(MakeValidPNG(pw, ph, seed))
}

func (m *MockSuwayomiServer) handleOffOriginMedia(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	m.offOriginHeaders = append(m.offOriginHeaders, r.Header.Clone())
	pw, ph := m.pageWidth, m.pageHeight
	m.mu.Unlock()

	seed := byte(len(r.URL.Path) & 0xFF)
	w.Header().Set("Content-Type", "image/png")
	_, _ = w.Write(MakeValidPNG(pw, ph, seed))
}

func serializeSuwayomiMangaNode(mg *SuwayomiManga) map[string]any {
	chapters := make([]map[string]any, 0, len(mg.Chapters))
	for _, ch := range mg.Chapters {
		chapters = append(chapters, map[string]any{
			"id":            ch.ID,
			"name":          ch.Name,
			"chapterNumber": ch.ChapterNumber,
			"scanlator":     ch.Scanlator,
			"uploadDate":    ch.UploadDate,
			"pageCount":     ch.PageCount,
			"sourceOrder":   ch.SourceOrder,
			"isRead":        ch.IsRead,
			"lastPageRead":  ch.LastPageRead,
		})
	}
	genres := mg.Genre
	if genres == nil {
		genres = []string{}
	}
	return map[string]any{
		"id":           mg.ID,
		"title":        mg.Title,
		"artist":       mg.Artist,
		"author":       mg.Author,
		"description":  mg.Description,
		"genre":        genres,
		"status":       mg.Status,
		"thumbnailUrl": mg.ThumbnailURL,
		"inLibrary":    mg.InLibrary,
		"chapters": map[string]any{
			"nodes": chapters,
		},
	}
}

func cloneSuwayomiManga(in SuwayomiManga) SuwayomiManga {
	out := in
	out.CategoryIDs = slices.Clone(in.CategoryIDs)
	out.Genre = slices.Clone(in.Genre)
	out.Chapters = make([]SuwayomiChapter, len(in.Chapters))
	for i, ch := range in.Chapters {
		chCopy := ch
		chCopy.PagePaths = slices.Clone(ch.PagePaths)
		out.Chapters[i] = chCopy
	}
	return out
}

func extractJSONInt(v any) (int, bool) {
	switch x := v.(type) {
	case float64:
		return int(x), true
	case int:
		return x, true
	case int64:
		return int(x), true
	case json.Number:
		n, err := x.Int64()
		return int(n), err == nil
	case string:
		n, err := strconv.Atoi(strings.TrimSpace(x))
		return n, err == nil
	default:
		return 0, false
	}
}

func mintSyntheticJWT(seq int64, exp time.Time) string {
	hdr := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT"}`))
	claims := fmt.Sprintf(`{"sub":"suw-user","jti":"%d","exp":%d}`, seq, exp.Unix())
	pay := base64.RawURLEncoding.EncodeToString([]byte(claims))
	sig := base64.RawURLEncoding.EncodeToString([]byte(fmt.Sprintf("sig-%d", seq)))
	return hdr + "." + pay + "." + sig
}
