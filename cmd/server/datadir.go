package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/xJogger/fake-komga-115/internal/updater"
)

const (
	mainDatabaseName    = "fake-komga-115.db"
	dataDirLockFileName = ".mangaalpha.lock"
)

var ErrDataDirLocked = errors.New("数据目录正在被另一个 MangaAlpha 实例占用，请先关闭已有实例或通过 --data-dir 指定其他目录")

type windowsDataDirDeps struct {
	getenv        func(string) string
	executable    func() (string, error)
	userConfigDir func() (string, error)
	userCacheDir  func() (string, error)
	tempDir       func() string
	lstat         func(string) (os.FileInfo, error)
	stat          func(string) (os.FileInfo, error)
	mkdir         func(string, os.FileMode) error
	checkReadDir  func(string) error
	checkDatabase func(string) error
	probeWrite    func(string) error
}

func systemWindowsDataDirDeps() windowsDataDirDeps {
	return windowsDataDirDeps{
		getenv: os.Getenv, executable: os.Executable,
		userConfigDir: os.UserConfigDir, userCacheDir: os.UserCacheDir, tempDir: os.TempDir,
		lstat: os.Lstat, stat: os.Stat, mkdir: os.Mkdir, checkReadDir: checkDirectoryReadable,
		checkDatabase: checkDatabaseAccess, probeWrite: probeDirectoryWrite,
	}
}

func prepareStartupDataDir(showVersion bool, waitPID int, printVersion func(), wait func(int, time.Duration), resolve func() (string, error, error)) (dir string, warning, err error) {
	if showVersion {
		printVersion()
		return "", nil, nil
	}
	if waitPID > 0 {
		wait(waitPID, 30*time.Second)
	}
	return resolve()
}

func resolveStartupDataDir(goos, cliDir string, explicit bool, deps windowsDataDirDeps) (dir string, warning, err error) {
	dir = cliDir
	if !explicit {
		dir = deps.getenv("FK115_DATA_DIR")
		if dir == "" {
			dir = "./data"
			if goos == "windows" {
				dir, warning, err = resolveWindowsDataDir(deps)
				if err != nil {
					return "", nil, err
				}
			}
		}
	}
	dir, err = filepath.Abs(dir)
	return dir, warning, err
}

func resolvePortableSymlink(portable string, info os.FileInfo, deps windowsDataDirDeps) (os.FileInfo, error) {
	if info == nil || info.Mode()&os.ModeSymlink == 0 {
		return info, nil
	}
	target, err := deps.stat(portable)
	if err != nil {
		return nil, err
	}
	if !target.IsDir() {
		return nil, errors.New("符号链接目标不是目录")
	}
	return target, nil
}

