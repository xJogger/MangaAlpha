package bangumi

// INVARIANT(§3.4)

import (
	"bytes"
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

	"golang.org/x/sync/semaphore"
	"golang.org/x/time/rate"

	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/diagnostics"
)

const (
	SettingTrackerEnabled        = "bangumi_tracker_enabled"
	SettingTrackerToken          = "bangumi_tracker_token"
	SettingTrackerNSFWMode       = "bangumi_tracker_nsfw_mode"
	SettingTrackerPrivateDefault = "bangumi_tracker_private_default"
	SettingTrackerUsername       = "bangumi_tracker_username"
	SettingTrackerNickname       = "bangumi_tracker_nickname"
	SettingTrackerUserID         = "bangumi_tracker_user_id"

	TrackerNSFWModeSkip    = "skip"
	TrackerNSFWModePrivate = "private"

	CollectionTypeWish    = 1 // 想读
	CollectionTypeCollect = 2 // 读过
	CollectionTypeDoing   = 3 // 在读
	CollectionTypeOnHold  = 4 // 搁置
	CollectionTypeDropped = 5 // 抛弃

	defaultTrackerDebounce = 5 * time.Second
)

var (
	ErrTrackerTokenInvalid = errors.New("Bangumi 授权已失效或过期，请重新点击 OAuth 授权或更换 Personal Access Token")
	ErrTrackerNotBound     = errors.New("请先通过 Bangumi OAuth 授权或配置有效的 Access Token")
	ErrTrackerUnboundItem  = errors.New("该作品尚未绑定 Bangumi 条目")
)

type TrackerConfigUpdate struct {
	Enabled                 *bool   `json:"enabled"`
	AccessToken             *string `json:"accessToken"`
	ClearToken              bool    `json:"clearToken"`
	NSFWMode                *string `json:"nsfwMode"`
	PrivateDefault          *bool   `json:"privateDefault"`
	CustomOAuthClientID     *string `json:"customOAuthClientId"`
	CustomOAuthClientSecret *string `json:"customOAuthClientSecret"`
	ClearCustomOAuthApp     bool    `json:"clearCustomOAuthApp"`
}

type TrackerUser struct {
	ID       int64  `json:"id"`
	Username string `json:"username"`
	Nickname string `json:"nickname"`
}

type TrackerStatus struct {
	Enabled              bool                            `json:"enabled"`
	HasToken             bool                            `json:"hasToken"`
	AuthMode             string                          `json:"authMode"`
	AutoRefresh          bool                            `json:"autoRefresh"`
	ExpiresAt            string                          `json:"expiresAt,omitempty"`
	ExpiresSoon          bool                            `json:"expiresSoon"`
	Expired              bool                            `json:"expired"`
	LastRefreshAt        string                          `json:"lastRefreshAt,omitempty"`
	LastRefreshError     string                          `json:"lastRefreshError,omitempty"`
	UsingCustomOAuthApp  bool                            `json:"usingCustomOAuthApp"`
	CustomOAuthClientID  string                          `json:"customOAuthClientId,omitempty"`
	HasCustomOAuthSecret bool                            `json:"hasCustomOAuthSecret"`
	Username             string                          `json:"username"`
	Nickname             string                          `json:"nickname"`
	NSFWMode             string                          `json:"nsfwMode"`
	PrivateDefault       bool                            `json:"privateDefault"`
	Records              []database.BangumiTrackerRecord `json:"records"`
}

type TrackerTestResult struct {
	OK        bool   `json:"ok"`
	Username  string `json:"username,omitempty"`
	Nickname  string `json:"nickname,omitempty"`
	ExpiresAt string `json:"expiresAt,omitempty"`
	LatencyMs int64  `json:"latencyMs"`
	Error     string `json:"error,omitempty"`
}

type SeriesTrackerSummary struct {
	Enabled         bool    `json:"enabled"`
	Status          string  `json:"status"`
	RemoteType      int     `json:"remoteType"`
	RemoteVolStatus int     `json:"remoteVolStatus"`
	RemoteEpStatus  int     `json:"remoteEpStatus"`
	RemotePrivate   bool    `json:"remotePrivate"`
	LastError       string  `json:"lastError,omitempty"`
	LastSyncedAt    *string `json:"lastSyncedAt,omitempty"`
}

type trackerConfig struct {
	Enabled                 bool
	Token                   string
	AuthMode                string
	RefreshToken            string
	ExpiresAt               string
	LastRefreshAt           string
	LastRefreshError        string
	OAuthRedirectURI        string
	CustomOAuthClientID     string
	CustomOAuthClientSecret string
	Username                string
	Nickname                string
	UserID                  string
	NSFWMode                string
	PrivateDefault          bool
}

func (c trackerConfig) userPathSegment() string {
	if u := strings.TrimSpace(c.Username); u != "" {
		return u
	}
	return strings.TrimSpace(c.UserID)
}

type trackerQueueItem struct {
	UserID   string
	SeriesID string
}

