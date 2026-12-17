package updater

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/xJogger/fake-komga-115/internal/bangumi"
	"github.com/xJogger/fake-komga-115/internal/buildinfo"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/diagnostics"
)

const (
	DefaultLatestReleaseURL       = "https://api.github.com/repos/xJogger/MangaAlpha/releases/latest"
	DefaultReleaseHTMLFallbackURL = "https://github.com/xJogger/MangaAlpha/releases/latest"
	DefaultMirrorLatestURL        = "https://malpha.cc/releases/latest.json"
	DefaultReleaseDownloadBaseURL = "https://github.com/xJogger/MangaAlpha/releases/download"
	DefaultReleaseTagBaseURL      = "https://github.com/xJogger/MangaAlpha/releases/tag"
	releaseTagPathPrefix          = "/xjogger/mangaalpha/releases/tag/"
	fallbackReleaseNotesNotice    = "已通过免限流回退通道获取最新版本信息，完整更新日志请点击上方链接前往 GitHub Release 查看。"
	mirrorReleaseNotesNotice      = "已通过官方镜像版本通道发现最新版本信息，完整更新日志请点击上方链接前往 GitHub Release 查看。"
	SettingUpdateCheckEnabled     = "update_check_enabled"
	SettingUpdateDismissedVersion = "update_dismissed_version"
	SettingUpdateCacheJSON        = "update_check_cache_json"
	DefaultCheckInterval          = 24 * time.Hour
	updateUserAgent               = "MangaAlpha-Updater/3.5 (https://github.com/xJogger/MangaAlpha)"

	SelfUpdateStateIdle        = "idle"
	SelfUpdateStateBackingUp   = "backing_up"
	SelfUpdateStateDownloading = "downloading"
	SelfUpdateStateVerifying   = "verifying"
	SelfUpdateStateExtracting  = "extracting"
	SelfUpdateStateInstalling  = "installing"
	SelfUpdateStateRestarting  = "restarting"
	SelfUpdateStateFailed      = "failed"

	StagingDirPrefix = ".mangaalpha-update-"

	maxSelfUpdateArchiveBytes = 256 << 20 // 256 MiB
	maxFallbackChecksumsBytes = 64 << 10  // 64 KiB
	maxMirrorJSONBytes        = 16 << 10  // 16 KiB
	backupExtraBufferBytes    = 64 << 20  // 64 MiB
)

var (
	apiProbeTimeout         = 10 * time.Second
	webRedirectProbeTimeout = 10 * time.Second
	mirrorProbeTimeout      = 10 * time.Second
	checksumsProbeTimeout   = 10 * time.Second
)

var (
	ErrSelfUpdateUnsupported  = errors.New("self-update is not supported in this environment")
	ErrSelfUpdateInProgress   = errors.New("a self-update is already in progress")
	ErrNoUpdateAvailable      = errors.New("no newer release available")
	ErrVersionRequired        = errors.New("请明确指定要升级到的版本")
	errUpdateChecksumMismatch = errors.New("SHA-256 校验不匹配")
	errReleaseAssetPending    = errors.New("release asset is not yet published in SHA256SUMS")
	errInvalidReleaseTag      = errors.New("release tag is not an official release version")
	ErrVersionMismatch        = errors.New("requested version does not match latest checked release")
	ErrInsufficientDiskSpace  = errors.New("insufficient disk space for database backup")
)

var allowedUpdateHosts = map[string]bool{
	"github.com":                            true,
	"api.github.com":                        true,
	"objects.githubusercontent.com":         true,
	"release-assets.githubusercontent.com":  true,
	"github-releases.githubusercontent.com": true,
}

// allowedMirrorHosts is strictly limited to Tier 3 read-only version discovery JSON.
// Executables and SHA256SUMS are ALWAYS restricted to allowedUpdateHosts (GitHub).
var allowedMirrorHosts = map[string]bool{
	"malpha.cc": true,
}

type Status struct {
	CurrentVersion       string `json:"currentVersion"`
	LatestVersion        string `json:"latestVersion,omitempty"`
	HasUpdate            bool   `json:"hasUpdate"`
	Dismissed            bool   `json:"dismissed"`
	DismissedVersion     string `json:"dismissedVersion,omitempty"`
	AutoCheckEnabled     bool   `json:"autoCheckEnabled"`
	Platform             string `json:"platform"`
	InDocker             bool   `json:"inDocker"`
	DockerCommand        string `json:"dockerCommand,omitempty"`
	ReleaseURL           string `json:"releaseUrl,omitempty"`
	ReleaseNotes         string `json:"releaseNotes,omitempty"`
	PublishedAt          string `json:"publishedAt,omitempty"`
	AssetName            string `json:"assetName,omitempty"`
	AssetURL             string `json:"assetUrl,omitempty"`
	AssetSize            int64  `json:"assetSize,omitempty"`
	ChecksumsURL         string `json:"checksumsUrl,omitempty"`
	ChecksumsUnavailable bool   `json:"checksumsUnavailable,omitempty"`
	CheckedAt            string `json:"checkedAt,omitempty"`
	Checking             bool   `json:"checking"`
	LastError            string `json:"lastError,omitempty"`

	// Self-update capability, diagnostics & live progress fields (always populated).
	SelfUpdateSupported     bool   `json:"selfUpdateSupported"`
	SelfUpdateReason        string `json:"selfUpdateReason,omitempty"`
	SelfUpdateLayout        string `json:"selfUpdateLayout"`
	SelfUpdateState         string `json:"selfUpdateState"`
	SelfUpdateTargetVersion string `json:"selfUpdateTargetVersion,omitempty"`
	SelfUpdateProgressBytes int64  `json:"selfUpdateProgressBytes,omitempty"`
	SelfUpdateTotalBytes    int64  `json:"selfUpdateTotalBytes,omitempty"`
	SelfUpdateMessage       string `json:"selfUpdateMessage,omitempty"`
	SelfUpdateError         string `json:"selfUpdateError,omitempty"`
	SelfUpdateBackupPath    string `json:"selfUpdateBackupPath,omitempty"`
	DBSizeBytes             int64  `json:"dbSizeBytes"`
	BackupFreeBytes         int64  `json:"backupFreeBytes"`
	BackupSpaceKnown        bool   `json:"backupSpaceKnown"`
}

type ApplyRequest struct {
	Version  string `json:"version"`
	BackupDB bool   `json:"backupDb"`
}

type SelfUpdatePlan struct {
	TargetVersion   string
	Layout          string
	StagedBinPath   string
	StagingDir      string
	TargetBinPath   string
	BaseDir         string
	ReleasesDir     string
	CurrentLinkPath string
	BinaryName      string
	CurrentRelDir   string
	BackupPath      string
}

// CleanupStaging removes the temporary files owned by this update plan.
func (p SelfUpdatePlan) CleanupStaging() {
	if p.StagingDir != "" && strings.HasPrefix(filepath.Base(p.StagingDir), StagingDirPrefix) {
		_ = os.RemoveAll(p.StagingDir)
	}
}

type cachedRelease struct {
	LatestVersion        string `json:"latestVersion"`
	ReleaseURL           string `json:"releaseUrl"`
	ReleaseNotes         string `json:"releaseNotes"`
	PublishedAt          string `json:"publishedAt"`
	AssetName            string `json:"assetName"`
	AssetURL             string `json:"assetUrl"`
	AssetSize            int64  `json:"assetSize"`
	ChecksumsURL         string `json:"checksumsUrl"`
	ChecksumsUnavailable bool   `json:"checksumsUnavailable,omitempty"`
	CheckedAt            string `json:"checkedAt"`
}

type Service struct {
	store                  *database.Store
	logger                 *slog.Logger
	dataDir                string
	releaseAPIURL          string
	releaseHTMLFallbackURL string
	releaseDownloadBaseURL string
	mirrorLatestURL        string
	mirrorLatestDisabled   bool
	currentVersion         string
	goos                   string
	goarch                 string
	inDocker               bool
	nowFunc                func() time.Time
	envProbe               *EnvProbe
	allowLoopbackTest      bool
	verifyBinaryFn         func(ctx context.Context, binPath, expectedVersion string) error
	freeSpaceFn            func(dir string) (int64, error)
	restartNotifyDelay     time.Duration

	ctx       context.Context
	cancel    context.CancelFunc
	done      chan struct{}
	applyWG   sync.WaitGroup
	restartCh chan SelfUpdatePlan

	mu                 sync.RWMutex
	checking           bool
	checkDone          chan struct{}
	checkErr           *error
	lastError          string
	autoCheckFailures  int
	lastAutoFailAt     time.Time
	cached             cachedRelease
	evictedCached      cachedRelease
	applyActive        bool
	selfUpdateState    string
	selfUpdateTarget   string
	selfUpdateProgress int64
	selfUpdateTotal    int64
	selfUpdateMessage  string
	selfUpdateError    string
	selfUpdateBackup   string
}

func NewService(store *database.Store, logger *slog.Logger) *Service {
	ctx, cancel := context.WithCancel(context.Background())
	s := &Service{
		store:              store,
		logger:             logger,
		releaseAPIURL:      DefaultLatestReleaseURL,
		currentVersion:     buildinfo.Version,
		goos:               runtime.GOOS,
		goarch:             runtime.GOARCH,
		inDocker:           detectDockerEnv(),
		nowFunc:            time.Now,
		verifyBinaryFn:     verifyStagedBinaryVersion,
		freeSpaceFn:        FreeSpaceBytes,
		restartNotifyDelay: 500 * time.Millisecond,
		ctx:                ctx,
		cancel:             cancel,
		done:               make(chan struct{}),
		restartCh:          make(chan SelfUpdatePlan, 1),
		selfUpdateState:    SelfUpdateStateIdle,
	}
	s.loadCached(ctx)
	go s.backgroundLoop()
	return s
}

