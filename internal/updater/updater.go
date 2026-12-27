package updater

// INVARIANT(§5.12)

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
	"unicode/utf8"

	"github.com/xJogger/fake-komga-115/internal/bangumi"
	"github.com/xJogger/fake-komga-115/internal/buildinfo"
	"github.com/xJogger/fake-komga-115/internal/database"
	"github.com/xJogger/fake-komga-115/internal/diagnostics"
	"github.com/xJogger/fake-komga-115/internal/releasesig"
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
	maxMirrorJSONBytes        = 16 << 10  // 16 KiB
	backupExtraBufferBytes    = 64 << 20  // 64 MiB
)

var (
	apiProbeTimeout         = 10 * time.Second
	webRedirectProbeTimeout = 10 * time.Second
	mirrorProbeTimeout      = 5 * time.Second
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
	errReleaseTagMismatch     = errors.New("release tag does not match discovered version")
	errUntrustedUpdateURL     = errors.New("untrusted update URL")
	errUntrustedMirrorURL     = errors.New("untrusted mirror URL")
	errMirrorResponseInvalid  = errors.New("invalid mirror latest response")
	ErrVersionMismatch        = errors.New("requested version does not match latest checked release")
	ErrInsufficientDiskSpace  = errors.New("insufficient disk space for database backup")
)

// allowedUpdateHosts strictly locks release archives, SHA256SUMS, and GitHub API/web probes
// to official GitHub hosts. NEVER add malpha.cc or third-party mirrors here.
var allowedUpdateHosts = map[string]bool{
	"github.com":                            true,
	"api.github.com":                        true,
	"objects.githubusercontent.com":         true,
	"release-assets.githubusercontent.com":  true,
	"github-releases.githubusercontent.com": true,
}

// allowedMirrorHosts is strictly limited to Tier 1 read-only version discovery JSON.
// Executables and SHA256SUMS are physically isolated to allowedUpdateHosts (GitHub).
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
	PointerOnly          bool   `json:"pointerOnly,omitempty"`
	CheckedAt            string `json:"checkedAt"`
}