type trackerManager struct {
	svc     *Service
	limiter *rate.Limiter

	mu                   sync.Mutex
	globalAppMu          sync.Mutex
	userRefreshMu        sync.Mutex
	userRefreshLocks     map[string]*sync.Mutex
	cooldownMu           sync.Mutex
	oauthCooldowns       map[string]oauthRefreshCooldown
	oauthBaseURL         string
	debounce             time.Duration
	timers               map[trackerQueueItem]*time.Timer
	seriesMarkedComplete map[trackerQueueItem]bool
	syncLocks            [64]*semaphore.Weighted
	queue                chan trackerQueueItem
	done                 chan struct{}
	refreshDone          chan struct{}
	closed               bool
}

func newTrackerManager(svc *Service) *trackerManager {
	tm := &trackerManager{
		svc:                  svc,
		limiter:              rate.NewLimiter(rate.Limit(1.0), 2),
		userRefreshLocks:     make(map[string]*sync.Mutex),
		oauthCooldowns:       make(map[string]oauthRefreshCooldown),
		debounce:             defaultTrackerDebounce,
		timers:               make(map[trackerQueueItem]*time.Timer),
		seriesMarkedComplete: make(map[trackerQueueItem]bool),
		queue:                make(chan trackerQueueItem, 256),
		done:                 make(chan struct{}),
		refreshDone:          make(chan struct{}),
	}
	for i := range tm.syncLocks {
		tm.syncLocks[i] = semaphore.NewWeighted(1)
	}
	go tm.worker()
	go tm.refreshLoop()
	return tm
}

func (tm *trackerManager) userRefreshLock(userID string) *sync.Mutex {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		userID = database.PrimaryAdminUserID
	}
	tm.userRefreshMu.Lock()
	defer tm.userRefreshMu.Unlock()
	lock := tm.userRefreshLocks[userID]
	if lock == nil {
		lock = &sync.Mutex{}
		tm.userRefreshLocks[userID] = lock
	}
	return lock
}

func (tm *trackerManager) Close() {
	if tm == nil {
		return
	}
	tm.mu.Lock()
	if tm.closed {
		tm.mu.Unlock()
		return
	}
	tm.closed = true
	for k, timer := range tm.timers {
		timer.Stop()
		delete(tm.timers, k)
	}
	tm.mu.Unlock()
	if tm.done != nil {
		<-tm.done
	}
	if tm.refreshDone != nil {
		<-tm.refreshDone
	}
}

func (tm *trackerManager) SetDebounce(d time.Duration) {
	if tm == nil || d <= 0 {
		return
	}
	tm.mu.Lock()
	tm.debounce = d
	tm.mu.Unlock()
}

func (tm *trackerManager) NotifyProgress(seriesID string) {
	tm.NotifyProgressForUser(database.PrimaryAdminUserID, seriesID)
}

func newTrackerQueueItem(userID, seriesID string) trackerQueueItem {
	userID = strings.TrimSpace(userID)
	if userID == "" {
		userID = database.PrimaryAdminUserID
	}
	return trackerQueueItem{UserID: userID, SeriesID: strings.TrimSpace(seriesID)}
}

func (tm *trackerManager) NotifyProgressForUser(userID, seriesID string) {
	tm.scheduleProgress(newTrackerQueueItem(userID, seriesID), false)
}

func (tm *trackerManager) NotifySeriesMarkedCompletedForUser(userID, seriesID string) {
	tm.scheduleProgress(newTrackerQueueItem(userID, seriesID), true)
}

func (tm *trackerManager) ClearSeriesMarkedCompletedForUser(userID, seriesID string) {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	delete(tm.seriesMarkedComplete, newTrackerQueueItem(userID, seriesID))
}

func (tm *trackerManager) scheduleProgress(item trackerQueueItem, explicitSeriesComplete bool) {
	if tm == nil || item.SeriesID == "" {
		return
	}
	tm.mu.Lock()
	defer tm.mu.Unlock()
	if tm.closed {
		return
	}
	if explicitSeriesComplete {
		tm.seriesMarkedComplete[item] = true
	}
	if prev := tm.timers[item]; prev != nil {
		prev.Stop()
	}
	var timer *time.Timer
	timer = time.AfterFunc(tm.debounce, func() {
		tm.mu.Lock()
		active := !tm.closed && tm.timers[item] == timer
		if active {
			delete(tm.timers, item)
		}
		tm.mu.Unlock()
		if active {
			select {
			case tm.queue <- item:
			case <-tm.svc.ctx.Done():
			default:
			}
		}
	})
	tm.timers[item] = timer
}

func (tm *trackerManager) worker() {
	defer close(tm.done)
	for {
		select {
		case <-tm.svc.ctx.Done():
			return
		case item := <-tm.queue:
			baseCtx := tm.svc.ctx
			if item.UserID != database.PrimaryAdminUserID {
				baseCtx = database.WithUserID(baseCtx, item.UserID)
			}
			syncCtx, cancel := context.WithTimeout(baseCtx, 25*time.Second)
			_, _ = tm.SyncSeries(syncCtx, item.SeriesID, false)
			cancel()
		}
	}
}

func normalizeTrackerNSFWMode(raw string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "", TrackerNSFWModeSkip:
		return TrackerNSFWModeSkip, nil
	case TrackerNSFWModePrivate:
		return TrackerNSFWModePrivate, nil
	default:
		return "", fmt.Errorf("invalid nsfwMode %q (use skip or private)", raw)
	}
}

