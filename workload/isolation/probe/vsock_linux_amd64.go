package probe

import (
	"errors"
	"fmt"
	"syscall"
	"time"
)

// The calls of the child that forkInt80 starts.
const (
	int80Getpid     = iota // getpid, which shows whether the entry exists
	int80Socket            // socket(AF_VSOCK, ...), i386 call 359
	int80Socketcall        // socketcall(SYS_SOCKET, ...), i386 call 102
	nativeSocket           // socket(AF_VSOCK, ...) through SYSCALL
)

// int80NoMemory is the exit status of a child that could not prepare its call.
const int80NoMemory = 255

// forkCall starts a child that makes one system call and exits with 0 or the
// error number. The child runs no Go code. Its parent
// waits for it with __WALL: it signals no exit, so that no other wait of the
// program takes it.
//
//go:noescape
func forkCall(call uintptr) (pid, errno uintptr)

// vsockEntries are the ways into the kernel to a vsock socket. Each is taken
// in a child process, also the native one: a filter may kill whoever makes the
// call, and a kernel without the 32-bit entry faults.
func vsockEntries(func() error) []vsockEntry {
	entry := func(name string, call uintptr) vsockEntry {
		return vsockEntry{name: name, try: func(timeout time.Duration) error { return tryCall(call, timeout) }}
	}
	return []vsockEntry{
		entry("the native call", nativeSocket),
		entry("int 0x80 socket", int80Socket),
		entry("int 0x80 socketcall", int80Socketcall),
	}
}

// tryCall makes a call in a child process and says what it gave.
func tryCall(call uintptr, timeout time.Duration) error {
	status, err := inChild(call, timeout)
	if err != nil {
		return err
	}
	result := childResult(status)
	if call != nativeSocket && errors.Is(result, errFault) {
		// A fault means no entry only when a harmless call faults too.
		if status, err := inChild(int80Getpid, timeout); err == nil && errors.Is(childResult(status), errFault) {
			return errNoEntry
		}
	}
	return result
}

var (
	errFault = errors.New("probe: the child crashed")
	// errChild: the child gave no answer of the call. It wraps no error number,
	// so that it is never read as a refusal.
	errChild = errors.New("probe: no answer from the child process")
)

// childResult says what the exit of the child means.
func childResult(status syscall.WaitStatus) error {
	switch {
	case status.Exited() && status.ExitStatus() == 0:
		return nil
	case status.Exited() && status.ExitStatus() == int80NoMemory:
		return fmt.Errorf("%w: it could not prepare its call", errChild)
	case status.Exited():
		return fmt.Errorf("create socket: %w", syscall.Errno(status.ExitStatus()))
	case status.Signaled() && status.Signal() == syscall.SIGSYS:
		return errSeccompKill
	case status.Signaled() && status.Signal() == syscall.SIGSEGV:
		return errFault
	}
	return fmt.Errorf("%w: it ended with wait status %#x", errChild, int(status))
}

// inChild runs the child and waits for it, killing it when it takes longer than
// the timeout: a filter can hold a call for another process to decide.
func inChild(call uintptr, timeout time.Duration) (syscall.WaitStatus, error) {
	var status syscall.WaitStatus
	pid, errno := forkCall(call)
	if errno != 0 {
		// Only the text: a fork that fails says nothing about vsock.
		return status, fmt.Errorf("%w: start it: %s", errChild, syscall.Errno(errno).Error())
	}
	deadline := time.Now().Add(timeout)
	for {
		got, err := syscall.Wait4(int(pid), &status, syscall.WALL|syscall.WNOHANG, nil)
		switch {
		case errors.Is(err, syscall.EINTR):
		case err != nil:
			return status, fmt.Errorf("%w: wait for it: %s", errChild, err.Error())
		case got != 0:
			return status, nil
		case time.Now().After(deadline):
			_ = syscall.Kill(int(pid), syscall.SIGKILL)
			_, _ = syscall.Wait4(int(pid), &status, syscall.WALL, nil)
			return status, fmt.Errorf("%w: it did not end in time", errChild)
		default:
			time.Sleep(time.Millisecond)
		}
	}
}
