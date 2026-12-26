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
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
	"golang.org/x/sync/singleflight"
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
)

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

type lazyDriveFs struct {
	sig    string
	f      fs.Fs
	listMu sync.Mutex // serializes ListR on the same Fs (rclone drive.(*Fs).list mutates f.lastQuery unsafely)
}

// Manager orchestrates lazy Google Drive ListR scanning, folder browsing, OAuth flows,
// and O(1) fileId Range reads with per-account DualChannelLimiter and single TokenStore.
type Manager struct {
	store            AccountStore
	proxyURLProvider func() string

	apiBaseURL        string
	authURL           string
	tokenURL          string
	rcloneTestProxy   string
	rcloneInsecureTLS bool
	allowLoopback     bool

	tokens *TokenStore

	clientMu              sync.Mutex
	directAPIClient       *http.Client
	directDownloadClient  *http.Client
	proxiedProxySig       string
	proxiedAPIClient      *http.Client
	proxiedDownloadClient *http.Client

	limiterMu sync.Mutex
	limiters  map[string]*accountLimiterEntry

	fsMu        sync.Mutex
	fsCache     map[string]*lazyDriveFs
	fsInitGroup singleflight.Group
}

type accountLimiterEntry struct {
	rps     float64
	limiter *DualChannelLimiter
}