func detectDockerEnv() bool {
	if runtime.GOOS != "linux" {
		return false
	}
	if _, err := os.Stat("/.dockerenv"); err == nil {
		return true
	}
	if strings.TrimSpace(os.Getenv("FK115_IN_DOCKER")) == "1" {
		return true
	}
	return false
}

func (s *Service) Close() {
	if s == nil {
		return
	}
	s.cancel()
	if s.done != nil {
		<-s.done
	}
	s.applyWG.Wait()
}

func (s *Service) SetDataDir(dir string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.dataDir = filepath.Clean(strings.TrimSpace(dir))
	s.mu.Unlock()
}

// SetEnvProbe overrides environment layout detection for automated testing.
func (s *Service) SetEnvProbe(probe *EnvProbe) {
	if s == nil {
		return
	}
	s.mu.Lock()
	if probe == nil {
		s.envProbe = nil
	} else {
		cp := *probe
		s.envProbe = &cp
	}
	s.mu.Unlock()
}

// SetAllowLoopbackTestURLs permits http://127.0.0.1 and http://localhost URLs in automated tests only.
func (s *Service) SetAllowLoopbackTestURLs(allow bool) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.allowLoopbackTest = allow
	s.mu.Unlock()
}

// SetMirrorLatestURL overrides or disables (when empty) the Tier 3 read-only latest.json fallback URL.
func (s *Service) SetMirrorLatestURL(rawURL string) {
	if s == nil {
		return
	}
	trimmed := strings.TrimSpace(rawURL)
	s.mu.Lock()
	s.mirrorLatestURL = trimmed
	s.mirrorLatestDisabled = trimmed == ""
	s.mu.Unlock()
}

// SetRestartNotifyDelay overrides the brief delay between setting state="restarting" and signaling RestartCh.
func (s *Service) SetRestartNotifyDelay(d time.Duration) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.restartNotifyDelay = d
	s.mu.Unlock()
}

// RestartCh delivers a validated SelfUpdatePlan once download, verification, extraction,
// and optional database backup have completed and the server should gracefully shut down and restart.
func (s *Service) RestartCh() <-chan SelfUpdatePlan {
	if s == nil {
		return nil
	}
	return s.restartCh
}

func (s *Service) SetCurrentVersion(v string) {
	v = strings.TrimSpace(v)
	if v == "" {
		return
	}
	clearPersisted := false
	s.mu.Lock()
	s.currentVersion = v
	if s.cached.LatestVersion != "" && isStaleCachedRelease(s.cached, v) {
		s.evictedCached = s.cached
		s.cached = cachedRelease{}
		clearPersisted = true
	} else if s.cached.LatestVersion == "" && s.evictedCached.LatestVersion != "" && !isStaleCachedRelease(s.evictedCached, v) {
		s.cached = s.evictedCached
		s.evictedCached = cachedRelease{}
	}
	s.mu.Unlock()
	if clearPersisted {
		s.clearCachedSetting(s.ctx)
	}
}

func (s *Service) autoCheckEnabled(ctx context.Context) bool {
	if s.store == nil {
		return true
	}
	raw, err := s.store.GetSetting(ctx, SettingUpdateCheckEnabled)
	if err != nil || strings.TrimSpace(raw) == "" {
		return true
	}
	parsed, err := strconv.ParseBool(strings.TrimSpace(raw))
	if err != nil {
		return true
	}
	return parsed
}

func (s *Service) dismissedVersion(ctx context.Context) string {
	if s.store == nil {
		return ""
	}
	raw, err := s.store.GetSetting(ctx, SettingUpdateDismissedVersion)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(raw)
}

func isStaleCachedRelease(c cachedRelease, currentVersion string) bool {
	return c.LatestVersion != "" && CompareVersions(c.LatestVersion, currentVersion) < 0
}

func (s *Service) clearCachedSetting(ctx context.Context) {
	if s.store == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	clearCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := s.store.SetSetting(clearCtx, SettingUpdateCacheJSON, ""); err != nil && s.logger != nil {
		s.logger.Debug("updater failed to clear stale cache setting", "error", err)
	}
}

func (s *Service) loadCached(ctx context.Context) {
	if s.store == nil {
		return
	}
	raw, err := s.store.GetSetting(ctx, SettingUpdateCacheJSON)
	if err != nil || strings.TrimSpace(raw) == "" {
		return
	}
	var c cachedRelease
	if json.Unmarshal([]byte(raw), &c) != nil {
		return
	}
	s.mu.Lock()
	cur := s.currentVersion
	if isStaleCachedRelease(c, cur) {
		s.cached = cachedRelease{}
		s.evictedCached = c
		s.mu.Unlock()
		s.clearCachedSetting(ctx)
		return
	}
	s.cached = c
	s.evictedCached = cachedRelease{}
	s.mu.Unlock()
}

func (s *Service) saveCached(ctx context.Context, c cachedRelease) {
	if s.store == nil {
		return
	}
	if raw, err := json.Marshal(c); err == nil {
		_ = s.store.SetSetting(ctx, SettingUpdateCacheJSON, string(raw))
	}
}

func (s *Service) backgroundLoop() {
	defer close(s.done)
	// Delay initial check slightly so startup stays snappy.
	select {
	case <-s.ctx.Done():
		return
	case <-time.After(15 * time.Second):
	}
	s.maybeAutoCheck()

	ticker := time.NewTicker(1 * time.Hour)
	defer ticker.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-ticker.C:
			s.maybeAutoCheck()
		}
	}
}

func autoCheckBackoffInterval(failures int) time.Duration {
	switch {
	case failures >= 4:
		return 12 * time.Hour
	case failures >= 3:
		return 6 * time.Hour
	default:
		return 0
	}
}

func (s *Service) maybeAutoCheck() {
	if !s.autoCheckEnabled(s.ctx) {
		return
	}
	s.mu.RLock()
	cur := s.currentVersion
	c := s.cached
	fails := s.autoCheckFailures
	lastFail := s.lastAutoFailAt
	s.mu.RUnlock()
	if backoff := autoCheckBackoffInterval(fails); backoff > 0 && !lastFail.IsZero() {
		if s.nowFunc().Sub(lastFail) < backoff {
			return
		}
	}
	if isStaleCachedRelease(c, cur) {
		c = cachedRelease{}
	}
	checkedAt := c.CheckedAt
	if checkedAt != "" {
		if t, err := time.Parse(time.RFC3339, checkedAt); err == nil {
			if s.nowFunc().Sub(t) < DefaultCheckInterval {
				return
			}
		}
	}
	checkCtx, cancel := context.WithTimeout(s.ctx, 35*time.Second)
	defer cancel()
	_, err := s.CheckNow(checkCtx)
	if err != nil && !errors.Is(err, context.Canceled) {
		s.mu.Lock()
		s.autoCheckFailures++
		s.lastAutoFailAt = s.nowFunc()
		s.mu.Unlock()
	}
}

func (s *Service) detectCapabilityLocked(goos, goarch, cur string, inDocker bool) SelfUpdateCapability {
	var probe EnvProbe
	if s.envProbe != nil {
		probe = *s.envProbe
		if probe.GOOS == "" {
			probe.GOOS = goos
		}
		if probe.GOARCH == "" {
			probe.GOARCH = goarch
		}
		if probe.CurrentVersion == "" {
			probe.CurrentVersion = cur
		}
	} else {
		probe = defaultEnvProbe(goos, goarch, cur, inDocker)
	}
	return DetectSelfUpdateCapability(probe)
}

func (s *Service) backupRootDirLocked() string {
	if strings.TrimSpace(s.dataDir) != "" && s.dataDir != "." {
		return filepath.Join(s.dataDir, "backups")
	}
	if s.store != nil && s.store.Path() != "" {
		return filepath.Join(filepath.Dir(s.store.Path()), "backups")
	}
	return ""
}

func (s *Service) effectiveDataDirLocked() string {
	if strings.TrimSpace(s.dataDir) != "" && s.dataDir != "." {
		return s.dataDir
	}
	if s.store != nil && s.store.Path() != "" {
		return filepath.Dir(s.store.Path())
	}
	return ""
}

