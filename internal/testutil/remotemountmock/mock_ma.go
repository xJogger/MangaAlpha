// In-process mock upstream MangaAlpha server with mount snapshot, SSE, and trap enforcement.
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
	"testing"
	"time"
)

// MAAuthor mirrors MangaAlpha's series metadata author shape.
type MAAuthor struct {
	Name string `json:"name"`
	Role string `json:"role"`
}

// MASeriesMetadata mirrors MangaAlpha's upstream snapshot metadata payload.
type MASeriesMetadata struct {
	Title        string     `json:"title"`
	Summary      string     `json:"summary"`
	Status       string     `json:"status"`
	Publisher    string     `json:"publisher"`
	Language     string     `json:"language"`
	AgeRating    *int       `json:"ageRating,omitempty"`
	IsNSFW       bool       `json:"isNsfw"`
	BgmSubjectID int64      `json:"bgmSubjectId"`
	Genres       []string   `json:"genres"`
	Tags         []string   `json:"tags"`
	Authors      []MAAuthor `json:"authors"`
}

// MABook mirrors a single upstream book entry in a MangaAlpha snapshot.
type MABook struct {
	ID              string  `json:"id"`
	Name            string  `json:"name"`
	Title           string  `json:"title"`
	Size            int64   `json:"size"`
	SHA1            string  `json:"sha1"`
	NumberSort      float64 `json:"numberSort"`
	PageCount       int     `json:"pageCount"`
	ActualPageCount int     `json:"-"`
	FileCreatedAt   string  `json:"fileCreatedAt"`
	FileModifiedAt  string  `json:"fileModifiedAt"`
	UpdatedAt       string  `json:"updatedAt"`
	ReadingDirHint  string  `json:"readingDirHint"`
}

// MASeries mirrors an upstream series entry in a MangaAlpha snapshot.
type MASeries struct {
	ID            string            `json:"id"`
	Name          string            `json:"name"`
	RelativePath  string            `json:"relativePath"`
	OneShot       bool              `json:"oneShot"`
	CoverRevision string            `json:"coverRevision"`
	UpdatedAt     string            `json:"updatedAt"`
	Metadata      *MASeriesMetadata `json:"metadata"`
	Books         []MABook          `json:"books"`
}

// MALibrary configures an upstream mountable library exposed by MockUpstreamMangaAlpha.
type MALibrary struct {
	ID           string
	Name         string
	ProviderType string
}

// MAProgressPush records a PATCH /api/v1/books/{id}/read-progress call received by the mock.
type MAProgressPush struct {
	BookID     string
	Page       int
	Completed  bool
	UpdatedAt  string
	ReceivedAt time.Time
}

type maLibraryState struct {
	info            MALibrary
	catalogRev      int64
	seriesOrder     []string
	seriesByID      map[string]*maSeriesState
	deletedAtRev    map[string]int64
	emptyFault      bool
	sseConnectedCh  chan struct{}
	sseConnNotified bool
}

type maSeriesState struct {
	series      MASeries
	modifiedRev int64
}

type maCoverAsset struct {
	etag string
	data []byte
}

type maBookPassword struct {
	password  string
	pageCount int
	unlocked  bool
}

type maBookFile struct {
	contentType string
	data        []byte
}

type maSSESubscriber struct {
	libID string
	ch    chan maSSEMessage
}

type maSSEMessage struct {
	eventType string
	payload   string
}

// MockUpstreamMangaAlpha is an in-process httptest-backed MangaAlpha upstream server
// supporting mount snapshots, pagination, incremental cursors, SSE events, covers,
// pages/manifest fallback, off-origin 302 media redirects, mount-chain validation,
// and reading-progress push capture.
type MockUpstreamMangaAlpha struct {
	trap            *RemotePageFetchTrapGuard
	server          *httptest.Server
	offOriginServer *httptest.Server

	done      chan struct{}
	closeOnce sync.Once

	mu                    sync.Mutex
	instanceID            string
	mountChainCheckID     string
	expectedAPIKey        string
	expectedBearer        string
	expectedBasicUser     string
	expectedBasicCred     string
	snapshotPageSize      int
	pagesEndpointStatus   int
	pageFaultMode         string
	offOriginPageRedirect bool
	pageWidth             int
	pageHeight            int

	libOrder      []string
	libraries     map[string]*maLibraryState
	seriesCovers  map[string]maCoverAsset
	bookCovers    map[string]maCoverAsset
	bookPasswords map[string]maBookPassword
	bookFiles     map[string]maBookFile
	unlockCounts  map[string]int
	fileFetches   map[string]int

	nextSubID      uint64
	sseSubscribers map[uint64]*maSSESubscriber

	lastHeaders      http.Header
	lastMountChain   string
	offOriginHeaders []http.Header
	progressPushes   []MAProgressPush
}

