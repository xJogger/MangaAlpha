//go:build !linux && !windows && !darwin

package localfs

import "runtime"

func probeMountPlatform(_, resolvedPath string) MountProbeResult {
	return MountProbeResult{
		Kind:           MountKindUnknown,
		FSType:         runtime.GOOS,
		ResolvedRoot:   resolvedPath,
		WatchSupported: false,
		Reason:         "当前操作系统暂不支持本地目录实时监听，请使用定时扫描或外部入库接口。",
	}
}
