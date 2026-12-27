//go:build !windows

// INVARIANT(§5.12)

package updater

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"sync"
)

// ApplyUnixPlan atomically installs the staged executable according to the probed Unix layout
// (standalone binary or current -> releases/<ver>/<bin> symlink directory).
// It returns a rollback callback and the executable path to invoke with syscall.Exec.
func ApplyUnixPlan(plan SelfUpdatePlan) (rollback func() error, execTarget string, err error) {
	return applyUnixPlanWithOps(plan, defaultSwapOps())
}

func applyUnixPlanWithOps(plan SelfUpdatePlan, ops swapOps) (rollback func() error, execTarget string, err error) {
	defer plan.CleanupStaging()
	ops = normalizeSwapOps(ops)
	switch plan.Layout {
	case LayoutStandalone:
		return applyUnixStandaloneWithOps(plan, ops)
	case LayoutSymlinkCurrent:
		return applyUnixSymlinkCurrentWithOps(plan, ops)
	default:
		return nil, "", errors.New("不支持当前 Unix 自升级布局")
	}
}

func applyUnixStandaloneWithOps(plan SelfUpdatePlan, ops swapOps) (func() error, string, error) {
	target := filepath.Clean(plan.TargetBinPath)
	staged := filepath.Clean(plan.StagedBinPath)
	origInfo, err := ops.stat(target)
	if err != nil {
		return nil, "", UpdateError("读取当前程序文件属性失败", err)
	}
	origSHA256, err := ops.sha256(target)
	if err != nil {
		return nil, "", UpdateError("校验当前程序文件失败", err)
	}
	origMode := origInfo.Mode().Perm()

	if err := ops.chmod(staged, 0o755); err != nil {
		return nil, "", UpdateError("设置新程序文件权限失败", err)
	}

	prevPath := target + ".prev"
	_ = ops.remove(prevPath)
	if err := backupExecutableCopyOrLinkWithOps(target, prevPath, ops); err != nil {
		return nil, "", UpdateError("保留旧程序失败", err)
	}

	if err := ops.rename(staged, target); err != nil {
		_ = ops.remove(prevPath)
		return nil, "", UpdateError("替换程序文件失败", err)
	}
	rollback := makeVerifiedBackupRollback(prevPath, target, origSHA256, origMode, ops)
	return rollback, target, nil
}

func applyUnixSymlinkCurrentWithOps(plan SelfUpdatePlan, ops swapOps) (rollback func() error, execTarget string, err error) {
	prevTarget, err := ops.readlink(plan.CurrentLinkPath)
	if err != nil {
		return nil, "", UpdateError("读取当前版本链接失败", err)
	}
	if plan.CurrentRelDir != "" {
		currentDir, err := filepath.EvalSymlinks(plan.CurrentLinkPath)
		if err != nil {
			return nil, "", UpdateError("确认当前版本目录失败", err)
		}
		if currentDir != plan.CurrentRelDir {
			return nil, "", errors.New("当前版本目录已被其他进程更改")
		}
	}
	if !filepath.IsLocal(plan.TargetVersion) || filepath.Base(plan.TargetVersion) != plan.TargetVersion ||
		!filepath.IsLocal(plan.BinaryName) || filepath.Base(plan.BinaryName) != plan.BinaryName {
		return nil, "", errors.New("版本目录或程序文件名无效")
	}
	staged := filepath.Clean(plan.StagedBinPath)
	if err := ops.chmod(staged, 0o755); err != nil {
		return nil, "", UpdateError("设置新程序文件权限失败", err)
	}

	targetVerDir := filepath.Join(plan.ReleasesDir, plan.TargetVersion)
	if _, err := ops.lstat(targetVerDir); err == nil {
		return nil, "", errors.New("目标版本目录已存在")
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, "", UpdateError("检查目标版本目录失败", err)
	}
	if err := ops.mkdir(targetVerDir, 0o755); err != nil {
		return nil, "", UpdateError("创建目标版本目录失败", err)
	}
	dstBin := filepath.Join(targetVerDir, plan.BinaryName)
	removeRelease := func() {
		_ = ops.remove(dstBin)
		_ = ops.remove(targetVerDir)
	}
	defer func() {
		if err != nil {
			removeRelease()
		}
	}()
	if err := ops.rename(staged, dstBin); err != nil {
		return nil, "", UpdateError("安装新版本程序文件失败", err)
	}

	newTarget := filepath.Join("releases", plan.TargetVersion)
	if filepath.IsAbs(prevTarget) {
		newTarget = targetVerDir
	}
	if err := replaceCurrentLinkWithOps(plan, prevTarget, newTarget, ops); err != nil {
		return nil, "", err
	}
	prevReleaseDir := plan.CurrentRelDir
	if prevReleaseDir == "" {
		if filepath.IsAbs(prevTarget) {
			prevReleaseDir = prevTarget
		} else {
			prevReleaseDir = filepath.Join(plan.BaseDir, prevTarget)
		}
	}
	var (
		rbMu     sync.Mutex
		restored bool
	)
	rollback = func() error {
		rbMu.Lock()
		defer rbMu.Unlock()
		if restored {
			return nil
		}
		if prevReleaseDir != "" {
			if _, statErr := ops.stat(prevReleaseDir); statErr != nil {
				if errors.Is(statErr, os.ErrNotExist) {
					return errors.Join(
						ErrRollbackFailed,
						ErrRollbackBackupMissing,
						UpdateError(errMsgRollbackManualRecovery, ErrRollbackBackupMissing),
					)
				}
				return errors.Join(ErrRollbackFailed, UpdateError(errMsgRollbackManualRecovery, statErr))
			}
		}
		if linkErr := replaceCurrentLinkWithOps(plan, newTarget, prevTarget, ops); linkErr != nil {
			return errors.Join(ErrRollbackFailed, UpdateError(errMsgRollbackManualRecovery, linkErr))
		}
		removeRelease()
		restored = true
		return nil
	}
	return rollback, filepath.Join(plan.CurrentLinkPath, plan.BinaryName), nil
}

func replaceCurrentLinkWithOps(plan SelfUpdatePlan, previous, next string, ops swapOps) error {
	// Stage the link on the same mount as current, separately from the executable.
	dir, err := ops.mkdirTemp(plan.BaseDir, StagingDirPrefix)
	if err != nil {
		return UpdateError("创建链接暂存目录失败", err)
	}
	defer func() { _ = ops.removeAll(dir) }()
	link := filepath.Join(dir, "current")
	if err := ops.symlink(next, link); err != nil {
		return UpdateError("创建版本链接失败", err)
	}
	if target, err := ops.readlink(plan.CurrentLinkPath); err != nil {
		return UpdateError("重新读取当前版本链接失败", err)
	} else if target != previous {
		return errors.New("当前版本链接已被其他进程更改")
	}
	if err := ops.rename(link, plan.CurrentLinkPath); err != nil {
		return UpdateError("切换当前版本链接失败", err)
	}
	return nil
}

func backupExecutableCopyOrLinkWithOps(src, dst string, ops swapOps) error {
	if err := ops.link(src, dst); err == nil {
		return nil
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	tmp := dst + ".tmp"
	_ = ops.remove(tmp)
	out, err := os.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		_ = ops.remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		_ = ops.remove(tmp)
		return err
	}
	if err := ops.rename(tmp, dst); err != nil {
		_ = ops.remove(tmp)
		return err
	}
	return nil
}
