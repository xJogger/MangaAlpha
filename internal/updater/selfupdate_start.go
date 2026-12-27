package updater

import (
	"context"
	"fmt"

	"github.com/xJogger/fake-komga-115/internal/buildinfo"
)

type selfUpdatePlan struct {
	cached      cachedRelease
	capRes      SelfUpdateCapability
	cur         string
	goos        string
	goarch      string
	backupDir   string
	dataDir     string
	freeSpaceFn func(string) (int64, error)
}

func (s *Service) isSelfUpdateBusyLocked() bool {
	return s.applyActive || s.selfUpdateState == SelfUpdateStateRestarting || s.selfUpdateState == SelfUpdateStateInstalling
}

func validateCachedReleaseForApply(c cachedRelease, reqVer, cur, goos, goarch string, allowLoopback bool) error {
	if c.LatestVersion == "" || CompareVersions(c.LatestVersion, cur) <= 0 {
		return ErrNoUpdateAvailable
	}
	if normalizeVersionTag(reqVer) != normalizeVersionTag(c.LatestVersion) {
		return fmt.Errorf("%w: 请求版本与最新检测版本不一致，请刷新后重试", ErrVersionMismatch)
	}
	if !buildinfo.IsOfficialReleaseVersion(c.LatestVersion) {
		return fmt.Errorf("%w: 目标版本不是正式发布版本", ErrSelfUpdateUnsupported)
	}
	if c.ChecksumsUnavailable {
		return fmt.Errorf("%w: 校验文件（SHA256SUMS）下载受阻，请配置代理并重新检查更新后再试", ErrSelfUpdateUnsupported)
	}
	expectedAsset := expectedAssetFilename(c.LatestVersion, goos, goarch)
	if c.AssetURL == "" || c.ChecksumsURL == "" || c.AssetName == "" || (expectedAsset != "" && c.AssetName != expectedAsset) {
		return fmt.Errorf("%w: 最新发布版本缺少适配 %s/%s 的安装包或校验文件", ErrSelfUpdateUnsupported, goos, goarch)
	}
	if err := isAllowedUpdateURL(c.AssetURL, allowLoopback); err != nil {
		return fmt.Errorf("%w: 安装包下载地址未通过安全校验", ErrSelfUpdateUnsupported)
	}
	if err := isAllowedUpdateURL(c.ChecksumsURL, allowLoopback); err != nil {
		return fmt.Errorf("%w: 校验文件下载地址未通过安全校验", ErrSelfUpdateUnsupported)
	}
	return nil
}

func (s *Service) prepareSelfUpdatePlan(reqVer string) (selfUpdatePlan, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.ctx.Err() != nil {
		return selfUpdatePlan{}, context.Canceled
	}
	if s.isSelfUpdateBusyLocked() {
		return selfUpdatePlan{}, ErrSelfUpdateInProgress
	}
	cur := s.currentVersion
	c := s.cached
	if isStaleCachedRelease(c, cur) || isUnhydratedPointerCache(c, cur) {
		c = cachedRelease{}
	}
	capRes := s.detectCapabilityLocked(s.goos, s.goarch, cur, s.inDocker)
	if !capRes.Supported {
		return selfUpdatePlan{}, fmt.Errorf("%w: %s", ErrSelfUpdateUnsupported, capRes.Reason)
	}
	if err := validateCachedReleaseForApply(c, reqVer, cur, s.goos, s.goarch, s.allowLoopbackTest); err != nil {
		return selfUpdatePlan{}, err
	}
	return selfUpdatePlan{
		cached:      c,
		capRes:      capRes,
		cur:         cur,
		goos:        s.goos,
		goarch:      s.goarch,
		backupDir:   s.backupRootDirLocked(),
		dataDir:     s.effectiveDataDirLocked(),
		freeSpaceFn: s.freeSpaceFn,
	}, nil
}

func (s *Service) verifySelfUpdateBackupSpace(backupDB bool, dataDir, backupDir string, freeSpaceFn func(string) (int64, error)) error {
	if !backupDB {
		return nil
	}
	if s.store == nil || s.store.Path() == "" || dataDir == "" {
		return fmt.Errorf("%w: 数据库路径未就绪，无法创建备份", ErrInsufficientDiskSpace)
	}
	return checkBackupSpace(s.store.DatabaseSizeBytes(), backupDir, freeSpaceFn)
}

func (s *Service) claimSelfUpdateSlot(c cachedRelease) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.ctx.Err() != nil {
		return context.Canceled
	}
	if s.isSelfUpdateBusyLocked() {
		return ErrSelfUpdateInProgress
	}
	s.applyActive = true
	s.selfUpdateState = SelfUpdateStateDownloading
	s.selfUpdateTarget = c.LatestVersion
	s.selfUpdateProgress = 0
	s.selfUpdateTotal = c.AssetSize
	s.selfUpdateMessage = fmt.Sprintf("正在下载 %s 更新包…", c.LatestVersion)
	s.selfUpdateError = ""
	s.selfUpdateBackup = ""
	s.applyWG.Add(1)
	return nil
}
