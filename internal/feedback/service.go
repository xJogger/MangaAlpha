package feedback

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/xJogger/fake-komga-115/internal/buildinfo"
	"github.com/xJogger/fake-komga-115/internal/diagnostics"
	"github.com/xJogger/fake-komga-115/internal/upgrade"
	"golang.org/x/sync/singleflight"
)

const (
	// SettingKeyFeedbackCode uses the *_secret suffix so database.Store.Settings()
	// automatically excludes it from generic admin settings exports.
	SettingKeyFeedbackCode = "feedback_code_secret"

	// SettingKeyAutoTelemetry persists the admin's tri-state preference for automated
	// sanitized telemetry uploads: "" (follow server default), "1" (enabled), or "0" (disabled).
	SettingKeyAutoTelemetry = "feedback_auto_telemetry"

	// SettingKeyLastDailyTelemetryAt stores the UTC RFC3339 timestamp of the last
	// successful daily telemetry upload to prevent duplicate uploads across restarts.
	SettingKeyLastDailyTelemetryAt = "feedback_last_daily_telemetry_at"

	// DefaultPortalURL is the official web portal for claiming feedback codes and viewing history.
	DefaultPortalURL = "https://malpha.cc/feedback"

	defaultStatusCacheTTL        = 15 * time.Second
	defaultNegativeCacheTTL      = 60 * time.Second
	defaultStatusTimeout         = 5 * time.Second
	defaultDailyCheckInterval    = 1 * time.Hour
	defaultSlowUpgradeThreshold  = 60 * time.Second
	defaultTelemetryUploadWindow = 20 * time.Second
	maxRecentSummaries           = 5
	minDescriptionRunes          = 10
	maxDescriptionRunes          = 4000
	maxTitleRunes                = 200
)

var (
	// ErrNotBound indicates an operation requires a bound feedback code.
	ErrNotBound = errors.New("尚未绑定官方反馈码")
	// ErrValidation indicates invalid user-supplied feedback fields.
	ErrValidation = errors.New("反馈内容校验未通过")
)

// Category enumerates allowed feedback categories matching the Worker contract.
type Category string

const (
	CategoryBug      Category = "bug"
	CategoryEink     Category = "eink"
	CategoryMetadata Category = "metadata"
	CategoryPerf     Category = "perf"
	CategoryOther    Category = "other"
)

// Store persists the admin's canonical feedback code.
// Plaintext codes stay in Go memory / DB only and must NEVER be serialized to JSON DTOs. INVARIANT(§5.6)
type Store interface {
	LoadFeedbackCode(ctx context.Context) (string, error)
	SaveFeedbackCode(ctx context.Context, canonicalCode string) error
	DeleteFeedbackCode(ctx context.Context) error
}

// TelemetryStore persists the local tri-state automated telemetry preference and
// last daily upload timestamp alongside the feedback code.
type TelemetryStore interface {
	LoadAutoTelemetryPreference(ctx context.Context) (string, error)
	SaveAutoTelemetryPreference(ctx context.Context, pref string) error
	LoadLastDailyTelemetryAt(ctx context.Context) (string, error)
	SaveLastDailyTelemetryAt(ctx context.Context, isoTime string) error
}

// SettingReaderWriter is implemented by *database.Store for wiring SettingStore.
type SettingReaderWriter interface {
	GetSetting(ctx context.Context, key string) (string, error)
	SetSetting(ctx context.Context, key, value string) error
}

type settingStore struct {
	rw SettingReaderWriter
}

// NewSettingStore adapts a key/value settings store (such as *database.Store) to Store.
func NewSettingStore(rw SettingReaderWriter) Store {
	if rw == nil {
		return nil
	}
	return &settingStore{rw: rw}
}

func (s *settingStore) LoadFeedbackCode(ctx context.Context) (string, error) {
	val, err := s.rw.GetSetting(ctx, SettingKeyFeedbackCode)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(val), nil
}

func (s *settingStore) SaveFeedbackCode(ctx context.Context, canonicalCode string) error {
	return s.rw.SetSetting(ctx, SettingKeyFeedbackCode, canonicalCode)
}

func (s *settingStore) DeleteFeedbackCode(ctx context.Context) error {
	if deleter, ok := s.rw.(interface {
		DeleteSetting(ctx context.Context, key string) error
	}); ok {
		return deleter.DeleteSetting(ctx, SettingKeyFeedbackCode)
	}
	return s.rw.SetSetting(ctx, SettingKeyFeedbackCode, "")
}

func (s *settingStore) LoadAutoTelemetryPreference(ctx context.Context) (string, error) {
	val, err := s.rw.GetSetting(ctx, SettingKeyAutoTelemetry)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return normalizeTelemetryPref(val), nil
}

func (s *settingStore) SaveAutoTelemetryPreference(ctx context.Context, pref string) error {
	norm := normalizeTelemetryPref(pref)
	if norm == "" {
		if deleter, ok := s.rw.(interface {
			DeleteSetting(ctx context.Context, key string) error
		}); ok {
			return deleter.DeleteSetting(ctx, SettingKeyAutoTelemetry)
		}
	}
	return s.rw.SetSetting(ctx, SettingKeyAutoTelemetry, norm)
}

func (s *settingStore) LoadLastDailyTelemetryAt(ctx context.Context) (string, error) {
	val, err := s.rw.GetSetting(ctx, SettingKeyLastDailyTelemetryAt)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(val), nil
}

func (s *settingStore) SaveLastDailyTelemetryAt(ctx context.Context, isoTime string) error {
	trimmed := strings.TrimSpace(isoTime)
	if trimmed == "" {
		if deleter, ok := s.rw.(interface {
			DeleteSetting(ctx context.Context, key string) error
		}); ok {
			return deleter.DeleteSetting(ctx, SettingKeyLastDailyTelemetryAt)
		}
	}
	return s.rw.SetSetting(ctx, SettingKeyLastDailyTelemetryAt, trimmed)
}

// MemoryStore is a thread-safe in-memory Store intended for unit tests.
type MemoryStore struct {
	mu                   sync.RWMutex
	code                 string
	autoTelemetryPref    string
	lastDailyTelemetryAt string
}

func NewMemoryStore() *MemoryStore {
	return &MemoryStore{}
}

