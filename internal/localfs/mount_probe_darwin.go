//go:build darwin

package localfs

func probeMountPlatform(_, resolvedPath string) MountProbeResult {
	return MountProbeResult{
		Kind:           MountKindMacOSUnsupported,
		FSType:         "darwin",
		ResolvedRoot:   resolvedPath,
		WatchSupported: false,
		Reason:         "macOS 平台纯 Go（零 CGO）构建暂不支持 FSEvents；为避免 kqueue 在大书库下耗尽系统文件句柄，已禁用本地目录实时监听，请使用定时扫描或外部入库接口。",
	}
}
