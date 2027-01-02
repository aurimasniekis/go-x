package probe

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"syscall"
	"time"
	"unsafe"
)

// The calls of the child that forkCall starts.
const (
	int80Getpid     = iota // getpid, which shows whether the entry exists
	int80Socket            // socket(AF_VSOCK, ...), i386 call 359
	int80Socketcall        // socketcall(SYS_SOCKET, ...), i386 call 102
	nativeSocket           // socket(AF_VSOCK, ...) through SYSCALL
	x32Socket              // the same with the x32 bit in the number
	ringSetup              // io_uring_setup without parameters
	ringEnter              // io_uring_enter without a ring
	childHangs             // pause, which never returns; for tests
	childDumpable          // prctl(PR_GET_DUMPABLE); for tests
)

// childPage is the memory that a child and its parent share.
type childPage struct {
	state  uint32 // one of the child states
	result int32  // what the call returned
}

// The states of a child.
const (
	childStarted  = iota // it has not made the call yet
	childCalling         // it is in the call
	childReturned        // the call returned
)

// forkCall starts a child that notes in the page how far it got, makes one
// system call and ends. The child runs no Go code. It shares the table of
// descriptors with its parent, so that it holds no copy of a descriptor that
// the program closes meanwhile, and it is not dumpable, so that a crash leaves
// no core dump of the program's memory. Its parent waits for it with __WALL:
// it signals no exit, so that no other wait of the program takes it.
//
//go:noescape
func forkCall(call uintptr, page *childPage) (pid, errno uintptr)

// vsockEntries are the ways into the kernel to a vsock socket. Each is taken
// in a child process, also the native one: a filter may kill whoever makes the
// call, and a kernel without the 32-bit entry faults.
func vsockEntries(func() error) []vsockEntry {
	entry := func(name string, call uintptr) vsockEntry {
		return vsockEntry{name: name, try: func(ctx context.Context) error { return tryCall(ctx, call, inChild, closeVsock) }}
	}
	return []vsockEntry{
		entry("the native call", nativeSocket),
		entry("the x32 call", x32Socket),
		entry("int 0x80 socket", int80Socket),
		entry("int 0x80 socketcall", int80Socketcall),
	}
}

// childEnd is how a child ended.
type childEnd struct {
	status syscall.WaitStatus
	page   childPage
}

type childRunner func(ctx context.Context, call uintptr) (childEnd, error)

// tryCall makes a socket call in a child process and says what it gave. A
// socket that the call left in the shared table is given to closeSocket, also
// when the child was cut off after the call.
func tryCall(ctx context.Context, call uintptr, run childRunner, closeSocket func(fd int)) error {
	wasOpen := openDescriptors()
	end, err := run(ctx, call)
	// A filter can make a call say that it worked without doing anything: a
	// descriptor that was open before the call is not one that the call made.
	if fd := int(end.page.result); call != int80Getpid &&
		end.page.state == childReturned && fd >= 0 && !wasOpen(fd) {
		closeSocket(fd)
	}
	if err != nil {
		return err
	}
	result := childResult(end)
	if (call == int80Socket || call == int80Socketcall) && errors.Is(result, errFault) {
		// A fault means no entry only when a harmless call faults too.
		if end, err := run(ctx, int80Getpid); err == nil && errors.Is(childResult(end), errFault) {
			return errNoEntry
		}
	}
	return result
}

// openDescriptors returns which descriptors are open now. Where /proc cannot be
// read, it takes the three standard ones for open.
func openDescriptors() func(fd int) bool {
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		return func(fd int) bool { return fd <= 2 }
	}
	open := map[int]bool{}
	for _, e := range entries {
		// The listing holds its own descriptor, which is closed by now.
		if fd, err := strconv.Atoi(e.Name()); err == nil && isOpen(fd) {
			open[fd] = true
		}
	}
	return func(fd int) bool { return open[fd] }
}

func isOpen(fd int) bool {
	_, _, errno := syscall.Syscall(syscall.SYS_FCNTL, uintptr(fd), syscall.F_GETFD, 0)
	return errno == 0
}

