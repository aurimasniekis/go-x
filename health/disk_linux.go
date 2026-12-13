//go:build linux

package health

import (
	"os"
	"syscall"
)

func statDisk(path string) (DiskUsage, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return DiskUsage{}, &os.PathError{Op: "statfs", Path: path, Err: err}
	}
	size := st.Frsize // block counts are in fragment-size units
	if size <= 0 {
		size = st.Bsize
	}
	if size <= 0 {
		return DiskUsage{}, nil
	}
	bs := uint64(size)
	return DiskUsage{Total: st.Blocks * bs, Free: st.Bfree * bs, Avail: st.Bavail * bs}, nil
}