func (tm *trackerManager) loadConfig(ctx context.Context) trackerConfig {
	cfg, _ := tm.loadConfigForOwner(ctx)
	return cfg
}

func (tm *trackerManager) loadConfigForOwner(ctx context.Context) (trackerConfig, error) {
	s := tm.svc.store
	if s == nil {
		return trackerConfig{NSFWMode: TrackerNSFWModeSkip}, nil
	}
	userID := database.UserIDFromContext(ctx)
	row, loadErr := s.UserBangumiTrackerConfig(ctx, userID)
	customClientID, _ := s.GetSetting(ctx, SettingTrackerOAuthClientID)
	customClientSecret, _ := s.GetSetting(ctx, SettingTrackerOAuthClientSecret)

	nsfwMode, err := normalizeTrackerNSFWMode(row.NSFWMode)
	if err != nil {
		nsfwMode = TrackerNSFWModeSkip
	}
	token := strings.TrimSpace(row.AccessToken)
	authMode := strings.ToLower(strings.TrimSpace(row.AuthMode))
	if token != "" && authMode == "" {
		authMode = TrackerAuthModePAT
	}
	return trackerConfig{
		Enabled:                 row.Enabled,
		Token:                   token,
		AuthMode:                authMode,
		RefreshToken:            strings.TrimSpace(row.RefreshToken),
		ExpiresAt:               strings.TrimSpace(row.ExpiresAt),
		LastRefreshAt:           strings.TrimSpace(row.LastRefreshAt),
		LastRefreshError:        strings.TrimSpace(row.LastRefreshError),
		OAuthRedirectURI:        strings.TrimSpace(row.OAuthRedirectURI),
		CustomOAuthClientID:     strings.TrimSpace(customClientID),
		CustomOAuthClientSecret: strings.TrimSpace(customClientSecret),
		Username:                strings.TrimSpace(row.BgmUsername),
		Nickname:                strings.TrimSpace(row.BgmNickname),
		UserID:                  strings.TrimSpace(row.BgmUserID),
		NSFWMode:                nsfwMode,
		PrivateDefault:          row.PrivateDefault,
	}, loadErr
}

// catalogToken selects credentials for read-only Bangumi requests. The owner
// context is confined to tracker storage and OAuth refresh.
func (tm *trackerManager) catalogToken(ctx context.Context) string {
	ownerCtx := ctx
	cfg, err := tm.loadConfigForOwner(ownerCtx)
	if err != nil {
		return ""
	}
	if cfg.Token == "" && cfg.RefreshToken == "" && database.UserIDFromContext(ctx) != database.PrimaryAdminUserID {
		ownerCtx = database.WithUserID(ctx, database.PrimaryAdminUserID)
		cfg, err = tm.loadConfigForOwner(ownerCtx)
		if err != nil {
			return ""
		}
	}
	if updated, err := tm.ensureFreshOAuthToken(ownerCtx, cfg); err == nil {
		return updated.Token
	}
	// A failed proactive refresh can leave a still-valid access token.
	if exp, err := time.Parse(time.RFC3339, cfg.ExpiresAt); err == nil && tm.svc.now().Before(exp) {
		return cfg.Token
	}
	return ""
}

func (tm *trackerManager) saveUserConfig(ctx context.Context, cfg trackerConfig) error {
	if tm.svc.store == nil {
		return nil
	}
	return tm.svc.store.SaveUserBangumiTrackerConfig(ctx, database.UserBangumiTracker{
		UserID:           database.UserIDFromContext(ctx),
		Enabled:          cfg.Enabled,
		AuthMode:         cfg.AuthMode,
		AccessToken:      cfg.Token,
		RefreshToken:     cfg.RefreshToken,
		ExpiresAt:        cfg.ExpiresAt,
		LastRefreshAt:    cfg.LastRefreshAt,
		LastRefreshError: cfg.LastRefreshError,
		OAuthRedirectURI: cfg.OAuthRedirectURI,
		BgmUserID:        cfg.UserID,
		BgmUsername:      cfg.Username,
		BgmNickname:      cfg.Nickname,
		NSFWMode:         cfg.NSFWMode,
		PrivateDefault:   cfg.PrivateDefault,
	})
}