func (s *Service) Status(ctx context.Context) Status {
	s.mu.RLock()
	cur := s.currentVersion
	c := s.cached
	checking := s.checking
	lastErr := s.lastError
	goos, goarch, inDocker := s.goos, s.goarch, s.inDocker
	capRes := s.detectCapabilityLocked(goos, goarch, cur, inDocker)
	backupDir := s.backupRootDirLocked()
	freeSpaceFn := s.freeSpaceFn
	suState := s.selfUpdateState
	if suState == "" {
		suState = SelfUpdateStateIdle
	}
	suTarget := s.selfUpdateTarget
	suProg := s.selfUpdateProgress
	suTotal := s.selfUpdateTotal
	suMsg := s.selfUpdateMessage
	suErr := s.selfUpdateError
	suBackup := s.selfUpdateBackup
	s.mu.RUnlock()

	if isStaleCachedRelease(c, cur) {
		c = cachedRelease{}
	}

	autoEnabled := s.autoCheckEnabled(ctx)
	dismissedVer := s.dismissedVersion(ctx)
	hasUpdate := c.LatestVersion != "" && CompareVersions(c.LatestVersion, cur) > 0
	dismissed := hasUpdate && dismissedVer != "" && normalizeVersionTag(dismissedVer) == normalizeVersionTag(c.LatestVersion)

	dockerCmd := ""
	if inDocker && c.LatestVersion != "" {
		dockerCmd = fmt.Sprintf("docker pull blacktal/fake-komga-115:%s", ensureVPrefix(c.LatestVersion))
	}

	checksumsUnavailable := hasUpdate && c.ChecksumsUnavailable
	if checksumsUnavailable {
		capRes.Supported = false
		capRes.Reason = fmt.Sprintf("已发现新版本 %s，但校验文件（SHA256SUMS）下载受阻，暂无法一键自升级。可配置代理后重试，或手动前往发布页下载。", c.LatestVersion)
	} else if hasUpdate && capRes.Supported {
		expectedAsset := expectedAssetFilename(c.LatestVersion, goos, goarch)
		if !buildinfo.IsOfficialReleaseVersion(c.LatestVersion) {
			capRes.Supported = false
			capRes.Reason = "目标版本不是正式发布版本"
		} else if c.AssetURL == "" || c.ChecksumsURL == "" || (expectedAsset != "" && c.AssetName != expectedAsset) {
			capRes.Supported = false
			capRes.Reason = fmt.Sprintf("最新发布版本缺少适配 %s/%s 的安装包或 SHA256SUMS 校验文件，请前往 GitHub Release 手动下载", goos, goarch)
		}
	}

	var dbSize int64
	if s.store != nil {
		dbSize = s.store.DatabaseSizeBytes()
	}
	var (
		backupFree  int64
		backupKnown bool
	)
	if backupDir != "" && freeSpaceFn != nil {
		if free, fErr := freeSpaceFn(backupDir); fErr == nil && free >= 0 {
			backupFree = free
			backupKnown = true
		}
	}

	return Status{
		CurrentVersion:          cur,
		LatestVersion:           c.LatestVersion,
		HasUpdate:               hasUpdate,
		Dismissed:               dismissed,
		DismissedVersion:        dismissedVer,
		AutoCheckEnabled:        autoEnabled,
		Platform:                goos + "/" + goarch,
		InDocker:                inDocker,
		DockerCommand:           dockerCmd,
		ReleaseURL:              c.ReleaseURL,
		ReleaseNotes:            c.ReleaseNotes,
		PublishedAt:             c.PublishedAt,
		AssetName:               c.AssetName,
		AssetURL:                c.AssetURL,
		AssetSize:               c.AssetSize,
		ChecksumsURL:            c.ChecksumsURL,
		ChecksumsUnavailable:    checksumsUnavailable,
		CheckedAt:               c.CheckedAt,
		Checking:                checking,
		LastError:               lastErr,
		SelfUpdateSupported:     capRes.Supported,
		SelfUpdateReason:        capRes.Reason,
		SelfUpdateLayout:        capRes.Layout,
		SelfUpdateState:         suState,
		SelfUpdateTargetVersion: suTarget,
		SelfUpdateProgressBytes: suProg,
		SelfUpdateTotalBytes:    suTotal,
		SelfUpdateMessage:       suMsg,
		SelfUpdateError:         suErr,
		SelfUpdateBackupPath:    suBackup,
		DBSizeBytes:             dbSize,
		BackupFreeBytes:         backupFree,
		BackupSpaceKnown:        backupKnown,
	}
}

func (s *Service) UpdateConfig(ctx context.Context, autoEnabled *bool, dismissVersion *string) (Status, error) {
	if s.store != nil {
		if autoEnabled != nil {
			if err := s.store.SetSetting(ctx, SettingUpdateCheckEnabled, strconv.FormatBool(*autoEnabled)); err != nil {
				return Status{}, err
			}
		}
		if dismissVersion != nil {
			if err := s.store.SetSetting(ctx, SettingUpdateDismissedVersion, strings.TrimSpace(*dismissVersion)); err != nil {
				return Status{}, err
			}
		}
	}
	return s.Status(ctx), nil
}

func isAllowedUpdateURL(rawURL string, allowLoopbackTest bool) error {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return errors.New("empty update URL")
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" || u.User != nil {
		return errors.New("invalid update URL")
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return errors.New("update URL missing host")
	}
	if allowLoopbackTest && (host == "127.0.0.1" || host == "localhost" || host == "::1") && (scheme == "http" || scheme == "https") {
		return nil
	}
	if scheme != "https" {
		return fmt.Errorf("update URL must use https: %s", scheme)
	}
	if !allowedUpdateHosts[host] {
		return fmt.Errorf("untrusted update download host: %s", host)
	}
	return nil
}

func isAllowedMirrorURL(rawURL string, allowLoopbackTest bool) error {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return errors.New("empty mirror URL")
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" || u.User != nil {
		return errors.New("invalid mirror URL")
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return errors.New("mirror URL missing host")
	}
	if allowLoopbackTest && (host == "127.0.0.1" || host == "localhost" || host == "::1") && (scheme == "http" || scheme == "https") {
		return nil
	}
	if scheme != "https" {
		return fmt.Errorf("mirror URL must use https: %s", scheme)
	}
	if !allowedMirrorHosts[host] {
		return fmt.Errorf("untrusted mirror host: %s", host)
	}
	return nil
}

func (s *Service) httpClient(ctx context.Context, timeout time.Duration) (*http.Client, string) {
	proxyRaw := ""
	if s.store != nil {
		if raw, err := s.store.GetSetting(ctx, bangumi.SettingProxyURL); err == nil {
			proxyRaw = strings.TrimSpace(raw)
		}
	}
	tr, err := bangumi.NewBangumiTransport(proxyRaw, timeout)
	if err != nil {
		tr, _ = bangumi.NewBangumiTransport("", timeout)
		proxyRaw = ""
	}
	s.mu.RLock()
	allowLoopback := s.allowLoopbackTest
	s.mu.RUnlock()
	client := &http.Client{
		Transport: tr,
		Timeout:   timeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("too many redirects")
			}
			if err := isAllowedUpdateURL(req.URL.String(), allowLoopback); err != nil {
				return fmt.Errorf("redirect blocked: %w", err)
			}
			if len(via) > 0 {
				orig := via[0].URL
				if !strings.EqualFold(orig.Scheme, req.URL.Scheme) || !strings.EqualFold(orig.Host, req.URL.Host) {
					req.Header.Del("Authorization")
					req.Header.Del("Proxy-Authorization")
					req.Header.Del("Cookie")
				}
			}
			return nil
		},
	}
	return client, proxyRaw
}

type githubReleaseDTO struct {
	TagName     string `json:"tag_name"`
	HTMLURL     string `json:"html_url"`
	Body        string `json:"body"`
	PublishedAt string `json:"published_at"`
	Draft       bool   `json:"draft"`
	Prerelease  bool   `json:"prerelease"`
	Assets      []struct {
		Name               string `json:"name"`
		BrowserDownloadURL string `json:"browser_download_url"`
		Size               int64  `json:"size"`
	} `json:"assets"`
}

func (s *Service) fallbackEndpointsLocked(apiURL string) (htmlURL, downloadBaseURL, mirrorURL string, hasWeb, hasMirror bool) {
	dlBase := strings.TrimRight(strings.TrimSpace(s.releaseDownloadBaseURL), "/")
	if dlBase == "" {
		dlBase = DefaultReleaseDownloadBaseURL
	}
	if fb := strings.TrimSpace(s.releaseHTMLFallbackURL); fb != "" {
		htmlURL, hasWeb = fb, true
	} else if apiURL == DefaultLatestReleaseURL {
		htmlURL, hasWeb = DefaultReleaseHTMLFallbackURL, true
	}
	if !s.mirrorLatestDisabled {
		if m := strings.TrimSpace(s.mirrorLatestURL); m != "" {
			mirrorURL, hasMirror = m, true
		} else if apiURL == DefaultLatestReleaseURL {
			mirrorURL, hasMirror = DefaultMirrorLatestURL, true
		}
	}
	return htmlURL, dlBase, mirrorURL, hasWeb, hasMirror
}

func shouldFallbackCheckError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.Canceled) {
		return false
	}
	var statusErr *githubHTTPStatusError
	if errors.As(err, &statusErr) {
		return statusErr.statusCode == http.StatusForbidden ||
			statusErr.statusCode == http.StatusTooManyRequests ||
			(statusErr.statusCode >= 500 && statusErr.statusCode <= 599)
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return true
	}
	switch diagnostics.ClassifyError(err) {
	case "TIMEOUT", "CONN_RESET", "TLS_ERROR", "CONN_REFUSED", "DNS_ERROR":
		return true
	default:
		return false
	}
}

func httpStatusFromErr(err error) int {
	var statusErr *githubHTTPStatusError
	if errors.As(err, &statusErr) {
		return statusErr.statusCode
	}
	return 0
}

func probeContext(parent context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if timeout <= 0 {
		return parent, func() {}
	}
	return context.WithTimeout(parent, timeout)
}

func extractReleaseTagFromPath(p string) (string, bool) {
	lower := strings.ToLower(p)
	if !strings.HasPrefix(lower, releaseTagPathPrefix) {
		return "", false
	}
	tag := strings.TrimSpace(p[len(releaseTagPathPrefix):])
	if tag == "" || strings.Contains(tag, "/") {
		return "", false
	}
	return tag, true
}