// NewMockUpstreamMangaAlpha creates and starts an in-process upstream MangaAlpha mock server
// along with a companion off-origin media server for cross-origin 302 redirect tests.
func NewMockUpstreamMangaAlpha(t testing.TB, trap *RemotePageFetchTrapGuard) *MockUpstreamMangaAlpha {
	if trap == nil {
		trap = NewRemotePageFetchTrapGuard()
	}
	m := &MockUpstreamMangaAlpha{
		trap:           trap,
		done:           make(chan struct{}),
		instanceID:     "mock-upstream-ma-instance-001",
		pageWidth:      64,
		pageHeight:     96,
		libraries:      make(map[string]*maLibraryState),
		seriesCovers:   make(map[string]maCoverAsset),
		bookCovers:     make(map[string]maCoverAsset),
		bookPasswords:  make(map[string]maBookPassword),
		bookFiles:      make(map[string]maBookFile),
		unlockCounts:   make(map[string]int),
		fileFetches:    make(map[string]int),
		sseSubscribers: make(map[uint64]*maSSESubscriber),
	}

	m.offOriginServer = httptest.NewServer(http.HandlerFunc(m.handleOffOriginMedia))
	m.server = httptest.NewServer(http.HandlerFunc(m.handleOrigin))

	if t != nil {
		t.Cleanup(m.Close)
	}
	return m
}

// URL returns the base URL of the primary mock MangaAlpha origin.
func (m *MockUpstreamMangaAlpha) URL() string {
	return m.server.URL
}

// OffOriginURL returns the base URL of the companion off-origin media redirect server.
func (m *MockUpstreamMangaAlpha) OffOriginURL() string {
	return m.offOriginServer.URL
}

// Trap returns the associated RemotePageFetchTrapGuard.
func (m *MockUpstreamMangaAlpha) Trap() *RemotePageFetchTrapGuard {
	return m.trap
}

// Close shuts down active SSE streams and both httptest servers cleanly.
func (m *MockUpstreamMangaAlpha) Close() {
	m.closeOnce.Do(func() {
		close(m.done)
		m.server.Close()
		m.offOriginServer.Close()
	})
}

// InstanceID returns the mock server's current X-MA-Instance-ID.
func (m *MockUpstreamMangaAlpha) InstanceID() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.instanceID
}

// SetInstanceID overrides the instanceId returned in headers and JSON responses.
func (m *MockUpstreamMangaAlpha) SetInstanceID(id string) {
	m.mu.Lock()
	m.instanceID = strings.TrimSpace(id)
	m.mu.Unlock()
}

// SetMountChainCheck overrides the instance ID matched when checking X-MA-Mount-Chain for cycles.
// An empty value reverts to checking against InstanceID().
func (m *MockUpstreamMangaAlpha) SetMountChainCheck(selfID string) {
	m.mu.Lock()
	m.mountChainCheckID = strings.TrimSpace(selfID)
	m.mu.Unlock()
}

// SetAPIKey configures required X-API-Key authentication (empty disables X-API-Key requirement).
func (m *MockUpstreamMangaAlpha) SetAPIKey(key string) {
	m.mu.Lock()
	m.expectedAPIKey = key
	m.mu.Unlock()
}

// SetBearerToken configures required Bearer authentication (empty disables Bearer requirement).
func (m *MockUpstreamMangaAlpha) SetBearerToken(bearer string) {
	m.mu.Lock()
	m.expectedBearer = bearer
	m.mu.Unlock()
}

// SetBasicAuth configures required HTTP Basic authentication (empty user and cred disables Basic requirement).
func (m *MockUpstreamMangaAlpha) SetBasicAuth(username, credential string) {
	m.mu.Lock()
	m.expectedBasicUser = username
	m.expectedBasicCred = credential
	m.mu.Unlock()
}

// SetSnapshotPageSize caps the number of series returned per snapshot page so tests can exercise
// multi-page pagination even when the client requests limit=500. Zero uses the client's limit.
func (m *MockUpstreamMangaAlpha) SetSnapshotPageSize(n int) {
	m.mu.Lock()
	m.snapshotPageSize = max(0, n)
	m.mu.Unlock()
}

// SetEmptySnapshotFault toggles UD-01 empty-root fault injection for libID.
func (m *MockUpstreamMangaAlpha) SetEmptySnapshotFault(libID string, enabled bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	lib := m.ensureLibraryLocked(libID)
	lib.emptyFault = enabled
}

// SetPagesEndpointStatus forces GET /api/v1/books/{id}/pages to return the given HTTP status
// (e.g. 404 to test fallback to /manifest). Zero restores normal 200 behavior.
func (m *MockUpstreamMangaAlpha) SetPagesEndpointStatus(code int) {
	m.mu.Lock()
	m.pagesEndpointStatus = code
	m.mu.Unlock()
}

// SetPageFault injects page image failures ("", "truncated_png", "html_error", "http_424", "http_429", "http_503").
func (m *MockUpstreamMangaAlpha) SetPageFault(mode string) {
	m.mu.Lock()
	m.pageFaultMode = strings.TrimSpace(mode)
	m.mu.Unlock()
}

// SetOffOriginPageRedirect toggles 302 cross-origin redirect from /pages/{page} to OffOriginMediaServer.
func (m *MockUpstreamMangaAlpha) SetOffOriginPageRedirect(enabled bool) {
	m.mu.Lock()
	m.offOriginPageRedirect = enabled
	m.mu.Unlock()
}

// SetPageDimensions configures the width and height of generated PNG page images.
func (m *MockUpstreamMangaAlpha) SetPageDimensions(width, height int) {
	m.mu.Lock()
	if width > 0 {
		m.pageWidth = width
	}
	if height > 0 {
		m.pageHeight = height
	}
	m.mu.Unlock()
}