func (tm *trackerManager) Status(ctx context.Context, recordLimit int) (TrackerStatus, error) {
	cfg := tm.loadConfig(ctx)
	records, err := tm.svc.store.ListBangumiTrackerRecords(ctx, recordLimit)
	if err != nil {
		return TrackerStatus{}, err
	}
	now := tm.svc.now().UTC()
	expired := false
	expiresSoon := false
	if cfg.Token != "" && cfg.ExpiresAt != "" {
		if exp, pErr := time.Parse(time.RFC3339, cfg.ExpiresAt); pErr == nil {
			rem := exp.Sub(now)
			if rem <= 0 {
				expired = true
			} else if cfg.AuthMode == TrackerAuthModePAT && rem <= patWarnSoonWindow {
				expiresSoon = true
			} else if cfg.AuthMode == TrackerAuthModeOAuth && rem <= oauthSyncRefreshWindow {
				expiresSoon = true
			}
		}
	}
	_, _, usingCustom := tm.effectiveOAuthApp(cfg)
	return TrackerStatus{
		Enabled:              cfg.Enabled && cfg.Token != "",
		HasToken:             cfg.Token != "",
		AuthMode:             cfg.AuthMode,
		AutoRefresh:          cfg.AuthMode == TrackerAuthModeOAuth && cfg.RefreshToken != "",
		ExpiresAt:            cfg.ExpiresAt,
		ExpiresSoon:          expiresSoon,
		Expired:              expired,
		LastRefreshAt:        cfg.LastRefreshAt,
		LastRefreshError:     cfg.LastRefreshError,
		UsingCustomOAuthApp:  usingCustom,
		CustomOAuthClientID:  cfg.CustomOAuthClientID,
		HasCustomOAuthSecret: cfg.CustomOAuthClientSecret != "",
		Username:             cfg.Username,
		Nickname:             cfg.Nickname,
		NSFWMode:             cfg.NSFWMode,
		PrivateDefault:       cfg.PrivateDefault,
		Records:              records,
	}, nil
}

func (tm *trackerManager) SeriesSummary(ctx context.Context, subjectID int64) *SeriesTrackerSummary {
	if tm == nil || subjectID <= 0 {
		return nil
	}
	cfg := tm.loadConfig(ctx)
	rec, found, err := tm.svc.store.BangumiTrackerRecordBySubject(ctx, subjectID)
	if err != nil {
		return nil
	}
	enabled := cfg.Enabled && cfg.Token != ""
	if !enabled && !found {
		return nil
	}
	if !found {
		return &SeriesTrackerSummary{
			Enabled: enabled,
			Status:  "idle",
		}
	}
	return &SeriesTrackerSummary{
		Enabled:         enabled,
		Status:          rec.Status,
		RemoteType:      rec.RemoteType,
		RemoteVolStatus: rec.RemoteVolStatus,
		RemoteEpStatus:  rec.RemoteEpStatus,
		RemotePrivate:   rec.RemotePrivate,
		LastError:       rec.LastError,
		LastSyncedAt:    rec.LastSyncedAt,
	}
}