func (s *Service) resolveTagViaGitHubWebRedirect(
	ctx context.Context,
	client *http.Client,
	fallbackHTMLURL string,
	allowLoopback bool,
) (string, error) {
	if err := isAllowedUpdateURL(fallbackHTMLURL, allowLoopback); err != nil {
		return "", err
	}

	redirectClient := *client
	redirectClient.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return errors.New("too many redirects")
		}
		if err := isAllowedUpdateURL(req.URL.String(), allowLoopback); err != nil {
			return fmt.Errorf("redirect blocked: %w", err)
		}
		if strings.HasPrefix(strings.ToLower(req.URL.Path), releaseTagPathPrefix) {
			return http.ErrUseLastResponse
		}
		if len(via) > 0 {
			orig := via[0].URL
			if !strings.EqualFold(orig.Scheme, req.URL.Scheme) || !strings.EqualFold(orig.Host, req.URL.Host) {
				req.Header.Del("Authorization")
				req.Header.Del("Proxy-Authorization")
				req.Header.Del("Cookie")
			}
		}
		return nil
	}

	reqCtx, cancel := probeContext(ctx, webRedirectProbeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, fallbackHTMLURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", updateUserAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml")

	resp, err := redirectClient.Do(req)
	if err != nil {
		return "", err
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	resp.Body.Close()

	var tag string
	switch resp.StatusCode {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		loc := strings.TrimSpace(resp.Header.Get("Location"))
		if loc == "" {
			return "", fmt.Errorf("%w: missing redirect location", errInvalidReleaseTag)
		}
		targetURL, parseErr := resp.Request.URL.Parse(loc)
		if parseErr != nil {
			return "", fmt.Errorf("%w: invalid redirect location", errInvalidReleaseTag)
		}
		if err := isAllowedUpdateURL(targetURL.String(), allowLoopback); err != nil {
			return "", fmt.Errorf("redirect blocked: %w", err)
		}
		var ok bool
		tag, ok = extractReleaseTagFromPath(targetURL.Path)
		if !ok {
			return "", fmt.Errorf("%w: unexpected redirect path", errInvalidReleaseTag)
		}
	case http.StatusOK:
		var ok bool
		tag, ok = extractReleaseTagFromPath(resp.Request.URL.Path)
		if !ok {
			return "", fmt.Errorf("%w: release redirect did not resolve to tag path", errInvalidReleaseTag)
		}
	default:
		return "", newGitHubHTTPStatusError("GitHub release web fallback", resp, nil)
	}

	if !buildinfo.IsOfficialReleaseVersion(tag) {
		return "", fmt.Errorf("%w: %s", errInvalidReleaseTag, tag)
	}
	return tag, nil
}

type mirrorLatestDTO struct {
	TagName     string `json:"tagName"`
	HTMLURL     string `json:"htmlUrl"`
	PublishedAt string `json:"publishedAt"`
}

func (s *Service) resolveTagViaMirrorJSON(
	ctx context.Context,
	client *http.Client,
	mirrorURL string,
	allowLoopback bool,
) (tag, releaseURL, publishedAt string, err error) {
	if err := isAllowedMirrorURL(mirrorURL, allowLoopback); err != nil {
		return "", "", "", err
	}

	mirrorClient := *client
	mirrorClient.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 3 {
			return errors.New("too many redirects")
		}
		if err := isAllowedMirrorURL(req.URL.String(), allowLoopback); err != nil {
			return fmt.Errorf("redirect blocked: %w", err)
		}
		if len(via) > 0 {
			orig := via[0].URL
			if !strings.EqualFold(orig.Scheme, req.URL.Scheme) || !strings.EqualFold(orig.Host, req.URL.Host) {
				req.Header.Del("Authorization")
				req.Header.Del("Proxy-Authorization")
				req.Header.Del("Cookie")
			}
		}
		return nil
	}

	reqCtx, cancel := probeContext(ctx, mirrorProbeTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, mirrorURL, nil)
	if err != nil {
		return "", "", "", err
	}
	req.Header.Set("User-Agent", updateUserAgent)
	req.Header.Set("Accept", "application/json")

	resp, err := mirrorClient.Do(req)
	if err != nil {
		return "", "", "", err
	}
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, maxMirrorJSONBytes+1))
	resp.Body.Close()
	if readErr != nil {
		return "", "", "", readErr
	}
	if resp.StatusCode != http.StatusOK {
		return "", "", "", newGitHubHTTPStatusError("mirror latest check", resp, body)
	}
	if int64(len(body)) > maxMirrorJSONBytes {
		return "", "", "", errors.New("mirror latest response exceeds size limit")
	}

	var dto mirrorLatestDTO
	if err := json.Unmarshal(body, &dto); err != nil {
		return "", "", "", fmt.Errorf("decode mirror latest JSON: %w", err)
	}
	tag = strings.TrimSpace(dto.TagName)
	if !buildinfo.IsOfficialReleaseVersion(tag) {
		return "", "", "", fmt.Errorf("%w: %s", errInvalidReleaseTag, tag)
	}
	// Always canonicalize the release page URL to official GitHub Release tag page.
	releaseURL = DefaultReleaseTagBaseURL + "/" + url.PathEscape(tag)
	if rawPub := strings.TrimSpace(dto.PublishedAt); rawPub != "" {
		if _, parseErr := time.Parse(time.RFC3339, rawPub); parseErr == nil {
			publishedAt = rawPub
		}
	}
	return tag, releaseURL, publishedAt, nil
}

func (s *Service) fetchChecksumsForTag(
	ctx context.Context,
	client *http.Client,
	tag, releaseURL, publishedAt, notes, goos, goarch, downloadBaseURL string,
	allowLoopback bool,
) (cachedRelease, error) {
	if err := isAllowedUpdateURL(downloadBaseURL, allowLoopback); err != nil {
		return cachedRelease{}, err
	}
	dlBase := strings.TrimRight(downloadBaseURL, "/")
	checksumsURL := dlBase + "/" + url.PathEscape(tag) + "/SHA256SUMS"
	if err := isAllowedUpdateURL(checksumsURL, allowLoopback); err != nil {
		return cachedRelease{}, err
	}

	sumCtx, cancel := probeContext(ctx, checksumsProbeTimeout)
	defer cancel()
	sumReq, err := http.NewRequestWithContext(sumCtx, http.MethodGet, checksumsURL, nil)
	if err != nil {
		return cachedRelease{}, err
	}
	sumReq.Header.Set("User-Agent", updateUserAgent)
	sumResp, err := client.Do(sumReq)
	if err != nil {
		return cachedRelease{}, err
	}
	sumBody, sumReadErr := io.ReadAll(io.LimitReader(sumResp.Body, maxFallbackChecksumsBytes))
	sumResp.Body.Close()
	if sumReadErr != nil {
		return cachedRelease{}, sumReadErr
	}
	if sumResp.StatusCode == http.StatusNotFound {
		return cachedRelease{}, fmt.Errorf("%w: SHA256SUMS returned HTTP 404", errReleaseAssetPending)
	}
	if sumResp.StatusCode != http.StatusOK {
		return cachedRelease{}, newGitHubHTTPStatusError("GitHub SHA256SUMS fallback", sumResp, sumBody)
	}

	wantAsset := expectedAssetFilename(tag, goos, goarch)
	if _, err := parseSHA256SUMS(sumBody, wantAsset); err != nil {
		return cachedRelease{}, fmt.Errorf("%w: %v", errReleaseAssetPending, err)
	}

	assetName := ""
	assetURL := ""
	if wantAsset != "" {
		assetName = wantAsset
		assetURL = dlBase + "/" + url.PathEscape(tag) + "/" + url.PathEscape(wantAsset)
		if err := isAllowedUpdateURL(assetURL, allowLoopback); err != nil {
			return cachedRelease{}, err
		}
	}

	return cachedRelease{
		LatestVersion:        tag,
		ReleaseURL:           releaseURL,
		ReleaseNotes:         notes,
		PublishedAt:          publishedAt,
		AssetName:            assetName,
		AssetURL:             assetURL,
		AssetSize:            0,
		ChecksumsURL:         checksumsURL,
		ChecksumsUnavailable: false,
		CheckedAt:            s.nowFunc().UTC().Format(time.RFC3339),
	}, nil
}

func sanitizeGitHubReleaseURL(rawURL, tag string) string {
	rawURL = strings.TrimSpace(rawURL)
	if strings.HasPrefix(rawURL, "https://github.com/") {
		if u, err := url.Parse(rawURL); err == nil &&
			strings.EqualFold(u.Scheme, "https") &&
			strings.EqualFold(u.Host, "github.com") &&
			u.User == nil {
			return rawURL
		}
	}
	return DefaultReleaseTagBaseURL + "/" + url.PathEscape(tag)
}

func (s *Service) CheckNow(ctx context.Context) (Status, error) {
	s.mu.Lock()
	if s.checking {
		done := s.checkDone
		errPtr := s.checkErr
		s.mu.Unlock()
		if done != nil {
			select {
			case <-done:
			case <-ctx.Done():
				return s.Status(ctx), ctx.Err()
			}
		}
		var waitErr error
		if errPtr != nil {
			waitErr = *errPtr
		}
		return s.Status(ctx), waitErr
	}
	done := make(chan struct{})
	errPtr := new(error)
	s.checking = true
	s.checkDone = done
	s.checkErr = errPtr
	s.lastError = ""
	cur := s.currentVersion
	goos, goarch := s.goos, s.goarch
	apiURL := s.releaseAPIURL
	allowLoopback := s.allowLoopbackTest
	fallbackHTMLURL, fallbackDLBase, mirrorURL, hasWebFallback, hasMirrorFallback := s.fallbackEndpointsLocked(apiURL)
	s.mu.Unlock()

	var (
		checkErr error
		finished bool
	)
	finish := func(err error) {
		if finished {
			return
		}
		finished = true
		*errPtr = err
		s.mu.Lock()
		s.checking = false
		if s.checkDone == done {
			s.checkDone = nil
			s.checkErr = nil
		}
		s.mu.Unlock()
		close(done)
	}
	defer func() {
		if !finished {
			finish(checkErr)
		}
	}()

	checkErr = s.runCheckNow(
		ctx, cur, goos, goarch, apiURL,
		fallbackHTMLURL, fallbackDLBase, mirrorURL,
		hasWebFallback, hasMirrorFallback, allowLoopback,
	)
	finish(checkErr)
	return s.Status(ctx), checkErr
}

