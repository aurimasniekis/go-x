//go:build plan9

package health

import "strings"

// isNoSpace reports whether err means the filesystem is full. Plan 9 has no
// errno values; its file servers report the condition as text.
func isNoSpace(err error) bool {
	return err != nil && strings.Contains(err.Error(), "file system full")
}