func (m *MemoryStore) LoadFeedbackCode(_ context.Context) (string, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.code, nil
}

func (m *MemoryStore) SaveFeedbackCode(_ context.Context, canonicalCode string) error {
	m.mu.Lock()
	m.code = canonicalCode
	m.mu.Unlock()
	return nil
}

func (m *MemoryStore) DeleteFeedbackCode(_ context.Context) error {
	m.mu.Lock()
	m.code = ""
	m.mu.Unlock()
	return nil
}

func (m *MemoryStore) LoadAutoTelemetryPreference(_ context.Context) (string, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.autoTelemetryPref, nil
}

func (m *MemoryStore) SaveAutoTelemetryPreference(_ context.Context, pref string) error {
	m.mu.Lock()
	m.autoTelemetryPref = normalizeTelemetryPref(pref)
	m.mu.Unlock()
	return nil
}

func (m *MemoryStore) LoadLastDailyTelemetryAt(_ context.Context) (string, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.lastDailyTelemetryAt, nil
}

func (m *MemoryStore) SaveLastDailyTelemetryAt(_ context.Context, isoTime string) error {
	m.mu.Lock()
	m.lastDailyTelemetryAt = strings.TrimSpace(isoTime)
	m.mu.Unlock()
	return nil
}

func normalizeTelemetryPref(raw string) string {
	switch strings.TrimSpace(raw) {
	case "1":
		return "1"
	case "0":
		return "0"
	default:
		return ""
	}
}

func computeEffectiveTelemetryEnabled(serverAllowed, autoUploadDefault bool, localPref string) bool {
	return computeEffectiveTelemetryEnabledAt(serverAllowed, autoUploadDefault, localPref, "", time.Time{})
}

func computeEffectiveTelemetryEnabledAt(serverAllowed, autoUploadDefault bool, localPref, expiresAt string, now time.Time) bool {
	if !serverAllowed || isTelemetryExpired(expiresAt, now) {
		return false
	}
	switch normalizeTelemetryPref(localPref) {
	case "1":
		return true
	case "0":
		return false
	default:
		return autoUploadDefault
	}
}

// Options configures a feedback Service.
// Production callers should leave Endpoint and HTTPClient empty so the service stays
// locked to DefaultEndpoint and uses cached SSRF-hardened extmeta.NewSafeHTTPClient.
type Options struct {
	Endpoint               string
	HTTPClient             *http.Client
	ProxyURLProvider       func(ctx context.Context) string
	AppVersion             string
	DiagnosticsExport      func(ctx context.Context) string
	Store                  Store
	TelemetryMetrics       *diagnostics.TelemetryMetrics
	UpgradeGate            *upgrade.Gate
	LibraryScaleProvider   func(ctx context.Context) TelemetryScaleRaw
	RuntimeHintProvider    func() string
	StatusCacheTTL         time.Duration
	NegativeCacheTTL       time.Duration
	StatusTimeout          time.Duration
	Timeout                time.Duration
	DailyCheckInterval     time.Duration
	SlowUpgradeThreshold   time.Duration
	TelemetryUploadTimeout time.Duration
	Now                    func() time.Time
}

// TelemetryStatus combines remote server telemetry policy with the local tri-state preference.
type TelemetryStatus struct {
	AutoUploadDefault bool   `json:"autoUploadDefault"`
	ServerAllowed     bool   `json:"serverAllowed"`
	ExpiresAt         string `json:"expiresAt,omitempty"`
	LastUploadedAt    string `json:"lastUploadedAt,omitempty"`
	LocalPreference   string `json:"localPreference"`
	EffectiveEnabled  bool   `json:"effectiveEnabled"`
	LocalLastDailyAt  string `json:"localLastDailyAt,omitempty"`
}

// Quota describes the current submission quota returned by GET /verify.
type Quota struct {
	DailyLimit     int    `json:"dailyLimit,omitempty"`
	DailyUsed      int    `json:"dailyUsed,omitempty"`
	DailyRemaining int    `json:"dailyRemaining,omitempty"`
	MonthlyLimit   int    `json:"monthlyLimit,omitempty"`
	MonthlyUsed    int    `json:"monthlyUsed,omitempty"`
	MaxImages      int    `json:"maxImages,omitempty"`
	ResetAt        string `json:"resetAt,omitempty"`
}

// Limits describes rate, attachment, and text-length limits returned by GET /verify.
type Limits struct {
	MaxPending    int `json:"maxPending,omitempty"`
	MaxPerDay     int `json:"maxPerDay,omitempty"`
	MaxPerHour    int `json:"maxPerHour,omitempty"`
	MaxImages     int `json:"maxImages,omitempty"`
	MaxImageBytes int `json:"maxImageBytes,omitempty"`
	MinDescChars  int `json:"minDescChars,omitempty"`
	MaxDescChars  int `json:"maxDescChars,omitempty"`
}

// Stats describes historical submission counters returned by GET /verify.
type Stats struct {
	TotalSubmitted int `json:"totalSubmitted,omitempty"`
	OpenCount      int `json:"openCount,omitempty"`
	AcceptedCount  int `json:"acceptedCount,omitempty"`
	ResolvedCount  int `json:"resolvedCount,omitempty"`
	Points         int `json:"points,omitempty"`
}

// Badge represents an earned community/feedback badge returned by GET /verify.
type Badge struct {
	ID          string `json:"id,omitempty"`
	Code        string `json:"code,omitempty"`
	Name        string `json:"name,omitempty"`
	Label       string `json:"label,omitempty"`
	Description string `json:"description,omitempty"`
	Icon        string `json:"icon,omitempty"`
	EarnedAt    string `json:"earnedAt,omitempty"`
	Tier        int    `json:"tier,omitempty"`
	IsFeatured  bool   `json:"isFeatured,omitempty"`
}

// RecentItem is a sanitized summary of a recent feedback submission.
type RecentItem struct {
	ID              string `json:"id"`
	Category        string `json:"category,omitempty"`
	Title           string `json:"title,omitempty"`
	Status          string `json:"status,omitempty"`
	StatusLabel     string `json:"statusLabel,omitempty"`
	MaintainerReply string `json:"maintainerReply,omitempty"`
	GitHubIssueURL  string `json:"githubIssueUrl,omitempty"`
	CreatedAt       string `json:"createdAt,omitempty"`
	UpdatedAt       string `json:"updatedAt,omitempty"`
	WebDetailURL    string `json:"webDetailUrl,omitempty"`
}