type Service struct {
	store                        *database.Store
	logger                       *slog.Logger
	dataDir                      string
	releaseAPIURL                string
	releaseHTMLFallbackURL       string
	releaseDownloadBaseURL       string
	mirrorLatestURL              string
	mirrorLatestDisabled         bool
	signedDownloadMirrorBaseURL  string
	signedDownloadMirrorDisabled bool
	releaseSigTrustedKeys        map[string]string
	currentVersion               string
	goos                         string
	goarch                       string
	inDocker                     bool
	nowFunc                      func() time.Time
	envProbe                     *EnvProbe
	allowLoopbackTest            bool
	verifyBinaryFn               func(ctx context.Context, binPath, expectedVersion string) error
	freeSpaceFn                  func(dir string) (int64, error)
	restartNotifyDelay           time.Duration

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

// SetMirrorLatestURL overrides or disables (when empty) the Tier 1 read-only official latest.json discovery URL.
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
	} else if s.cached.LatestVersion != "" && isUnhydratedPointerCache(s.cached, v) {
		s.cached = cachedRelease{}
		s.evictedCached = cachedRelease{}
		clearPersisted = true
	} else if s.cached.LatestVersion == "" && s.evictedCached.LatestVersion != "" &&
		!isStaleCachedRelease(s.evictedCached, v) && !isUnhydratedPointerCache(s.evictedCached, v) {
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

// isUnhydratedPointerCache detects a Tier 1 up-to-date pointer-only cache that became newer
// than currentVersion (e.g. after rolling back to an older binary sharing the same dataDir).
// Such entries lack platform assets/checksums and must be ignored/cleared so a full check runs.
func isUnhydratedPointerCache(c cachedRelease, currentVersion string) bool {
	return c.PointerOnly && c.LatestVersion != "" && CompareVersions(c.LatestVersion, currentVersion) > 0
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
	if isUnhydratedPointerCache(c, cur) {
		s.cached = cachedRelease{}
		s.evictedCached = cachedRelease{}
		s.mu.Unlock()
		s.clearCachedSetting(ctx)
		return
	}
	s.cached = c
	s.evictedCached = cachedRelease{}
	s.mu.Unlock()
}

func (s *Service) saveCached(_ context.Context, c cachedRelease) {
	if s.store == nil {
		return
	}
	raw, err := json.Marshal(c)
	if err != nil {
		return
	}
	// Derive an independent bounded SQLite write timeout from service lifetime s.ctx (not caller
	// probe ctx) so partial discoveries persist cleanly even if the probe deadline just elapsed.
	baseCtx := s.ctx
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	if baseCtx.Err() != nil {
		return
	}
	saveCtx, cancel := context.WithTimeout(baseCtx, 2*time.Second)
	defer cancel()
	if err := s.store.SetSetting(saveCtx, SettingUpdateCacheJSON, string(raw)); err != nil && s.logger != nil {
		s.logger.Debug("updater failed to save cache setting", "error", err)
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
	checkedAt := ""
	if isUnhydratedPointerCache(c, cur) {
		c = cachedRelease{}
	} else {
		// Retain CheckedAt for 24h throttling even when local version is ahead of the mirror
		// (isStaleCachedRelease hides display fields without causing hourly mirror re-polling).
		checkedAt = c.CheckedAt
		if isStaleCachedRelease(c, cur) {
			c = cachedRelease{}
		}
	}
	if checkedAt != "" {
		if t, err := time.Parse(time.RFC3339, checkedAt); err == nil {
			if s.nowFunc().Sub(t) < DefaultCheckInterval {
				return
			}
		}
	}
	// Top-level budget (55s) exceeds worst-case serial probe chain:
	// Tier 1 (5s) + Tier 2 (10s) + Tier 3 (10s) + GitHub SHA256SUMS (10s) + Signed Mirror (6s) = 41s.
	checkCtx, cancel := context.WithTimeout(s.ctx, autoCheckTimeout)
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

	if isStaleCachedRelease(c, cur) || isUnhydratedPointerCache(c, cur) {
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

// isAllowedUpdateURL enforces the GitHub-only download & API host boundary, physically
// isolated from isAllowedMirrorURL so mirror hosts can never serve binaries or SHA256SUMS.
func isAllowedUpdateURL(rawURL string, allowLoopbackTest bool) error {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return fmt.Errorf("%w: empty update URL", errUntrustedUpdateURL)
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" || u.User != nil {
		return fmt.Errorf("%w: invalid update URL", errUntrustedUpdateURL)
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return fmt.Errorf("%w: update URL missing host", errUntrustedUpdateURL)
	}
	if allowLoopbackTest && (host == "127.0.0.1" || host == "localhost" || host == "::1") && (scheme == "http" || scheme == "https") {
		return nil
	}
	if scheme != "https" {
		return fmt.Errorf("%w: update URL must use https: %s", errUntrustedUpdateURL, scheme)
	}
	if !allowedUpdateHosts[host] {
		return fmt.Errorf("%w: untrusted update download host: %s", errUntrustedUpdateURL, host)
	}
	return nil
}

// isAllowedMirrorURL enforces the Tier 1 read-only version discovery host boundary,
// physically isolated from isAllowedUpdateURL.
func isAllowedMirrorURL(rawURL string, allowLoopbackTest bool) error {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return fmt.Errorf("%w: empty mirror URL", errUntrustedMirrorURL)
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.Host == "" || u.User != nil {
		return fmt.Errorf("%w: invalid mirror URL", errUntrustedMirrorURL)
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(u.Hostname())
	if host == "" {
		return fmt.Errorf("%w: mirror URL missing host", errUntrustedMirrorURL)
	}
	if allowLoopbackTest && (host == "127.0.0.1" || host == "localhost" || host == "::1") && (scheme == "http" || scheme == "https") {
		return nil
	}
	if scheme != "https" {
		return fmt.Errorf("%w: mirror URL must use https: %s", errUntrustedMirrorURL, scheme)
	}
	if !allowedMirrorHosts[host] {
		return fmt.Errorf("%w: untrusted mirror host: %s", errUntrustedMirrorURL, host)
	}
	return nil
}

func sanitizeUAToken(raw, fallback string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" || len(s) > 16 {
		return fallback
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' || c == '-') {
			return fallback
		}
	}
	return s
}

// userAgent builds a privacy-free User-Agent strictly from normalized SemVer (or "dev"),
// OS/arch, and runtime type (docker|binary) — never hostnames, IPs, device IDs, or paths.
func (s *Service) userAgent() string {
	var (
		cur      = buildinfo.Version
		goos     = runtime.GOOS
		goarch   = runtime.GOARCH
		inDocker bool
	)
	if s != nil {
		s.mu.RLock()
		cur = s.currentVersion
		goos = s.goos
		goarch = s.goarch
		inDocker = s.inDocker
		s.mu.RUnlock()
	}
	if goos == "" {
		goos = runtime.GOOS
	}
	if goarch == "" {
		goarch = runtime.GOARCH
	}
	ver := "dev"
	if p := parseSemver(cur); p.valid {
		ver = fmt.Sprintf("v%d.%d.%d", p.major, p.minor, p.patch)
	}
	osToken := sanitizeUAToken(goos, "unknown")
	archToken := sanitizeUAToken(goarch, "unknown")
	runtimeKind := "binary"
	if inDocker {
		runtimeKind = "docker"
	}
	return fmt.Sprintf("MangaAlpha/%s (%s/%s; %s)", ver, osToken, archToken, runtimeKind)
}

func truncateUTF8Bytes(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	end := maxBytes
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end]
}

// httpClient constructs an isolated client using only the explicit in-app proxy setting
// (never reading OS/Windows/env proxy settings).
func (s *Service) httpClient(ctx context.Context, timeout time.Duration) (*http.Client, string) {
	proxyRaw := ""
	if s.store != nil {
		if raw, err := s.store.GetSetting(ctx, bangumi.SettingProxyURL); err == nil {
			proxyRaw = strings.TrimSpace(raw)
		}
	}
	hdrTimeout := clampResponseHeaderTimeout(timeout)
	tr, err := bangumi.NewBangumiTransport(proxyRaw, hdrTimeout)
	if err != nil {
		tr, _ = bangumi.NewBangumiTransport("", hdrTimeout)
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
	req.Header.Set("User-Agent", s.userAgent())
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
	req.Header.Set("User-Agent", s.userAgent())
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
		return "", "", "", fmt.Errorf("%w: mirror latest response exceeds size limit", errMirrorResponseInvalid)
	}

	var dto mirrorLatestDTO
	if err := json.Unmarshal(body, &dto); err != nil {
		return "", "", "", fmt.Errorf("%w: decode mirror latest JSON: %v", errMirrorResponseInvalid, err)
	}
	tag = strings.TrimSpace(dto.TagName)
	if tag == "" {
		return "", "", "", fmt.Errorf("%w: mirror latest JSON missing tagName", errMirrorResponseInvalid)
	}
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
	sumReq.Header.Set("User-Agent", s.userAgent())
	sumResp, err := client.Do(sumReq)
	if err != nil {
		return cachedRelease{}, err
	}
	sumBody, sumReadErr := io.ReadAll(io.LimitReader(sumResp.Body, releasesig.MaxManifestBytes+1))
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
	if len(sumBody) > releasesig.MaxManifestBytes {
		return cachedRelease{}, fmt.Errorf("%w: SHA256SUMS exceeds %d bytes", releasesig.ErrMalformedManifest, releasesig.MaxManifestBytes)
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

func releaseTagAPIURL(apiURL, tag string) string {
	trimmed := strings.TrimSpace(apiURL)
	if u, err := url.Parse(trimmed); err == nil && strings.HasSuffix(u.Path, "/releases/latest") {
		u.Path = strings.TrimSuffix(u.Path, "/releases/latest") + "/releases/tags/" + tag
		u.RawPath = ""
		return u.String()
	}
	return trimmed
}

func shouldFallbackMirrorError(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}
	if errors.Is(err, errUntrustedMirrorURL) || errors.Is(err, errInvalidReleaseTag) {
		return false
	}
	if shouldFallbackCheckError(err) {
		return true
	}
	if httpStatusFromErr(err) == http.StatusNotFound {
		return true
	}
	return errors.Is(err, errMirrorResponseInvalid)
}

func shouldDegradeTagAPIError(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) {
		return false
	}
	if errors.Is(err, errInvalidReleaseTag) || errors.Is(err, errReleaseTagMismatch) || errors.Is(err, errUntrustedUpdateURL) {
		return false
	}
	if httpStatusFromErr(err) == http.StatusNotFound {
		return false
	}
	return shouldFallbackCheckError(err)
}

func (s *Service) commitCachedRelease(ctx context.Context, c cachedRelease, lastErr string) {
	s.mu.Lock()
	s.cached = c
	s.evictedCached = cachedRelease{}
	s.lastError = lastErr
	s.autoCheckFailures = 0
	s.lastAutoFailAt = time.Time{}
	s.mu.Unlock()
	s.saveCached(ctx, c)
}

func (s *Service) fetchGitHubReleaseAPI(
	ctx context.Context,
	client *http.Client,
	endpointURL, goos, goarch, expectedTag, fallbackPublishedAt string,
	allowLoopback bool,
) (cachedRelease, error) {
	if err := isAllowedUpdateURL(endpointURL, allowLoopback); err != nil {
		return cachedRelease{}, err
	}

	apiCtx, cancelAPI := probeContext(ctx, apiProbeTimeout)
	defer cancelAPI()

	req, err := http.NewRequestWithContext(apiCtx, http.MethodGet, endpointURL, nil)
	if err != nil {
		return cachedRelease{}, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", s.userAgent())

	resp, err := client.Do(req)
	if err != nil {
		return cachedRelease{}, err
	}
	body, readErr := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	resp.Body.Close()
	if readErr != nil {
		return cachedRelease{}, readErr
	}
	if resp.StatusCode != http.StatusOK {
		return cachedRelease{}, newGitHubHTTPStatusError("GitHub release check", resp, body)
	}

	var dto githubReleaseDTO
	if err := json.Unmarshal(body, &dto); err != nil {
		return cachedRelease{}, err
	}
	if dto.Draft || dto.Prerelease {
		return cachedRelease{}, fmt.Errorf("%w: draft or prerelease release is not eligible", errInvalidReleaseTag)
	}
	tag := strings.TrimSpace(dto.TagName)
	if tag == "" {
		return cachedRelease{}, errors.New("latest release missing tag_name")
	}
	if !buildinfo.IsOfficialReleaseVersion(tag) {
		return cachedRelease{}, fmt.Errorf("%w: %s", errInvalidReleaseTag, tag)
	}
	if expectedTag != "" && normalizeVersionTag(tag) != normalizeVersionTag(expectedTag) {
		return cachedRelease{}, fmt.Errorf("%w: got %s, want %s", errReleaseTagMismatch, tag, expectedTag)
	}
	dto.TagName = tag

	assetName, assetURL, assetSize, checksumsURL := matchPlatformAsset(dto, goos, goarch)
	// Enforce GitHub-only download host boundary for API-supplied asset and checksum URLs.
	if assetURL != "" {
		if err := isAllowedUpdateURL(assetURL, allowLoopback); err != nil {
			return cachedRelease{}, err
		}
	}
	if checksumsURL != "" {
		if err := isAllowedUpdateURL(checksumsURL, allowLoopback); err != nil {
			return cachedRelease{}, err
		}
	}

	notes := strings.TrimSpace(dto.Body)
	if len(notes) > 4000 {
		notes = truncateUTF8Bytes(notes, 4000) + "\n…"
	}
	publishedAt := strings.TrimSpace(dto.PublishedAt)
	if publishedAt == "" {
		publishedAt = fallbackPublishedAt
	}
	return cachedRelease{
		LatestVersion:        tag,
		ReleaseURL:           sanitizeGitHubReleaseURL(dto.HTMLURL, tag),
		ReleaseNotes:         notes,
		PublishedAt:          publishedAt,
		AssetName:            assetName,
		AssetURL:             assetURL,
		AssetSize:            assetSize,
		ChecksumsURL:         checksumsURL,
		ChecksumsUnavailable: false,
		CheckedAt:            s.nowFunc().UTC().Format(time.RFC3339),
	}, nil
}

func (s *Service) runCheckNow(
	ctx context.Context,
	cur, goos, goarch, apiURL string,
	fallbackHTMLURL, fallbackDLBase, mirrorURL string,
	hasWebFallback, hasMirror, allowLoopback bool,
) error {
	client, proxyRaw := s.httpClient(ctx, 25*time.Second)
	defer client.CloseIdleConnections()
	proxied := proxyRaw != ""

	// Tier 1: Official website read-only latest.json (4A smart bandwidth-saving discovery).
	// Strictly read-only version pointer; all downloads & SHA256SUMS stay locked to GitHub.
	var mirrorErr error
	if hasMirror {
		mTag, mReleaseURL, mPublishedAt, mErr := s.resolveTagViaMirrorJSON(ctx, client, mirrorURL, allowLoopback)
		if mErr == nil {
			if parseSemver(cur).valid && CompareVersions(mTag, cur) <= 0 {
				// Already up-to-date: persist pointer-only cache with zero GitHub requests.
				// Non-SemVer/dev versions skip this short-circuit so assets can still hydrate.
				s.commitCachedRelease(ctx, cachedRelease{
					LatestVersion:        mTag,
					ReleaseURL:           mReleaseURL,
					PublishedAt:          mPublishedAt,
					ChecksumsUnavailable: false,
					PointerOnly:          true,
					CheckedAt:            s.nowFunc().UTC().Format(time.RFC3339),
				}, "")
				return nil
			}

			// New version discovered via Tier 1:
			// 4A-a) Fetch full release notes & verified GitHub asset metadata via bounded tag API.
			tagAPIURL := releaseTagAPIURL(apiURL, mTag)
			c, tagAPIErr := s.fetchGitHubReleaseAPI(ctx, client, tagAPIURL, goos, goarch, mTag, mPublishedAt, allowLoopback)
			if tagAPIErr == nil {
				s.commitCachedRelease(ctx, c, "")
				return nil
			}
			if errors.Is(ctx.Err(), context.Canceled) || errors.Is(tagAPIErr, context.Canceled) || errors.Is(tagAPIErr, errUntrustedUpdateURL) {
				s.recordCheckError("api", tagAPIErr, proxied)
				return tagAPIErr
			}
			if shouldDegradeTagAPIError(tagAPIErr) {
				// 4A-b) GitHub tag API rate-limited/5xx/transiently unavailable: degrade to GitHub SHA256SUMS verification.
				return s.finishDiscoveredTagViaChecksums(
					ctx, client, cur, goos, goarch,
					mTag, mReleaseURL, mPublishedAt, mirrorReleaseNotesNotice,
					"mirror_json", fallbackDLBase, allowLoopback, proxied, tagAPIErr,
				)
			}
			// Authoritative tag API rejection (HTTP 404 / draft / prerelease / tag_name mismatch / invalid payload):
			// never synthesize HasUpdate=true via SHA256SUMS; safely fall back to Tier 2 GET /releases/latest.
			mirrorErr = tagAPIErr
		} else {
			mirrorErr = mErr
			if ctx.Err() != nil || !shouldFallbackMirrorError(mErr) {
				s.recordCheckError("mirror_json", mErr, proxied)
				return mErr
			}
		}
	}

	// Tier 2: GitHub Releases API (when Tier 1 failed, disabled, or bypassed by custom releaseAPIURL).
	c, apiErr := s.fetchGitHubReleaseAPI(ctx, client, apiURL, goos, goarch, "", "", allowLoopback)
	if apiErr == nil {
		s.commitCachedRelease(ctx, c, "")
		if mirrorErr != nil {
			meta := map[string]any{
				"phase":   "api",
				"proxied": proxied,
				"version": c.LatestVersion,
			}
			if mStatus := httpStatusFromErr(mirrorErr); mStatus > 0 {
				meta["httpStatus"] = mStatus
			}
			diagnostics.Default().Record(diagnostics.Event{
				Level:     diagnostics.LevelInfo,
				Component: "updater",
				Stage:     "update_check",
				Action:    "fallback_ok",
				Detail:    fmt.Sprintf("resolved %s via api fallback after mirror %s", c.LatestVersion, diagnostics.ClassifyError(mirrorErr)),
				Meta:      meta,
			})
		}
		return nil
	}

	// Tier 3: GitHub Releases web 302 redirect (no API quota).
	if ctx.Err() == nil && hasWebFallback && shouldFallbackCheckError(apiErr) {
		webTag, webErr := s.resolveTagViaGitHubWebRedirect(ctx, client, fallbackHTMLURL, allowLoopback)
		if webErr != nil {
			s.recordCheckError("web_redirect", webErr, proxied)
			return webErr
		}
		releaseURL := DefaultReleaseTagBaseURL + "/" + url.PathEscape(webTag)
		return s.finishDiscoveredTagViaChecksums(
			ctx, client, cur, goos, goarch,
			webTag, releaseURL, "", fallbackReleaseNotesNotice,
			"web_redirect", fallbackDLBase, allowLoopback, proxied, apiErr,
		)
	}

	s.recordCheckError("api", apiErr, proxied)
	return apiErr
}

func (s *Service) finishDiscoveredTagViaChecksums(
	ctx context.Context,
	client *http.Client,
	cur, goos, goarch string,
	tag, releaseURL, publishedAt, notes, discoveredPhase string,
	fallbackDLBase string,
	allowLoopback, proxied bool,
	causeErr error,
) error {
	// Verify platform asset & SHA256SUMS strictly from GitHub Release download host.
	fallbackCache, sumErr := s.fetchChecksumsForTag(ctx, client, tag, releaseURL, publishedAt, notes, goos, goarch, fallbackDLBase, allowLoopback)
	if sumErr == nil {
		s.commitCachedRelease(ctx, fallbackCache, "")

		meta := map[string]any{
			"phase":   discoveredPhase,
			"proxied": proxied,
			"version": fallbackCache.LatestVersion,
		}
		if causeStatus := httpStatusFromErr(causeErr); causeStatus > 0 {
			meta["httpStatus"] = causeStatus
		}
		diagnostics.Default().Record(diagnostics.Event{
			Level:     diagnostics.LevelInfo,
			Component: "updater",
			Stage:     "update_check",
			Action:    "fallback_ok",
			Detail:    fmt.Sprintf("resolved %s via %s fallback after API %s", fallbackCache.LatestVersion, discoveredPhase, diagnostics.ClassifyError(causeErr)),
			Meta:      meta,
		})
		return nil
	}

	if errors.Is(ctx.Err(), context.Canceled) || errors.Is(sumErr, context.Canceled) ||
		errors.Is(sumErr, errReleaseAssetPending) || errors.Is(sumErr, errUntrustedUpdateURL) {
		s.recordCheckError("checksums", sumErr, proxied)
		return sumErr
	}

	// Domain 3 fallback: if GitHub SHA256SUMS failed, try dl.malpha.cc with mandatory Ed25519 verification.
	if mirrorCache, ok, mErr := s.trySignedMirrorDiscoveryFallback(ctx, tag, releaseURL, publishedAt, notes, goos, goarch, fallbackDLBase, allowLoopback); ok {
		s.commitCachedRelease(ctx, mirrorCache, "")
		diagnostics.Default().Record(diagnostics.Event{
			Level:     diagnostics.LevelInfo,
			Component: "updater",
			Stage:     "update_check",
			Action:    "fallback_ok",
			Detail:    fmt.Sprintf("resolved %s via signed_mirror fallback after checksums %s", mirrorCache.LatestVersion, diagnostics.ClassifyError(sumErr)),
			Meta:      map[string]any{"phase": "signed_mirror", "proxied": proxied, "version": mirrorCache.LatestVersion},
		})
		return nil
	} else if mErr != nil {
		if errors.Is(ctx.Err(), context.Canceled) || errors.Is(mErr, context.Canceled) {
			s.recordCheckError("signed_mirror", mErr, proxied)
			return mErr
		}
		diagnostics.Default().Record(diagnostics.Event{
			Level:     diagnostics.LevelWarn,
			Component: "updater",
			Stage:     "update_check",
			Action:    "signed_mirror_rejected",
			Code:      diagnostics.ClassifyError(mErr),
			Detail:    UpdateError("加速镜像校验未通过", mErr).Error(),
			Meta:      map[string]any{"phase": "signed_mirror", "proxied": proxied, "version": tag},
		})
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
		s.commitCachedRelease(ctx, partial, cleanWarn)

		fbMeta := map[string]any{
			"phase":   discoveredPhase,
			"proxied": proxied,
			"version": tag,
		}
		if causeStatus := httpStatusFromErr(causeErr); causeStatus > 0 {
			fbMeta["httpStatus"] = causeStatus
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
		return nil
	}

	if parseSemver(cur).valid && cmp == 0 {
		same := cachedRelease{
			LatestVersion:        tag,
			ReleaseURL:           releaseURL,
			ReleaseNotes:         notes,
			PublishedAt:          publishedAt,
			ChecksumsUnavailable: false,
			PointerOnly:          true,
			CheckedAt:            s.nowFunc().UTC().Format(time.RFC3339),
		}
		s.commitCachedRelease(ctx, same, "")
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
		return nil
	}

	s.recordCheckError("checksums", sumErr, proxied)
	return sumErr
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
	if isStaleCachedRelease(c, cur) || isUnhydratedPointerCache(c, cur) {
		c = cachedRelease{}
	}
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
	clean := sanitizeApplyFailureError(err)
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
		Meta: map[string]any{
			"targetVersion":  targetVer,
			"rollbackFailed": errors.Is(err, ErrRollbackFailed),
		},
	})
}

// FormatApplyFailure formats an apply/restart/rollback error into a concise,
// path-sanitized user-facing summary string.
func FormatApplyFailure(err error) string {
	return sanitizeApplyFailureError(err)
}

func sanitizeApplyFailureError(err error) string {
	if err == nil {
		return "应用更新失败"
	}
	var parts []string
	seen := make(map[string]struct{})
	var collect func(error)
	collect = func(e error) {
		if e == nil {
			return
		}
		if ue, ok := e.(*updateError); ok {
			msg := diagnostics.SanitizeText(ue.Error())
			if _, dup := seen[msg]; !dup {
				seen[msg] = struct{}{}
				parts = append(parts, msg)
			}
			return
		}
		if se, ok := e.(*staticApplyPrecheckError); ok {
			msg := diagnostics.SanitizeText(se.Error())
			if _, dup := seen[msg]; !dup {
				seen[msg] = struct{}{}
				parts = append(parts, msg)
			}
			return
		}
		if multi, ok := e.(interface{ Unwrap() []error }); ok {
			for _, sub := range multi.Unwrap() {
				collect(sub)
			}
			return
		}
		if inner := errors.Unwrap(e); inner != nil {
			collect(inner)
		}
	}
	collect(err)
	if len(parts) > 0 {
		return strings.Join(parts, "；")
	}
	return diagnostics.SanitizeText(UpdateError("应用更新失败", err).Error())
}

// RecordApplyFailure transitions the self-update state machine out of installing/restarting
// into a terminal failed state with a sanitized error message so secondary swap or rollback
// faults never leave the updater wedged or leak filesystem paths.
func (s *Service) RecordApplyFailure(err error) {
	if s == nil {
		return
	}
	if err == nil {
		err = errors.New("应用更新未完成")
	}
	s.failSelfUpdate(err)
}

// ExecutePlanWithRollback applies a staged SelfUpdatePlan, invokes activateFn to launch or
// verify the replacement binary, and automatically rolls back on activation failure. If
// rollback itself fails, it returns a joined error matching ErrRollbackFailed with manual
// recovery guidance and transitions the Service state machine cleanly to SelfUpdateStateFailed.
func (s *Service) ExecutePlanWithRollback(
	plan SelfUpdatePlan,
	applyFn func(SelfUpdatePlan) (rollback func() error, target string, err error),
	activateFn func(target string) error,
) error {
	if applyFn == nil {
		err := UpdateError("应用更新失败", errors.New("missing apply function"))
		s.RecordApplyFailure(err)
		plan.CleanupStaging()
		return err
	}
	rollback, target, err := applyFn(plan)
	if err != nil {
		s.RecordApplyFailure(err)
		return err
	}
	if activateFn == nil {
		return nil
	}
	actErr := activateFn(target)
	if actErr == nil {
		return nil
	}
	primaryErr := UpdateError("启动新版本失败", actErr)
	var rbErr error
	if rollback == nil {
		rbErr = errors.Join(ErrRollbackFailed, UpdateError(errMsgRollbackManualRecovery, ErrRollbackFailed))
	} else {
		rbErr = rollback()
	}
	if rbErr != nil {
		if !errors.Is(rbErr, ErrRollbackFailed) {
			rbErr = errors.Join(ErrRollbackFailed, UpdateError(errMsgRollbackManualRecovery, rbErr))
		}
		combined := errors.Join(primaryErr, rbErr)
		s.RecordApplyFailure(combined)
		return combined
	}
	s.RecordApplyFailure(primaryErr)
	return primaryErr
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

	ctx, cancel := context.WithTimeout(s.ctx, selfUpdateTotalTimeout)
	defer cancel()

	archivePath := filepath.Join(stagingDir, sanitizePathToken(rel.LatestVersion)+"-"+filepath.Base(rel.AssetName))
	expectedHex, err := s.resolveAndDownloadSelfUpdateArchive(ctx, rel, archivePath)
	if err != nil {
		failWithCleanup(err)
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
			failWithCleanup(context.Canceled)
			return
		case <-time.After(notifyDelay):
		}
	}

	cleanupStaging = false
	select {
	case s.restartCh <- plan:
	case <-s.ctx.Done():
		_ = os.RemoveAll(stagingDir)
		s.failSelfUpdate(context.Canceled)
	}
}

func (s *Service) downloadReleaseArchive(
	ctx context.Context,
	client *http.Client,
	assetURL string,
	destPath string,
	hintSize int64,
	expectedHex string,
	maxBytes int64,
) error {
	if hintSize > maxBytes {
		return archiveSizeLimitError(hintSize, maxBytes)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, assetURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("User-Agent", s.userAgent())
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("下载更新包失败: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return newGitHubHTTPStatusError("下载更新包", resp, nil)
	}
	if resp.ContentLength > maxBytes {
		return archiveSizeLimitError(resp.ContentLength, maxBytes)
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
	limited := io.LimitReader(resp.Body, maxBytes+1)
	buf := make([]byte, 128<<10)
	var downloaded int64
	var lastUpdate time.Time

	for {
		n, rErr := limited.Read(buf)
		if n > 0 {
			if downloaded+int64(n) > maxBytes {
				out.Close()
				_ = os.Remove(partPath)
				return archiveSizeLimitError(downloaded+int64(n), maxBytes)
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
	return s.downloadVerifiedAssetWithFallback(ctx, st, destDir, onProgress)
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
