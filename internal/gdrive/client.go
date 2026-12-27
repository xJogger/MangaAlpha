// Package gdrive implements a read/write-split Google Drive storage source:
//   - Scan write-path: strictly lazy-loaded bare rclone/backend/drive Fs ListR
//     (skip_gdocs="true", zero startup network calls, never wrapped with crypt.Fs).
//   - Read page-path: O(1) fileId Range reads over internal/netguard with per-account
//     DualChannelLimiter and single SQLite TokenStore.
//
// INVARIANT(§3.4, §5.1)
package gdrive

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	_ "github.com/rclone/rclone/backend/drive" // Register upstream rclone drive backend only.
	"github.com/rclone/rclone/fs"
	"github.com/rclone/rclone/fs/config/configmap"
	"golang.org/x/oauth2"
	"golang.org/x/text/unicode/norm"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/netguard"
	"github.com/xJogger/fake-komga-115/internal/netlimit"
)

const (
	driveFolderMimeType   = "application/vnd.google-apps.folder"
	driveShortcutMimeType = "application/vnd.google-apps.shortcut"
	shortcutIDSeparator   = '\t'
	defaultAPIHTTPTimeout = 30 * time.Second
	rcloneConnectTimeout  = 15 * time.Second
	rcloneIOTimeout       = 60 * time.Second
)

// ErrRangeNotSupported indicates the upstream download ignored the HTTP Range header
// (for example, returning HTTP 200 OK for an offset or oversized payload).
var ErrRangeNotSupported = errors.New("gdrive: upstream did not honor HTTP Range")

// Entry represents a scanned directory or file from bare rclone/backend/drive ListR.
type Entry struct {
	FileID      string
	ResourceKey string
	RawRelPath  string // slash-cleaned remote path before Unicode NFC normalization (for crypt decryption)
	RelPath     string // NFC-normalized forward-slash path relative to library root
	Name        string
	IsDir       bool
	RawSize     int64
	ModTime     time.Time
}

// FolderItem describes a Google Drive folder returned by ListFolders for the admin picker.
type FolderItem struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	ResourceKey string `json:"resourceKey,omitempty"`
}

// Option configures Manager behavior (proxy provider, test endpoints, loopback allowance).
type Option func(*Manager)

// WithProxyURLProvider dynamically resolves the global outbound HTTP/SOCKS proxy URL.
func WithProxyURLProvider(fn func() string) Option {
	return func(m *Manager) {
		m.proxyURLProvider = fn
	}
}

// WithEndpointsForTest overrides Google Drive API and OAuth endpoints plus optional
// rclone HTTP CONNECT proxy settings for offline GDriveMock tests.
func WithEndpointsForTest(apiBaseURL, authURL, tokenURL, rcloneHTTPProxy string, rcloneInsecureTLS bool) Option {
	return func(m *Manager) {
		if strings.TrimSpace(apiBaseURL) != "" {
			m.apiBaseURL = strings.TrimRight(strings.TrimSpace(apiBaseURL), "/")
		}
		if strings.TrimSpace(authURL) != "" {
			m.authURL = strings.TrimSpace(authURL)
		}
		if strings.TrimSpace(tokenURL) != "" {
			m.tokenURL = strings.TrimSpace(tokenURL)
		}
		m.rcloneTestProxy = strings.TrimSpace(rcloneHTTPProxy)
		m.rcloneInsecureTLS = rcloneInsecureTLS
		m.allowLoopback = true
	}
}

// WithDirectDialTargetForTest redirects direct (useProxy=false) rclone Drive API
// CONNECT tunnels to tlsTargetAddr in offline tests without touching HTTPS_PROXY.
func WithDirectDialTargetForTest(tlsTargetAddr string) Option {
	return func(m *Manager) {
		m.rcloneDirectTargetAddr = strings.TrimSpace(tlsTargetAddr)
		m.allowLoopback = true
	}
}

type lazyDriveFs struct {
	sig    string
	f      fs.Fs
	cancel context.CancelFunc
	listMu sync.Mutex // serializes ListR on the same Fs (rclone drive.(*Fs).list mutates f.lastQuery unsafely)
}

type fsInitFlight struct {
	done      chan struct{}
	entry     *lazyDriveFs
	err       error
	cancel    context.CancelFunc
	waiters   int
	committed bool
}

// Manager orchestrates lazy Google Drive ListR scanning, folder browsing, OAuth flows,
// and O(1) fileId Range reads with per-account DualChannelLimiter and single TokenStore.
type Manager struct {
	store            AccountStore
	proxyURLProvider func() string

	apiBaseURL             string
	authURL                string
	tokenURL               string
	rcloneTestProxy        string
	rcloneDirectTargetAddr string
	rcloneInsecureTLS      bool
	allowLoopback          bool

	closeCtx    context.Context
	closeCancel context.CancelFunc

	tokens *TokenStore

	clientMu              sync.Mutex
	directAPIClient       *http.Client
	directDownloadClient  *http.Client
	proxiedProxySig       string
	proxiedAPIClient      *http.Client
	proxiedDownloadClient *http.Client

	directProxyMu sync.Mutex
	directProxy   *directBypassProxy

	limiterMu sync.Mutex
	limiters  map[string]*accountLimiterEntry

	fsMu       sync.Mutex
	fsCache    map[string]*lazyDriveFs
	fsInflight map[string]*fsInitFlight
	fsInitWG   sync.WaitGroup
}

