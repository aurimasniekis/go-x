//go:build linux

package redact_test

import (
	"syscall"
	"time"
)

// rusageThread is RUSAGE_THREAD, which package syscall does not export.
const rusageThread = 1

// cpuTime returns the CPU time the calling OS thread has used so far. Callers
// pin the goroutine with runtime.LockOSThread, so that garbage collection
// workers, the race detector's background work and other tests running in the
// process cannot add to the measurement. Unlike wall-clock time it does not
// grow while the thread waits for a busy machine to schedule it.
func cpuTime() time.Duration {
	var ru syscall.Rusage
	if err := syscall.Getrusage(rusageThread, &ru); err != nil {
		return time.Duration(time.Now().UnixNano())
	}
	return time.Duration(ru.Utime.Nano() + ru.Stime.Nano())
}
