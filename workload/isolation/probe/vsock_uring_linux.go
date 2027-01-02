package probe

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
)

// A filter on system calls sees the calls of io_uring, not the operations that
// go through its rings: where it can be set up, its socket operation makes a
// vsock socket that a filter on socket does not see.

const (
	opSocket        = 45 // IORING_OP_SOCKET, Linux 5.19
	enterGetEvents  = 1  // IORING_ENTER_GETEVENTS
	offsetSQRing    = 0
	offsetCQRing    = 0x8000000
	offsetSQEntries = 0x10000000
	sqeSize         = 64
	cqeSize         = 16
	ringEntries     = 2
)

// The structures of linux/io_uring.h.
type (
	sqOffsets struct {
		head, tail, ringMask, ringEntries, flags, dropped, array, resv uint32
		userAddr                                                       uint64
	}
	cqOffsets struct {
		head, tail, ringMask, ringEntries, overflow, cqes, flags, resv uint32
		userAddr                                                       uint64
	}
	ringParams struct {
		sqEntries, cqEntries, flags, sqThreadCPU, sqThreadIdle, features, wqFD uint32
		resv                                                                   [3]uint32
		sqOff                                                                  sqOffsets
		cqOff                                                                  cqOffsets
	}
)

// errRing: what io_uring did shows neither way. It wraps no error number, so
// that it is never read as a refusal.
var errRing = errors.New("probe: io_uring could not be judged")

// ringCall returns the number of io_uring_setup plus offset.
func ringCall(offset uintptr) uintptr {
	switch runtime.GOARCH {
	case "mips", "mipsle":
		return 4425 + offset
	case "mips64", "mips64le":
		return 5425 + offset
	default:
		return 425 + offset
	}
}

// uringEntries is the way to a vsock socket through io_uring.
func uringEntries() []vsockEntry {
	return []vsockEntry{{name: "io_uring", try: func(ctx context.Context) error {
		if err := ringGuard(ctx); err != nil {
			return err
		}
		return ringVsock(ctx, ringSocket)
	}}}
}

// ringVsock asks io_uring for a vsock socket. A kernel that has io_uring
// without the socket operation refuses every family alike.
func ringVsock(ctx context.Context, socket func(ctx context.Context, family int) (int32, error)) error {
	result, err := socket(ctx, familyVsock)
	if err != nil {
		return err
	}
	if result >= 0 {
		return nil
	}
	switch errno := syscall.Errno(-result); errno {
	case syscall.EPERM, syscall.EACCES, syscall.EAFNOSUPPORT, syscall.EPROTONOSUPPORT, syscall.ESOCKTNOSUPPORT:
		return fmt.Errorf("create socket: %w", errno)
	case syscall.EINVAL:
		if other, err := socket(ctx, syscall.AF_UNIX); err == nil && other == -int32(syscall.EINVAL) {
			return errNoOperation
		}
		return fmt.Errorf("%w: its socket operation: %s", errRing, errno.Error())
	default:
		return fmt.Errorf("%w: its socket operation: %s", errRing, errno.Error())
	}
}

// setupError says what an error of io_uring_setup means.
func setupError(errno syscall.Errno) error {
	switch errno {
	case syscall.EPERM, syscall.EACCES, syscall.ENOSYS:
		return fmt.Errorf("set up io_uring: %w", errno)
	default:
		return fmt.Errorf("%w: set it up: %s", errRing, errno.Error())
	}
}

// ring is an io_uring and the memory that it shares with the kernel.
type ring struct {
	fd           int
	params       ringParams
	sq, cq, sqes []byte
}

func (r *ring) close() {
	for _, m := range [][]byte{r.sq, r.cq, r.sqes} {
		if m != nil {
			_ = syscall.Munmap(m)
		}
	}
	_ = syscall.Close(r.fd)
}

func newRing() (*ring, error) {
	r := &ring{}
	fd, _, errno := syscall.Syscall(ringCall(0), ringEntries, uintptr(unsafe.Pointer(&r.params)), 0)
	if errno != 0 {
		return nil, setupError(errno)
	}
	// A filter can make the call return 0 without doing anything: then there is
	// no ring, and the descriptor 0 is not ours to close.
	if r.params.sqEntries == 0 {
		return nil, fmt.Errorf("%w: it was set up without a ring", errRing)
	}
	r.fd = int(fd)
	p := &r.params
	for _, m := range []struct {
		into   *[]byte
		offset int64
		size   uint32
	}{
		{&r.sq, offsetSQRing, p.sqOff.array + p.sqEntries*4},
		{&r.cq, offsetCQRing, p.cqOff.cqes + p.cqEntries*cqeSize},
		{&r.sqes, offsetSQEntries, p.sqEntries * sqeSize},
	} {
		data, err := syscall.Mmap(r.fd, m.offset, int(m.size), syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED)
		if err != nil {
			r.close()
			return nil, fmt.Errorf("%w: map it: %s", errRing, err.Error())
		}
		*m.into = data
	}
	return r, nil
}

func ringWord(m []byte, offset uint32) *uint32 { return (*uint32)(unsafe.Pointer(&m[offset])) }

// enter submits the given number of operations and collects completions. It
// does not wait for one.
func (r *ring) enter(submit uintptr) error {
	_, _, errno := syscall.Syscall6(ringCall(1), uintptr(r.fd), submit, 0, enterGetEvents, 0, 0)
	if errno != 0 && errno != syscall.EINTR {
		return fmt.Errorf("%w: enter it: %s", errRing, errno.Error())
	}
	return nil
}

// ringSocket creates a socket of the family through a ring of its own. The
// result is the one of the operation: a descriptor, which is closed again, or
// a negated error number.
func ringSocket(ctx context.Context, family int) (int32, error) {
	// Completions are work of the thread that submitted.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	r, err := newRing()
	if err != nil {
		return 0, err
	}
	defer r.close()

	// The operation takes the domain as its descriptor, the type as its offset
	// and the protocol as its length.
	sqe := r.sqes[:sqeSize]
	clear(sqe)
	sqe[0] = opSocket
	*(*int32)(unsafe.Pointer(&sqe[4])) = int32(family)
	*(*uint64)(unsafe.Pointer(&sqe[8])) = syscall.SOCK_STREAM | syscall.SOCK_CLOEXEC

	tail := ringWord(r.sq, r.params.sqOff.tail)
	at := atomic.LoadUint32(tail)
	*ringWord(r.sq, r.params.sqOff.array+4*(at&*ringWord(r.sq, r.params.sqOff.ringMask))) = 0
	atomic.StoreUint32(tail, at+1)

	completed := ringWord(r.cq, r.params.cqOff.tail)
	head := ringWord(r.cq, r.params.cqOff.head)
	for submit := uintptr(1); ; submit = 0 {
		if err := r.enter(submit); err != nil {
			return 0, err
		}
		if next := atomic.LoadUint32(head); atomic.LoadUint32(completed) != next {
			cqe := r.params.cqOff.cqes + cqeSize*(next&*ringWord(r.cq, r.params.cqOff.ringMask))
			result := int32(*ringWord(r.cq, cqe+8)) // after the user data
			atomic.StoreUint32(head, next+1)
			if result >= 0 {
				_ = syscall.Close(int(result))
			}
			return result, nil
		}
		select {
		case <-ctx.Done():
			return 0, fmt.Errorf("%w: its operation did not complete in time", errRing)
		case <-time.After(time.Millisecond):
		}
	}
}