func (tm *trackerManager) UpdateConfig(ctx context.Context, upd TrackerConfigUpdate) (TrackerStatus, error) {
	var normalizedNSFWMode string
	if upd.NSFWMode != nil {
		var err error
		normalizedNSFWMode, err = normalizeTrackerNSFWMode(*upd.NSFWMode)
		if err != nil {
			return TrackerStatus{}, err
		}
	}

	// Perform external network verification outside any lock so one user's token
	// verification never stalls other users' tracker or OAuth operations.
	var verifiedToken string
	var verifiedUser TrackerUser
	var verifiedExpiresAt string
	if !upd.ClearToken && upd.AccessToken != nil {
		if tok := strings.TrimSpace(*upd.AccessToken); tok != "" {
			user, err := tm.VerifyToken(ctx, tok)
			if err != nil {
				return TrackerStatus{}, err
			}
			expiresAt := ""
			if ts, ok := tm.QueryTokenStatus(ctx, tok); ok {
				expiresAt = ts.UTC().Format(time.RFC3339)
			}
			verifiedToken = tok
			verifiedUser = user
			verifiedExpiresAt = expiresAt
		}
	}

	userID := database.UserIDFromContext(ctx)
	userLock := tm.userRefreshLock(userID)
	userLock.Lock()
	defer userLock.Unlock()

	cfg := tm.loadConfig(ctx)
	previousToken, previousRefreshToken := cfg.Token, cfg.RefreshToken
	scope, hasScope := database.UserScopeFromContext(ctx)
	canEditGlobalApp := !hasScope || scope.IsAdmin

	if upd.NSFWMode != nil {
		cfg.NSFWMode = normalizedNSFWMode
	}
	if upd.PrivateDefault != nil {
		cfg.PrivateDefault = *upd.PrivateDefault
	}

	if canEditGlobalApp && (upd.ClearCustomOAuthApp || upd.CustomOAuthClientID != nil || upd.CustomOAuthClientSecret != nil) {
		tm.globalAppMu.Lock()
		if upd.ClearCustomOAuthApp {
			for _, k := range []string{SettingTrackerOAuthClientID, SettingTrackerOAuthClientSecret} {
				if err := tm.svc.store.SetSetting(ctx, k, ""); err != nil {
					tm.globalAppMu.Unlock()
					return TrackerStatus{}, err
				}
			}
			cfg.CustomOAuthClientID = ""
			cfg.CustomOAuthClientSecret = ""
			tm.clearAllOAuthCooldowns()
		} else {
			nextID := cfg.CustomOAuthClientID
			nextSecret := cfg.CustomOAuthClientSecret
			if upd.CustomOAuthClientID != nil {
				nextID = strings.TrimSpace(*upd.CustomOAuthClientID)
			}
			if upd.CustomOAuthClientSecret != nil {
				if s := strings.TrimSpace(*upd.CustomOAuthClientSecret); s != "" {
					nextSecret = s
				}
			}
			if nextID == "" && nextSecret == "" {
				_ = tm.svc.store.SetSetting(ctx, SettingTrackerOAuthClientID, "")
				_ = tm.svc.store.SetSetting(ctx, SettingTrackerOAuthClientSecret, "")
				cfg.CustomOAuthClientID = ""
				cfg.CustomOAuthClientSecret = ""
				tm.clearAllOAuthCooldowns()
			} else {
				if nextID == "" || nextSecret == "" {
					tm.globalAppMu.Unlock()
					return TrackerStatus{}, errors.New("自定义 Bangumi OAuth 应用需同时填写 App ID 和 App Secret")
				}
				if err := tm.svc.store.SetSetting(ctx, SettingTrackerOAuthClientID, nextID); err != nil {
					tm.globalAppMu.Unlock()
					return TrackerStatus{}, err
				}
				if err := tm.svc.store.SetSetting(ctx, SettingTrackerOAuthClientSecret, nextSecret); err != nil {
					tm.globalAppMu.Unlock()
					return TrackerStatus{}, err
				}
				cfg.CustomOAuthClientID = nextID
				cfg.CustomOAuthClientSecret = nextSecret
				tm.clearAllOAuthCooldowns()
			}
		}
		tm.globalAppMu.Unlock()
	}

	if upd.ClearToken {
		cfg.Token = ""
		cfg.AuthMode = ""
		cfg.RefreshToken = ""
		cfg.ExpiresAt = ""
		cfg.LastRefreshAt = ""
		cfg.LastRefreshError = ""
		cfg.OAuthRedirectURI = ""
		cfg.Username = ""
		cfg.Nickname = ""
		cfg.UserID = ""
		cfg.Enabled = false
		if err := tm.saveUserConfig(ctx, cfg); err != nil {
			return TrackerStatus{}, err
		}
		tm.clearOAuthCooldown(userID)
		if previousToken != "" || previousRefreshToken != "" {
			tm.svc.invalidateUserCoverFailures(userID)
		}
		return tm.Status(ctx, 30)
	}

	if verifiedToken != "" {
		cfg.Token = verifiedToken
		cfg.AuthMode = TrackerAuthModePAT
		cfg.RefreshToken = ""
		cfg.OAuthRedirectURI = ""
		cfg.ExpiresAt = verifiedExpiresAt
		cfg.LastRefreshAt = ""
		cfg.LastRefreshError = ""
		cfg.Username = verifiedUser.Username
		cfg.Nickname = verifiedUser.Nickname
		cfg.UserID = strconv.FormatInt(verifiedUser.ID, 10)
		tm.clearOAuthCooldown(userID)
	}

	if upd.Enabled != nil {
		if *upd.Enabled && cfg.Token == "" {
			return TrackerStatus{}, ErrTrackerNotBound
		}
		cfg.Enabled = *upd.Enabled
	}

	if err := tm.saveUserConfig(ctx, cfg); err != nil {
		return TrackerStatus{}, err
	}
	if verifiedToken != "" ||
		previousToken != cfg.Token || previousRefreshToken != cfg.RefreshToken {
		tm.svc.invalidateUserCoverFailures(userID)
	}
	return tm.Status(ctx, 30)
}

// mergeSavedUserProfile persists Bangumi user profile fields under userRefreshLock
// after reloading the latest stored config so concurrent OAuth token rotations are never overwritten.
func (tm *trackerManager) mergeSavedUserProfile(ctx context.Context, verifiedToken string, user TrackerUser, expiresAt string) (trackerConfig, string) {
	userID := database.UserIDFromContext(ctx)
	userLock := tm.userRefreshLock(userID)
	userLock.Lock()
	defer userLock.Unlock()

	latest := tm.loadConfig(ctx)
	if latest.Token != "" {
		latest.Username = user.Username
		latest.Nickname = user.Nickname
		latest.UserID = strconv.FormatInt(user.ID, 10)
		if expiresAt != "" && latest.Token == verifiedToken {
			latest.ExpiresAt = expiresAt
		}
		_ = tm.saveUserConfig(ctx, latest)
	}
	userKey := latest.userPathSegment()
	if userKey == "" {
		fallback := trackerConfig{
			Username: user.Username,
			Nickname: user.Nickname,
			UserID:   strconv.FormatInt(user.ID, 10),
		}
		userKey = fallback.userPathSegment()
	}
	return latest, userKey
}

func (tm *trackerManager) TestToken(ctx context.Context, candidateToken *string) TrackerTestResult {
	testingSaved := candidateToken == nil || strings.TrimSpace(*candidateToken) == ""
	tok := ""
	if !testingSaved {
		tok = strings.TrimSpace(*candidateToken)
	} else {
		savedCfg := tm.loadConfig(ctx)
		if savedCfg.AuthMode == TrackerAuthModeOAuth && savedCfg.RefreshToken != "" {
			savedCfg, _ = tm.ensureFreshOAuthToken(ctx, savedCfg)
		}
		tok = savedCfg.Token
	}
	if tok == "" {
		return TrackerTestResult{OK: false, Error: ErrTrackerNotBound.Error()}
	}
	start := time.Now()
	user, err := tm.VerifyToken(ctx, tok)
	latency := time.Since(start).Milliseconds()
	if err != nil {
		return TrackerTestResult{OK: false, LatencyMs: latency, Error: err.Error()}
	}
	expiresAt := ""
	if ts, ok := tm.QueryTokenStatus(ctx, tok); ok {
		expiresAt = ts.UTC().Format(time.RFC3339)
	}
	if testingSaved {
		_, _ = tm.mergeSavedUserProfile(ctx, tok, user, expiresAt)
	}
	return TrackerTestResult{
		OK:        true,
		Username:  user.Username,
		Nickname:  user.Nickname,
		ExpiresAt: expiresAt,
		LatencyMs: latency,
	}
}