type accountLimiterEntry struct {
	rps     float64
	limiter *DualChannelLimiter
}

// NewManager creates a Manager without performing any network calls or rclone initialization.
func NewManager(store AccountStore, opts ...Option) *Manager {
	closeCtx, closeCancel := context.WithCancel(context.Background())
	m := &Manager{
		store:       store,
		apiBaseURL:  defaultDriveAPIBase,
		authURL:     defaultGoogleAuthURL,
		tokenURL:    defaultGoogleTokenURL,
		closeCtx:    closeCtx,
		closeCancel: closeCancel,
		limiters:    make(map[string]*accountLimiterEntry),
		fsCache:     make(map[string]*lazyDriveFs),
		fsInflight:  make(map[string]*fsInitFlight),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(m)
		}
	}
	m.tokens = newTokenStore(store, m.apiHTTPClient, m.authURL, m.tokenURL)
	return m
}

// InvalidateAccount evicts cached tokens, lazy drive.Fs instances, and limiters for accountID.
func (m *Manager) InvalidateAccount(accountID string) {
	if m == nil {
		return
	}
	accountID = strings.TrimSpace(accountID)
	m.tokens.Invalidate(accountID)

	m.limiterMu.Lock()
	delete(m.limiters, accountID)
	m.limiterMu.Unlock()

	m.fsMu.Lock()
	prefix := accountID + "|"
	for k, entry := range m.fsCache {
		if strings.HasPrefix(k, prefix) {
			if entry != nil && entry.cancel != nil {
				entry.cancel()
			}
			delete(m.fsCache, k)
		}
	}
	for k, flight := range m.fsInflight {
		if strings.HasPrefix(k, prefix) {
			if flight != nil && flight.cancel != nil {
				flight.cancel()
			}
			delete(m.fsInflight, k)
		}
	}
	m.fsMu.Unlock()
}

// Close cancels manager-scoped rclone lifecycles, stops any lazy direct bypass relay,
// waits for in-flight Fs initializations to drain, and closes idle HTTP connections.
func (m *Manager) Close() {
	if m == nil {
		return
	}
	m.closeCancel()

	m.fsMu.Lock()
	for k, entry := range m.fsCache {
		if entry != nil && entry.cancel != nil {
			entry.cancel()
		}
		delete(m.fsCache, k)
	}
	for k, flight := range m.fsInflight {
		if flight != nil && flight.cancel != nil {
			flight.cancel()
		}
		delete(m.fsInflight, k)
	}
	m.fsMu.Unlock()

	m.directProxyMu.Lock()
	dp := m.directProxy
	m.directProxy = nil
	m.directProxyMu.Unlock()
	if dp != nil {
		dp.Close()
	}

	m.fsInitWG.Wait()

	m.clientMu.Lock()
	defer m.clientMu.Unlock()
	for _, c := range []*http.Client{
		m.directAPIClient,
		m.directDownloadClient,
		m.proxiedAPIClient,
		m.proxiedDownloadClient,
	} {
		if c != nil {
			c.CloseIdleConnections()
		}
	}
}

func (m *Manager) ensureDirectBypassProxy() string {
	if m == nil || m.closeCtx.Err() != nil {
		return ""
	}
	m.directProxyMu.Lock()
	defer m.directProxyMu.Unlock()
	if m.closeCtx.Err() != nil {
		return ""
	}
	if m.directProxy != nil {
		return m.directProxy.URL()
	}
	dp, err := newDirectBypassProxy(m.closeCtx, m.rcloneDirectTargetAddr, m.allowLoopback)
	if err != nil {
		return ""
	}
	m.directProxy = dp
	return dp.URL()
}

func (m *Manager) currentProxyURL() string {
	if m.proxyURLProvider == nil {
		return ""
	}
	return strings.TrimSpace(m.proxyURLProvider())
}

// effectiveProxy resolves the outbound proxy for rclone ListR and cache-key derivation.
// When useProxy is false it always returns "" (100% direct, never using rcloneTestProxy
// or the global scraping proxy).
func (m *Manager) effectiveProxy(useProxy bool) string {
	if !useProxy {
		return ""
	}
	if m.rcloneTestProxy != "" {
		return m.rcloneTestProxy
	}
	return m.currentProxyURL()
}

// effectiveHTTPProxy resolves the outbound proxy for netguard HTTP clients (OAuth, Drive v3
// metadata, and fileId Range reads). rcloneTestProxy is a CONNECT-only tunnel for rclone's
// hardcoded https://www.googleapis.com endpoint and is not used for direct apiBaseURL calls.
func (m *Manager) effectiveHTTPProxy(useProxy bool) string {
	if !useProxy {
		return ""
	}
	return m.currentProxyURL()
}

func (m *Manager) newClientPair(proxy string) (*http.Client, *http.Client) {
	var opts []netguard.ClientOption
	if m.allowLoopback {
		opts = append(opts, netguard.WithAllowLoopbackForTest(true))
	}
	apiClient := netguard.NewSafeHTTPClientWithOptions(proxy, defaultAPIHTTPTimeout, opts...)
	dlClient, err := netguard.NewSafeDownloadClientWithOptions(proxy, opts...)
	if err != nil {
		dlClient = apiClient
	}
	return apiClient, dlClient
}