// AddLibrary registers or updates a mountable upstream library.
func (m *MockUpstreamMangaAlpha) AddLibrary(lib MALibrary) {
	id := strings.TrimSpace(lib.ID)
	if id == "" {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	st := m.ensureLibraryLocked(id)
	if strings.TrimSpace(lib.Name) != "" {
		st.info.Name = strings.TrimSpace(lib.Name)
	}
	if strings.TrimSpace(lib.ProviderType) != "" {
		st.info.ProviderType = strings.TrimSpace(lib.ProviderType)
	}
}

// AddSeries inserts or updates a series in libID and advances the library's catalog revision.
func (m *MockUpstreamMangaAlpha) AddSeries(libID string, s MASeries) {
	sid := strings.TrimSpace(s.ID)
	if sid == "" {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	lib := m.ensureLibraryLocked(libID)
	lib.catalogRev++
	delete(lib.deletedAtRev, sid)
	cloned := cloneMASeries(s)
	if cloned.RelativePath == "" {
		cloned.RelativePath = lib.info.Name + "/" + cloned.Name
	}
	if existing, ok := lib.seriesByID[sid]; ok {
		existing.series = cloned
		existing.modifiedRev = lib.catalogRev
	} else {
		lib.seriesOrder = append(lib.seriesOrder, sid)
		lib.seriesByID[sid] = &maSeriesState{
			series:      cloned,
			modifiedRev: lib.catalogRev,
		}
	}
}

// AddBook inserts or replaces a book within an existing series and advances catalog revision.
func (m *MockUpstreamMangaAlpha) AddBook(libID, seriesID string, b MABook) {
	bid := strings.TrimSpace(b.ID)
	sid := strings.TrimSpace(seriesID)
	if bid == "" || sid == "" {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	lib := m.ensureLibraryLocked(libID)
	st, ok := lib.seriesByID[sid]
	if !ok {
		st = &maSeriesState{
			series: MASeries{
				ID:           sid,
				Name:         sid,
				RelativePath: lib.info.Name + "/" + sid,
			},
		}
		lib.seriesOrder = append(lib.seriesOrder, sid)
		lib.seriesByID[sid] = st
	}
	lib.catalogRev++
	delete(lib.deletedAtRev, sid)

	replaced := false
	for i := range st.series.Books {
		if st.series.Books[i].ID == bid {
			st.series.Books[i] = b
			replaced = true
			break
		}
	}
	if !replaced {
		st.series.Books = append(st.series.Books, b)
	}
	st.modifiedRev = lib.catalogRev
}

// SetSeriesMetadata updates metadata on a series and advances the library's catalog revision.
func (m *MockUpstreamMangaAlpha) SetSeriesMetadata(libID, seriesID string, meta *MASeriesMetadata) {
	sid := strings.TrimSpace(seriesID)
	if sid == "" {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	lib := m.ensureLibraryLocked(libID)
	st, ok := lib.seriesByID[sid]
	if !ok {
		return
	}
	lib.catalogRev++
	st.series.Metadata = cloneMASeriesMetadata(meta)
	st.modifiedRev = lib.catalogRev
}

// DeleteSeries removes a series from libID, records its tombstone, and advances catalog revision.
func (m *MockUpstreamMangaAlpha) DeleteSeries(libID, seriesID string) {
	sid := strings.TrimSpace(seriesID)
	if sid == "" {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	lib := m.ensureLibraryLocked(libID)
	if _, ok := lib.seriesByID[sid]; !ok {
		return
	}
	lib.catalogRev++
	delete(lib.seriesByID, sid)
	lib.seriesOrder = slices.DeleteFunc(lib.seriesOrder, func(id string) bool { return id == sid })
	lib.deletedAtRev[sid] = lib.catalogRev
}

// SetSeriesCover sets custom ETag and PNG bytes for GET /api/v1/series/{seriesID}/thumbnail.
func (m *MockUpstreamMangaAlpha) SetSeriesCover(seriesID, etag string, pngData []byte) {
	m.mu.Lock()
	m.seriesCovers[strings.TrimSpace(seriesID)] = maCoverAsset{
		etag: etag,
		data: slices.Clone(pngData),
	}
	m.mu.Unlock()
}

// SetBookCover sets custom ETag and PNG bytes for GET /api/v1/books/{bookID}/thumbnail.
func (m *MockUpstreamMangaAlpha) SetBookCover(bookID, etag string, pngData []byte) {
	m.mu.Lock()
	m.bookCovers[strings.TrimSpace(bookID)] = maCoverAsset{
		etag: etag,
		data: slices.Clone(pngData),
	}
	m.mu.Unlock()
}

// SetBookPassword locks bookID behind password until POST /api/v1/books/{bookID}/unlock succeeds.
func (m *MockUpstreamMangaAlpha) SetBookPassword(bookID, password string, pageCount int) {
	m.mu.Lock()
	m.bookPasswords[strings.TrimSpace(bookID)] = maBookPassword{
		password:  password,
		pageCount: pageCount,
		unlocked:  false,
	}
	m.mu.Unlock()
}

// UnlockAttempts returns how many POST /api/v1/books/{bookID}/unlock calls reached the mock.
func (m *MockUpstreamMangaAlpha) UnlockAttempts(bookID string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.unlockCounts[strings.TrimSpace(bookID)]
}

// SetBookFile configures the raw payload returned by GET /api/v1/books/{bookID}/file.
func (m *MockUpstreamMangaAlpha) SetBookFile(bookID, contentType string, data []byte) {
	m.mu.Lock()
	m.bookFiles[strings.TrimSpace(bookID)] = maBookFile{
		contentType: contentType,
		data:        slices.Clone(data),
	}
	m.mu.Unlock()
}

// FileFetchCount returns how many GET/HEAD /api/v1/books/{bookID}/file calls reached the mock.
func (m *MockUpstreamMangaAlpha) FileFetchCount(bookID string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.fileFetches[strings.TrimSpace(bookID)]
}

// EmitSSEEvent pushes an SSE event to all active subscribers of libID and returns the count notified.
func (m *MockUpstreamMangaAlpha) EmitSSEEvent(libID, eventType, payloadJSON string) int {
	targetLib := strings.TrimSpace(libID)
	evType := strings.TrimSpace(eventType)
	if evType == "" {
		evType = "MetadataChanged"
	}
	payload := strings.TrimSpace(payloadJSON)
	if payload == "" {
		payload = fmt.Sprintf(`{"libraryId":%q}`, targetLib)
	}
	msg := maSSEMessage{eventType: evType, payload: payload}

	m.mu.Lock()
	var targets []*maSSESubscriber
	for _, sub := range m.sseSubscribers {
		if sub.libID == targetLib {
			targets = append(targets, sub)
		}
	}
	m.mu.Unlock()

	delivered := 0
	for _, sub := range targets {
		select {
		case sub.ch <- msg:
			delivered++
		default:
		}
	}
	return delivered
}

// WaitSSEConnected waits until at least one SSE client has connected to libID or timeout expires.
func (m *MockUpstreamMangaAlpha) WaitSSEConnected(libID string, timeout time.Duration) bool {
	m.mu.Lock()
	lib := m.ensureLibraryLocked(libID)
	ch := lib.sseConnectedCh
	m.mu.Unlock()

	if timeout <= 0 {
		select {
		case <-ch:
			return true
		default:
			return false
		}
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-ch:
		return true
	case <-timer.C:
		return false
	}
}

// SSEClientCount returns the number of currently connected SSE clients for libID.
func (m *MockUpstreamMangaAlpha) SSEClientCount(libID string) int {
	targetLib := strings.TrimSpace(libID)
	m.mu.Lock()
	defer m.mu.Unlock()
	n := 0
	for _, sub := range m.sseSubscribers {
		if sub.libID == targetLib {
			n++
		}
	}
	return n
}

// LastRequestHeaders returns a copy of the HTTP headers from the most recent origin request.
func (m *MockUpstreamMangaAlpha) LastRequestHeaders() http.Header {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.lastHeaders == nil {
		return http.Header{}
	}
	return m.lastHeaders.Clone()
}

// LastMountChain returns the X-MA-Mount-Chain header value from the most recent origin request.
func (m *MockUpstreamMangaAlpha) LastMountChain() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.lastMountChain
}

// OffOriginReceivedHeaders returns cloned copies of headers observed by OffOriginMediaServer.
func (m *MockUpstreamMangaAlpha) OffOriginReceivedHeaders() []http.Header {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]http.Header, len(m.offOriginHeaders))
	for i, h := range m.offOriginHeaders {
		out[i] = h.Clone()
	}
	return out
}

// ProgressPushes returns a snapshot of all PATCH /api/v1/books/{id}/read-progress calls received.
func (m *MockUpstreamMangaAlpha) ProgressPushes() []MAProgressPush {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.progressPushes)
}

func (m *MockUpstreamMangaAlpha) ensureLibraryLocked(libID string) *maLibraryState {
	id := strings.TrimSpace(libID)
	if id == "" {
		id = "default"
	}
	if st, ok := m.libraries[id]; ok {
		return st
	}
	st := &maLibraryState{
		info: MALibrary{
			ID:           id,
			Name:         id,
			ProviderType: "local",
		},
		catalogRev:     1,
		seriesByID:     make(map[string]*maSeriesState),
		deletedAtRev:   make(map[string]int64),
		sseConnectedCh: make(chan struct{}),
	}
	m.libOrder = append(m.libOrder, id)
	m.libraries[id] = st
	return st
}

func (m *MockUpstreamMangaAlpha) checkAuthLocked(r *http.Request) bool {
	if m.expectedAPIKey != "" {
		if r.Header.Get("X-API-Key") != m.expectedAPIKey {
			return false
		}
	}
	if m.expectedBearer != "" {
		if r.Header.Get("Authorization") != "Bearer "+m.expectedBearer {
			return false
		}
	}
	if m.expectedBasicUser != "" || m.expectedBasicCred != "" {
		u, p, ok := r.BasicAuth()
		if !ok || u != m.expectedBasicUser || p != m.expectedBasicCred {
			return false
		}
	}
	return true
}

func validateMountChainHeader(selfID string, values []string) bool {
	raw := strings.Join(values, ",")
	if strings.TrimSpace(raw) == "" {
		return true
	}
	parts := strings.Split(raw, ",")
	seen := make(map[string]struct{}, len(parts))
	hops := 0
	for _, part := range parts {
		hop := strings.TrimSpace(part)
		if hop == "" {
			continue
		}
		if selfID != "" && strings.EqualFold(hop, selfID) {
			return false
		}
		key := strings.ToLower(hop)
		if _, dup := seen[key]; dup {
			return false
		}
		seen[key] = struct{}{}
		hops++
		if hops > maxMountChainHops {
			return false
		}
	}
	return true
}

func (m *MockUpstreamMangaAlpha) handleOrigin(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	instID := m.instanceID
	chainSelf := m.mountChainCheckID
	if chainSelf == "" {
		chainSelf = instID
	}
	m.lastHeaders = r.Header.Clone()
	m.lastMountChain = strings.Join(r.Header.Values(headerMAMountChain), ",")
	authOK := m.checkAuthLocked(r)
	m.mu.Unlock()

	w.Header().Set(headerMAInstanceID, instID)

	if !validateMountChainHeader(chainSelf, r.Header.Values(headerMAMountChain)) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code":  "REMOTE_MOUNT_CYCLE_DETECTED",
			"error": "remote mount cycle or max hop depth exceeded",
		})
		return
	}

	if r.URL.Path == "/api/v1/instance-identity" {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Cache-Control", "private, no-store")
		if r.Method == http.MethodHead {
			w.WriteHeader(http.StatusOK)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"instanceId":    instID,
			"product":       "MangaAlpha",
			"mountProtocol": 1,
		})
		return
	}

	if !authOK {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code":  "UNAUTHORIZED",
			"error": "authentication required",
		})
		return
	}

	p := r.URL.EscapedPath()
	switch {
	case p == "/api/v1/series":
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"content": []any{}})
		return
	case p == "/api/v1/mount/libraries":
		m.handleListLibraries(w, instID)
		return
	case strings.HasPrefix(p, "/api/v1/mount/libraries/"):
		m.handleMountLibrarySubroute(w, r, instID)
		return
	case strings.HasPrefix(p, "/api/v1/series/") && strings.HasSuffix(p, "/thumbnail"):
		seriesID := strings.TrimSuffix(strings.TrimPrefix(p, "/api/v1/series/"), "/thumbnail")
		m.handleThumbnail(w, r, "series", seriesID)
		return
	case strings.HasPrefix(p, "/api/v1/books/"):
		m.handleBookSubroute(w, r)
		return
	default:
		http.NotFound(w, r)
	}
}