// closeVsock closes the socket that a child left in the shared table. A filter
// can make a call say that it worked without doing anything, so the descriptor
// is closed only when it is such a socket. Nothing is lost when closing fails.
func closeVsock(fd int) {
	const soDomain = 39
	if family, err := syscall.GetsockoptInt(fd, syscall.SOL_SOCKET, soDomain); err == nil && family == familyVsock {
		_ = syscall.Close(fd)
	}
}

// ringGuard tries the calls of io_uring in child processes first, with
// arguments that do nothing, so that a filter that kills does not take the
// probe with it.
func ringGuard(ctx context.Context) error { return guardRing(ctx, inChild) }

func guardRing(ctx context.Context, run childRunner) error {
	end, err := run(ctx, ringSetup)
	if err != nil {
		return err
	}
	var errno syscall.Errno
	switch result := childResult(end); {
	case errors.Is(result, errSeccompKill):
		return result
	case errors.As(result, &errno) && (errno == syscall.EFAULT || errno == syscall.EINVAL):
		// The kernel read the arguments: the call is open.
	case errno != 0:
		return setupError(errno)
	default:
		return fmt.Errorf("%w: setting it up without parameters gave %s", errRing, fmt.Sprint(result))
	}
	// A filter that refuses only the second call does not close io_uring: a
	// ring can be made to need none.
	end, err = run(ctx, ringEnter)
	if err != nil {
		return err
	}
	if result := childResult(end); !errors.Is(result, syscall.EBADF) {
		return fmt.Errorf("%w: io_uring_setup is open and io_uring_enter gave: %s", errRing, fmt.Sprint(result))
	}
	return nil
}

var (
	errFault = errors.New("probe: the child crashed")
	// errChild: the child gave no answer of the call. It wraps no error number,
	// so that it is never read as a refusal.
	errChild = errors.New("probe: no answer from the child process")
)

// childResult says what the child ran into: what the call returned, whatever
// became of the child after it, or how the child died in the call. A child
// that died before the call shows nothing.
func childResult(end childEnd) error {
	switch {
	case end.page.state == childReturned && end.page.result >= 0:
		return nil
	case end.page.state == childReturned:
		return fmt.Errorf("create socket: %w", syscall.Errno(-end.page.result))
	case end.page.state != childCalling:
		return fmt.Errorf("%w: it ended before the call, with wait status %#x", errChild, int(end.status))
	case end.status.Signaled() && end.status.Signal() == syscall.SIGSYS:
		return errSeccompKill
	case end.status.Signaled() && end.status.Signal() == syscall.SIGSEGV:
		return errFault
	}
	return fmt.Errorf("%w: it ended with wait status %#x", errChild, int(end.status))
}

// inChild runs the child and waits for it, killing it when ctx ends first: a
// filter can hold a call for another process to decide.
func inChild(ctx context.Context, call uintptr) (childEnd, error) {
	var end childEnd
	size := int(unsafe.Sizeof(childPage{}))
	shared, err := syscall.Mmap(-1, 0, size, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED|syscall.MAP_ANONYMOUS)
	if err != nil {
		return end, fmt.Errorf("%w: share memory with it: %s", errChild, err.Error())
	}
	defer func() { _ = syscall.Munmap(shared) }()
	page := (*childPage)(unsafe.Pointer(&shared[0]))

	pid, errno := forkCall(call, page)
	if errno != 0 {
		// Only the text: a fork that fails says nothing about vsock.
		return end, fmt.Errorf("%w: start it: %s", errChild, syscall.Errno(errno).Error())
	}
	for {
		got, err := syscall.Wait4(int(pid), &end.status, syscall.WALL|syscall.WNOHANG, nil)
		switch {
		case errors.Is(err, syscall.EINTR):
		case err != nil:
			return end, fmt.Errorf("%w: wait for it: %s", errChild, err.Error())
		case got != 0:
			end.page = *page
			return end, nil
		case ctx.Err() != nil:
			_ = syscall.Kill(int(pid), syscall.SIGKILL)
			_, _ = syscall.Wait4(int(pid), &end.status, syscall.WALL, nil)
			// The call may have returned before the kill.
			end.page = *page
			return end, fmt.Errorf("%w: it did not end in time", errChild)
		default:
			time.Sleep(time.Millisecond)
		}
	}
}