func resolveWindowsDataDir(deps windowsDataDirDeps) (dir string, warning, err error) {
	var legacy []string
	if base := strings.TrimSpace(deps.getenv("LOCALAPPDATA")); base != "" {
		legacy = append(legacy, filepath.Join(base, "fake-komga-115", "data"))
	}
	if base, err := deps.userConfigDir(); err == nil && strings.TrimSpace(base) != "" {
		legacy = append(legacy, filepath.Join(base, "fake-komga-115", "data"))
	}
	legacy = append(legacy, "./data")

	portable := portableDataDir(deps)
	if portable == "" {
		return legacy[0], nil, nil
	}
	failPortable := func(err error) (string, error, error) {
		return "", nil, fmt.Errorf("无法使用程序同目录的数据目录 %q，请修复目录权限或显式传入 --data-dir (%w)", portable, err)
	}

	info, err := deps.lstat(portable)
	create := errors.Is(err, os.ErrNotExist)
	if err != nil && !create {
		return failPortable(err)
	}
	info, err = resolvePortableSymlink(portable, info, deps)
	if err != nil {
		return failPortable(err)
	}
	if info != nil && info.IsDir() {
		if err := deps.checkReadDir(portable); err != nil {
			return failPortable(err)
		}
		database := filepath.Join(portable, mainDatabaseName)
		if info, err := deps.stat(database); err == nil {
			if !info.Mode().IsRegular() {
				return failPortable(fmt.Errorf("%s 不是常规文件", mainDatabaseName))
			}
			if err := deps.checkDatabase(database); err != nil {
				return failPortable(err)
			}
			if err := deps.probeWrite(portable); err != nil {
				return failPortable(err)
			}
			return portable, nil, nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return failPortable(err)
		}
		// Stat also reports a dangling database symlink as missing.
		if _, err := deps.lstat(database); err == nil {
			return failPortable(fmt.Errorf("%s 无法访问", mainDatabaseName))
		} else if !errors.Is(err, os.ErrNotExist) {
			return failPortable(err)
		}
	} else if !create {
		warning = fmt.Errorf("程序同目录的数据目录 %q 无法用作目录，沿用旧版数据目录", portable)
	}

	for _, candidate := range legacy {
		// The working directory can be the executable directory.
		abs, err := filepath.Abs(candidate)
		if err != nil {
			return "", nil, err
		}
		if relative, err := filepath.Rel(portable, abs); err == nil && relative == "." {
			continue
		}
		info, err := deps.stat(abs)
		if errors.Is(err, os.ErrNotExist) || (err == nil && !info.IsDir()) {
			continue
		}
		if err == nil {
			info, err = deps.stat(filepath.Join(abs, mainDatabaseName))
			if err == nil && info.Mode().IsRegular() {
				return abs, warning, nil
			}
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", nil, fmt.Errorf("无法检查旧版数据目录 %q，请修复目录权限或显式传入 --data-dir (%w)", abs, err)
		}
	}
	if warning != nil {
		return legacy[0], warning, nil
	}

	var created os.FileInfo
	if create {
		if err := deps.mkdir(portable, 0o700); err != nil {
			if errors.Is(err, os.ErrExist) {
				// Another process populated the path after Lstat. Classify it before probing.
				return resolveWindowsDataDir(deps)
			}
			return legacy[0], portableFallbackWarning(portable, err), nil
		}
		created, _ = deps.lstat(portable)
	}
	if err := deps.probeWrite(portable); err != nil {
		if created != nil && created.IsDir() {
			if current, err := deps.lstat(portable); err == nil && os.SameFile(created, current) {
				_ = os.Remove(portable) // Only removes the directory if it is still empty.
			}
		}
		return legacy[0], portableFallbackWarning(portable, err), nil
	}
	return portable, nil, nil
}

func portableFallbackWarning(dir string, err error) error {
	return fmt.Errorf("无法写入程序同目录的数据目录 %q，沿用旧版数据目录 (%w)", dir, err)
}

func portableDataDir(deps windowsDataDirDeps) string {
	exe, err := deps.executable()
	if err != nil || !filepath.IsAbs(exe) {
		return ""
	}
	cacheDirs := []string{deps.getenv("GOCACHE"), deps.getenv("GOTMPDIR"), deps.getenv("TEMP")}
	if cache, err := deps.userCacheDir(); err == nil && cache != "" {
		cacheDirs = append(cacheDirs, filepath.Join(cache, "go-build"))
	}
	if updater.IsTemporaryExecutable(exe, deps.tempDir(), cacheDirs) {
		return ""
	}
	info, err := deps.stat(exe)
	if err != nil || !info.Mode().IsRegular() {
		return ""
	}
	return filepath.Join(filepath.Dir(exe), "data")
}

func checkDirectoryReadable(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	_, err = f.Readdirnames(1)
	if errors.Is(err, io.EOF) {
		err = nil
	}
	return errors.Join(err, f.Close())
}

func checkDatabaseAccess(path string) error {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	return f.Close()
}

func probeDirectoryWrite(dir string) error {
	f, err := os.CreateTemp(dir, ".mangaalpha-data-probe-*")
	if err != nil {
		return err
	}
	_, err = f.WriteString("MangaAlpha")
	return errors.Join(err, f.Close(), os.Remove(f.Name()))
}