func (m *Manager) ensureClientsLocked(useProxy bool) (*http.Client, *http.Client) {
	proxy := m.effectiveHTTPProxy(useProxy)
	if proxy == "" {
		if useProxy && (m.proxiedAPIClient != nil || m.proxiedDownloadClient != nil) {
			if m.proxiedAPIClient != nil {
				m.proxiedAPIClient.CloseIdleConnections()
			}
			if m.proxiedDownloadClient != nil {
				m.proxiedDownloadClient.CloseIdleConnections()
			}
			m.proxiedAPIClient = nil
			m.proxiedDownloadClient = nil
			m.proxiedProxySig = ""
		}
		if m.directAPIClient == nil || m.directDownloadClient == nil {
			m.directAPIClient, m.directDownloadClient = m.newClientPair("")
		}
		return m.directAPIClient, m.directDownloadClient
	}
	if m.proxiedAPIClient != nil && m.proxiedDownloadClient != nil && m.proxiedProxySig == proxy {
		return m.proxiedAPIClient, m.proxiedDownloadClient
	}
	apiClient, dlClient := m.newClientPair(proxy)
	if m.proxiedAPIClient != nil {
		m.proxiedAPIClient.CloseIdleConnections()
	}
	if m.proxiedDownloadClient != nil {
		m.proxiedDownloadClient.CloseIdleConnections()
	}
	m.proxiedAPIClient = apiClient
	m.proxiedDownloadClient = dlClient
	m.proxiedProxySig = proxy
	return m.proxiedAPIClient, m.proxiedDownloadClient
}

func (m *Manager) apiHTTPClient(useProxy bool) *http.Client {
	m.clientMu.Lock()
	defer m.clientMu.Unlock()
	apiClient, _ := m.ensureClientsLocked(useProxy)
	return apiClient
}

func (m *Manager) downloadHTTPClient(useProxy bool) *http.Client {
	m.clientMu.Lock()
	defer m.clientMu.Unlock()
	_, dlClient := m.ensureClientsLocked(useProxy)
	return dlClient
}

// LimiterFor returns the shared per-account DualChannelLimiter.
func (m *Manager) LimiterFor(accountID string, rps float64) *DualChannelLimiter {
	accountID = strings.TrimSpace(accountID)
	rps = clampRatePerSecond(rps)
	m.limiterMu.Lock()
	defer m.limiterMu.Unlock()
	if entry, ok := m.limiters[accountID]; ok && entry.rps == rps {
		return entry.limiter
	}
	lim := NewDualChannelLimiter(rps)
	m.limiters[accountID] = &accountLimiterEntry{rps: rps, limiter: lim}
	return lim
}

func (m *Manager) rcloneContext(ctx context.Context, useProxy bool) context.Context {
	fsCtx, ci := fs.AddConfig(ctx)
	// Always clear inherited global RCLONE_HTTP_PROXY first; when direct mode applies
	// (no effective proxy), route via the authenticated loopback direct-dial relay so
	// upstream rclone/fs/fshttp never falls back to http.ProxyFromEnvironment.
	ci.HTTPProxy = ""
	if proxy := m.effectiveProxy(useProxy); proxy != "" {
		ci.HTTPProxy = proxy
	} else if directURL := m.ensureDirectBypassProxy(); directURL != "" {
		ci.HTTPProxy = directURL
	}
	if m.rcloneInsecureTLS {
		ci.InsecureSkipVerify = true
	}
	ci.ConnectTimeout = fs.Duration(rcloneConnectTimeout)
	ci.Timeout = fs.Duration(rcloneIOTimeout)
	// rclone/backend/drive.(*Fs).list writes f.lastQuery without synchronization across
	// listRRunner workers; keep Checkers=1 so ListR stays race-free and smoothly rate-limited.
	ci.Checkers = 1
	ci.LowLevelRetries = 2
	return fsCtx
}

func (m *Manager) buildDriveFs(
	initCtx context.Context,
	initCancel context.CancelFunc,
	account database.GDriveAccountSecret,
	cleanRoot, rootFolderID, sig string,
) (*lazyDriveFs, error) {
	regInfo, err := fs.Find("drive")
	if err != nil {
		return nil, fmt.Errorf("gdrive: rclone drive backend unavailable: %w", err)
	}
	cfgMap := newSQLiteConfigMap(account, rootFolderID, m.tokens, m.authURL, m.tokenURL)
	defaults := configmap.Simple{}
	for _, opt := range regInfo.Options {
		defaults[opt.Name] = opt.String()
	}
	mapper := configmap.New()
	mapper.AddGetter(cfgMap, configmap.PriorityNormal)
	mapper.AddGetter(defaults, configmap.PriorityDefault)
	mapper.AddSetter(cfgMap)
	// Bind cached drive.Fs lifecycle to manager-scoped initCtx (child of m.closeCtx) so
	// rclone's oauthutil.TokenSource survives individual scan ctx cancellation while still
	// aborting immediately on Manager.Close() or when all pre-commit waiters cancel.
	fsCtx := m.rcloneContext(initCtx, account.UseProxy)
	f, err := regInfo.NewFs(fsCtx, "gdrive_"+account.ID, cleanRoot, mapper)
	if err != nil {
		return nil, fmt.Errorf("gdrive: initialize drive fs: %w", err)
	}
	return &lazyDriveFs{sig: sig, f: f, cancel: initCancel}, nil
}

