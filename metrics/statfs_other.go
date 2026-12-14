//go:build !linux

package metrics

import (
	"errors"
	"runtime"
)

// statfs is the default [WithStatfs] function; it is not implemented on
// this system.
func statfs(string) (FilesystemStats, error) {
	return FilesystemStats{}, errors.New("metrics: statfs is not supported on " + runtime.GOOS)
}
