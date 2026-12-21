//go:build windows

package database

import (
	"math"
	"unsafe"

	"golang.org/x/sys/windows"
)

type memoryStatusEx struct {
	dwLength                uint32
	dwMemoryLoad            uint32
	ullTotalPhys            uint64
	ullAvailPhys            uint64
	ullTotalPageFile        uint64
	ullAvailPageFile        uint64
	ullTotalVirtual         uint64
	ullAvailVirtual         uint64
	ullAvailExtendedVirtual uint64
}

var (
	heavyConnKernel32DLL     = windows.NewLazySystemDLL("kernel32.dll")
	procGlobalMemoryStatusEx = heavyConnKernel32DLL.NewProc("GlobalMemoryStatusEx")
)

func availableSystemMemoryBytes() int64 {
	var st memoryStatusEx
	st.dwLength = uint32(unsafe.Sizeof(st))
	r1, _, _ := procGlobalMemoryStatusEx.Call(uintptr(unsafe.Pointer(&st)))
	if r1 == 0 {
		return 0
	}
	if st.ullAvailPhys > math.MaxInt64 {
		return math.MaxInt64
	}
	return int64(st.ullAvailPhys)
}

func systemMaxMapCount() int64 {
	return 0
}
