//go:build !linux && !darwin

package fsguard

// fsType cannot detect filesystems on this platform; it reports a local one.
func fsType(string) (string, error) { return "", nil }