func (m *MockUpstreamMangaAlpha) handleListLibraries(w http.ResponseWriter, instID string) {
	m.mu.Lock()
	items := make([]map[string]any, 0, len(m.libOrder))
	for _, id := range m.libOrder {
		lib := m.libraries[id]
		if lib == nil {
			continue
		}
		bookCnt := 0
		for _, st := range lib.seriesByID {
			bookCnt += len(st.series.Books)
		}
		items = append(items, map[string]any{
			"id":              lib.info.ID,
			"name":            lib.info.Name,
			"providerType":    lib.info.ProviderType,
			"seriesCount":     len(lib.seriesByID),
			"bookCount":       bookCnt,
			"catalogRevision": lib.catalogRev,
		})
	}
	m.mu.Unlock()

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"instanceId": instID,
		"libraries":  items,
	})
}

func (m *MockUpstreamMangaAlpha) handleMountLibrarySubroute(w http.ResponseWriter, r *http.Request, instID string) {
	rest := strings.TrimPrefix(r.URL.EscapedPath(), "/api/v1/mount/libraries/")
	slash := strings.IndexByte(rest, '/')
	if slash <= 0 {
		http.NotFound(w, r)
		return
	}
	rawLibID := rest[:slash]
	libID, err := url.PathUnescape(rawLibID)
	if err != nil {
		libID = rawLibID
	}
	action := rest[slash+1:]
	switch action {
	case "snapshot":
		m.handleSnapshot(w, r, instID, libID)
	case "events":
		m.handleSSEEvents(w, r, libID)
	default:
		http.NotFound(w, r)
	}
}

