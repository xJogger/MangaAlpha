//go:build !windows

package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"time"

	"github.com/xJogger/fake-komga-115/internal/updater"
)

func cleanupStaleUpdateFilesForCurrentExe() {
	exe, err := os.Executable()
	if err != nil {
		return
	}
	now := time.Now()
	cleanupStaleUpdateDirs(filepath.Dir(exe), now)
	if base, releases := updater.CurrentReleaseDirs(exe); base != "" {
		cleanupStaleUpdateDirs(base, now)
		cleanupStaleUpdateDirs(releases, now)
	}
}

func cleanupPreviousExecutableForCurrentExe() {}

func waitForPIDExit(pid int, timeout time.Duration) {
	if pid <= 0 {
		return
	}
	deadline := time.Now().Add(timeout)
	for {
		err := syscall.Kill(pid, 0)
		if err != nil && err != syscall.EPERM {
			return
		}
		if time.Now().After(deadline) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func applySelfUpdateAndRestart(plan updater.SelfUpdatePlan, origArgs, environ []string, dataDir string, _ bool) error {
	if runtime.GOOS == "android" {
		return fmt.Errorf("self-update restart is not supported on android")
	}
	previousExe, _ := os.Executable()
	restartArgs, err := unixRestartArgs(plan, origArgs, dataDir)
	if err != nil {
		plan.CleanupStaging()
		return restartPreviousUnix(previousExe, pinRestartDataDir(origArgs, dataDir), environ, err)
	}
	rollback, execTarget, err := updater.ApplyUnixPlan(plan)
	if err != nil {
		return restartPreviousUnix(previousExe, restartArgs, environ, err)
	}
	return execWithRollback(execTarget, restartArgs, environ, rollback, syscall.Exec)
}

func unixRestartArgs(plan updater.SelfUpdatePlan, args []string, dataDir string) ([]string, error) {
	if plan.Layout == updater.LayoutSymlinkCurrent && dataDir != "" {
		// Resolve aliases to current while it still points to the running release.
		resolved, err := filepath.EvalSymlinks(dataDir)
		if err != nil {
			return nil, updater.UpdateError("确认当前数据目录失败，已停止自升级", err)
		}
		dataDir = resolved
	}
	return pinRestartDataDir(args, dataDir), nil
}

func restartPreviousUnix(exe string, args, environ []string, cause error) error {
	if exe == "" {
		return cause
	}
	_, _ = fmt.Fprintln(os.Stderr, updater.FormatApplyFailure(cause), "正在重新启动旧版本。")
	return errors.Join(cause, updater.UpdateError("重新启动旧版本失败", syscall.Exec(exe, args, environ)))
}

func execWithRollback(target string, args, environ []string, rollback func() error, exec func(string, []string, []string) error) error {
	if len(args) == 0 {
		args = []string{target}
	}
	execErr := updater.UpdateError("启动新版本失败", exec(target, args, environ))
	if execErr == nil {
		return nil
	}
	if err := rollback(); err != nil {
		return errors.Join(execErr, updater.UpdateError("恢复旧版本失败", err))
	}
	_, _ = fmt.Fprintln(os.Stderr, updater.FormatApplyFailure(execErr), "已恢复旧版本文件，正在重启。")
	// Restoring the executable or current link makes target resolve to the old binary.
	if err := exec(target, args, environ); err != nil {
		return errors.Join(execErr, updater.UpdateError("重新启动旧版本失败", err))
	}
	return nil
}