func (s *Service) runCheckNow(
	ctx context.Context,
	cur, goos, goarch, apiURL string,
	fallbackHTMLURL, fallbackDLBase, mirrorURL string,
	hasWebFallback, hasMirrorFallback, allowLoopback bool,
) error {
	if err := isAllowedUpdateURL(apiURL, allowLoopback); err != nil {
		s.recordCheckError("api", err, false)
		return err
	}

	client, proxyRaw := s.httpClient(ctx, 25*time.Second)
	defer client.CloseIdleConnections()
	proxied := proxyRaw != ""

	// Tier 1: GitHub Releases API (short bounded timeout to preserve fallback budget).
	var apiErr error
	var body []byte
	apiCtx, cancelAPI := probeContext(ctx, apiProbeTimeout)
	req, err := http.NewRequestWithContext(apiCtx, http.MethodGet, apiURL, nil)
	if err != nil {
		cancelAPI()
		s.recordCheckError("api", err, proxied)
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", updateUserAgent)

	resp, doErr := client.Do(req)
	if doErr != nil {
		apiErr = doErr
	} else {
		var readErr error
		body, readErr = io.ReadAll(io.LimitReader(resp.Body, 2<<20))
		resp.Body.Close()
		if readErr != nil {
			apiErr = readErr
		} else if resp.StatusCode != http.StatusOK {
			apiErr = newGitHubHTTPStatusError("GitHub release check", resp, body)
		}
	}
	cancelAPI()

	if apiErr != nil {
		if ctx.Err() == nil && (hasWebFallback || hasMirrorFallback) && shouldFallbackCheckError(apiErr) {
			_, fbErr := s.checkViaFallbackTiers(
				ctx, client, cur, goos, goarch,
				fallbackHTMLURL, fallbackDLBase, mirrorURL,
				hasWebFallback, hasMirrorFallback, allowLoopback, proxied, apiErr,
			)
			return fbErr
		}
		s.recordCheckError("api", apiErr, proxied)
		return apiErr
	}

	var dto githubReleaseDTO
	if err := json.Unmarshal(body, &dto); err != nil {
		s.recordCheckError("api", err, proxied)
		return err
	}
	if dto.Draft || dto.Prerelease {
		err = fmt.Errorf("%w: draft or prerelease release is not eligible", errInvalidReleaseTag)
		s.recordCheckError("api", err, proxied)
		return err
	}
	tag := strings.TrimSpace(dto.TagName)
	if tag == "" {
		err = errors.New("latest release missing tag_name")
		s.recordCheckError("api", err, proxied)
		return err
	}
	if !buildinfo.IsOfficialReleaseVersion(tag) {
		err = fmt.Errorf("%w: %s", errInvalidReleaseTag, tag)
		s.recordCheckError("api", err, proxied)
		return err
	}
	dto.TagName = tag

	assetName, assetURL, assetSize, checksumsURL := matchPlatformAsset(dto, goos, goarch)
	notes := strings.TrimSpace(dto.Body)
	if len(notes) > 4000 {
		notes = notes[:4000] + "\n…"
	}
	c := cachedRelease{
		LatestVersion:        tag,
		ReleaseURL:           sanitizeGitHubReleaseURL(dto.HTMLURL, tag),
		ReleaseNotes:         notes,
		PublishedAt:          strings.TrimSpace(dto.PublishedAt),
		AssetName:            assetName,
		AssetURL:             assetURL,
		AssetSize:            assetSize,
		ChecksumsURL:         checksumsURL,
		ChecksumsUnavailable: false,
		CheckedAt:            s.nowFunc().UTC().Format(time.RFC3339),
	}
	s.mu.Lock()
	s.cached = c
	s.evictedCached = cachedRelease{}
	s.lastError = ""
	s.autoCheckFailures = 0
	s.lastAutoFailAt = time.Time{}
	s.mu.Unlock()
	s.saveCached(ctx, c)
	return nil
}

func (s *Service) checkViaFallbackTiers(
	ctx context.Context,
	client *http.Client,
	cur, goos, goarch string,
	fallbackHTMLURL, fallbackDLBase, mirrorURL string,
	hasWebFallback, hasMirrorFallback, allowLoopback, proxied bool,
	apiErr error,
) (Status, error) {
	var (
		tag             string
		releaseURL      string
		publishedAt     string
		notes           string
		discoveredPhase string
		lastPhase       = "api"
		lastErr         = apiErr
	)

	// Tier 2: GitHub Releases web 302 redirect (no API quota).
	if hasWebFallback {
		webTag, webErr := s.resolveTagViaGitHubWebRedirect(ctx, client, fallbackHTMLURL, allowLoopback)
		if webErr == nil {
			tag = webTag
			releaseURL = DefaultReleaseTagBaseURL + "/" + url.PathEscape(webTag)
			notes = fallbackReleaseNotesNotice
			discoveredPhase = "web_redirect"
		} else {
			lastPhase = "web_redirect"
			lastErr = webErr
			if !hasMirrorFallback || ctx.Err() != nil || !shouldFallbackCheckError(webErr) {
				s.recordCheckError(lastPhase, lastErr, proxied)
				return s.Status(ctx), lastErr
			}
		}
	}

	// Tier 3: Read-only mirror latest.json discovery (version discovery ONLY; downloads stay strictly on GitHub).
	if tag == "" && hasMirrorFallback && ctx.Err() == nil {
		mTag, mReleaseURL, mPublishedAt, mErr := s.resolveTagViaMirrorJSON(ctx, client, mirrorURL, allowLoopback)
		if mErr != nil {
			s.recordCheckError("mirror_json", mErr, proxied)
			return s.Status(ctx), mErr
		}
		tag = mTag
		releaseURL = mReleaseURL
		publishedAt = mPublishedAt
		notes = mirrorReleaseNotesNotice
		discoveredPhase = "mirror_json"
	}

	if tag == "" {
		s.recordCheckError(lastPhase, lastErr, proxied)
		return s.Status(ctx), lastErr
	}

	// Verify platform asset & SHA256SUMS strictly from GitHub Release download host.
	fallbackCache, sumErr := s.fetchChecksumsForTag(ctx, client, tag, releaseURL, publishedAt, notes, goos, goarch, fallbackDLBase, allowLoopback)
	if sumErr == nil {
		s.mu.Lock()
		s.cached = fallbackCache
		s.evictedCached = cachedRelease{}
		s.lastError = ""
		s.autoCheckFailures = 0
		s.lastAutoFailAt = time.Time{}
		s.mu.Unlock()
		s.saveCached(ctx, fallbackCache)

		meta := map[string]any{
			"phase":   discoveredPhase,
			"proxied": proxied,
			"version": fallbackCache.LatestVersion,
		}
		if apiStatus := httpStatusFromErr(apiErr); apiStatus > 0 {
			meta["httpStatus"] = apiStatus
		}
		diagnostics.Default().Record(diagnostics.Event{
			Level:     diagnostics.LevelInfo,
			Component: "updater",
			Stage:     "update_check",
			Action:    "fallback_ok",
			Detail:    fmt.Sprintf("resolved %s via %s fallback after API %s", fallbackCache.LatestVersion, discoveredPhase, diagnostics.ClassifyError(apiErr)),
			Meta:      meta,
		})
		return s.Status(ctx), nil
	}

	if errors.Is(sumErr, errReleaseAssetPending) {
		s.recordCheckError("checksums", sumErr, proxied)
		return s.Status(ctx), sumErr
	}

	// SHA256SUMS fetch failed (blocked/network/5xx/403/429): preserve discovered official release!
	cmp := CompareVersions(tag, cur)
	if cmp > 0 {
		partial := cachedRelease{
			LatestVersion:        tag,
			ReleaseURL:           releaseURL,
			ReleaseNotes:         notes,
			PublishedAt:          publishedAt,
			ChecksumsUnavailable: true,
			CheckedAt:            s.nowFunc().UTC().Format(time.RFC3339),
		}
		cleanWarn := UpdateError("已发现新版本，但校验文件下载受阻", sumErr).Error()
		s.mu.Lock()
		s.cached = partial
		s.evictedCached = cachedRelease{}
		s.lastError = cleanWarn
		s.autoCheckFailures = 0
		s.lastAutoFailAt = time.Time{}
		s.mu.Unlock()
		s.saveCached(ctx, partial)

		fbMeta := map[string]any{
			"phase":   discoveredPhase,
			"proxied": proxied,
			"version": tag,
		}
		if apiStatus := httpStatusFromErr(apiErr); apiStatus > 0 {
			fbMeta["httpStatus"] = apiStatus
		}
		diagnostics.Default().Record(diagnostics.Event{
			Level:     diagnostics.LevelInfo,
			Component: "updater",
			Stage:     "update_check",
			Action:    "fallback_ok",
			Detail:    fmt.Sprintf("discovered %s via %s fallback", tag, discoveredPhase),
			Meta:      fbMeta,
		})

		sumMeta := map[string]any{
			"phase":   "checksums",
			"proxied": proxied,
			"version": tag,
		}
		if sumStatus := httpStatusFromErr(sumErr); sumStatus > 0 {
			sumMeta["httpStatus"] = sumStatus
		}
		diagnostics.Default().Record(diagnostics.Event{
			Level:     diagnostics.LevelWarn,
			Component: "updater",
			Stage:     "update_check",
			Action:    "checksums_unavailable",
			Code:      diagnostics.ClassifyError(sumErr),
			Detail:    cleanWarn,
			Meta:      sumMeta,
		})
		return s.Status(ctx), nil
	}

	if cmp == 0 {
		same := cachedRelease{
			LatestVersion:        tag,
			ReleaseURL:           releaseURL,
			ReleaseNotes:         notes,
			PublishedAt:          publishedAt,
			ChecksumsUnavailable: false,
			CheckedAt:            s.nowFunc().UTC().Format(time.RFC3339),
		}
		s.mu.Lock()
		s.cached = same
		s.evictedCached = cachedRelease{}
		s.lastError = ""
		s.autoCheckFailures = 0
		s.lastAutoFailAt = time.Time{}
		s.mu.Unlock()
		s.saveCached(ctx, same)
		diagnostics.Default().Record(diagnostics.Event{
			Level:     diagnostics.LevelInfo,
			Component: "updater",
			Stage:     "update_check",
			Action:    "fallback_ok",
			Detail:    fmt.Sprintf("confirmed up-to-date %s via %s fallback", tag, discoveredPhase),
			Meta: map[string]any{
				"phase":   discoveredPhase,
				"proxied": proxied,
				"version": tag,
			},
		})
		return s.Status(ctx), nil
	}

	s.recordCheckError("checksums", sumErr, proxied)
	return s.Status(ctx), sumErr
}

func (s *Service) recordError(err error) {
	s.recordCheckError("api", err, false)
}

func (s *Service) recordCheckError(phase string, err error, proxied bool) {
	clean := UpdateError("检查更新失败", err).Error()
	s.mu.Lock()
	s.lastError = clean
	s.mu.Unlock()
	meta := map[string]any{
		"phase":   phase,
		"proxied": proxied,
	}
	if status := httpStatusFromErr(err); status > 0 {
		meta["httpStatus"] = status
	}
	diagnostics.Default().Record(diagnostics.Event{
		Level:     diagnostics.LevelWarn,
		Component: "updater",
		Stage:     "update_check",
		Action:    "check",
		Code:      diagnostics.ClassifyError(err),
		Detail:    clean,
		Meta:      meta,
	})
}

func expectedAssetFilename(tagName, goos, goarch string) string {
	switch goos {
	case "android":
		return "mangaalpha-arm64.apk"
	case "windows":
		return fmt.Sprintf("mangaalpha_%s_windows_%s.zip", tagName, goarch)
	case "linux", "darwin":
		return fmt.Sprintf("mangaalpha_%s_%s_%s.tar.gz", tagName, goos, goarch)
	default:
		return ""
	}
}

func matchPlatformAsset(dto githubReleaseDTO, goos, goarch string) (name, url string, size int64, checksumsURL string) {
	wantName := expectedAssetFilename(dto.TagName, goos, goarch)
	for _, a := range dto.Assets {
		if a.Name == "SHA256SUMS" {
			checksumsURL = a.BrowserDownloadURL
		}
		if wantName != "" && a.Name == wantName {
			name = a.Name
			url = a.BrowserDownloadURL
			size = a.Size
		}
	}
	return name, url, size, checksumsURL
}

// StartSelfUpdate validates eligibility, acquires the single-instance update lock,
// and launches the background download -> SHA256SUMS verify -> extract -> --version verify
// -> optional DB backup -> shutdown/restart handoff pipeline.
func (s *Service) StartSelfUpdate(ctx context.Context, req ApplyRequest) (Status, error) {
	if s == nil {
		return Status{}, ErrSelfUpdateUnsupported
	}
	reqVer := strings.TrimSpace(req.Version)
	if reqVer == "" {
		return Status{}, ErrVersionRequired
	}
	s.mu.Lock()
	if s.applyActive || s.selfUpdateState == SelfUpdateStateRestarting || s.selfUpdateState == SelfUpdateStateInstalling {
		s.mu.Unlock()
		return s.Status(ctx), ErrSelfUpdateInProgress
	}

	cur := s.currentVersion
	c := s.cached
	goos, goarch, inDocker := s.goos, s.goarch, s.inDocker
	allowLoopback := s.allowLoopbackTest
	capRes := s.detectCapabilityLocked(goos, goarch, cur, inDocker)
	if !capRes.Supported {
		s.mu.Unlock()
		return Status{}, fmt.Errorf("%w: %s", ErrSelfUpdateUnsupported, capRes.Reason)
	}
	if c.LatestVersion == "" || CompareVersions(c.LatestVersion, cur) <= 0 {
		s.mu.Unlock()
		return Status{}, ErrNoUpdateAvailable
	}
	if normalizeVersionTag(reqVer) != normalizeVersionTag(c.LatestVersion) {
		s.mu.Unlock()
		return Status{}, fmt.Errorf("%w: 请求版本与最新检测版本不一致，请刷新后重试", ErrVersionMismatch)
	}
	if !buildinfo.IsOfficialReleaseVersion(c.LatestVersion) {
		s.mu.Unlock()
		return Status{}, fmt.Errorf("%w: 目标版本不是正式发布版本", ErrSelfUpdateUnsupported)
	}
	if c.ChecksumsUnavailable {
		s.mu.Unlock()
		return Status{}, fmt.Errorf("%w: 校验文件（SHA256SUMS）下载受阻，请配置代理并重新检查更新后再试", ErrSelfUpdateUnsupported)
	}
	expectedAsset := expectedAssetFilename(c.LatestVersion, goos, goarch)
	if c.AssetURL == "" || c.ChecksumsURL == "" || c.AssetName == "" || (expectedAsset != "" && c.AssetName != expectedAsset) {
		s.mu.Unlock()
		return Status{}, fmt.Errorf("%w: 最新发布版本缺少适配 %s/%s 的安装包或校验文件", ErrSelfUpdateUnsupported, goos, goarch)
	}
	if err := isAllowedUpdateURL(c.AssetURL, allowLoopback); err != nil {
		s.mu.Unlock()
		return Status{}, fmt.Errorf("%w: 安装包下载地址未通过安全校验", ErrSelfUpdateUnsupported)
	}
	if err := isAllowedUpdateURL(c.ChecksumsURL, allowLoopback); err != nil {
		s.mu.Unlock()
		return Status{}, fmt.Errorf("%w: 校验文件下载地址未通过安全校验", ErrSelfUpdateUnsupported)
	}

	backupDir := s.backupRootDirLocked()
	dataDir := s.effectiveDataDirLocked()
	freeSpaceFn := s.freeSpaceFn
	s.mu.Unlock()

	if req.BackupDB {
		if s.store == nil || s.store.Path() == "" || dataDir == "" {
			return Status{}, fmt.Errorf("%w: 数据库路径未就绪，无法创建备份", ErrInsufficientDiskSpace)
		}
		if err := checkBackupSpace(s.store.DatabaseSizeBytes(), backupDir, freeSpaceFn); err != nil {
			return Status{}, err
		}
	}

	s.mu.Lock()
	if s.applyActive || s.selfUpdateState == SelfUpdateStateRestarting || s.selfUpdateState == SelfUpdateStateInstalling {
		s.mu.Unlock()
		return s.Status(ctx), ErrSelfUpdateInProgress
	}
	s.applyActive = true
	s.selfUpdateState = SelfUpdateStateDownloading
	s.selfUpdateTarget = c.LatestVersion
	s.selfUpdateProgress = 0
	s.selfUpdateTotal = c.AssetSize
	s.selfUpdateMessage = fmt.Sprintf("正在下载 %s 更新包…", c.LatestVersion)
	s.selfUpdateError = ""
	s.selfUpdateBackup = ""
	frozen := c
	s.applyWG.Add(1)
	s.mu.Unlock()

	go s.runSelfUpdate(frozen, capRes, req.BackupDB, cur, goos, goarch, dataDir)
	return s.Status(ctx), nil
}

func RequiredBackupSpaceBytes(dbSize int64) int64 {
	if dbSize < 0 {
		dbSize = 0
	}
	return dbSize + (dbSize+4)/5 + backupExtraBufferBytes
}

func checkBackupSpace(dbSize int64, backupDir string, freeSpaceFn func(string) (int64, error)) error {
	if freeSpaceFn == nil || backupDir == "" {
		return nil
	}
	free, err := freeSpaceFn(backupDir)
	if err != nil {
		return fmt.Errorf("%w: %s", ErrInsufficientDiskSpace, UpdateError("检测备份目录可用空间失败", err))
	}
	need := RequiredBackupSpaceBytes(dbSize)
	if free < need {
		return fmt.Errorf("%w: 备份目录磁盘空间不足（剩余 %s，至少需要 %s）", ErrInsufficientDiskSpace, formatBytesHuman(free), formatBytesHuman(need))
	}
	return nil
}

func (s *Service) setSelfUpdateProgress(state, msg string, done, total int64) {
	s.mu.Lock()
	s.selfUpdateState = state
	s.selfUpdateMessage = msg
	if done >= 0 {
		s.selfUpdateProgress = done
	}
	if total >= 0 {
		s.selfUpdateTotal = total
	}
	s.mu.Unlock()
}

func (s *Service) failSelfUpdate(err error) {
	clean := err.Error()
	s.mu.Lock()
	s.applyActive = false
	s.selfUpdateState = SelfUpdateStateFailed
	s.selfUpdateError = clean
	s.selfUpdateMessage = clean
	targetVer := s.selfUpdateTarget
	s.mu.Unlock()

	diagnostics.Default().Record(diagnostics.Event{
		Level:     diagnostics.LevelError,
		Component: "updater",
		Stage:     "self_update",
		Action:    "failed",
		Code:      diagnostics.ClassifyError(err),
		Detail:    clean,
		Meta:      map[string]any{"targetVersion": targetVer},
	})
}

func (s *Service) runSelfUpdate(
	rel cachedRelease,
	capRes SelfUpdateCapability,
	backupDB bool,
	fromVer, goos, goarch, dataDir string,
) {
	defer s.applyWG.Done()

	var stagingParent string
	if capRes.Layout == LayoutSymlinkCurrent {
		// The staged executable and the new version directory must share a mount.
		stagingParent = capRes.ReleasesDir
	} else {
		stagingParent = filepath.Dir(capRes.TargetBinPath)
	}
	stagingDir, err := os.MkdirTemp(stagingParent, StagingDirPrefix)
	if err != nil {
		s.failSelfUpdate(UpdateError("创建更新暂存目录失败", err))
		return
	}
	cleanupStaging := true
	cleanupNow := func() {
		if cleanupStaging && stagingDir != "" {
			_ = os.RemoveAll(stagingDir)
			cleanupStaging = false
		}
	}
	defer cleanupNow()
	failWithCleanup := func(err error) {
		cleanupNow()
		s.failSelfUpdate(err)
	}

	ctx, cancel := context.WithTimeout(s.ctx, 12*time.Minute)
	defer cancel()

	client, _ := s.httpClient(ctx, 10*time.Minute)
	defer client.CloseIdleConnections()
	expectedHex, err := fetchExpectedSHA256(ctx, client, rel.ChecksumsURL, rel.AssetName)
	if err != nil {
		failWithCleanup(UpdateError("获取或解析 SHA256SUMS 失败", err))
		return
	}

	archivePath := filepath.Join(stagingDir, sanitizePathToken(rel.LatestVersion)+"-"+filepath.Base(rel.AssetName))
	if err := s.downloadReleaseArchive(ctx, client, rel.AssetURL, archivePath, rel.AssetSize, expectedHex); err != nil {
		failWithCleanup(UpdateError("下载更新包失败", err))
		return
	}

	verifyDone, verifyTotal := rel.AssetSize, rel.AssetSize
	if verifyTotal <= 0 {
		verifyDone, verifyTotal = -1, -1
	}
	s.setSelfUpdateProgress(SelfUpdateStateVerifying, "正在核验安装包 SHA-256 与目录结构…", verifyDone, verifyTotal)
	if actualHex, err := sha256File(archivePath); err != nil {
		failWithCleanup(UpdateError("读取更新包以校验 SHA-256 失败", err))
		return
	} else if actualHex != expectedHex {
		failWithCleanup(errUpdateChecksumMismatch)
		return
	}

	// Inside release archives the binary is always mangaalpha / mangaalpha.exe;
	// symlink_current preserves the deployed BinaryName when installing into releases/<ver>/.
	binName := expectedReleaseBinaryName(goos)
	stagedBinPath := filepath.Join(stagingDir, binName)
	s.setSelfUpdateProgress(SelfUpdateStateExtracting, "正在解压并校验可执行文件版本…", -1, -1)
	if err := ExtractVerifiedBinary(ctx, archivePath, rel.LatestVersion, goos, goarch, stagedBinPath); err != nil {
		failWithCleanup(UpdateError("解压安装包失败", err))
		return
	}
	// Remove archive immediately after extraction to reclaim disk space before optional DB backup.
	_ = os.Remove(archivePath)

	s.mu.RLock()
	verifyFn := s.verifyBinaryFn
	freeSpaceFn := s.freeSpaceFn
	notifyDelay := s.restartNotifyDelay
	s.mu.RUnlock()
	if verifyFn == nil {
		verifyFn = verifyStagedBinaryVersion
	}
	if err := verifyFn(ctx, stagedBinPath, rel.LatestVersion); err != nil {
		failWithCleanup(UpdateError("新版本程序自检失败", err))
		return
	}

	var backupRelPath string
	var backupAbsPath string
	if backupDB {
		s.setSelfUpdateProgress(SelfUpdateStateBackingUp, "正在创建数据库一致性备份…", -1, -1)
		backupRoot := filepath.Join(dataDir, "backups")
		if err := checkBackupSpace(s.store.DatabaseSizeBytes(), backupRoot, freeSpaceFn); err != nil {
			failWithCleanup(err)
			return
		}
		utcTS := s.nowFunc().UTC().Format("20060102T150405Z")
		folderName := fmt.Sprintf("db-before-self-update-%s-to-%s-%s",
			sanitizePathToken(fromVer), sanitizePathToken(rel.LatestVersion), utcTS)
		backupDir := filepath.Join(backupRoot, folderName)
		backupAbsPath = filepath.Join(backupDir, "fake-komga-115.db")
		backupRelPath = filepath.ToSlash(filepath.Join("backups", folderName, "fake-komga-115.db"))
		if err := s.store.BackupTo(ctx, backupAbsPath); err != nil {
			_ = os.RemoveAll(backupDir)
			failWithCleanup(UpdateError("数据库备份失败", err))
			return
		}
		s.mu.Lock()
		s.selfUpdateBackup = backupRelPath
		s.mu.Unlock()
	}

	s.mu.Lock()
	s.selfUpdateState = SelfUpdateStateInstalling
	s.selfUpdateMessage = fmt.Sprintf("校验完成，准备切换至 %s 并重启服务…", rel.LatestVersion)
	s.mu.Unlock()

	plan := SelfUpdatePlan{
		TargetVersion:   ensureVPrefix(rel.LatestVersion),
		Layout:          capRes.Layout,
		StagedBinPath:   stagedBinPath,
		StagingDir:      stagingDir,
		TargetBinPath:   capRes.TargetBinPath,
		BaseDir:         capRes.BaseDir,
		ReleasesDir:     capRes.ReleasesDir,
		CurrentLinkPath: capRes.CurrentLinkPath,
		BinaryName:      capRes.BinaryName,
		CurrentRelDir:   capRes.CurrentRelDir,
		BackupPath:      backupAbsPath,
	}

	diagnostics.Default().Record(diagnostics.Event{
		Level:     diagnostics.LevelInfo,
		Component: "updater",
		Stage:     "self_update",
		Action:    "ready_to_restart",
		Detail:    fmt.Sprintf("verified %s (%s) ready for handoff", rel.LatestVersion, capRes.Layout),
		Meta:      map[string]any{"layout": capRes.Layout, "backupDb": backupDB},
	})

	s.mu.Lock()
	s.selfUpdateState = SelfUpdateStateRestarting
	s.selfUpdateMessage = fmt.Sprintf("正在平滑重启并切换至 %s…", rel.LatestVersion)
	s.mu.Unlock()

	if notifyDelay > 0 {
		select {
		case <-s.ctx.Done():
			return
		case <-time.After(notifyDelay):
		}
	}

	cleanupStaging = false
	select {
	case s.restartCh <- plan:
	case <-s.ctx.Done():
		_ = os.RemoveAll(stagingDir)
	}
}

func (s *Service) downloadReleaseArchive(
	ctx context.Context,
	client *http.Client,
	assetURL string,
	destPath string,
	hintSize int64,
	expectedHex string,
) error {
	if hintSize > maxSelfUpdateArchiveBytes {
		return fmt.Errorf("安装包体积 (%d 字节) 超过安全上限 (%d 字节)", hintSize, maxSelfUpdateArchiveBytes)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, assetURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", updateUserAgent)
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("下载更新包失败: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return newGitHubHTTPStatusError("下载更新包", resp, nil)
	}
	if resp.ContentLength > maxSelfUpdateArchiveBytes {
		return fmt.Errorf("安装包体积 (%d 字节) 超过安全上限 (%d 字节)", resp.ContentLength, maxSelfUpdateArchiveBytes)
	}

	total := resp.ContentLength
	if total <= 0 {
		total = hintSize
	}

	partPath := destPath + ".part"
	out, err := os.OpenFile(partPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}

	hasher := sha256.New()
	limited := io.LimitReader(resp.Body, maxSelfUpdateArchiveBytes+1)
	buf := make([]byte, 128<<10)
	var downloaded int64
	var lastUpdate time.Time

	for {
		n, rErr := limited.Read(buf)
		if n > 0 {
			if downloaded+int64(n) > maxSelfUpdateArchiveBytes {
				out.Close()
				_ = os.Remove(partPath)
				return fmt.Errorf("安装包体积超过安全上限 (%d 字节)", maxSelfUpdateArchiveBytes)
			}
			if _, wErr := out.Write(buf[:n]); wErr != nil {
				out.Close()
				_ = os.Remove(partPath)
				return wErr
			}
			_, _ = hasher.Write(buf[:n])
			downloaded += int64(n)
			now := time.Now()
			if lastUpdate.IsZero() || now.Sub(lastUpdate) >= 120*time.Millisecond {
				lastUpdate = now
				s.setSelfUpdateProgress(SelfUpdateStateDownloading, "正在下载更新包…", downloaded, total)
			}
		}
		if rErr == io.EOF {
			break
		}
		if rErr != nil {
			out.Close()
			_ = os.Remove(partPath)
			return fmt.Errorf("下载更新包中断: %w", rErr)
		}
	}
	s.setSelfUpdateProgress(SelfUpdateStateDownloading, "下载完成，准备校验…", downloaded, max(total, downloaded))

	if err := out.Close(); err != nil {
		_ = os.Remove(partPath)
		return err
	}
	actualHex := hex.EncodeToString(hasher.Sum(nil))
	if actualHex != expectedHex {
		_ = os.Remove(partPath)
		return errUpdateChecksumMismatch
	}
	if err := os.Rename(partPath, destPath); err != nil {
		_ = os.Remove(partPath)
		return err
	}
	return nil
}

// DownloadVerifiedAsset downloads the matched platform asset (e.g. mangaalpha-arm64.apk)
// reusing the configured Bangumi proxy (or direct if unset) and strictly verifies its
// SHA-256 against the Release's SHA256SUMS file before moving it into destDir.
func (s *Service) DownloadVerifiedAsset(
	ctx context.Context,
	destDir string,
	onProgress func(downloaded, total int64),
) (string, error) {
	st := s.Status(ctx)
	if st.AssetURL == "" || st.AssetName == "" {
		var err error
		st, err = s.CheckNow(ctx)
		if err != nil {
			return "", err
		}
	}
	if st.ChecksumsUnavailable {
		return "", errors.New("SHA256SUMS download is unavailable; refusing unverified download")
	}
	if st.AssetURL == "" || st.AssetName == "" {
		return "", errors.New("no downloadable package found for this platform")
	}
	if st.ChecksumsURL == "" {
		return "", errors.New("SHA256SUMS not found in latest release; refusing unverified download")
	}

	s.mu.RLock()
	allowLoopback := s.allowLoopbackTest
	s.mu.RUnlock()
	if err := isAllowedUpdateURL(st.ChecksumsURL, allowLoopback); err != nil {
		return "", err
	}
	if err := isAllowedUpdateURL(st.AssetURL, allowLoopback); err != nil {
		return "", err
	}

	client, proxyRaw := s.httpClient(ctx, 10*time.Minute)
	defer client.CloseIdleConnections()
	expectedHex, err := fetchExpectedSHA256(ctx, client, st.ChecksumsURL, st.AssetName)
	if err != nil {
		return "", fmt.Errorf("fetch SHA256SUMS: %s", bangumi.SanitizeProxyError(err, proxyRaw))
	}

	if err := os.MkdirAll(destDir, 0o700); err != nil {
		return "", err
	}
	safeVer := sanitizePathToken(st.LatestVersion)
	finalPath := filepath.Join(destDir, safeVer+"-"+filepath.Base(st.AssetName))
	if existingHex, hErr := sha256File(finalPath); hErr == nil && existingHex == expectedHex {
		if onProgress != nil {
			if info, sErr := os.Stat(finalPath); sErr == nil {
				onProgress(info.Size(), info.Size())
			}
		}
		return finalPath, nil
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, st.AssetURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", updateUserAgent)
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("download update package: %s", bangumi.SanitizeProxyError(err, proxyRaw))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download update package returned HTTP %d", resp.StatusCode)
	}
	if resp.ContentLength > maxSelfUpdateArchiveBytes {
		return "", fmt.Errorf("update package exceeds max size limit (%d bytes)", maxSelfUpdateArchiveBytes)
	}

	tmpPath := finalPath + ".part"
	out, err := os.OpenFile(tmpPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return "", err
	}
	total := resp.ContentLength
	if total <= 0 {
		total = st.AssetSize
	}
	hasher := sha256.New()
	limited := io.LimitReader(resp.Body, maxSelfUpdateArchiveBytes+1)
	buf := make([]byte, 128<<10)
	var downloaded int64
	for {
		n, rErr := limited.Read(buf)
		if n > 0 {
			if downloaded+int64(n) > maxSelfUpdateArchiveBytes {
				out.Close()
				_ = os.Remove(tmpPath)
				return "", fmt.Errorf("update package exceeds max size limit (%d bytes)", maxSelfUpdateArchiveBytes)
			}
			if _, wErr := out.Write(buf[:n]); wErr != nil {
				out.Close()
				_ = os.Remove(tmpPath)
				return "", wErr
			}
			_, _ = hasher.Write(buf[:n])
			downloaded += int64(n)
			if onProgress != nil {
				onProgress(downloaded, total)
			}
		}
		if rErr == io.EOF {
			break
		}
		if rErr != nil {
			out.Close()
			_ = os.Remove(tmpPath)
			return "", fmt.Errorf("download interrupted: %s", bangumi.SanitizeProxyError(rErr, proxyRaw))
		}
	}
	if err := out.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return "", err
	}

	actualHex := hex.EncodeToString(hasher.Sum(nil))
	if actualHex != expectedHex {
		_ = os.Remove(tmpPath)
		return "", fmt.Errorf("SHA256 verification failed for %s", st.AssetName)
	}
	if err := os.Rename(tmpPath, finalPath); err != nil {
		_ = os.Remove(tmpPath)
		return "", err
	}
	diagnostics.Default().Record(diagnostics.Event{
		Level:     diagnostics.LevelInfo,
		Component: "updater",
		Stage:     "update_download",
		Action:    "verified",
		Detail:    fmt.Sprintf("downloaded and verified %s (%s)", st.AssetName, st.LatestVersion),
	})
	return finalPath, nil
}

func fetchExpectedSHA256(ctx context.Context, client *http.Client, checksumsURL, assetName string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, checksumsURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", updateUserAgent)
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	raw, readErr := io.ReadAll(io.LimitReader(resp.Body, 512<<10))
	resp.Body.Close()
	if readErr != nil {
		return "", readErr
	}
	if resp.StatusCode != http.StatusOK {
		return "", newGitHubHTTPStatusError("SHA256SUMS", resp, raw)
	}
	return parseSHA256SUMS(raw, assetName)
}

func parseSHA256SUMS(raw []byte, assetName string) (string, error) {
	var matched string
	var validEntries int
	for _, line := range strings.Split(string(raw), "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) < 2 {
			continue
		}
		hash := strings.ToLower(fields[0])
		name := strings.TrimPrefix(fields[1], "*")
		if !isValidSHA256Hex(hash) {
			continue
		}
		validEntries++
		if assetName != "" && name == assetName {
			if matched != "" && matched != hash {
				return "", fmt.Errorf("conflicting SHA256SUMS entries for %s", assetName)
			}
			matched = hash
		}
	}
	if assetName == "" {
		if validEntries == 0 {
			return "", errors.New("SHA256SUMS has no valid entries")
		}
		return "", nil
	}
	if matched != "" {
		return matched, nil
	}
	return "", fmt.Errorf("%s not listed in SHA256SUMS", assetName)
}