func (m *MockUpstreamMangaAlpha) handleSnapshot(w http.ResponseWriter, r *http.Request, instID, libID string) {
	cursor := strings.TrimSpace(r.URL.Query().Get("cursor"))
	reqLimit := 500
	if rawLimit := strings.TrimSpace(r.URL.Query().Get("limit")); rawLimit != "" {
		if n, err := strconv.Atoi(rawLimit); err == nil && n > 0 {
			reqLimit = n
		}
	}

	m.mu.Lock()
	lib, ok := m.libraries[libID]
	if !ok {
		m.mu.Unlock()
		http.NotFound(w, r)
		return
	}
	pageSize := reqLimit
	if m.snapshotPageSize > 0 && m.snapshotPageSize < pageSize {
		pageSize = m.snapshotPageSize
	}
	curRev := lib.catalogRev
	curCursor := fmt.Sprintf("rev:%d", curRev)
	libName := lib.info.Name

	if lib.emptyFault {
		m.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"instanceId":       instID,
			"libraryId":        libID,
			"libraryName":      libName,
			"cursor":           curCursor,
			"catalogRevision":  curRev,
			"fullSnapshot":     true,
			"unchanged":        false,
			"hasMore":          false,
			"series":           []MASeries{},
			"deletedSeriesIds": []string{},
		})
		return
	}

	var (
		fullSnapshot bool
		cursorReset  bool
		unchanged    bool
		offset       int
		afterCID     string
		sinceRev     int64
		isDelta      bool
	)

	switch {
	case cursor == "":
		fullSnapshot = true
	case strings.HasPrefix(cursor, "cid:"):
		rest := strings.TrimPrefix(cursor, "cid:")
		b64CID, revStr, sepOK := strings.Cut(rest, ":rev:")
		if sepOK {
			decoded, decErr := base64.RawURLEncoding.DecodeString(b64CID)
			revVal, revErr := strconv.ParseInt(revStr, 10, 64)
			if decErr == nil && len(decoded) > 0 && revErr == nil && revVal >= 0 {
				if revVal != curRev {
					cursorReset = true
				} else {
					afterCID = string(decoded)
				}
			}
		}
		fullSnapshot = true
	case strings.HasPrefix(cursor, "full:"):
		parts := strings.Split(cursor, ":")
		if len(parts) == 3 {
			if revVal, err := strconv.ParseInt(parts[1], 10, 64); err == nil && revVal != curRev {
				cursorReset = true
			} else if off, err := strconv.Atoi(parts[2]); err == nil && off >= 0 {
				offset = off
			}
		}
		fullSnapshot = true
	case strings.HasPrefix(cursor, "rev:"):
		if revVal, err := strconv.ParseInt(strings.TrimPrefix(cursor, "rev:"), 10, 64); err == nil && revVal >= 0 {
			switch {
			case revVal == curRev:
				unchanged = true
			case revVal < curRev:
				isDelta = true
				sinceRev = revVal
			default:
				fullSnapshot = true
			}
		} else {
			fullSnapshot = true
		}
	case strings.HasPrefix(cursor, "delta:"):
		parts := strings.Split(cursor, ":")
		if len(parts) == 4 {
			sRev, err1 := strconv.ParseInt(parts[1], 10, 64)
			off, err2 := strconv.Atoi(parts[3])
			if err1 == nil && err2 == nil && off >= 0 {
				isDelta = true
				sinceRev = sRev
				offset = off
			} else {
				fullSnapshot = true
			}
		} else {
			fullSnapshot = true
		}
	default:
		fullSnapshot = true
	}

	if unchanged {
		m.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"instanceId":      instID,
			"libraryId":       libID,
			"libraryName":     libName,
			"cursor":          curCursor,
			"catalogRevision": curRev,
			"fullSnapshot":    false,
			"unchanged":       true,
			"hasMore":         false,
		})
		return
	}

	var allMatched []MASeries
	var deletedIDs []string
	if isDelta {
		for _, sid := range lib.seriesOrder {
			st := lib.seriesByID[sid]
			if st != nil && st.modifiedRev > sinceRev {
				allMatched = append(allMatched, cloneMASeries(st.series))
			}
		}
		if offset == 0 {
			for sid, delRev := range lib.deletedAtRev {
				if delRev > sinceRev {
					deletedIDs = append(deletedIDs, sid)
				}
			}
			slices.Sort(deletedIDs)
		}
	} else {
		fullSnapshot = true
		sortedIDs := make([]string, 0, len(lib.seriesByID))
		for sid := range lib.seriesByID {
			if afterCID != "" && sid <= afterCID {
				continue
			}
			sortedIDs = append(sortedIDs, sid)
		}
		slices.Sort(sortedIDs)
		for _, sid := range sortedIDs {
			st := lib.seriesByID[sid]
			if st != nil {
				allMatched = append(allMatched, cloneMASeries(st.series))
			}
		}
	}
	m.mu.Unlock()

	if offset > len(allMatched) {
		offset = len(allMatched)
	}
	end := min(offset+pageSize, len(allMatched))
	pageSeries := allMatched[offset:end]
	if pageSeries == nil {
		pageSeries = []MASeries{}
	}
	if deletedIDs == nil {
		deletedIDs = []string{}
	}
	hasMore := end < len(allMatched)
	nextCursor := ""
	if hasMore {
		if isDelta {
			nextCursor = fmt.Sprintf("delta:%d:%d:%d", sinceRev, curRev, end)
		} else if len(pageSeries) > 0 {
			lastKey := base64.RawURLEncoding.EncodeToString([]byte(pageSeries[len(pageSeries)-1].ID))
			nextCursor = fmt.Sprintf("cid:%s:rev:%d", lastKey, curRev)
		}
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"instanceId":       instID,
		"libraryId":        libID,
		"libraryName":      libName,
		"cursor":           curCursor,
		"nextCursor":       nextCursor,
		"catalogRevision":  curRev,
		"fullSnapshot":     fullSnapshot,
		"cursorReset":      cursorReset,
		"unchanged":        false,
		"hasMore":          hasMore,
		"series":           pageSeries,
		"deletedSeriesIds": deletedIDs,
	})
}

