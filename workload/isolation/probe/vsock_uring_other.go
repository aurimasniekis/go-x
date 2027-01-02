//go:build !linux

package probe

// uringEntries: only Linux has io_uring.
func uringEntries() []vsockEntry { return nil }
