//go:build linux

package tgmarkdown

import (
	"syscall"
	"time"
)

// rusageThread is RUSAGE_THREAD, which package syscall does not export.
const rusageThread = 1

// cpuTime returns the user CPU time the calling OS thread has used so far. Callers pin the goroutine with
// runtime.LockOSThread, so that garbage collection workers, the race detector's background work and other tests
// running in the process cannot add to the measurement. Unlike wall-clock time it does not grow while the thread
// waits for a busy machine to schedule it. System time is left out: it is mostly page faults on memory the
// process has just taken from the kernel, which on a virtual machine costs far more per byte than the work done
// with it and grows faster than the input.
func cpuTime() time.Duration {
	var ru syscall.Rusage
	if err := syscall.Getrusage(rusageThread, &ru); err != nil {
		return time.Duration(time.Now().UnixNano())
	}
	return time.Duration(ru.Utime.Nano())
}