// Status is the safe JSON DTO returned by Status/Bind.
// It intentionally contains NO feedback code field.
type Status struct {
	Bound          bool             `json:"bound"`
	Online         *bool            `json:"online,omitempty"`
	Error          string           `json:"error,omitempty"`
	ErrorCode      string           `json:"errorCode,omitempty"`
	RetryAfterSec  int              `json:"retryAfterSec,omitempty"`
	Tier           string           `json:"tier,omitempty"`
	TierLabel      string           `json:"tierLabel,omitempty"`
	Level          int              `json:"level,omitempty"`
	DisplayName    string           `json:"displayName,omitempty"`
	Nickname       string           `json:"nickname,omitempty"`
	GitHubLogin    string           `json:"githubLogin,omitempty"`
	CodeTail       string           `json:"codeTail,omitempty"`
	CanSubmitNow   *bool            `json:"canSubmitNow,omitempty"`
	BlockReason    string           `json:"blockReason,omitempty"`
	ImagesDisabled bool             `json:"imagesDisabled,omitempty"`
	PortalURL      string           `json:"portalUrl,omitempty"`
	Quota          *Quota           `json:"quota,omitempty"`
	Limits         *Limits          `json:"limits,omitempty"`
	Stats          *Stats           `json:"stats,omitempty"`
	Badges         []Badge          `json:"badges,omitempty"`
	Recent         []RecentItem     `json:"recent,omitempty"`
	Telemetry      *TelemetryStatus `json:"telemetry,omitempty"`
	VerifiedAt     string           `json:"verifiedAt,omitempty"`
	Cached         bool             `json:"cached,omitempty"`
}

// IsOnline reports whether Status reflects a successful live verification.
func (s Status) IsOnline() bool {
	return s.Online != nil && *s.Online
}

// RawImage carries an uploaded raw image payload to be validated and EXIF-stripped.
type RawImage struct {
	Filename string
	Data     []byte
}

// SubmitInput holds the parameters for POST /submit.
type SubmitInput struct {
	Category           Category
	Title              string
	Description        string
	IncludeDiagnostics bool
	Images             []RawImage
	IdempotencyKey     string
}

// SubmitResult is the safe JSON DTO returned after a successful feedback submission.
type SubmitResult struct {
	ID           string `json:"id"`
	Status       string `json:"status,omitempty"`
	WebDetailURL string `json:"webDetailUrl,omitempty"`
}

type statusCacheEntry struct {
	code      string
	status    Status
	expiresAt time.Time
}

type telemetryPolicyCacheEntry struct {
	code              string
	serverAllowed     bool
	autoUploadDefault bool
	expiresAt         string
	checkedAt         time.Time
}

// Service orchestrates official feedback verification, binding, submission, and sanitized telemetry.
type Service struct {
	endpoint               string
	customHTTPClient       *http.Client
	proxyURLProvider       func(ctx context.Context) string
	appVersion             string
	diagnosticsExport      func(ctx context.Context) string
	store                  Store
	fallbackTelemetryStore *MemoryStore
	telemetryMetrics       *diagnostics.TelemetryMetrics
	upgradeGate            *upgrade.Gate
	libraryScaleProvider   func(ctx context.Context) TelemetryScaleRaw
	runtimeHintProvider    func() string
	statusCacheTTL         time.Duration
	negativeCacheTTL       time.Duration
	statusTimeout          time.Duration
	timeout                time.Duration
	dailyCheckInterval     time.Duration
	slowUpgradeThreshold   time.Duration
	telemetryUploadTimeout time.Duration
	now                    func() time.Time

	baseCtx    context.Context
	baseCancel context.CancelFunc

	clientMu     sync.Mutex
	cachedProxy  string
	cachedClient *http.Client

	bindMu  sync.Mutex
	bindGen uint64

	cacheMu              sync.RWMutex
	cacheGen             uint64
	statusCache          *statusCacheEntry
	telemetryPolicyCache *telemetryPolicyCacheEntry

	telemetryLoopMu sync.Mutex
	telemetryLoop   *telemetryLoopHandle
	telemetryWakeCh chan struct{}

	verifyGroup singleflight.Group
}