func (tm *trackerManager) VerifyToken(ctx context.Context, token string) (TrackerUser, error) {
	token = strings.TrimSpace(token)
	if token == "" {
		return TrackerUser{}, ErrTrackerNotBound
	}
	endpoint := strings.TrimRight(tm.svc.live.baseURL, "/") + "/v0/me"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return TrackerUser{}, err
	}
	setBangumiBearer(req, token)
	req.Header.Set("User-Agent", archiveUserAgent)
	req.Header.Set("Accept", "application/json")

	client, proxyRaw := tm.svc.live.httpClient()
	resp, err := client.Do(req)
	if err != nil {
		return TrackerUser{}, errors.New(SanitizeProxyError(err, proxyRaw))
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return TrackerUser{}, ErrTrackerTokenInvalid
	}
	if resp.StatusCode != http.StatusOK {
		return TrackerUser{}, fmt.Errorf("Bangumi /v0/me returned HTTP %d", resp.StatusCode)
	}
	var user TrackerUser
	if err := json.Unmarshal(body, &user); err != nil {
		return TrackerUser{}, fmt.Errorf("parse Bangumi user profile: %w", err)
	}
	if user.ID <= 0 && strings.TrimSpace(user.Username) == "" {
		return TrackerUser{}, ErrTrackerTokenInvalid
	}
	return user, nil
}

type remoteCollectionState struct {
	Type      int  `json:"type"`
	VolStatus int  `json:"vol_status"`
	EpStatus  int  `json:"ep_status"`
	Private   bool `json:"private"`
}

