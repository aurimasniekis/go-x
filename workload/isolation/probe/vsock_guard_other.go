//go:build linux && !amd64

package probe

import "context"

// ringGuard: there is no child process to try the calls of io_uring in first,
// so a filter that kills on them ends the probe, as it does with the other
// entries of this architecture.
func ringGuard(context.Context) error { return nil }