func (m *Manager) lazyDriveFs(ctx context.Context, account database.GDriveAccountSecret, rootPath, rootFolderID string) (*lazyDriveFs, error) {
	cleanRoot := strings.Trim(strings.ReplaceAll(strings.TrimSpace(rootPath), "\\", "/"), "/")
	rootFolderID = strings.TrimSpace(rootFolderID)
	if rootFolderID == "root" {
		rootFolderID = ""
	}
	cacheKey := strings.Join([]string{account.ID, rootFolderID, cleanRoot}, "|")
	secretHash := sha256.Sum256([]byte(strings.TrimSpace(account.ClientSecret)))
	// Derive cache signature solely from immutable Drive Fs configuration so routine
	// OAuth access_token refreshes (which bump account.UpdatedAt) never tear down active ListR.
	sig := strings.Join([]string{
		account.ID,
		strings.TrimSpace(account.ClientID),
		hex.EncodeToString(secretHash[:]),
		strings.TrimSpace(account.TeamDriveID),
		strconv.FormatBool(account.UseProxy),
		m.effectiveProxy(account.UseProxy),
	}, "|")

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := m.closeCtx.Err(); err != nil {
		return nil, err
	}

	flightKey := cacheKey + "|" + sig
	m.fsMu.Lock()
	if err := m.closeCtx.Err(); err != nil {
		m.fsMu.Unlock()
		return nil, err
	}
	if cached, ok := m.fsCache[cacheKey]; ok && cached.sig == sig {
		m.fsMu.Unlock()
		return cached, nil
	}
	flight := m.fsInflight[flightKey]
	if flight != nil {
		flight.waiters++
		m.fsMu.Unlock()
	} else {
		initCtx, initCancel := context.WithCancel(m.closeCtx)
		flight = &fsInitFlight{
			done:    make(chan struct{}),
			cancel:  initCancel,
			waiters: 1,
		}
		m.fsInflight[flightKey] = flight
		m.fsInitWG.Add(1)
		m.fsMu.Unlock()

		go func() {
			defer m.fsInitWG.Done()
			entry, initErr := m.buildDriveFs(initCtx, initCancel, account, cleanRoot, rootFolderID, sig)
			m.fsMu.Lock()
			if m.fsInflight[flightKey] == flight {
				delete(m.fsInflight, flightKey)
			}
			if initErr == nil && m.closeCtx.Err() == nil && initCtx.Err() == nil {
				flight.committed = true
				if prev, existed := m.fsCache[cacheKey]; existed && prev != nil && prev.cancel != nil {
					prev.cancel()
				}
				m.fsCache[cacheKey] = entry
				flight.entry = entry
			} else {
				initCancel()
				if initErr == nil {
					initErr = m.closeCtx.Err()
					if initErr == nil {
						initErr = initCtx.Err()
					}
				}
				flight.err = initErr
			}
			close(flight.done)
			m.fsMu.Unlock()
		}()
	}

	select {
	case <-ctx.Done():
		m.releaseFSInitWaiter(flightKey, flight)
		return nil, ctx.Err()
	case <-m.closeCtx.Done():
		m.releaseFSInitWaiter(flightKey, flight)
		return nil, m.closeCtx.Err()
	case <-flight.done:
		if flight.err != nil {
			return nil, flight.err
		}
		return flight.entry, nil
	}
}

func (m *Manager) releaseFSInitWaiter(flightKey string, flight *fsInitFlight) {
	m.fsMu.Lock()
	flight.waiters--
	if flight.waiters <= 0 && !flight.committed {
		if m.fsInflight[flightKey] == flight {
			delete(m.fsInflight, flightKey)
		}
		flight.cancel()
	}
	m.fsMu.Unlock()
}

// DereferenceID extracts the real target Google Drive fileId from rclone's ID string.
// For shortcuts, rclone encodes composite IDs as "actualID\tshortcutID".
func DereferenceID(rawID string) string {
	if idx := strings.IndexRune(rawID, shortcutIDSeparator); idx >= 0 {
		return strings.TrimSpace(rawID[:idx])
	}
	return strings.TrimSpace(rawID)
}

func cleanRawEntryPath(remote string) string {
	cleaned := strings.Trim(strings.ReplaceAll(remote, "\\", "/"), "/")
	if cleaned == "" || cleaned == "." {
		return ""
	}
	return cleaned
}

// NormalizeEntryPath normalizes a Google Drive remote path to forward slashes and Unicode NFC.
func NormalizeEntryPath(remote string) string {
	cleaned := cleanRawEntryPath(remote)
	if cleaned == "" {
		return ""
	}
	return norm.NFC.String(cleaned)
}

type resourceKeyer interface {
	ResourceKey() string
}