// NewManager creates a Manager without performing any network calls or rclone initialization.
func NewManager(store AccountStore, opts ...Option) *Manager {
	m := &Manager{
		store:      store,
		apiBaseURL: defaultDriveAPIBase,
		authURL:    defaultGoogleAuthURL,
		tokenURL:   defaultGoogleTokenURL,
		limiters:   make(map[string]*accountLimiterEntry),
		fsCache:    make(map[string]*lazyDriveFs),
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
	for k := range m.fsCache {
		if strings.HasPrefix(k, prefix) {
			delete(m.fsCache, k)
		}
	}
	m.fsMu.Unlock()
}

// Close releases idle HTTP connections on pooled netguard clients.
func (m *Manager) Close() {
	if m == nil {
		return
	}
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
	if proxy := m.effectiveProxy(useProxy); proxy != "" {
		ci.HTTPProxy = proxy
	}
	if m.rcloneInsecureTLS {
		ci.InsecureSkipVerify = true
	}
	// rclone/backend/drive.(*Fs).list writes f.lastQuery without synchronization across
	// listRRunner workers; keep Checkers=1 so ListR stays race-free and smoothly rate-limited.
	ci.Checkers = 1
	ci.LowLevelRetries = 2
	return fsCtx
}

func (m *Manager) lazyDriveFs(ctx context.Context, account database.GDriveAccountSecret, rootPath, rootFolderID string) (*lazyDriveFs, error) {
	cleanRoot := strings.Trim(strings.ReplaceAll(strings.TrimSpace(rootPath), "\\", "/"), "/")
	rootFolderID = strings.TrimSpace(rootFolderID)
	if rootFolderID == "root" {
		rootFolderID = ""
	}
	cacheKey := strings.Join([]string{account.ID, rootFolderID, cleanRoot}, "|")
	sig := strings.Join([]string{
		account.UpdatedAt,
		account.ClientID,
		account.TeamDriveID,
		strconv.FormatBool(account.UseProxy),
		m.effectiveProxy(account.UseProxy),
	}, "|")

	m.fsMu.Lock()
	if cached, ok := m.fsCache[cacheKey]; ok && cached.sig == sig {
		m.fsMu.Unlock()
		return cached, nil
	}
	m.fsMu.Unlock()

	if err := ctx.Err(); err != nil {
		return nil, err
	}

	v, err, _ := m.fsInitGroup.Do(cacheKey+"|"+sig, func() (any, error) {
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
		// Detach cancellation when constructing the cached drive.Fs because rclone's
		// oauthutil.TokenSource captures fsCtx for all future internal token refreshes;
		// ListRecursive still passes a per-scan cancelable rcloneContext to listR.
		fsCtx := m.rcloneContext(context.WithoutCancel(ctx), account.UseProxy)
		f, err := regInfo.NewFs(fsCtx, "gdrive_"+account.ID, cleanRoot, mapper)
		if err != nil {
			return nil, fmt.Errorf("gdrive: initialize drive fs: %w", err)
		}
		entry := &lazyDriveFs{sig: sig, f: f}
		m.fsMu.Lock()
		m.fsCache[cacheKey] = entry
		m.fsMu.Unlock()
		return entry, nil
	})
	if err != nil {
		return nil, err
	}
	return v.(*lazyDriveFs), nil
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

// TestConnection verifies credentials via metadata-only /about without reading any file content.
// When testing an already-persisted account without credential overrides, it reuses TokenStore.ValidToken
// singleflight refresh so concurrent refresh_token rotations never race.
func (m *Manager) TestConnection(ctx context.Context, account database.GDriveAccountSecret) (string, error) {
	accountID := strings.TrimSpace(account.ID)
	useStoredSingleflight := false
	if accountID != "" && m.store != nil {
		if stored, gerr := m.store.GDriveAccountSecret(ctx, accountID); gerr == nil {
			useStoredSingleflight = isSamePersistedCredentials(account, stored)
		}
	}

	var accessToken string
	if useStoredSingleflight {
		tok, err := m.tokens.ValidToken(ctx, accountID)
		if err != nil {
			return "", err
		}
		accessToken = tok.AccessToken
	} else {
		tok, err := parseTokenJSON(account.TokenJSON)
		if err != nil {
			return "", err
		}
		accessToken = tok.AccessToken
		if !isTokenUsable(tok, time.Now()) {
			if strings.TrimSpace(tok.RefreshToken) != "" && strings.TrimSpace(account.ClientID) != "" {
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
				refreshed, rerr := cfg.TokenSource(oauthCtx, &oauth2.Token{
					RefreshToken: tok.RefreshToken,
					TokenType:    tok.TokenType,
					Expiry:       time.Now().Add(-time.Minute),
				}).Token()
				if rerr != nil {
					return "", fmt.Errorf("gdrive: token refresh failed: %w", rerr)
				}
				accessToken = refreshed.AccessToken
			}
		}
	}
	email, err := m.ProbeUserEmail(ctx, accessToken, account.UseProxy)
	if err != nil {
		return "", err
	}
	if useStoredSingleflight && email != "" && m.store != nil {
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
	escapedParent := strings.ReplaceAll(parent, `'`, `\'`)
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
		body, status, err := m.doAuthorizedGet(ctx, account.ID, endpoint, "", "", false, account.UseProxy)
		if err != nil {
			return parent, nil, err
		}
		if status != http.StatusOK {
			return parent, nil, fmt.Errorf("gdrive: list folders returned HTTP %d", status)
		}
		var resp struct {
			NextPageToken string `json:"nextPageToken"`
			Files         []struct {
				ID              string `json:"id"`
				Name            string `json:"name"`
				MimeType        string `json:"mimeType"`
				ResourceKey     string `json:"resourceKey"`
				ShortcutDetails *struct {
					TargetID       string `json:"targetId"`
					TargetMimeType string `json:"targetMimeType"`
				} `json:"shortcutDetails"`
			} `json:"files"`
		}
		if err := json.Unmarshal(body, &resp); err != nil {
			return parent, nil, fmt.Errorf("gdrive: decode folder list: %w", err)
		}
		for _, f := range resp.Files {
			targetID := strings.TrimSpace(f.ID)
			if f.MimeType == driveShortcutMimeType {
				if f.ShortcutDetails == nil || f.ShortcutDetails.TargetMimeType != driveFolderMimeType {
					continue
				}
				targetID = strings.TrimSpace(f.ShortcutDetails.TargetID)
			}
			if targetID == "" {
				continue
			}
			folders = append(folders, FolderItem{
				ID:          targetID,
				Name:        norm.NFC.String(f.Name),
				ResourceKey: strings.TrimSpace(f.ResourceKey),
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
	body, status, err := m.doAuthorizedGet(ctx, account.ID, endpoint, "", rkHeader, false, account.UseProxy)
	if err != nil {
		return 0, "", err
	}
	if status != http.StatusOK {
		return 0, "", fmt.Errorf("gdrive: stat file returned HTTP %d", status)
	}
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
	if start < 0 || end < start {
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
	endpoint := fmt.Sprintf("%s/files/%s?alt=media&supportsAllDrives=true",
		strings.TrimRight(m.apiBaseURL, "/"), url.PathEscape(fileID))
	rangeHeader := fmt.Sprintf("bytes=%d-%d", start, end)
	rkHeader := formatResourceKeyHeader(fileID, resourceKey)
	data, status, err := m.doAuthorizedGet(ctx, account.ID, endpoint, rangeHeader, rkHeader, true, account.UseProxy)
	if err != nil {
		return nil, err
	}
	if status != http.StatusPartialContent && status != http.StatusOK {
		return nil, fmt.Errorf("gdrive: range fetch returned HTTP %d", status)
	}
	// If server ignored Range and returned 200 OK with full payload, slice to requested range.
	if status == http.StatusOK {
		if start >= int64(len(data)) {
			return nil, io.EOF
		}
		stop := end + 1
		if stop > int64(len(data)) {
			stop = int64(len(data))
		}
		return data[start:stop], nil
	}
	return data, nil
}

func (m *Manager) doAuthorizedGet(
	ctx context.Context,
	accountID, endpoint, rangeHeader, resourceKeyHeader string,
	isDownload, useProxy bool,
) ([]byte, int, error) {
	tok, err := m.tokens.ValidToken(ctx, accountID)
	if err != nil {
		return nil, 0, err
	}
	data, status, err := m.executeGet(ctx, endpoint, tok.AccessToken, rangeHeader, resourceKeyHeader, isDownload, useProxy)
	if err != nil {
		return nil, 0, err
	}
	if status == http.StatusUnauthorized {
		refreshed, rerr := m.tokens.ForceRefresh(ctx, accountID, tok.AccessToken)
		if rerr != nil {
			return nil, status, rerr
		}
		return m.executeGet(ctx, endpoint, refreshed.AccessToken, rangeHeader, resourceKeyHeader, isDownload, useProxy)
	}
	return data, status, nil
}

func (m *Manager) executeGet(
	ctx context.Context,
	endpoint, accessToken, rangeHeader, resourceKeyHeader string,
	isDownload, useProxy bool,
) ([]byte, int, error) {
	reqCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("Authorization", "Bearer "+accessToken)
	if rangeHeader != "" {
		req.Header.Set("Range", rangeHeader)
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
		return nil, 0, err
	}
	defer resp.Body.Close()

	var reader io.Reader
	if isDownload {
		idle := netguard.NewIdleTimeoutReader(resp.Body, netguard.DefaultDownloadIdleTimeout, cancel)
		defer idle.Close()
		reader = idle
	} else {
		reader = io.LimitReader(resp.Body, 8<<20)
	}
	body, err := io.ReadAll(reader)
	if err != nil {
		return nil, resp.StatusCode, err
	}
	return body, resp.StatusCode, nil
}

func formatResourceKeyHeader(fileID, resourceKey string) string {
	fileID = strings.TrimSpace(fileID)
	resourceKey = strings.TrimSpace(resourceKey)
	if fileID == "" || resourceKey == "" {
		return ""
	}
	return fileID + "/" + resourceKey
}
