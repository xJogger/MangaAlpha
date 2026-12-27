package main

import (
	"errors"

	"github.com/xJogger/fake-komga-115/internal/updater"
)

// applyWindowsSelfUpdateWithOps coordinates Windows binary swap, child launch,
// verified rollback, and previous-binary relaunch so headless Windows services
// do not stay offline after a recoverable pre-swap or start failure.
func applyWindowsSelfUpdateWithOps(
	plan updater.SelfUpdatePlan,
	prevExe string,
	origArgs []string,
	dataDir string,
	pid int,
	applySwap func(updater.SelfUpdatePlan) (func() error, string, error),
	startProc func(exe string, args []string) error,
	onDialog func(title, msg string),
) error {
	pinnedArgs := pinRestartDataDir(origArgs, dataDir)
	var restArgs []string
	if len(pinnedArgs) > 1 {
		restArgs = pinnedArgs[1:]
	}
	restartArgs := buildWindowsRestartArgs(restArgs, pid)

	rollback, targetPath, err := applySwap(plan)
	if err != nil {
		if !errors.Is(err, updater.ErrRollbackFailed) && prevExe != "" {
			if relaunchErr := startProc(prevExe, restartArgs); relaunchErr != nil {
				err = errors.Join(err, updater.UpdateError("重新启动旧版本失败", relaunchErr))
			}
		}
		if onDialog != nil {
			onDialog("MangaAlpha 更新失败", updater.FormatApplyFailure(err))
		}
		return err
	}

	if startErr := startProc(targetPath, restartArgs); startErr != nil {
		rbErr := rollback()
		combined := errors.Join(updater.UpdateError("启动新版本失败", startErr), rbErr)
		if rbErr == nil && targetPath != "" {
			if relaunchErr := startProc(targetPath, restartArgs); relaunchErr != nil {
				combined = errors.Join(combined, updater.UpdateError("重新启动旧版本失败", relaunchErr))
			}
		}
		if onDialog != nil {
			onDialog("MangaAlpha 重启失败", updater.FormatApplyFailure(combined))
		}
		return combined
	}
	return nil
}
