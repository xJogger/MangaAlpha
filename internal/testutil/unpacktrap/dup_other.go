//go:build !unix

package unpacktrap

import "errors"

func openDuplicatedReadOnlyFD(string) (int32, error) {
	return -1, errors.New("duplicated fd trap is only supported on unix platforms")
}

func supportsPOSIXChmodTrap() bool {
	return false
}
