//go:build windows

package updater

import "path/filepath"

// ApplyWindowsSwap retains the running executable until the replacement starts listening. INVARIANT(§5.12)
func ApplyWindowsSwap(plan SelfUpdatePlan) (rollback func() error, targetPath string, err error) {
	rollback, err = applyExecutableSwapWithOldBackup(plan)
	if err != nil {
		return nil, "", err
	}
	return rollback, filepath.Clean(plan.TargetBinPath), nil
}