// ListRecursive lazily initializes a bare rclone/backend/drive Fs (never crypt.Fs),
// runs Features().ListR with skip_gdocs="true", extracts dereferenced fileIds,
// normalizes paths to NFC, and paces callbacks through the low-priority limiter channel.
func (m *Manager) ListRecursive(
	ctx context.Context,
	accountID, rootPath, rootFolderID string,
	onEntry func(Entry) error,
) error {
	if onEntry == nil {
		return errors.New("gdrive: nil onEntry callback")
	}
	account, err := m.store.GDriveAccountSecret(ctx, accountID)
	if err != nil {
		return err
	}
	// Ensure token is valid via single SQLite TokenStore before constructing/using drive.Fs.
	if _, err := m.tokens.ValidToken(ctx, account.ID); err != nil {
		return err
	}
	account, err = m.store.GDriveAccountSecret(ctx, accountID)
	if err != nil {
		return err
	}

	fsEntry, err := m.lazyDriveFs(ctx, account, rootPath, rootFolderID)
	if err != nil {
		return err
	}
	listR := fsEntry.f.Features().ListR
	if listR == nil {
		return errors.New("gdrive: drive backend ListR not supported")
	}
	limiter := m.LimiterFor(account.ID, account.RatePerSecond)
	fsCtx := m.rcloneContext(ctx, account.UseProxy)

	fsEntry.listMu.Lock()
	defer fsEntry.listMu.Unlock()
	return listR(fsCtx, "", func(entries fs.DirEntries) error {
		if err := limiter.WaitLow(ctx); err != nil {
			return err
		}
		for _, entry := range entries {
			if err := ctx.Err(); err != nil {
				return err
			}
			rawRelPath := cleanRawEntryPath(entry.Remote())
			if rawRelPath == "" {
				continue
			}
			relPath := norm.NFC.String(rawRelPath)
			var fileID string
			if ider, ok := entry.(fs.IDer); ok {
				fileID = DereferenceID(ider.ID())
			}
			var resourceKey string
			if rker, ok := entry.(resourceKeyer); ok {
				resourceKey = strings.TrimSpace(rker.ResourceKey())
			}
			_, isDir := entry.(fs.Directory)
			if !isDir {
				// Defensive guard against Google native docs (Size == -1) if any slip past skip_gdocs.
				if entry.Size() < 0 {
					continue
				}
				if fileID == "" {
					continue
				}
			}
			name := relPath
			if idx := strings.LastIndexByte(relPath, '/'); idx >= 0 {
				name = relPath[idx+1:]
			}
			out := Entry{
				FileID:      fileID,
				ResourceKey: resourceKey,
				RawRelPath:  rawRelPath,
				RelPath:     relPath,
				Name:        name,
				IsDir:       isDir,
				RawSize:     entry.Size(),
				ModTime:     entry.ModTime(ctx),
			}
			if err := onEntry(out); err != nil {
				return err
			}
		}
		return nil
	})
}

func isSamePersistedCredentials(account, stored database.GDriveAccountSecret) bool {
	if account.UseProxy != stored.UseProxy ||
		strings.TrimSpace(account.ClientID) != strings.TrimSpace(stored.ClientID) ||
		strings.TrimSpace(account.ClientSecret) != strings.TrimSpace(stored.ClientSecret) {
		return false
	}
	reqTokRaw := strings.TrimSpace(account.TokenJSON)
	storedTokRaw := strings.TrimSpace(stored.TokenJSON)
	if reqTokRaw == "" || reqTokRaw == storedTokRaw {
		return true
	}
	reqTok, err1 := parseTokenJSON(reqTokRaw)
	storedTok, err2 := parseTokenJSON(storedTokRaw)
	if err1 != nil || err2 != nil {
		return false
	}
	// If another goroutine just refreshed the same persisted account's access token in SQLite,
	// callers holding the pre-refresh snapshot still share the same refresh_token and an
	// expired access_token — route them through TokenStore.ValidToken singleflight too.
	return !isTokenUsable(reqTok, time.Now()) &&
		strings.TrimSpace(reqTok.RefreshToken) != "" &&
		strings.TrimSpace(reqTok.RefreshToken) == strings.TrimSpace(storedTok.RefreshToken)
}

func (m *Manager) refreshEphemeralAccessToken(ctx context.Context, account database.GDriveAccountSecret, tok *oauth2.Token) (string, error) {
	if tok == nil || strings.TrimSpace(tok.RefreshToken) == "" || strings.TrimSpace(account.ClientID) == "" {
		return "", errors.New("gdrive: cannot refresh token without refresh_token and client_id")
	}
	cfg := &oauth2.Config{
		ClientID:     strings.TrimSpace(account.ClientID),
		ClientSecret: strings.TrimSpace(account.ClientSecret),
		Scopes:       []string{DefaultScope},
		Endpoint: oauth2.Endpoint{
			AuthURL:  m.authURL,
			TokenURL: m.tokenURL,
		},
	}
	oauthCtx := context.WithValue(ctx, oauth2.HTTPClient, m.apiHTTPClient(account.UseProxy))
	refreshed, err := cfg.TokenSource(oauthCtx, &oauth2.Token{
		RefreshToken: tok.RefreshToken,
		TokenType:    tok.TokenType,
		Expiry:       time.Now().Add(-time.Minute),
	}).Token()
	if err != nil {
		return "", fmt.Errorf("gdrive: token refresh failed: %w", err)
	}
	return refreshed.AccessToken, nil
}

type testConnAuth struct {
	accessToken           string
	parsedTok             *oauth2.Token
	useStoredSingleflight bool
	refreshed             bool
}

func (m *Manager) resolveTestConnectionAuth(ctx context.Context, account database.GDriveAccountSecret) (testConnAuth, error) {
	accountID := strings.TrimSpace(account.ID)
	if accountID != "" && m.store != nil {
		if stored, gerr := m.store.GDriveAccountSecret(ctx, accountID); gerr == nil && isSamePersistedCredentials(account, stored) {
			tok, err := m.tokens.ValidToken(ctx, accountID)
			if err != nil {
				return testConnAuth{}, err
			}
			return testConnAuth{accessToken: tok.AccessToken, useStoredSingleflight: true}, nil
		}
	}
	tok, err := parseTokenJSON(account.TokenJSON)
	if err != nil {
		return testConnAuth{}, err
	}
	auth := testConnAuth{accessToken: tok.AccessToken, parsedTok: tok}
	if !isTokenUsable(tok, time.Now()) && strings.TrimSpace(tok.RefreshToken) != "" && strings.TrimSpace(account.ClientID) != "" {
		nextTok, rerr := m.refreshEphemeralAccessToken(ctx, account, tok)
		if rerr != nil {
			return testConnAuth{}, rerr
		}
		auth.accessToken = nextTok
		auth.refreshed = true
	}
	return auth, nil
}