// NewService constructs a feedback Service.
func NewService(opts Options) *Service {
	appVer := strings.TrimSpace(opts.AppVersion)
	if appVer == "" {
		appVer = strings.TrimSpace(buildinfo.Version)
	}
	if appVer == "" {
		appVer = "dev"
	}
	cacheTTL := opts.StatusCacheTTL
	if cacheTTL <= 0 {
		cacheTTL = defaultStatusCacheTTL
	}
	negCacheTTL := opts.NegativeCacheTTL
	if negCacheTTL <= 0 {
		negCacheTTL = defaultNegativeCacheTTL
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = defaultHTTPTimeout
	}
	statusTimeout := opts.StatusTimeout
	if statusTimeout <= 0 {
		statusTimeout = defaultStatusTimeout
		if opts.Timeout > 0 && opts.Timeout < statusTimeout {
			statusTimeout = opts.Timeout
		}
	}
	dailyInterval := opts.DailyCheckInterval
	if dailyInterval <= 0 {
		dailyInterval = defaultDailyCheckInterval
	}
	slowThreshold := opts.SlowUpgradeThreshold
	if slowThreshold <= 0 {
		slowThreshold = defaultSlowUpgradeThreshold
	}
	uploadTimeout := opts.TelemetryUploadTimeout
	if uploadTimeout <= 0 {
		uploadTimeout = defaultTelemetryUploadWindow
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	store := opts.Store
	if store == nil {
		store = NewMemoryStore()
	}
	baseCtx, baseCancel := context.WithCancel(context.Background())
	return &Service{
		endpoint:               sanitizeEndpoint(opts.Endpoint),
		customHTTPClient:       opts.HTTPClient,
		proxyURLProvider:       opts.ProxyURLProvider,
		appVersion:             appVer,
		diagnosticsExport:      opts.DiagnosticsExport,
		store:                  store,
		fallbackTelemetryStore: NewMemoryStore(),
		telemetryMetrics:       opts.TelemetryMetrics,
		upgradeGate:            opts.UpgradeGate,
		libraryScaleProvider:   opts.LibraryScaleProvider,
		runtimeHintProvider:    opts.RuntimeHintProvider,
		statusCacheTTL:         cacheTTL,
		negativeCacheTTL:       negCacheTTL,
		statusTimeout:          statusTimeout,
		timeout:                timeout,
		dailyCheckInterval:     dailyInterval,
		slowUpgradeThreshold:   slowThreshold,
		telemetryUploadTimeout: uploadTimeout,
		now:                    nowFn,
		baseCtx:                baseCtx,
		baseCancel:             baseCancel,
		telemetryWakeCh:        make(chan struct{}, 1),
	}
}

// Endpoint returns the effective endpoint URL (always DefaultEndpoint in production).
func (s *Service) Endpoint() string {
	if s == nil {
		return DefaultEndpoint
	}
	return s.endpoint
}

// Close releases idle HTTP connections held by the cached safe client, stops the
// background telemetry scheduler, and cancels in-flight verifies.
func (s *Service) Close() {
	if s == nil {
		return
	}
	if s.baseCancel != nil {
		s.baseCancel()
	}
	s.StopTelemetryLoop()
	s.clientMu.Lock()
	client := s.cachedClient
	s.cachedClient = nil
	s.cachedProxy = ""
	s.clientMu.Unlock()
	if client != nil {
		client.CloseIdleConnections()
	}
}

func (s *Service) telemetryStore() TelemetryStore {
	if ts, ok := s.store.(TelemetryStore); ok && ts != nil {
		return ts
	}
	return s.fallbackTelemetryStore
}

func (s *Service) applyLocalTelemetryState(ctx context.Context, st *Status) {
	if s == nil || st == nil || st.Telemetry == nil {
		return
	}
	ts := s.telemetryStore()
	pref, _ := ts.LoadAutoTelemetryPreference(ctx)
	lastDaily, _ := ts.LoadLastDailyTelemetryAt(ctx)
	st.Telemetry.LocalPreference = normalizeTelemetryPref(pref)
	st.Telemetry.LocalLastDailyAt = strings.TrimSpace(lastDaily)
	st.Telemetry.EffectiveEnabled = computeEffectiveTelemetryEnabledAt(
		st.Telemetry.ServerAllowed,
		st.Telemetry.AutoUploadDefault,
		st.Telemetry.LocalPreference,
		st.Telemetry.ExpiresAt,
		s.now(),
	)
}

// Status returns the current binding and remote verification status.
// Equivalent to StatusWithRefresh(ctx, false).
func (s *Service) Status(ctx context.Context) (Status, error) {
	return s.StatusWithRefresh(ctx, false)
}

// StatusWithRefresh returns the current binding and remote verification status.
// When unbound, it returns Status{Bound: false} without making network calls.
// When bound, online results are cached for StatusCacheTTL (default 15s) and offline/degraded
// results are negatively cached for NegativeCacheTTL (default 60s), unless forceRefresh is true.
// Remote /verify calls enforce a short StatusTimeout (default 5s) and are deduplicated via singleflight.
func (s *Service) StatusWithRefresh(ctx context.Context, forceRefresh bool) (Status, error) {
	canonical, err := s.loadBoundCode(ctx)
	if err != nil {
		return Status{}, err
	}
	if canonical == "" {
		return Status{Bound: false, PortalURL: DefaultPortalURL}, nil
	}

	if forceRefresh {
		s.invalidateStatusCache()
	} else {
		if cached, ok := s.getCachedStatus(canonical); ok {
			cached.Cached = true
			s.applyLocalTelemetryState(ctx, &cached)
			return cached, nil
		}
	}

	st, err := s.verifyStatusSingleflight(ctx, canonical)
	if err != nil {
		return Status{}, err
	}
	s.applyLocalTelemetryState(ctx, &st)
	if forceRefresh {
		s.wakeTelemetryLoop()
	}
	return st, nil
}

func (s *Service) verifyStatusSingleflight(ctx context.Context, canonical string) (Status, error) {
	if err := ctx.Err(); err != nil {
		return degradedStatusFromError(classifyTransportError(err)), nil
	}
	startGen := s.currentCacheGen()
	sfKey := strconv.FormatUint(startGen, 10) + ":" + canonical

	ch := s.verifyGroup.DoChan(sfKey, func() (any, error) {
		verifyCtx, cancel := context.WithTimeout(s.baseCtx, s.statusTimeout)
		defer cancel()

		st, verifyErr := s.verifyRemote(verifyCtx, canonical)
		if verifyErr != nil {
			degraded := degradedStatusFromError(verifyErr)
			if s.baseCtx.Err() == nil && !errors.Is(verifyErr, context.Canceled) {
				s.setCachedStatusIfGen(canonical, degraded, s.negativeCacheTTL, startGen)
			}
			return degraded, nil
		}
		s.setCachedStatusIfGen(canonical, st, s.statusCacheTTL, startGen)
		return st, nil
	})

	select {
	case res := <-ch:
		if res.Err != nil {
			return Status{}, res.Err
		}
		st, _ := res.Val.(Status)
		return cloneStatus(st), nil
	case <-ctx.Done():
		return degradedStatusFromError(classifyTransportError(ctx.Err())), nil
	}
}

func degradedStatusFromError(verifyErr error) Status {
	offline := false
	degraded := Status{
		Bound:     true,
		Online:    &offline,
		Error:     verifyErr.Error(),
		PortalURL: DefaultPortalURL,
	}
	var apiErr *APIError
	if errors.As(verifyErr, &apiErr) {
		degraded.ErrorCode = apiErr.Code
		degraded.RetryAfterSec = apiErr.RetryAfterSec
	}
	return degraded
}

// Bind validates rawCode locally (Crockford Base32 + SHA-256 checksum), confirms it
// against remote GET /verify, persists the canonical code on success, and returns Status.
func (s *Service) Bind(ctx context.Context, rawCode string) (Status, error) {
	canonical, err := NormalizeCode(rawCode)
	if err != nil {
		return Status{}, err
	}
	s.invalidateStatusCache()
	st, err := s.verifyRemote(ctx, canonical)
	if err != nil {
		return Status{}, err
	}
	s.bindMu.Lock()
	prevCode, _ := s.loadBoundCode(ctx)
	s.bindGen++
	if prevCode != "" && prevCode != canonical {
		// Replacing a bound code resets local telemetry preference and daily cursor so
		// a new code never inherits a previous maintainer/ordinary code's state.
		_ = s.telemetryStore().SaveAutoTelemetryPreference(ctx, "")
		_ = s.telemetryStore().SaveLastDailyTelemetryAt(ctx, "")
	}
	saveErr := s.store.SaveFeedbackCode(ctx, canonical)
	s.bindMu.Unlock()
	if saveErr != nil {
		return Status{}, fmt.Errorf("保存反馈码失败：%w", saveErr)
	}
	s.applyLocalTelemetryState(ctx, &st)
	s.setCachedStatus(canonical, st, s.statusCacheTTL)
	s.wakeTelemetryLoop()
	return st, nil
}

// Unbind removes the locally persisted feedback code, clears local telemetry preferences
// and daily upload cursor so future bindings start cleanly, and clears the status cache.
func (s *Service) Unbind(ctx context.Context) error {
	defer func() {
		s.invalidateStatusCache()
		s.wakeTelemetryLoop()
	}()
	s.bindMu.Lock()
	defer s.bindMu.Unlock()
	s.bindGen++
	if err := s.store.DeleteFeedbackCode(ctx); err != nil {
		return err
	}
	if err := s.telemetryStore().SaveAutoTelemetryPreference(ctx, ""); err != nil {
		return err
	}
	return s.telemetryStore().SaveLastDailyTelemetryAt(ctx, "")
}

// SetAutoTelemetryPreference saves the administrator's explicit telemetry toggle ("1" or "0"),
// invalidates cached policy state, immediately re-verifies remote policy, and returns refreshed Status.
func (s *Service) SetAutoTelemetryPreference(ctx context.Context, enabled bool) (Status, error) {
	canonical, err := s.loadBoundCode(ctx)
	if err != nil {
		return Status{}, err
	}
	if canonical == "" {
		return Status{}, ErrNotBound
	}
	pref := "0"
	if enabled {
		pref = "1"
	}
	if err := s.telemetryStore().SaveAutoTelemetryPreference(ctx, pref); err != nil {
		return Status{}, fmt.Errorf("保存自动遥测偏好失败：%w", err)
	}
	return s.StatusWithRefresh(ctx, true)
}

// Submit validates inputs, strips image EXIF/XMP/IPTC metadata, optionally compresses
// secondary-sanitized diagnostics, posts multipart/form-data to POST /submit, and
// invalidates the short status cache on success.
func (s *Service) Submit(ctx context.Context, input SubmitInput) (SubmitResult, error) {
	canonical, err := s.loadBoundCode(ctx)
	if err != nil {
		return SubmitResult{}, err
	}
	if canonical == "" {
		return SubmitResult{}, ErrNotBound
	}

	cat, err := normalizeCategory(input.Category)
	if err != nil {
		return SubmitResult{}, err
	}
	title := strings.TrimSpace(input.Title)
	if title != "" {
		titleRunes := utf8.RuneCountInString(title)
		if titleRunes > maxTitleRunes {
			return SubmitResult{}, fmt.Errorf("%w：反馈标题不能超过 %d 字", ErrValidation, maxTitleRunes)
		}
		if containsFeedbackCodeLeak(title, canonical) {
			return SubmitResult{}, fmt.Errorf("%w：反馈标题不得包含反馈码（MAFB-），请删除后再提交", ErrValidation)
		}
	}

	desc := strings.TrimSpace(input.Description)
	descRunes := utf8.RuneCountInString(desc)
	if descRunes == 0 {
		return SubmitResult{}, fmt.Errorf("%w：请填写问题描述", ErrValidation)
	}
	if descRunes < minDescriptionRunes {
		return SubmitResult{}, fmt.Errorf("%w：问题描述至少需要 %d 个字", ErrValidation, minDescriptionRunes)
	}
	if descRunes > maxDescriptionRunes {
		return SubmitResult{}, fmt.Errorf("%w：问题描述不能超过 %d 个字", ErrValidation, maxDescriptionRunes)
	}
	if containsFeedbackCodeLeak(desc, canonical) {
		return SubmitResult{}, fmt.Errorf("%w：问题描述不得包含反馈码（MAFB-），请删除后再提交", ErrValidation)
	}

	if len(input.Images) > MaxSubmitImages {
		return SubmitResult{}, fmt.Errorf("%w：单次最多上传 %d 张图片", ErrImageInvalid, MaxSubmitImages)
	}

	type cleanImage struct {
		data     []byte
		mimeType string
		filename string
	}
	cleanedImages := make([]cleanImage, 0, len(input.Images))
	for i, img := range input.Images {
		cleaned, mimeType, imgErr := SanitizeAndStripImageEXIF(img.Data)
		if imgErr != nil {
			return SubmitResult{}, fmt.Errorf("第 %d 张图片：%w", i+1, imgErr)
		}
		cleanedImages = append(cleanedImages, cleanImage{
			data:     cleaned,
			mimeType: mimeType,
			filename: fmt.Sprintf("image-%d%s", i+1, imageExtForMIME(mimeType)),
		})
	}

	var diagBundle *DiagnosticsBundle
	if input.IncludeDiagnostics && s.diagnosticsExport != nil {
		rawDiag := s.diagnosticsExport(ctx)
		if strings.TrimSpace(rawDiag) != "" {
			b, dErr := CompressDiagnosticsBundle(rawDiag)
			if dErr != nil {
				return SubmitResult{}, fmt.Errorf("诊断报告处理失败：%w", dErr)
			}
			diagBundle = &b
		}
	}

	idempotencyKey := strings.TrimSpace(input.IdempotencyKey)
	if idempotencyKey == "" {
		var keyErr error
		idempotencyKey, keyErr = newIdempotencyKey()
		if keyErr != nil {
			return SubmitResult{}, fmt.Errorf("生成幂等键失败：%w", keyErr)
		}
	}

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	writeField := func(name, value string) error {
		return mw.WriteField(name, value)
	}
	for _, kv := range [][2]string{
		{"category", string(cat)},
		{"title", title},
		{"description", desc},
		{"idempotencyKey", idempotencyKey},
		{"appVersion", s.appVersion},
		{"os", runtime.GOOS},
		{"arch", runtime.GOARCH},
		{"includeDiagnostics", strconv.FormatBool(diagBundle != nil)},
	} {
		if err := writeField(kv[0], kv[1]); err != nil {
			return SubmitResult{}, err
		}
	}
	if diagBundle != nil {
		if err := writeField("diagnosticsRawLen", strconv.Itoa(diagBundle.RawLen)); err != nil {
			return SubmitResult{}, err
		}
		if err := writeField("diagnosticsSha256", diagBundle.SHA256); err != nil {
			return SubmitResult{}, err
		}
		part, err := createMultipartPart(mw, "diagnostics", "diagnostics.txt.gz", "application/gzip")
		if err != nil {
			return SubmitResult{}, err
		}
		if _, err := part.Write(diagBundle.Data); err != nil {
			return SubmitResult{}, err
		}
	}
	for _, img := range cleanedImages {
		part, err := createMultipartPart(mw, "images", img.filename, img.mimeType)
		if err != nil {
			return SubmitResult{}, err
		}
		if _, err := part.Write(img.data); err != nil {
			return SubmitResult{}, err
		}
	}
	if err := mw.Close(); err != nil {
		return SubmitResult{}, err
	}

	payload, err := s.doJSONRequest(
		ctx,
		http.MethodPost,
		"/submit",
		canonical,
		mw.FormDataContentType(),
		&body,
		map[string]string{"Idempotency-Key": idempotencyKey},
	)
	s.invalidateStatusCache()
	if err != nil {
		return SubmitResult{}, err
	}

	var rawRes struct {
		ID           string `json:"id"`
		FeedbackID   string `json:"feedbackId"`
		Status       string `json:"status"`
		WebDetailURL string `json:"webDetailUrl"`
		DetailURL    string `json:"detailUrl"`
		URL          string `json:"url"`
	}
	if err := json.Unmarshal(payload, &rawRes); err != nil {
		return SubmitResult{}, &APIError{
			Code:    "INVALID_RESPONSE",
			Message: "解析提交结果失败",
			Err:     err,
		}
	}

	res := SubmitResult{
		ID:           firstNonEmpty(rawRes.ID, rawRes.FeedbackID),
		Status:       strings.TrimSpace(rawRes.Status),
		WebDetailURL: firstNonEmpty(rawRes.WebDetailURL, rawRes.DetailURL, rawRes.URL),
	}
	return res, nil
}

func (s *Service) loadBoundCode(ctx context.Context) (string, error) {
	raw, err := s.store.LoadFeedbackCode(ctx)
	if err != nil {
		return "", err
	}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	canonical, err := NormalizeCode(raw)
	if err != nil {
		// Corrupted local setting behaves as unbound rather than sending garbage remotely.
		return "", nil
	}
	return canonical, nil
}

func (s *Service) verifyRemote(ctx context.Context, canonical string) (Status, error) {
	payload, err := s.doJSONRequest(ctx, http.MethodGet, "/verify", canonical, "", nil, nil)
	if err != nil {
		return Status{}, err
	}
	return parseVerifyStatus(payload, s.now())
}

type rawBadge struct {
	ID            string `json:"id"`
	Code          string `json:"code"`
	Slug          string `json:"slug"`
	Name          string `json:"name"`
	NameZh        string `json:"nameZh"`
	NameEn        string `json:"nameEn"`
	Label         string `json:"label"`
	Description   string `json:"description"`
	DescriptionZh string `json:"descriptionZh"`
	Icon          string `json:"icon"`
	IconKey       string `json:"iconKey"`
	EarnedAt      string `json:"earnedAt"`
	AwardedAt     string `json:"awardedAt"`
	Tier          int    `json:"tier"`
	IsFeatured    bool   `json:"isFeatured"`
}

type rawRecentItem struct {
	ID              string `json:"id"`
	Category        string `json:"category"`
	Title           string `json:"title"`
	ShortExcerpt    string `json:"shortExcerpt"`
	Status          string `json:"status"`
	StatusLabel     string `json:"statusLabel"`
	MaintainerReply string `json:"maintainerReply"`
	GitHubIssueURL  string `json:"githubIssueUrl"`
	CreatedAt       string `json:"createdAt"`
	UpdatedAt       string `json:"updatedAt"`
	WebDetailURL    string `json:"webDetailUrl"`
}

type rawTelemetryPolicy struct {
	AutoUploadDefault bool   `json:"autoUploadDefault"`
	ServerAllowed     bool   `json:"serverAllowed"`
	ExpiresAt         string `json:"expiresAt"`
	LastUploadedAt    string `json:"lastUploadedAt"`
}

func parseVerifyStatus(payload json.RawMessage, now time.Time) (Status, error) {
	var raw struct {
		Tier              json.RawMessage     `json:"tier"`
		TierLabel         string              `json:"tierLabel"`
		Level             int                 `json:"level"`
		DisplayName       string              `json:"displayName"`
		Nickname          string              `json:"nickname"`
		GitHubLogin       string              `json:"githubLogin"`
		CodeTail          string              `json:"codeTail"`
		SubmittedCount    *int                `json:"submittedCount"`
		AdoptedCount      *int                `json:"adoptedCount"`
		ActivePending     *int                `json:"activePending"`
		CanSubmitNow      *bool               `json:"canSubmitNow"`
		BlockReason       string              `json:"blockReason"`
		ImagesDisabled    bool                `json:"imagesDisabled"`
		PortalURL         string              `json:"portalUrl"`
		Quota             *Quota              `json:"quota"`
		Limits            *Limits             `json:"limits"`
		Stats             *Stats              `json:"stats"`
		Badges            []rawBadge          `json:"badges"`
		FeaturedBadges    []rawBadge          `json:"featuredBadges"`
		Recent            []rawRecentItem     `json:"recent"`
		RecentSubmissions []rawRecentItem     `json:"recentSubmissions"`
		Submissions       []rawRecentItem     `json:"submissions"`
		Telemetry         *rawTelemetryPolicy `json:"telemetry"`
	}
	if err := json.Unmarshal(payload, &raw); err != nil {
		return Status{}, &APIError{
			Code:    "INVALID_RESPONSE",
			Message: "解析反馈码状态失败",
			Err:     err,
		}
	}

	tier, tierLabel, level := parseTierField(raw.Tier, raw.TierLabel, raw.Level)
	if tierLabel == "" {
		tierLabel = defaultTierLabel(tier)
	}

	displayName := diagnostics.SanitizeText(raw.DisplayName)
	ghLogin := diagnostics.SanitizeText(raw.GitHubLogin)
	nickname := diagnostics.SanitizeText(raw.Nickname)
	if displayName != "" {
		nickname = displayName
	} else if nickname == "" && ghLogin != "" {
		nickname = ghLogin
	}

	portalURL := strings.TrimSpace(raw.PortalURL)
	if portalURL == "" {
		portalURL = DefaultPortalURL
	}

	stats := raw.Stats
	if stats == nil && (raw.SubmittedCount != nil || raw.AdoptedCount != nil || raw.ActivePending != nil) {
		s := &Stats{}
		if raw.SubmittedCount != nil {
			s.TotalSubmitted = *raw.SubmittedCount
		}
		if raw.AdoptedCount != nil {
			s.AcceptedCount = *raw.AdoptedCount
		}
		if raw.ActivePending != nil {
			s.OpenCount = *raw.ActivePending
		}
		stats = s
	}

	quota := raw.Quota
	if quota == nil && raw.Limits != nil {
		quota = &Quota{
			DailyLimit: raw.Limits.MaxPerDay,
			MaxImages:  raw.Limits.MaxImages,
		}
	}

	recentSrc := raw.Recent
	if len(recentSrc) == 0 {
		recentSrc = raw.RecentSubmissions
	}
	if len(recentSrc) == 0 {
		recentSrc = raw.Submissions
	}
	recent := make([]RecentItem, 0, min(len(recentSrc), maxRecentSummaries))
	for _, ri := range recentSrc {
		if len(recent) >= maxRecentSummaries {
			break
		}
		status := strings.TrimSpace(ri.Status)
		statusLabel := diagnostics.SanitizeText(ri.StatusLabel)
		if statusLabel == "" {
			statusLabel = defaultSubmissionStatusLabel(status)
		}
		recent = append(recent, RecentItem{
			ID:              strings.TrimSpace(ri.ID),
			Category:        strings.TrimSpace(ri.Category),
			Title:           diagnostics.SanitizeText(firstNonEmpty(ri.Title, ri.ShortExcerpt)),
			Status:          status,
			StatusLabel:     statusLabel,
			MaintainerReply: diagnostics.SanitizeText(ri.MaintainerReply),
			GitHubIssueURL:  strings.TrimSpace(ri.GitHubIssueURL),
			CreatedAt:       strings.TrimSpace(ri.CreatedAt),
			UpdatedAt:       strings.TrimSpace(ri.UpdatedAt),
			WebDetailURL:    strings.TrimSpace(ri.WebDetailURL),
		})
	}

	badges := make([]Badge, 0, len(raw.Badges)+len(raw.FeaturedBadges))
	badgeIdxByCode := make(map[string]int, len(raw.Badges)+len(raw.FeaturedBadges))
	normalizeRawBadge := func(rb rawBadge, forceFeatured bool) Badge {
		b := Badge{
			ID:          strings.TrimSpace(rb.ID),
			Code:        diagnostics.SanitizeText(firstNonEmpty(rb.Code, rb.Slug)),
			Name:        diagnostics.SanitizeText(firstNonEmpty(rb.Name, rb.NameZh, rb.NameEn)),
			Label:       diagnostics.SanitizeText(firstNonEmpty(rb.Label, rb.NameZh, rb.NameEn)),
			Description: diagnostics.SanitizeText(firstNonEmpty(rb.Description, rb.DescriptionZh)),
			Icon:        diagnostics.SanitizeText(firstNonEmpty(rb.Icon, rb.IconKey)),
			EarnedAt:    strings.TrimSpace(firstNonEmpty(rb.EarnedAt, rb.AwardedAt)),
			Tier:        rb.Tier,
			IsFeatured:  rb.IsFeatured || forceFeatured,
		}
		if strings.EqualFold(b.Code, "core_user") {
			b.Code = "core_user"
			if b.Label == "" {
				b.Label = "核心用户"
			}
			if b.Name == "" {
				b.Name = b.Label
			}
			if b.Icon == "" {
				b.Icon = "star"
			}
			if b.Tier == 0 {
				b.Tier = 3
			}
		}
		return b
	}
	appendBadge := func(rb rawBadge, forceFeatured bool) {
		b := normalizeRawBadge(rb, forceFeatured)
		key := strings.ToLower(strings.TrimSpace(b.Code))
		if key != "" {
			if idx, exists := badgeIdxByCode[key]; exists {
				if b.IsFeatured {
					badges[idx].IsFeatured = true
				}
				if badges[idx].Label == "" {
					badges[idx].Label = b.Label
				}
				if badges[idx].Name == "" {
					badges[idx].Name = b.Name
				}
				if badges[idx].Icon == "" {
					badges[idx].Icon = b.Icon
				}
				if badges[idx].Tier == 0 {
					badges[idx].Tier = b.Tier
				}
				return
			}
			badgeIdxByCode[key] = len(badges)
		}
		badges = append(badges, b)
	}
	for _, rb := range raw.Badges {
		appendBadge(rb, false)
	}
	for _, rb := range raw.FeaturedBadges {
		appendBadge(rb, true)
	}

	var telemetry *TelemetryStatus
	if raw.Telemetry != nil {
		expiresAt := diagnostics.SanitizeText(raw.Telemetry.ExpiresAt)
		telemetry = &TelemetryStatus{
			AutoUploadDefault: raw.Telemetry.AutoUploadDefault,
			ServerAllowed:     raw.Telemetry.ServerAllowed,
			ExpiresAt:         expiresAt,
			LastUploadedAt:    diagnostics.SanitizeText(raw.Telemetry.LastUploadedAt),
			EffectiveEnabled:  computeEffectiveTelemetryEnabledAt(raw.Telemetry.ServerAllowed, raw.Telemetry.AutoUploadDefault, "", expiresAt, now),
		}
	}

	online := true
	return Status{
		Bound:          true,
		Online:         &online,
		Tier:           tier,
		TierLabel:      tierLabel,
		Level:          level,
		DisplayName:    displayName,
		Nickname:       nickname,
		GitHubLogin:    ghLogin,
		CodeTail:       diagnostics.SanitizeText(raw.CodeTail),
		CanSubmitNow:   raw.CanSubmitNow,
		BlockReason:    diagnostics.SanitizeText(raw.BlockReason),
		ImagesDisabled: raw.ImagesDisabled,
		PortalURL:      portalURL,
		Quota:          quota,
		Limits:         raw.Limits,
		Stats:          stats,
		Badges:         badges,
		Recent:         recent,
		Telemetry:      telemetry,
		VerifiedAt:     now.UTC().Format(time.RFC3339),
	}, nil
}

func defaultTierLabel(tier string) string {
	switch strings.ToLower(strings.TrimSpace(tier)) {
	case "regular":
		return "正式用户"
	case "probation":
		return "新手观察期"
	default:
		return ""
	}
}

func defaultSubmissionStatusLabel(status string) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "pending":
		return "待处理"
	case "triaging":
		return "排查中"
	case "adopted":
		return "已采纳"
	case "resolved":
		return "已解决"
	case "rejected":
		return "未采纳"
	case "spam":
		return "已拦截"
	default:
		return ""
	}
}

