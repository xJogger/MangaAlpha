package updater

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
)

type swapOps struct {
	lstat     func(string) (os.FileInfo, error)
	stat      func(string) (os.FileInfo, error)
	rename    func(oldpath, newpath string) error
	remove    func(string) error
	removeAll func(string) error
	chmod     func(string, os.FileMode) error
	link      func(oldname, newname string) error
	readlink  func(string) (string, error)
	symlink   func(oldname, newname string) error
	mkdir     func(string, os.FileMode) error
	mkdirTemp func(string, string) (string, error)
	sha256    func(string) (string, error)
}

func defaultSwapOps() swapOps {
	return swapOps{
		lstat:     os.Lstat,
		stat:      os.Stat,
		rename:    os.Rename,
		remove:    os.Remove,
		removeAll: os.RemoveAll,
		chmod:     os.Chmod,
		link:      os.Link,
		readlink:  os.Readlink,
		symlink:   os.Symlink,
		mkdir:     os.Mkdir,
		mkdirTemp: os.MkdirTemp,
		sha256:    sha256File,
	}
}

func normalizeSwapOps(ops swapOps) swapOps {
	def := defaultSwapOps()
	if ops.lstat == nil {
		ops.lstat = def.lstat
	}
	if ops.stat == nil {
		ops.stat = def.stat
	}
	if ops.rename == nil {
		ops.rename = def.rename
	}
	if ops.remove == nil {
		ops.remove = def.remove
	}
	if ops.removeAll == nil {
		ops.removeAll = def.removeAll
	}
	if ops.chmod == nil {
		ops.chmod = def.chmod
	}
	if ops.link == nil {
		ops.link = def.link
	}
	if ops.readlink == nil {
		ops.readlink = def.readlink
	}
	if ops.symlink == nil {
		ops.symlink = def.symlink
	}
	if ops.mkdir == nil {
		ops.mkdir = def.mkdir
	}
	if ops.mkdirTemp == nil {
		ops.mkdirTemp = def.mkdirTemp
	}
	if ops.sha256 == nil {
		ops.sha256 = def.sha256
	}
	return ops
}

func makeVerifiedBackupRollback(
	backupPath string,
	targetPath string,
	expectedSHA256 string,
	origMode os.FileMode,
	ops swapOps,
) func() error {
	var (
		mu       sync.Mutex
		restored bool
	)
	return func() error {
		mu.Lock()
		defer mu.Unlock()
		if restored {
			return nil
		}
		info, err := ops.stat(backupPath)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return errors.Join(
					ErrRollbackFailed,
					ErrRollbackBackupMissing,
					UpdateError(errMsgRollbackManualRecovery, ErrRollbackBackupMissing),
				)
			}
			return errors.Join(ErrRollbackFailed, UpdateError(errMsgRollbackManualRecovery, err))
		}
		if !info.Mode().IsRegular() {
			return errors.Join(
				ErrRollbackFailed,
				ErrRollbackBackupCorrupted,
				UpdateError(errMsgRollbackManualRecovery, ErrRollbackBackupCorrupted),
			)
		}
		gotSHA256, err := ops.sha256(backupPath)
		if err != nil {
			return errors.Join(ErrRollbackFailed, UpdateError(errMsgRollbackManualRecovery, err))
		}
		if expectedSHA256 != "" && gotSHA256 != expectedSHA256 {
			return errors.Join(
				ErrRollbackFailed,
				ErrRollbackBackupCorrupted,
				UpdateError(errMsgRollbackManualRecovery, ErrRollbackBackupCorrupted),
			)
		}
		if err := ops.rename(backupPath, targetPath); err != nil {
			return errors.Join(ErrRollbackFailed, UpdateError(errMsgRollbackManualRecovery, err))
		}
		if origMode != 0 {
			_ = ops.chmod(targetPath, origMode)
		}
		restored = true
		return nil
	}
}

// applyExecutableSwapWithOldBackup retains the current executable as target+".old"
// before moving the staged replacement into place, rolling back automatically if the
// replacement rename fails and refusing to overwrite an existing .old backup. INVARIANT(§5.12)
func applyExecutableSwapWithOldBackup(plan SelfUpdatePlan) (rollback func() error, err error) {
	return applyExecutableSwapWithOps(plan, defaultSwapOps())
}

func applyExecutableSwapWithOps(plan SelfUpdatePlan, ops swapOps) (rollback func() error, err error) {
	defer plan.CleanupStaging()
	ops = normalizeSwapOps(ops)
	target := filepath.Clean(plan.TargetBinPath)
	staged := filepath.Clean(plan.StagedBinPath)
	oldPath := target + ".old"

	if _, err := ops.lstat(oldPath); err == nil {
		return nil, errApplyExistingOldBackup
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, UpdateError("检查旧程序文件失败", err)
	}
	origInfo, err := ops.stat(target)
	if err != nil {
		return nil, UpdateError("读取当前程序文件属性失败", err)
	}
	origSHA256, err := ops.sha256(target)
	if err != nil {
		return nil, UpdateError("校验当前程序文件失败", err)
	}
	origMode := origInfo.Mode().Perm()

	if err := ops.rename(target, oldPath); err != nil {
		return nil, UpdateError("保留旧程序失败", err)
	}
	rollback = makeVerifiedBackupRollback(oldPath, target, origSHA256, origMode, ops)
	if swapErr := ops.rename(staged, target); swapErr != nil {
		if rbErr := rollback(); rbErr != nil {
			return nil, errors.Join(UpdateError("替换程序文件失败", swapErr), rbErr)
		}
		return nil, UpdateError("替换程序文件失败", swapErr)
	}
	return rollback, nil
}
