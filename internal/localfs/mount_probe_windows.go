//go:build windows

package localfs

import (
	"fmt"
	"strings"

	"golang.org/x/sys/windows"
)

func probeMountPlatform(cleanPath, resolvedPath string) MountProbeResult {
	target := cleanPath
	if target == "" {
		target = resolvedPath
	}
	pathPtr, err := windows.UTF16PtrFromString(target)
	if err != nil {
		return MountProbeResult{
			Kind:           MountKindUnknown,
			ResolvedRoot:   resolvedPath,
			WatchSupported: false,
			Reason:         fmt.Sprintf("路径格式无效：%v", err),
		}
	}
	handle, err := windows.CreateFile(
		pathPtr,
		windows.FILE_LIST_DIRECTORY,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil,
		windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS,
		0,
	)
	if err != nil {
		return MountProbeResult{
			Kind:           MountKindUnknown,
			ResolvedRoot:   resolvedPath,
			WatchSupported: false,
			Reason:         fmt.Sprintf("无法打开目录句柄以探测卷信息：%v", err),
		}
	}
	defer windows.CloseHandle(handle)

	finalPath, finalErr := getWindowsFinalPath(handle)
	if finalErr != nil || finalPath == "" {
		finalPath = resolvedPath
	}

	var fsName string
	volBuf := make([]uint16, 261)
	fsBuf := make([]uint16, 261)
	if err := windows.GetVolumeInformationByHandle(
		handle,
		&volBuf[0], uint32(len(volBuf)),
		nil, nil, nil,
		&fsBuf[0], uint32(len(fsBuf)),
	); err == nil {
		fsName = windows.UTF16ToString(fsBuf)
	}

	driveType := windowsDriveTypeFromFinalPath(finalPath)
	return classifyWindowsMount(finalPath, fsName, driveType)
}

// VOLUME_NAME_DOS (0x0) | FILE_NAME_NORMALIZED (0x0) per Win32 GetFinalPathNameByHandleW.
const winVolumeNameDOS uint32 = 0x0

func getWindowsFinalPath(handle windows.Handle) (string, error) {
	buf := make([]uint16, 512)
	for attempt := 0; attempt < 3; attempt++ {
		n, err := windows.GetFinalPathNameByHandle(handle, &buf[0], uint32(len(buf)), winVolumeNameDOS)
		if err != nil {
			return "", err
		}
		if n == 0 {
			return "", nil
		}
		if int(n) < len(buf) {
			return windows.UTF16ToString(buf[:n]), nil
		}
		buf = make([]uint16, n+1)
	}
	return "", fmt.Errorf("final path exceeds buffer")
}

func windowsDriveTypeFromFinalPath(finalPath string) uint32 {
	trimmed := strings.TrimSpace(finalPath)
	upper := strings.ToUpper(trimmed)
	if strings.HasPrefix(upper, `\\?\UNC\`) || (strings.HasPrefix(trimmed, `\\`) && !strings.HasPrefix(trimmed, `\\?\`)) {
		return winDriveRemote
	}
	stripped := strings.TrimPrefix(trimmed, `\\?\`)
	if len(stripped) >= 2 && stripped[1] == ':' {
		root := stripped[:2] + `\`
		if ptr, err := windows.UTF16PtrFromString(root); err == nil {
			return windows.GetDriveType(ptr)
		}
	}
	return winDriveUnknown
}