func parseTierField(raw json.RawMessage, fallbackLabel string, fallbackLevel int) (string, string, int) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return "", diagnostics.SanitizeText(fallbackLabel), fallbackLevel
	}
	if trimmed[0] == '"' {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			return strings.TrimSpace(s), diagnostics.SanitizeText(fallbackLabel), fallbackLevel
		}
	}
	if trimmed[0] == '{' {
		var obj struct {
			ID    string `json:"id"`
			Code  string `json:"code"`
			Name  string `json:"name"`
			Label string `json:"label"`
			Level int    `json:"level"`
		}
		if json.Unmarshal(raw, &obj) == nil {
			tier := firstNonEmpty(obj.Code, obj.ID, obj.Name)
			label := firstNonEmpty(obj.Label, fallbackLabel, obj.Name)
			lvl := obj.Level
			if lvl == 0 {
				lvl = fallbackLevel
			}
			return strings.TrimSpace(tier), diagnostics.SanitizeText(label), lvl
		}
	}
	return "", diagnostics.SanitizeText(fallbackLabel), fallbackLevel
}

func (s *Service) currentCacheGen() uint64 {
	s.cacheMu.RLock()
	gen := s.cacheGen
	s.cacheMu.RUnlock()
	return gen
}

func (s *Service) getCachedStatus(canonical string) (Status, bool) {
	s.cacheMu.RLock()
	entry := s.statusCache
	s.cacheMu.RUnlock()
	if entry == nil || entry.code != canonical || !s.now().Before(entry.expiresAt) {
		return Status{}, false
	}
	return cloneStatus(entry.status), true
}

