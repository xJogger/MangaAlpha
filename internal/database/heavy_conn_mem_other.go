//go:build !linux && !windows

package database

// availableSystemMemoryBytes safely falls back to 0 on platforms without
// /proc/meminfo or GlobalMemoryStatusEx, allowing ComputeHeavySQLiteCacheKB
// to use the conservative 32 MiB floor without introducing CGO.
func availableSystemMemoryBytes() int64 {
	return 0
}

func systemMaxMapCount() int64 {
	return 0
}
