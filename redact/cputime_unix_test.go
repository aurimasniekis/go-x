//go:build unix && !linux

package redact_test

import (
	"syscall"
	"time"
)

// cpuTime returns the CPU time the whole process has used so far. Unlike wall-clock
// time it does not grow while the process waits for a busy machine to
// schedule it.
func cpuTime() time.Duration {
	var ru syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &ru); err != nil {
		return time.Duration(time.Now().UnixNano())
	}
	return time.Duration(ru.Utime.Nano() + ru.Stime.Nano())
}
