//go:build linux

package localfs

import (
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

func probeMountPlatform(_, resolvedPath string) MountProbeResult {
	var st unix.Statfs_t
	var magic uint64
	statErr := unix.Statfs(resolvedPath, &st)
	if statErr == nil {
		// Cast through uint32 first to prevent sign-extension mismatch on 32-bit ARM
		// where unix.Statfs_t.Type is int32 (e.g. 0xFF534D42 / 0xFE534D42).
		magic = uint64(uint32(st.Type))
	}

	var mi linuxMountInfoEntry
	var hasMI bool
	if raw, err := os.ReadFile("/proc/self/mountinfo"); err == nil {
		entries := parseLinuxMountInfo(string(raw))
		mi, hasMI = matchLinuxMountInfo(resolvedPath, entries)
	}

	if statErr != nil && !hasMI {
		return MountProbeResult{
			Kind:           MountKindUnknown,
			ResolvedRoot:   resolvedPath,
			WatchSupported: false,
			Reason:         fmt.Sprintf("无法探测目录挂载文件系统：%v", statErr),
		}
	}
	return classifyLinuxMount(resolvedPath, magic, mi, hasMI)
}
