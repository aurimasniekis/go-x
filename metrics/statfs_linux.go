//go:build linux

package metrics

import (
	"fmt"
	"syscall"
)

// statfs is the default [WithStatfs] function.
func statfs(path string) (FilesystemStats, error) {
	var s syscall.Statfs_t
	if err := syscall.Statfs(path, &s); err != nil {
		return FilesystemStats{}, fmt.Errorf("metrics: statfs %q: %w", path, err)
	}
	bs := uint64(s.Bsize)
	return FilesystemStats{Size: s.Blocks * bs, Avail: s.Bavail * bs}, nil
}