func (s *Service) updateTelemetryPolicyLocked(canonical string, st Status) {
	if !st.IsOnline() {
		return
	}
	entry := &telemetryPolicyCacheEntry{
		code:      canonical,
		checkedAt: s.now(),
	}
	if st.Telemetry != nil {
		entry.serverAllowed = st.Telemetry.ServerAllowed
		entry.autoUploadDefault = st.Telemetry.AutoUploadDefault
		entry.expiresAt = st.Telemetry.ExpiresAt
	}
	s.telemetryPolicyCache = entry
}

func (s *Service) setCachedStatus(canonical string, st Status, ttl time.Duration) {
	cp := cloneStatus(st)
	cp.Cached = false
	s.cacheMu.Lock()
	s.cacheGen++
	s.statusCache = &statusCacheEntry{
		code:      canonical,
		status:    cp,
		expiresAt: s.now().Add(ttl),
	}
	s.updateTelemetryPolicyLocked(canonical, cp)
	s.cacheMu.Unlock()
}

func (s *Service) setCachedStatusIfGen(canonical string, st Status, ttl time.Duration, expectedGen uint64) {
	cp := cloneStatus(st)
	cp.Cached = false
	s.cacheMu.Lock()
	if s.cacheGen == expectedGen {
		s.statusCache = &statusCacheEntry{
			code:      canonical,
			status:    cp,
			expiresAt: s.now().Add(ttl),
		}
		s.updateTelemetryPolicyLocked(canonical, cp)
	}
	s.cacheMu.Unlock()
}