func (m *Manager) retryTestConnectionAfter401(ctx context.Context, account database.GDriveAccountSecret, auth testConnAuth) (string, error) {
	if auth.useStoredSingleflight {
		nextTok, err := m.tokens.ForceRefresh(ctx, strings.TrimSpace(account.ID), auth.accessToken)
		if err != nil {
			return "", err
		}
		email, _, err := m.probeUserEmailStatus(ctx, nextTok.AccessToken, account.UseProxy)
		return email, err
	}
	if auth.refreshed {
		return "", errors.New("gdrive: already refreshed")
	}
	nextAccess, err := m.refreshEphemeralAccessToken(ctx, account, auth.parsedTok)
	if err != nil {
		return "", err
	}
	email, _, err := m.probeUserEmailStatus(ctx, nextAccess, account.UseProxy)
	return email, err
}

// TestConnection verifies credentials via metadata-only /about without reading any file content.
// When testing an already-persisted account without credential overrides, it reuses TokenStore.ValidToken
// singleflight refresh so concurrent refresh_token rotations never race, and retries once on HTTP 401.
func (m *Manager) TestConnection(ctx context.Context, account database.GDriveAccountSecret) (string, error) {
	auth, err := m.resolveTestConnectionAuth(ctx, account)
	if err != nil {
		return "", err
	}
	email, status, err := m.probeUserEmailStatus(ctx, auth.accessToken, account.UseProxy)
	if err != nil && status == http.StatusUnauthorized {
		if retriedEmail, rerr := m.retryTestConnectionAfter401(ctx, account, auth); rerr == nil {
			email, err = retriedEmail, nil
		}
	}
	if err != nil {
		return "", err
	}
	accountID := strings.TrimSpace(account.ID)
	if auth.useStoredSingleflight && email != "" && m.store != nil {
		if existing, gerr := m.store.GDriveAccountSecret(ctx, accountID); gerr == nil && existing.Email != email && existing.TokenJSON != "" {
			_ = m.store.UpdateGDriveAccountToken(ctx, accountID, existing.TokenJSON, email)
		}
	}
	return email, nil
}

