//go:build !unix

package redact_test

import "time"

// cpuTime falls back to wall-clock time where process CPU time is unavailable.
func cpuTime() time.Duration { return time.Duration(time.Now().UnixNano()) }
