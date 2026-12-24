//go:build !windows

package updater

import (
	"errors"
	"math"
	"os"
	"path/filepath"
	"syscall"
)

// FreeSpaceBytes returns the available unprivileged disk space in bytes for dir,
// walking up to the nearest existing ancestor directory if dir does not exist yet.
func FreeSpaceBytes(dir string) (int64, error) {
	cur := filepath.Clean(dir)
	if cur == "" || cur == "." {
		if wd, err := os.Getwd(); err == nil {
			cur = wd
		}
	}
	for {
		info, err := os.Stat(cur)
		if err == nil && info.IsDir() {
			break
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			if err != nil {
				return 0, err
			}
			return 0, errors.New("unable to locate directory for disk space check")
		}
		cur = parent
	}
	var st syscall.Statfs_t
	if err := syscall.Statfs(cur, &st); err != nil {
		return 0, err
	}
	if st.Bsize <= 0 {
		return 0, errors.New("invalid filesystem block size")
	}
	bavail := uint64(st.Bavail) //nolint:unconvert // Statfs_t.Bavail is int64 on BSD Unix targets
	bsize := uint64(st.Bsize)
	if bavail > math.MaxInt64/bsize {
		return math.MaxInt64, nil
	}
	return int64(bavail * bsize), nil
}