// ListFolders lists immediate child folders under parentFolderID ("root" or Drive folder ID)
// using metadata-only Drive v3 files.list over internal/netguard.
func (m *Manager) ListFolders(ctx context.Context, accountID, parentFolderID string) (string, []FolderItem, error) {
	account, err := m.store.GDriveAccountSecret(ctx, accountID)
	if err != nil {
		return "", nil, err
	}
	parent := strings.TrimSpace(parentFolderID)
	if parent == "" {
		if strings.TrimSpace(account.TeamDriveID) != "" {
			parent = strings.TrimSpace(account.TeamDriveID)
		} else {
			parent = "root"
		}
	}
	limiter := m.LimiterFor(account.ID, account.RatePerSecond)
	var (
		folders   []FolderItem
		pageToken string
	)
	escapedParent := strings.ReplaceAll(strings.ReplaceAll(parent, `\`, `\\`), `'`, `\'`)
	q := fmt.Sprintf("'%s' in parents and trashed=false and (mimeType='%s' or mimeType='%s')", escapedParent, driveFolderMimeType, driveShortcutMimeType)

	for {
		if err := limiter.WaitHigh(ctx); err != nil {
			return parent, nil, err
		}
		values := url.Values{}
		values.Set("q", q)
		values.Set("fields", "nextPageToken,files(id,name,mimeType,resourceKey,shortcutDetails)")
		values.Set("pageSize", "200")
		values.Set("orderBy", "name")
		values.Set("supportsAllDrives", "true")
		values.Set("includeItemsFromAllDrives", "true")
		if td := strings.TrimSpace(account.TeamDriveID); td != "" {
			values.Set("driveId", td)
			values.Set("corpora", "drive")
		}
		if pageToken != "" {
			values.Set("pageToken", pageToken)
		}
		endpoint := strings.TrimRight(m.apiBaseURL, "/") + "/files?" + values.Encode()
		res, err := m.doAuthorizedGet(ctx, account.ID, endpoint, "", "", false, account.UseProxy, 8<<20, true)
		if err != nil {
			return parent, nil, err
		}
		if res.status != http.StatusOK {
			return parent, nil, fmt.Errorf("gdrive: list folders returned HTTP %d", res.status)
		}
		body := res.body
		var resp struct {
			NextPageToken string `json:"nextPageToken"`
			Files         []struct {
				ID              string `json:"id"`
				Name            string `json:"name"`
				MimeType        string `json:"mimeType"`
				ResourceKey     string `json:"resourceKey"`
				ShortcutDetails *struct {
					TargetID          string `json:"targetId"`
					TargetMimeType    string `json:"targetMimeType"`
					TargetResourceKey string `json:"targetResourceKey"`
				} `json:"shortcutDetails"`
			} `json:"files"`
		}
		if err := json.Unmarshal(body, &resp); err != nil {
			return parent, nil, fmt.Errorf("gdrive: decode folder list: %w", err)
		}
		for _, f := range resp.Files {
			targetID := strings.TrimSpace(f.ID)
			resourceKey := strings.TrimSpace(f.ResourceKey)
			if f.MimeType == driveShortcutMimeType {
				if f.ShortcutDetails == nil || f.ShortcutDetails.TargetMimeType != driveFolderMimeType {
					continue
				}
				targetID = strings.TrimSpace(f.ShortcutDetails.TargetID)
				resourceKey = strings.TrimSpace(f.ShortcutDetails.TargetResourceKey)
			}
			if targetID == "" {
				continue
			}
			folders = append(folders, FolderItem{
				ID:          targetID,
				Name:        norm.NFC.String(f.Name),
				ResourceKey: resourceKey,
			})
		}
		if resp.NextPageToken == "" {
			break
		}
		pageToken = resp.NextPageToken
	}
	return parent, folders, nil
}

// StatFileSize fetches the exact physical file size and optional resourceKey via Drive v3
// metadata endpoint (zero alt=media content read), used for rawSize <= 32 calibration.
func (m *Manager) StatFileSize(ctx context.Context, accountID, fileID, resourceKey string) (int64, string, error) {
	account, err := m.store.GDriveAccountSecret(ctx, accountID)
	if err != nil {
		return 0, "", err
	}
	fileID = DereferenceID(fileID)
	if fileID == "" {
		return 0, "", errors.New("gdrive: missing fileId")
	}
	limiter := m.LimiterFor(account.ID, account.RatePerSecond)
	if err := limiter.Wait(ctx); err != nil {
		return 0, "", err
	}
	endpoint := fmt.Sprintf("%s/files/%s?fields=id,size,resourceKey&supportsAllDrives=true",
		strings.TrimRight(m.apiBaseURL, "/"), url.PathEscape(fileID))
	rkHeader := formatResourceKeyHeader(fileID, resourceKey)
	res, err := m.doAuthorizedGet(ctx, account.ID, endpoint, "", rkHeader, false, account.UseProxy, 8<<20, true)
	if err != nil {
		return 0, "", err
	}
	if res.status != http.StatusOK {
		return 0, "", fmt.Errorf("gdrive: stat file returned HTTP %d", res.status)
	}
	body := res.body
	var meta struct {
		ID          string `json:"id"`
		Size        string `json:"size"`
		ResourceKey string `json:"resourceKey"`
	}
	if err := json.Unmarshal(body, &meta); err != nil {
		return 0, "", fmt.Errorf("gdrive: decode file stat: %w", err)
	}
	size, err := strconv.ParseInt(strings.TrimSpace(meta.Size), 10, 64)
	if err != nil || size < 0 {
		return 0, "", fmt.Errorf("gdrive: invalid file size %q", meta.Size)
	}
	rk := strings.TrimSpace(meta.ResourceKey)
	if rk == "" {
		rk = strings.TrimSpace(resourceKey)
	}
	return size, rk, nil
}

// OpenRawRangeByFileID reads an inclusive byte range [start, end] directly from Google Drive
// using fileId O(1) alt=media streaming over internal/netguard + DualChannelLimiter.
// On HTTP 401, it force-refreshes via singleflight TokenStore and retries once.
func (m *Manager) OpenRawRangeByFileID(
	ctx context.Context,
	accountID, fileID, resourceKey string,
	start, end int64,
	highPriority bool,
) ([]byte, error) {
	if start < 0 || end < start || end-start >= math.MaxInt64-1 {
		return nil, fmt.Errorf("gdrive: invalid range %d-%d", start, end)
	}
	fileID = DereferenceID(fileID)
	if fileID == "" {
		return nil, errors.New("gdrive: missing fileId")
	}
	account, err := m.store.GDriveAccountSecret(ctx, accountID)
	if err != nil {
		return nil, err
	}
	limiter := m.LimiterFor(account.ID, account.RatePerSecond)
	if highPriority && !netlimit.IsLowPriority(ctx) {
		if err := limiter.WaitHigh(ctx); err != nil {
			return nil, err
		}
	} else {
		if err := limiter.WaitLow(ctx); err != nil {
			return nil, err
		}
	}
	expected := end - start + 1
	endpoint := fmt.Sprintf("%s/files/%s?alt=media&supportsAllDrives=true",
		strings.TrimRight(m.apiBaseURL, "/"), url.PathEscape(fileID))
	rangeHeader := fmt.Sprintf("bytes=%d-%d", start, end)
	rkHeader := formatResourceKeyHeader(fileID, resourceKey)
	res, err := m.doAuthorizedGet(ctx, account.ID, endpoint, rangeHeader, rkHeader, true, account.UseProxy, expected+1, start == 0)
	if err != nil {
		return nil, err
	}
	switch res.status {
	case http.StatusOK:
		if start > 0 || int64(len(res.body)) > expected {
			return nil, ErrRangeNotSupported
		}
		if res.contentLength >= 0 && int64(len(res.body)) != res.contentLength {
			return nil, fmt.Errorf("gdrive: truncated HTTP 200 range response: got %d bytes, content-length %d", len(res.body), res.contentLength)
		}
		return res.body, nil
	case http.StatusPartialContent:
		if res.contentLength >= 0 && int64(len(res.body)) != res.contentLength {
			return nil, fmt.Errorf("gdrive: range response length %d does not match Content-Length %d", len(res.body), res.contentLength)
		}
		rangeStart, _, total, hasRange, hasTotal := parseContentRange(res.contentRange)
		if hasRange && rangeStart != start {
			return nil, fmt.Errorf("gdrive: unexpected Content-Range start %d, expected %d", rangeStart, start)
		}
		if int64(len(res.body)) > expected {
			return nil, fmt.Errorf("gdrive: range response returned %d bytes, expected %d", len(res.body), expected)
		}
		if int64(len(res.body)) < expected {
			if hasTotal && total > start && start+int64(len(res.body)) == total {
				return res.body, nil
			}
			return nil, fmt.Errorf("gdrive: truncated range response: got %d bytes, expected %d", len(res.body), expected)
		}
		return res.body, nil
	default:
		return nil, fmt.Errorf("gdrive: range fetch returned HTTP %d", res.status)
	}
}

type getResponse struct {
	body          []byte
	status        int
	contentRange  string
	contentLength int64
}

func (m *Manager) doAuthorizedGet(
	ctx context.Context,
	accountID, endpoint, rangeHeader, resourceKeyHeader string,
	isDownload, useProxy bool,
	maxBytes int64,
	allowOKBody bool,
) (getResponse, error) {
	tok, err := m.tokens.ValidToken(ctx, accountID)
	if err != nil {
		return getResponse{}, err
	}
	res, err := m.executeGet(ctx, endpoint, tok.AccessToken, rangeHeader, resourceKeyHeader, isDownload, useProxy, maxBytes, allowOKBody)
	if err != nil {
		return getResponse{}, err
	}
	if res.status == http.StatusUnauthorized {
		refreshed, rerr := m.tokens.ForceRefresh(ctx, accountID, tok.AccessToken)
		if rerr != nil {
			return res, rerr
		}
		return m.executeGet(ctx, endpoint, refreshed.AccessToken, rangeHeader, resourceKeyHeader, isDownload, useProxy, maxBytes, allowOKBody)
	}
	return res, nil
}

func (m *Manager) executeGet(
	ctx context.Context,
	endpoint, accessToken, rangeHeader, resourceKeyHeader string,
	isDownload, useProxy bool,
	maxBytes int64,
	allowOKBody bool,
) (getResponse, error) {
	reqCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return getResponse{}, err
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	if rangeHeader != "" {
		req.Header.Set("Range", rangeHeader)
		req.Header.Set("Accept-Encoding", "identity")
	}
	if resourceKeyHeader != "" {
		req.Header.Set("X-Goog-Drive-Resource-Keys", resourceKeyHeader)
	}
	client := m.apiHTTPClient(useProxy)
	if isDownload {
		client = m.downloadHTTPClient(useProxy)
	}
	resp, err := client.Do(req)
	if err != nil {
		return getResponse{}, err
	}
	defer resp.Body.Close()

	res := getResponse{
		status:        resp.StatusCode,
		contentRange:  resp.Header.Get("Content-Range"),
		contentLength: resp.ContentLength,
	}

	if isDownload {
		if resp.StatusCode != http.StatusPartialContent && resp.StatusCode != http.StatusOK {
			_, _ = io.CopyN(io.Discard, resp.Body, 4096)
			return res, nil
		}
		if resp.StatusCode == http.StatusOK {
			if !allowOKBody || (maxBytes > 0 && resp.ContentLength >= maxBytes) {
				return res, ErrRangeNotSupported
			}
		}
		idle := netguard.NewIdleTimeoutReader(resp.Body, netguard.DefaultDownloadIdleTimeout, cancel)
		defer idle.Close()
		var reader io.Reader = idle
		if maxBytes > 0 {
			reader = io.LimitReader(idle, maxBytes)
		}
		body, err := io.ReadAll(reader)
		if err != nil {
			return res, err
		}
		res.body = body
		return res, nil
	}

	limit := maxBytes
	if limit <= 0 {
		limit = 8 << 20
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit))
	if err != nil {
		return res, err
	}
	res.body = body
	return res, nil
}

// parseContentRange parses RFC 9110 "bytes start-end/total" or "bytes start-end/*" headers.
func parseContentRange(header string) (start, end, total int64, hasRange, hasTotal bool) {
	header = strings.TrimSpace(header)
	if header == "" {
		return 0, 0, 0, false, false
	}
	rest := header
	if len(rest) >= 6 && strings.EqualFold(rest[:6], "bytes ") {
		rest = strings.TrimSpace(rest[6:])
	}
	slash := strings.LastIndexByte(rest, '/')
	if slash < 0 || slash+1 >= len(rest) {
		return 0, 0, 0, false, false
	}
	rangePart := strings.TrimSpace(rest[:slash])
	totalPart := strings.TrimSpace(rest[slash+1:])
	if dash := strings.IndexByte(rangePart, '-'); dash > 0 && dash+1 < len(rangePart) {
		s, err1 := strconv.ParseInt(strings.TrimSpace(rangePart[:dash]), 10, 64)
		e, err2 := strconv.ParseInt(strings.TrimSpace(rangePart[dash+1:]), 10, 64)
		if err1 == nil && err2 == nil && s >= 0 && e >= s {
			start, end, hasRange = s, e, true
		}
	}
	if totalPart != "" && totalPart != "*" {
		if t, err := strconv.ParseInt(totalPart, 10, 64); err == nil && t > 0 {
			total, hasTotal = t, true
		}
	}
	return start, end, total, hasRange, hasTotal
}

func formatResourceKeyHeader(fileID, resourceKey string) string {
	fileID = strings.TrimSpace(fileID)
	resourceKey = strings.TrimSpace(resourceKey)
	if fileID == "" || resourceKey == "" {
		return ""
	}
	return fileID + "/" + resourceKey
}
