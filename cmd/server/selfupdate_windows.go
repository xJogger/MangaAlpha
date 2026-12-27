//go:build windows

package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"github.com/xJogger/fake-komga-115/internal/updater"
	"golang.org/x/sys/windows"
)

func cleanupStaleUpdateFilesForCurrentExe() {
	exe, err := os.Executable()
	if err != nil {
		return
	}
	cleanupStaleUpdateDirs(filepath.Dir(exe), time.Now())
}

// cleanupPreviousExecutableForCurrentExe removes the .old executable retained by ApplyWindowsSwap once the replacement starts. INVARIANT(§5.12)
func cleanupPreviousExecutableForCurrentExe() {
	if exe, err := os.Executable(); err == nil {
		_ = os.Remove(exe + ".old")
	}
}

func waitForPIDExit(pid int, timeout time.Duration) {
	if pid <= 0 {
		return
	}
	handle, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		return
	}
	defer windows.CloseHandle(handle)

	waitMs := uint32(timeout.Milliseconds())
	if waitMs == 0 {
		waitMs = 1
	}
	_, _ = windows.WaitForSingleObject(handle, waitMs)
}

func applySelfUpdateAndRestart(plan updater.SelfUpdatePlan, origArgs, _ []string, dataDir string, trayMode bool) error {
	rollback, targetPath, err := updater.ApplyWindowsSwap(plan)
	if err != nil {
		if trayMode {
			showMessageBox("MangaAlpha 更新失败", updater.FormatApplyFailure(err), mbOK|mbIconError)
		}
		return err
	}

	origArgs = pinRestartDataDir(origArgs, dataDir)
	var restArgs []string
	if len(origArgs) > 1 {
		restArgs = origArgs[1:]
	}
	restartArgs := buildWindowsRestartArgs(restArgs, os.Getpid())
	cmd := exec.Command(targetPath, restartArgs...)
	// GUI builds can have absent standard handles when launched from Explorer.
	if os.Stdout != nil {
		cmd.Stdout = os.Stdout
	}
	if os.Stderr != nil {
		cmd.Stderr = os.Stderr
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: windows.CREATE_NEW_PROCESS_GROUP,
	}
	if err := cmd.Start(); err != nil {
		err = errors.Join(updater.UpdateError("启动新版本失败", err), rollback())
		if trayMode {
			showMessageBox("MangaAlpha 重启失败", updater.FormatApplyFailure(err), mbOK|mbIconError)
		}
		return err
	}
	return nil
}