// SyncSeries pushes monotonic reading progress for a single series to Bangumi.
// When manualRetry is false, automatic sync requires tracker to be enabled and skips no-op pushes.
func (tm *trackerManager) SyncSeries(ctx context.Context, seriesID string, manualRetry bool) (database.BangumiTrackerRecord, error) {
	store := tm.svc.store
	if store == nil {
		return database.BangumiTrackerRecord{}, nil
	}
	userID := database.UserIDFromContext(ctx)
	if user, err := store.UserByID(ctx, userID); err == nil {
		if !user.Enabled {
			return database.BangumiTrackerRecord{}, nil
		}
		ctx = database.WithUserScope(ctx, user.Scope())
	} else if hasAdmin, err := store.HasAdmin(ctx); err != nil || hasAdmin || userID != database.PrimaryAdminUserID {
		return database.BangumiTrackerRecord{}, nil
	}

	cfg := tm.loadConfig(ctx)
	if !manualRetry && (!cfg.Enabled || cfg.Token == "") {
		return database.BangumiTrackerRecord{}, nil
	}
	if cfg.Token == "" {
		return database.BangumiTrackerRecord{}, ErrTrackerNotBound
	}
	snap, ok, err := store.BangumiTrackerSeriesSnapshot(ctx, seriesID)
	if err != nil || !ok {
		return database.BangumiTrackerRecord{}, err
	}
	if snap.CompletedCount <= 0 {
		existing, _, err := store.BangumiTrackerRecordBySubject(ctx, snap.BgmSubjectID)
		return existing, err
	}
	if snap.BgmSubjectID <= 0 {
		if manualRetry {
			return database.BangumiTrackerRecord{}, ErrTrackerUnboundItem
		}
		return database.BangumiTrackerRecord{}, nil
	}

	// Serialize the remote read and write for a subject across background and manual syncs.
	lock := tm.syncLocks[snap.BgmSubjectID%int64(len(tm.syncLocks))]
	if err := lock.Acquire(ctx, 1); err != nil {
		return database.BangumiTrackerRecord{}, err
	}
	defer lock.Release(1)
	existingRec, hasExisting, err := store.BangumiTrackerRecordBySubject(ctx, snap.BgmSubjectID)
	if err != nil {
		return database.BangumiTrackerRecord{}, err
	}
	tm.mu.Lock()
	explicitSeriesComplete := tm.seriesMarkedComplete[newTrackerQueueItem(userID, snap.SeriesID)]
	tm.mu.Unlock()
	desiredType, desiredVol, desiredEp := desiredTrackerProgress(snap, explicitSeriesComplete)
	nowStr := tm.svc.now().UTC().Format(time.RFC3339)

	wantPrivate := cfg.PrivateDefault
	if snap.IsNSFW {
		if cfg.NSFWMode == TrackerNSFWModeSkip {
			rec := existingRec
			rec.BgmSubjectID, rec.SeriesID, rec.SeriesTitle = snap.BgmSubjectID, snap.SeriesID, snap.SeriesTitle
			rec.Status = "skipped"
			rec.LastLocalVol, rec.LastLocalEp = desiredVol, desiredEp
			rec.LastError = "NSFW 作品已按设置跳过同步"
			rec.UpdatedAt = nowStr
			return rec, store.UpsertBangumiTrackerRecord(ctx, rec)
		}
		wantPrivate = true
	}

	if !manualRetry && hasExisting && existingRec.Status == "synced" {
		volNoop := desiredVol <= existingRec.RemoteVolStatus
		typeNoop := desiredType == existingRec.RemoteType ||
			existingRec.RemoteType == CollectionTypeCollect ||
			existingRec.RemoteType == CollectionTypeOnHold ||
			existingRec.RemoteType == CollectionTypeDropped
		if volNoop && desiredEp <= existingRec.RemoteEpStatus && typeNoop {
			return existingRec, nil
		}
	}

	// Proactive OAuth refresh if expiring within 24h.
	refreshedOnce := false
	if cfg.AuthMode == TrackerAuthModeOAuth && cfg.RefreshToken != "" {
		if nextCfg, rErr := tm.ensureFreshOAuthToken(ctx, cfg); rErr == nil {
			if nextCfg.Token != cfg.Token {
				refreshedOnce = true
			}
			cfg = nextCfg
		}
	}
	tryRefreshAfter401 := func() bool {
		if refreshedOnce || cfg.AuthMode != TrackerAuthModeOAuth || cfg.RefreshToken == "" {
			return false
		}
		refreshedOnce = true
		if _, rErr := tm.RefreshOAuthToken(ctx, true); rErr != nil {
			return false
		}
		cfg = tm.loadConfig(ctx)
		return cfg.Token != ""
	}

	// Ensure userPathSegment is available (backfill via /v0/me if missing).
	userKey := cfg.userPathSegment()
	if userKey == "" {
		user, uErr := tm.VerifyToken(ctx, cfg.Token)
		if errors.Is(uErr, ErrTrackerTokenInvalid) && tryRefreshAfter401() {
			user, uErr = tm.VerifyToken(ctx, cfg.Token)
		}
		if uErr != nil {
			return tm.saveFailure(ctx, snap, desiredVol, desiredEp, existingRec, nowStr, uErr)
		}
		cfg, userKey = tm.mergeSavedUserProfile(ctx, cfg.Token, user, "")
	}

	if err := tm.limiter.Wait(ctx); err != nil {
		return database.BangumiTrackerRecord{}, err
	}

	remote, exists, err := tm.fetchRemoteCollection(ctx, cfg.Token, userKey, snap.BgmSubjectID)
	if errors.Is(err, ErrTrackerTokenInvalid) && tryRefreshAfter401() {
		remote, exists, err = tm.fetchRemoteCollection(ctx, cfg.Token, userKey, snap.BgmSubjectID)
	}
	if err != nil {
		return tm.saveFailure(ctx, snap, desiredVol, desiredEp, existingRec, nowStr, err)
	}

	finalType := desiredType
	finalVol, finalEp := desiredVol, desiredEp
	finalPrivate := wantPrivate

	if !exists {
		payload := map[string]any{
			"type":    desiredType,
			"private": wantPrivate,
		}
		if desiredVol > 0 {
			payload["vol_status"] = desiredVol
		}
		if desiredEp > 0 {
			payload["ep_status"] = desiredEp
		}
		err = tm.pushCollection(ctx, http.MethodPost, cfg.Token, snap.BgmSubjectID, payload)
		if errors.Is(err, ErrTrackerTokenInvalid) && tryRefreshAfter401() {
			err = tm.pushCollection(ctx, http.MethodPost, cfg.Token, snap.BgmSubjectID, payload)
		}
		if err != nil {
			return tm.saveFailure(ctx, snap, desiredVol, desiredEp, existingRec, nowStr, err)
		}
	} else {
		finalType = remote.Type
		finalPrivate = remote.Private

		patch := map[string]any{}
		// Only promote 想读 -> 在读/读过, or 在读 -> 读过; never downgrade 读过/搁置/抛弃.
		if remote.Type == CollectionTypeWish {
			patch["type"] = desiredType
			finalType = desiredType
		} else if remote.Type == CollectionTypeDoing && desiredType == CollectionTypeCollect {
			patch["type"] = CollectionTypeCollect
			finalType = CollectionTypeCollect
		}
		volAdvanced := desiredVol > remote.VolStatus
		epAdvanced := desiredEp > remote.EpStatus
		finalVol, finalEp = max(desiredVol, remote.VolStatus), max(desiredEp, remote.EpStatus)
		if volAdvanced || epAdvanced {
			// Include both sides of mixed progress so Bangumi's timeline retains both counters.
			mixed := finalVol > 0 && finalEp > 0
			if volAdvanced || mixed {
				patch["vol_status"] = finalVol
			}
			if epAdvanced || mixed {
				patch["ep_status"] = finalEp
			}
		}
		if len(patch) > 0 {
			err = tm.pushCollection(ctx, http.MethodPatch, cfg.Token, snap.BgmSubjectID, patch)
			if errors.Is(err, ErrTrackerTokenInvalid) && tryRefreshAfter401() {
				err = tm.pushCollection(ctx, http.MethodPatch, cfg.Token, snap.BgmSubjectID, patch)
			}
			if err != nil {
				return tm.saveFailure(ctx, snap, desiredVol, desiredEp, existingRec, nowStr, err)
			}
		}
	}

	syncedAt := nowStr
	rec := database.BangumiTrackerRecord{
		BgmSubjectID:    snap.BgmSubjectID,
		SeriesID:        snap.SeriesID,
		SeriesTitle:     snap.SeriesTitle,
		Status:          "synced",
		RemoteType:      finalType,
		RemoteVolStatus: finalVol,
		RemoteEpStatus:  finalEp,
		RemotePrivate:   finalPrivate,
		LastLocalVol:    desiredVol,
		LastLocalEp:     desiredEp,
		LastError:       "",
		LastSyncedAt:    &syncedAt,
		UpdatedAt:       nowStr,
	}
	if err := store.UpsertBangumiTrackerRecord(ctx, rec); err != nil {
		return rec, err
	}
	diagnostics.Default().RecordVerbose(diagnostics.Event{
		Level:     diagnostics.LevelInfo,
		Component: "bangumi",
		Stage:     "tracker",
		Action:    "synced",
		Detail:    fmt.Sprintf("synced subject #%d (type=%d vol=%d ep=%d)", snap.BgmSubjectID, finalType, finalVol, finalEp),
	})
	return rec, nil
}

