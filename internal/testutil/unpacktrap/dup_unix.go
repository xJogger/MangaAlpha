//go:build unix

package unpacktrap

import (
	"os"
	"syscall"
)

func openDuplicatedReadOnlyFD(fullPath string) (int32, error) {
	f, err := os.Open(fullPath)
	if err != nil {
		return -1, err
	}
	defer f.Close()
	dupFD, err := syscall.Dup(int(f.Fd()))
	if err != nil {
		return -1, err
	}
	return int32(dupFD), nil
}

func supportsPOSIXChmodTrap() bool {
	return os.Geteuid() != 0
}