func isValidSHA256Hex(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func sha256File(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func sanitizePathToken(raw string) string {
	s := strings.Map(func(r rune) rune {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '-' || r == '_' {
			return r
		}
		return '_'
	}, strings.TrimSpace(raw))
	if s == "" || s == "." || s == ".." {
		return "unknown"
	}
	return s
}

func formatBytesHuman(n int64) string {
	if n < 1024 {
		return fmt.Sprintf("%d B", n)
	}
	units := []string{"KiB", "MiB", "GiB", "TiB"}
	v := float64(n)
	for _, u := range units {
		v /= 1024
		if v < 1024 || u == "TiB" {
			return fmt.Sprintf("%.1f %s", v, u)
		}
	}
	return fmt.Sprintf("%d B", n)
}

type parsedSemver struct {
	major      int
	minor      int
	patch      int
	prerelease string
	valid      bool
}

func parseSemver(raw string) parsedSemver {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(strings.TrimPrefix(s, "v"), "V")
	if idx := strings.IndexByte(s, '+'); idx >= 0 {
		s = s[:idx]
	}
	pre := ""
	if idx := strings.IndexByte(s, '-'); idx >= 0 {
		pre = s[idx+1:]
		s = s[:idx]
	}
	parts := strings.Split(s, ".")
	if len(parts) < 2 || len(parts) > 3 {
		return parsedSemver{}
	}
	maj, err1 := strconv.Atoi(parts[0])
	min, err2 := strconv.Atoi(parts[1])
	pat := 0
	var err3 error
	if len(parts) == 3 {
		pat, err3 = strconv.Atoi(parts[2])
	}
	if err1 != nil || err2 != nil || err3 != nil || maj < 0 || min < 0 || pat < 0 {
		return parsedSemver{}
	}
	return parsedSemver{major: maj, minor: min, patch: pat, prerelease: pre, valid: true}
}

func normalizeVersionTag(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(strings.TrimPrefix(s, "v"), "V")
	return s
}

func ensureVPrefix(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if strings.HasPrefix(s, "v") || strings.HasPrefix(s, "V") {
		return "v" + s[1:]
	}
	return "v" + s
}

// CompareVersions compares two SemVer strings (v2.5.0 > v2.5.0-preview.1 > v2.4.0).
// Returns >0 if a > b, <0 if a < b, 0 if equal or unparseable.
func CompareVersions(a, b string) int {
	pa := parseSemver(a)
	pb := parseSemver(b)
	if !pa.valid || !pb.valid {
		return 0
	}
	if pa.major != pb.major {
		if pa.major > pb.major {
			return 1
		}
		return -1
	}
	if pa.minor != pb.minor {
		if pa.minor > pb.minor {
			return 1
		}
		return -1
	}
	if pa.patch != pb.patch {
		if pa.patch > pb.patch {
			return 1
		}
		return -1
	}
	// Stable release beats prerelease of the same version.
	if pa.prerelease == "" && pb.prerelease != "" {
		return 1
	}
	if pa.prerelease != "" && pb.prerelease == "" {
		return -1
	}
	if pa.prerelease == pb.prerelease {
		return 0
	}
	if pa.prerelease > pb.prerelease {
		return 1
	}
	return -1
}