func (tm *trackerManager) saveFailure(
	ctx context.Context,
	snap database.BangumiTrackerSeriesSnapshot,
	desiredVol, desiredEp int,
	prev database.BangumiTrackerRecord,
	nowStr string,
	syncErr error,
) (database.BangumiTrackerRecord, error) {
	_, proxyRaw := tm.svc.live.httpClient()
	cleanErr := SanitizeProxyError(syncErr, proxyRaw)
	rec := database.BangumiTrackerRecord{
		BgmSubjectID:    snap.BgmSubjectID,
		SeriesID:        snap.SeriesID,
		SeriesTitle:     snap.SeriesTitle,
		Status:          "failed",
		RemoteType:      prev.RemoteType,
		RemoteVolStatus: prev.RemoteVolStatus,
		RemoteEpStatus:  prev.RemoteEpStatus,
		RemotePrivate:   prev.RemotePrivate,
		LastLocalVol:    desiredVol,
		LastLocalEp:     desiredEp,
		LastError:       cleanErr,
		LastSyncedAt:    prev.LastSyncedAt,
		UpdatedAt:       nowStr,
	}
	_ = tm.svc.store.UpsertBangumiTrackerRecord(ctx, rec)
	diagnostics.Default().Record(diagnostics.Event{
		Level:     diagnostics.LevelWarn,
		Component: "bangumi",
		Stage:     "tracker",
		Action:    "sync_failed",
		Code:      diagnostics.ClassifyError(syncErr),
		Detail:    cleanErr,
	})
	return rec, errors.New(cleanErr)
}

func (tm *trackerManager) fetchRemoteCollection(
	ctx context.Context,
	token, userKey string,
	subjectID int64,
) (remoteCollectionState, bool, error) {
	endpoint := fmt.Sprintf("%s/v0/users/%s/collections/%d",
		strings.TrimRight(tm.svc.live.baseURL, "/"),
		url.PathEscape(userKey),
		subjectID,
	)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return remoteCollectionState{}, false, err
	}
	setBangumiBearer(req, token)
	req.Header.Set("User-Agent", archiveUserAgent)
	req.Header.Set("Accept", "application/json")

	client, proxyRaw := tm.svc.live.httpClient()
	resp, err := client.Do(req)
	if err != nil {
		return remoteCollectionState{}, false, errors.New(SanitizeProxyError(err, proxyRaw))
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	if resp.StatusCode == http.StatusNotFound {
		return remoteCollectionState{}, false, nil
	}
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return remoteCollectionState{}, false, ErrTrackerTokenInvalid
	}
	if resp.StatusCode != http.StatusOK {
		return remoteCollectionState{}, false, fmt.Errorf("Bangumi collection GET returned HTTP %d", resp.StatusCode)
	}
	var state remoteCollectionState
	if err := json.Unmarshal(body, &state); err != nil {
		return remoteCollectionState{}, false, fmt.Errorf("parse Bangumi collection: %w", err)
	}
	return state, true, nil
}

func (tm *trackerManager) pushCollection(
	ctx context.Context,
	method, token string,
	subjectID int64,
	payload map[string]any,
) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	endpoint := fmt.Sprintf("%s/v0/users/-/collections/%d",
		strings.TrimRight(tm.svc.live.baseURL, "/"),
		subjectID,
	)
	req, err := http.NewRequestWithContext(ctx, method, endpoint, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	setBangumiBearer(req, token)
	req.Header.Set("User-Agent", archiveUserAgent)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	client, proxyRaw := tm.svc.live.httpClient()
	resp, err := client.Do(req)
	if err != nil {
		return errors.New(SanitizeProxyError(err, proxyRaw))
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return ErrTrackerTokenInvalid
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("Bangumi collection %s returned HTTP %d", method, resp.StatusCode)
	}
	return nil
}
