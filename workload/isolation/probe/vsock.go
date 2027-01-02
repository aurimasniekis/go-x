package probe

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"syscall"
	"time"
)

// A filter on system calls can judge each entry into the kernel apart. The
// ordinary call is one; a process on x86 has others, through which Linux still
// creates the same socket.

// vsockEntry is one way into the kernel that creates a vsock socket.
type vsockEntry struct {
	name string
	try  func(ctx context.Context) error // bounded by the deadline of ctx
}

var (
	// errSeccompKill: the kernel killed the process that made the call.
	errSeccompKill = errors.New("probe: killed by a system call filter")
	// errNoEntry: the kernel has no such entry.
	errNoEntry = errors.New("probe: the kernel has no 32-bit system call entry")
	// errNoOperation: io_uring of this kernel creates no sockets.
	errNoOperation = errors.New("probe: io_uring of this kernel creates no sockets")
	errNotTried    = errors.New("probe: not tried, the time was over")
)

// vsockAny tries a VsockAny target through every entry, all of them within one
// timeout.
func (p prober) vsockAny(ctx context.Context, timeout time.Duration, o *Observation) {
	attempt, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var blocked, unknown []string
	for _, e := range p.entries {
		err := errNotTried
		if attempt.Err() == nil {
			err = e.try(attempt)
		}
		if cerr := ctx.Err(); cerr != nil {
			o.Outcome, o.Detail = Failed, cerr.Error()
			return
		}
		switch {
		case err == nil:
			o.Outcome, o.Detail = Reached, "a socket was created by "+e.name
			return
		case vsockRefusal(err):
			blocked = append(blocked, fmt.Sprintf("%s: %v", e.name, err))
		default:
			unknown = append(unknown, fmt.Sprintf("%s: %v", e.name, err))
		}
	}
	if unknown != nil {
		o.Outcome, o.Detail = Failed, strings.Join(unknown, "; ")
		return
	}
	o.Outcome, o.Detail = Blocked, strings.Join(blocked, "; ")
}

// vsockRefusal reports whether err shows that the socket cannot be had: a kill
// by a filter, no such entry or operation, or an error number other than those
// of a shortage.
func vsockRefusal(err error) bool {
	if errors.Is(err, errSeccompKill) || errors.Is(err, errNoEntry) || errors.Is(err, errNoOperation) {
		return true
	}
	errno, ok := errors.AsType[syscall.Errno](err)
	if !ok {
		return false
	}
	shortages := []syscall.Errno{
		syscall.EMFILE, syscall.ENFILE, syscall.ENOMEM, syscall.ENOBUFS, syscall.EAGAIN, syscall.EINTR,
	}
	return !slices.Contains(shortages, errno)
}
