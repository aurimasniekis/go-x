//go:build !linux || (!amd64 && !386)

package probe

import "context"

// vsockEntries holds the ordinary call alone: a process of this system and
// architecture has no other way into the kernel that the probe can take without
// running another program.
func vsockEntries(ordinary func() error) []vsockEntry {
	return []vsockEntry{{name: "the ordinary call", try: func(context.Context) error { return ordinary() }}}
}