func (m *MockUpstreamMangaAlpha) handleSSEEvents(w http.ResponseWriter, r *http.Request, libID string) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}

	m.mu.Lock()
	lib := m.ensureLibraryLocked(libID)
	m.nextSubID++
	subID := m.nextSubID
	sub := &maSSESubscriber{
		libID: libID,
		ch:    make(chan maSSEMessage, 16),
	}
	m.sseSubscribers[subID] = sub
	if !lib.sseConnNotified {
		lib.sseConnNotified = true
		close(lib.sseConnectedCh)
	}
	m.mu.Unlock()

	defer func() {
		m.mu.Lock()
		delete(m.sseSubscribers, subID)
		m.mu.Unlock()
	}()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	_, _ = io.WriteString(w, ": connected\n\n")
	flusher.Flush()

	for {
		select {
		case <-m.done:
			return
		case <-r.Context().Done():
			return
		case msg := <-sub.ch:
			_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", msg.eventType, msg.payload)
			flusher.Flush()
		}
	}
}

func (m *MockUpstreamMangaAlpha) handleThumbnail(w http.ResponseWriter, r *http.Request, kind, rawID string) {
	id, err := url.PathUnescape(rawID)
	if err != nil {
		id = rawID
	}
	id = strings.TrimSpace(id)
	m.trap.recordCoverFetch()

	m.mu.Lock()
	var asset maCoverAsset
	var hasCustom bool
	if kind == "series" {
		asset, hasCustom = m.seriesCovers[id]
	} else {
		asset, hasCustom = m.bookCovers[id]
	}
	coverRev := "v1"
	if !hasCustom && kind == "series" {
		for _, lib := range m.libraries {
			if st, ok := lib.seriesByID[id]; ok && strings.TrimSpace(st.series.CoverRevision) != "" {
				coverRev = strings.TrimSpace(st.series.CoverRevision)
				break
			}
		}
	}
	m.mu.Unlock()

	etag := asset.etag
	if etag == "" {
		etag = fmt.Sprintf(`"ma-cover-%s-%s-%s"`, kind, id, coverRev)
	}
	w.Header().Set("ETag", etag)
	if strings.TrimSpace(r.Header.Get("If-None-Match")) == etag {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	data := asset.data
	if len(data) == 0 {
		seed := byte(len(id) + len(kind))
		if len(id) > 0 {
			seed ^= id[0]
		}
		data = MakeValidPNG(64, 96, seed)
	}
	w.Header().Set("Content-Type", "image/png")
	_, _ = w.Write(data)
}

func (m *MockUpstreamMangaAlpha) handleBookSubroute(w http.ResponseWriter, r *http.Request) {
	rest := strings.TrimPrefix(r.URL.EscapedPath(), "/api/v1/books/")
	slash := strings.IndexByte(rest, '/')
	if slash <= 0 {
		http.NotFound(w, r)
		return
	}
	rawBookID := rest[:slash]
	bookID, err := url.PathUnescape(rawBookID)
	if err != nil {
		bookID = rawBookID
	}
	sub := rest[slash+1:]

	switch {
	case sub == "thumbnail":
		m.handleThumbnail(w, r, "book", bookID)
	case sub == "pages":
		m.handleBookPagesList(w, r, bookID)
	case sub == "manifest":
		m.handleBookManifest(w, r, bookID)
	case sub == "unlock":
		m.handleBookUnlock(w, r, bookID)
	case sub == "file":
		m.handleBookFile(w, r, bookID)
	case strings.HasPrefix(sub, "pages/"):
		pageStr := strings.TrimPrefix(sub, "pages/")
		m.handleBookPageImage(w, r, bookID, pageStr)
	case sub == "read-progress":
		m.handleReadProgressPush(w, r, bookID)
	default:
		http.NotFound(w, r)
	}
}

func (m *MockUpstreamMangaAlpha) handleBookUnlock(w http.ResponseWriter, r *http.Request, bookID string) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Password string `json:"password"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]any{"code": "INVALID_JSON", "error": "INVALID_JSON"})
		return
	}
	m.mu.Lock()
	m.unlockCounts[bookID]++
	pw, locked := m.bookPasswords[bookID]
	pageCount, found := m.resolveBookPageCountLocked(bookID)
	if !found {
		m.mu.Unlock()
		http.NotFound(w, r)
		return
	}
	if locked && req.Password != pw.password {
		m.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnprocessableEntity)
		_ = json.NewEncoder(w).Encode(map[string]any{"code": "ARCHIVE_PASSWORD_INVALID", "error": "ARCHIVE_PASSWORD_INVALID"})
		return
	}
	if locked {
		pw.unlocked = true
		m.bookPasswords[bookID] = pw
		if pw.pageCount > 0 {
			pageCount = pw.pageCount
		}
	}
	m.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok":        true,
		"bookId":    bookID,
		"pageCount": pageCount,
	})
}

func (m *MockUpstreamMangaAlpha) handleBookFile(w http.ResponseWriter, r *http.Request, bookID string) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	m.mu.Lock()
	m.fileFetches[bookID]++
	fileAsset, hasCustom := m.bookFiles[bookID]
	_, found := m.resolveBookPageCountLocked(bookID)
	m.mu.Unlock()
	if !found && !hasCustom {
		http.NotFound(w, r)
		return
	}
	data := fileAsset.data
	ct := fileAsset.contentType
	if len(data) == 0 {
		data = []byte("PK\x03\x04mock-archive-bytes-" + bookID)
	}
	if ct == "" {
		ct = "application/zip"
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Content-Length", strconv.Itoa(len(data)))
	if r.Method == http.MethodHead {
		w.WriteHeader(http.StatusOK)
		return
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func (m *MockUpstreamMangaAlpha) resolveBookPageCountLocked(bookID string) (int, bool) {
	for _, lib := range m.libraries {
		for _, st := range lib.seriesByID {
			for _, b := range st.series.Books {
				if b.ID == bookID {
					if b.ActualPageCount > 0 {
						return b.ActualPageCount, true
					}
					if b.PageCount > 0 {
						return b.PageCount, true
					}
					return 3, true
				}
			}
		}
	}
	return 0, false
}

func (m *MockUpstreamMangaAlpha) handleBookPagesList(w http.ResponseWriter, r *http.Request, bookID string) {
	if m.trap.interceptMAManifest(w, r) {
		return
	}
	m.mu.Lock()
	overrideStatus := m.pagesEndpointStatus
	pwCfg, hasPW := m.bookPasswords[bookID]
	pageCount, found := m.resolveBookPageCountLocked(bookID)
	pw, ph := m.pageWidth, m.pageHeight
	m.mu.Unlock()

	if overrideStatus != 0 && overrideStatus != http.StatusOK {
		http.Error(w, "pages endpoint override", overrideStatus)
		return
	}
	if !found {
		http.NotFound(w, r)
		return
	}
	if hasPW && !pwCfg.unlocked {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnprocessableEntity)
		_ = json.NewEncoder(w).Encode(map[string]any{"code": "ARCHIVE_PASSWORD_REQUIRED", "error": "ARCHIVE_PASSWORD_REQUIRED"})
		return
	}
	if hasPW && pwCfg.pageCount > 0 {
		pageCount = pwCfg.pageCount
	}
	pages := make([]map[string]any, 0, pageCount)
	for i := 1; i <= pageCount; i++ {
		pages = append(pages, map[string]any{
			"number":    i,
			"fileName":  fmt.Sprintf("%04d.png", i),
			"mediaType": "image/png",
			"width":     pw,
			"height":    ph,
		})
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(pages)
}

func (m *MockUpstreamMangaAlpha) handleBookManifest(w http.ResponseWriter, r *http.Request, bookID string) {
	if m.trap.interceptMAManifest(w, r) {
		return
	}
	m.mu.Lock()
	pageCount, found := m.resolveBookPageCountLocked(bookID)
	pw, ph := m.pageWidth, m.pageHeight
	m.mu.Unlock()

	if !found {
		http.NotFound(w, r)
		return
	}
	order := make([]map[string]any, 0, pageCount)
	for i := 1; i <= pageCount; i++ {
		order = append(order, map[string]any{
			"href":   fmt.Sprintf("/api/v1/books/%s/pages/%d", url.PathEscape(bookID), i),
			"type":   "image/png",
			"width":  pw,
			"height": ph,
		})
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"readingOrder": order,
	})
}

func (m *MockUpstreamMangaAlpha) handleBookPageImage(w http.ResponseWriter, r *http.Request, bookID, pageStr string) {
	if m.trap.interceptMAPageFetch(w, r) {
		return
	}
	pageNum, err := strconv.Atoi(pageStr)
	if err != nil || pageNum < 1 {
		http.NotFound(w, r)
		return
	}

	m.mu.Lock()
	pageCount, found := m.resolveBookPageCountLocked(bookID)
	fault := m.pageFaultMode
	redirect := m.offOriginPageRedirect
	pw, ph := m.pageWidth, m.pageHeight
	offOriginURL := m.offOriginServer.URL
	m.mu.Unlock()

	if !found || pageNum > pageCount {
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
		_, _ = io.WriteString(w, "<html><body>upstream error</body></html>")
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
		dest := fmt.Sprintf("%s/media/books/%s/pages/%d", offOriginURL, url.PathEscape(bookID), pageNum)
		http.Redirect(w, r, dest, http.StatusFound)
		return
	}

	seed := byte(pageNum)
	if len(bookID) > 0 {
		seed ^= bookID[len(bookID)-1]
	}
	w.Header().Set("Content-Type", "image/png")
	_, _ = w.Write(MakeValidPNG(pw, ph, seed))
}

func (m *MockUpstreamMangaAlpha) handleOffOriginMedia(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	m.offOriginHeaders = append(m.offOriginHeaders, r.Header.Clone())
	pw, ph := m.pageWidth, m.pageHeight
	m.mu.Unlock()

	seed := byte(len(r.URL.Path))
	if len(r.URL.Path) > 0 {
		seed ^= r.URL.Path[len(r.URL.Path)-1]
	}
	w.Header().Set("Content-Type", "image/png")
	_, _ = w.Write(MakeValidPNG(pw, ph, seed))
}

func (m *MockUpstreamMangaAlpha) handleReadProgressPush(w http.ResponseWriter, r *http.Request, bookID string) {
	if r.Method != http.MethodPatch {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		Page      int  `json:"page"`
		Completed bool `json:"completed"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		http.Error(w, "invalid json", http.StatusBadRequest)
		return
	}
	push := MAProgressPush{
		BookID:     bookID,
		Page:       body.Page,
		Completed:  body.Completed,
		UpdatedAt:  r.Header.Get("X-FK115-Progress-Client-Updated-At"),
		ReceivedAt: time.Now().UTC(),
	}
	m.mu.Lock()
	m.progressPushes = append(m.progressPushes, push)
	m.mu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

func cloneMASeries(s MASeries) MASeries {
	out := s
	out.Metadata = cloneMASeriesMetadata(s.Metadata)
	out.Books = slices.Clone(s.Books)
	return out
}

func cloneMASeriesMetadata(meta *MASeriesMetadata) *MASeriesMetadata {
	if meta == nil {
		return nil
	}
	cp := *meta
	if meta.AgeRating != nil {
		v := *meta.AgeRating
		cp.AgeRating = &v
	}
	cp.Genres = slices.Clone(meta.Genres)
	cp.Tags = slices.Clone(meta.Tags)
	cp.Authors = slices.Clone(meta.Authors)
	return &cp
}
