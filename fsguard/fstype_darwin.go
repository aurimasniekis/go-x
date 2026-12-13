//go:build darwin

package fsguard

import (
	"fmt"
	"syscall"
)

// fsType returns the f_fstypename of dir's filesystem.
func fsType(dir string) (string, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return "", fmt.Errorf("statfs: %w", err)
	}
	var b []byte
	for _, c := range st.Fstypename {
		if c == 0 {
			break
		}
		b = append(b, byte(c)) //nolint:gosec // C char of a filesystem type name
	}
	return string(b), nil
}