func (s *Service) invalidateStatusCache() {
	s.cacheMu.Lock()
	s.cacheGen++
	s.statusCache = nil
	s.telemetryPolicyCache = nil
	s.cacheMu.Unlock()
}

func cloneStatus(st Status) Status {
	out := st
	if st.Online != nil {
		v := *st.Online
		out.Online = &v
	}
	if st.CanSubmitNow != nil {
		v := *st.CanSubmitNow
		out.CanSubmitNow = &v
	}
	if st.Quota != nil {
		q := *st.Quota
		out.Quota = &q
	}
	if st.Limits != nil {
		lim := *st.Limits
		out.Limits = &lim
	}
	if st.Stats != nil {
		stats := *st.Stats
		out.Stats = &stats
	}
	if len(st.Badges) > 0 {
		out.Badges = append([]Badge(nil), st.Badges...)
	}
	if len(st.Recent) > 0 {
		out.Recent = append([]RecentItem(nil), st.Recent...)
	}
	if st.Telemetry != nil {
		tel := *st.Telemetry
		out.Telemetry = &tel
	}
	return out
}

func normalizeCategory(cat Category) (Category, error) {
	c := Category(strings.ToLower(strings.TrimSpace(string(cat))))
	switch c {
	case CategoryBug, CategoryEink, CategoryMetadata, CategoryPerf, CategoryOther:
		return c, nil
	default:
		return "", fmt.Errorf("%w：不支持的反馈分类（仅允许 bug / eink / metadata / perf / other）", ErrValidation)
	}
}

func createMultipartPart(mw *multipart.Writer, fieldName, filename, contentType string) (interface{ Write([]byte) (int, error) }, error) {
	h := make(textproto.MIMEHeader)
	h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="%s"; filename="%s"`, fieldName, filename))
	h.Set("Content-Type", contentType)
	return mw.CreatePart(h)
}

func newIdempotencyKey() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	// RFC 4122 version 4 UUID.
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x",
		b[0:4], b[4:6], b[6:8], b[8:10], b[10:16]), nil
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}
