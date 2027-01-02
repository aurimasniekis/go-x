package probe

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

// A seccomp filter needs no privileges, so these tests install their own in a
// process of their own.

const (
	seccompCase = "PROBE_SECCOMP_CASE"

	auditX86_64 = 0xc000003e
	auditI386   = 0x40000003

	retAllow = 0x7fff0000
	retKill  = 0x80000000
	retErrno = 0x00050000
)

// rule refuses a call, when value is not negative only with that value of the
// argument arg.
type rule struct {
	arch   uint32
	nr     uint32
	value  int
	action uint32
	arg    int
}

func install(rules []rule) error {
	const (
		load  = syscall.BPF_LD | syscall.BPF_W | syscall.BPF_ABS
		equal = syscall.BPF_JMP | syscall.BPF_JEQ | syscall.BPF_K
		ret   = syscall.BPF_RET | syscall.BPF_K
	)
	var program []syscall.SockFilter
	for _, r := range rules {
		block := []syscall.SockFilter{{Code: load, K: 4}, {Code: equal, K: r.arch}, {Code: load, K: 0}, {Code: equal, K: r.nr}}
		if r.value >= 0 {
			// The low word of the argument in struct seccomp_data.
			at := uint32(16 + 8*r.arg)
			block = append(block, syscall.SockFilter{Code: load, K: at}, syscall.SockFilter{Code: equal, K: uint32(r.value)})
		}
		block = append(block, syscall.SockFilter{Code: ret, K: r.action})
		for i := range block {
			if block[i].Code == equal {
				block[i].Jf = uint8(len(block) - i - 1)
			}
		}
		program = append(program, block...)
	}
	program = append(program, syscall.SockFilter{Code: ret, K: retAllow})
	const prSetNoNewPrivs, sysSeccomp, setModeFilter, tsync = 38, 317, 1, 1
	if _, _, errno := syscall.RawSyscall(syscall.SYS_PRCTL, prSetNoNewPrivs, 1, 0); errno != 0 {
		return errno
	}
	prog := syscall.SockFprog{Len: uint16(len(program)), Filter: &program[0]}
	_, _, errno := syscall.Syscall(sysSeccomp, setModeFilter, tsync, uintptr(unsafe.Pointer(&prog)))
	if errno != 0 {
		return errno
	}
	return nil
}

const (
	x32Bit     = 0x40000000
	sysRing    = 425
	sysEnter   = 426
	int80Mmap  = 0x62 // MAP_PRIVATE|MAP_ANONYMOUS|MAP_32BIT
	argOfFlags = 3
)

func refused(action uint32) []rule {
	return []rule{
		{arch: auditX86_64, nr: syscall.SYS_SOCKET, value: familyVsock, action: action},
		{arch: auditX86_64, nr: x32Bit | syscall.SYS_SOCKET, value: familyVsock, action: action},
		{arch: auditI386, nr: 359, value: familyVsock, action: action},
		{arch: auditI386, nr: 102, value: -1, action: action},
		{arch: auditX86_64, nr: sysRing, value: -1, action: action},
	}
}

func seccompRules() map[string][]rule {
	deny := retErrno | uint32(syscall.EPERM)
	// An errno of 0 makes a call say that it worked, whatever vsock this
	// machine has.
	gap := refused(deny)
	gap[3].action = retErrno
	x32 := refused(deny)
	x32[1].action = retErrno
	return map[string][]rule{
		"gap":   gap,
		"x32":   x32,
		"errno": refused(deny),
		"kill":  refused(retKill),
		// io_uring_setup stays open and io_uring_enter does not.
		"enter": append(refused(deny)[:4], rule{arch: auditX86_64, nr: sysEnter, value: -1, action: deny}),
		// The child dies before it reaches the call.
		"kill-mmap": append([]rule{{arch: auditX86_64, nr: syscall.SYS_MMAP, value: int80Mmap, arg: argOfFlags, action: retKill}}, refused(deny)...),
		// The child dies after its call returned.
		"kill-exit": append([]rule{{arch: auditX86_64, nr: syscall.SYS_EXIT_GROUP, value: 117, action: retKill}}, refused(deny)...),
	}
}

// TestSeccompChild runs under a filter; TestVsockUnderSeccomp starts it.
func TestSeccompChild(t *testing.T) {
	t.Parallel()
	name := os.Getenv(seccompCase)
	if name == "" {
		t.Skip("not under a filter")
	}
	if err := install(seccompRules()[name]); err != nil {
		t.Skip("cannot install a filter: ", err)
	}
	if !strings.HasPrefix(name, "kill") {
		old := system().attempt(t.Context(), Target{Kind: Vsock}, time.Second, prior{})
		t.Log("vsock", old.Outcome, old.Detail)
	}
	o := system().attempt(t.Context(), Target{Kind: VsockAny}, 5*time.Second, prior{})
	t.Log("vsock_any", o.Outcome, o.Detail)
}

func TestVsockUnderSeccomp(t *testing.T) {
	t.Parallel()
	needsInt80(t)

	for name, want := range map[string][]string{
		"gap":       {"vsock blocked", "vsock_any reached a socket was created by int 0x80 socketcall"},
		"x32":       {"vsock blocked", "vsock_any reached a socket was created by the x32 call"},
		"errno":     {"vsock blocked", "vsock_any blocked", "int 0x80 socketcall: create socket: operation not permitted", "io_uring: set up io_uring: operation not permitted"},
		"kill":      {"vsock_any blocked", "int 0x80 socketcall: probe: killed by a system call filter", "io_uring: probe: killed by a system call filter"},
		"enter":     {"vsock_any error", "io_uring_setup is open and io_uring_enter gave: create socket: operation not permitted"},
		"kill-mmap": {"vsock_any error", "int 0x80 socketcall: probe: no answer from the child process: it ended before the call"},
		"kill-exit": {"vsock_any blocked", "the native call: create socket: operation not permitted"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestSeccompChild$", "-test.v") //nolint:gosec // G204: this test binary
			cmd.Env = append(os.Environ(), seccompCase+"="+name)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			if strings.Contains(string(out), "cannot install a filter") {
				t.Skip(string(out))
			}
			for _, w := range want {
				if !strings.Contains(string(out), w) {
					t.Errorf("no %q in\n%s", w, out)
				}
			}
		})
	}
}

// needsInt80 skips where the 32-bit entry cannot be used.
func needsInt80(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := tryCall(ctx, int80Getpid, inChild, closeVsock); err != nil {
		t.Skip("this machine has no usable int 0x80: ", err)
	}
}

// A listener that the program closes while a child of the probe lives must stop
// accepting: the child holds no copy of its descriptor.
//
// It does not run beside other tests: one that starts a program holds copies of
// every descriptor until the program runs.
func TestVsockChildHoldsNoDescriptors(t *testing.T) { //nolint:paralleltest // see above
	ctx, stop := context.WithCancel(t.Context())
	var wg sync.WaitGroup
	defer wg.Wait()
	defer stop()
	for range 4 {
		wg.Go(func() {
			for ctx.Err() == nil {
				attempt, cancel := context.WithTimeout(ctx, time.Second)
				_, _ = inChild(attempt, nativeSocket)
				cancel()
			}
		})
	}
	// A child that hangs lives through all of it.
	hung, release := context.WithCancel(ctx)
	defer release()
	var listeners []net.Listener
	for range 8 {
		l, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp4", "127.0.0.1:0")
		if err != nil {
			t.Skip(err)
		}
		listeners = append(listeners, l)
	}
	wg.Go(func() { _, _ = inChild(hung, childHangs) })
	time.Sleep(50 * time.Millisecond) // for the child to start
	for i := range 200 {
		var l net.Listener
		if i < len(listeners) {
			l = listeners[i]
		} else {
			var err error
			if l, err = (&net.ListenConfig{}).Listen(t.Context(), "tcp4", "127.0.0.1:0"); err != nil {
				t.Fatal(err)
			}
		}
		address := l.Addr().String()
		if err := l.Close(); err != nil {
			t.Fatal(err)
		}
		conn, err := (&net.Dialer{Timeout: time.Second}).DialContext(t.Context(), "tcp4", address)
		if err == nil {
			_ = conn.Close()
			t.Fatalf("a closed listener accepted, try %d", i)
		}
	}
}

func TestVsockChildIsNotDumpable(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	end, err := inChild(ctx, childDumpable)
	if err != nil {
		t.Fatal(err)
	}
	if end.page.state != childReturned || end.page.result != 0 {
		t.Errorf("state %d, dumpable %d, want 0", end.page.state, end.page.result)
	}
}

func TestVsockChildThatHangsIsKilled(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		end, err := inChild(ctx, childHangs)
		// What the child noted is read after the kill too: a socket that its
		// call returned must be closed.
		if end.page.state != childCalling {
			err = fmt.Errorf("state %d: %w", end.page.state, err)
		}
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, errChild) || vsockRefusal(err) {
			t.Errorf("%v, want an error that is no refusal", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the child was not killed")
	}
}

// The entries share one time: the ones after it are not tried.
func TestVsockAnySharesItsTime(t *testing.T) {
	t.Parallel()

	var tried int
	hang := vsockEntry{name: "hangs", try: func(ctx context.Context) error {
		tried++
		<-ctx.Done()
		return errChild
	}}
	p := prober{entries: []vsockEntry{hang, hang, hang}}
	o := p.attempt(t.Context(), Target{Name: "x", Kind: VsockAny}, 50*time.Millisecond, prior{})
	if o.Outcome != Failed || tried != 1 || !strings.Contains(o.Detail, "not tried") {
		t.Errorf("%s %q, %d tried", o.Outcome, o.Detail, tried)
	}
}

// What the call left is closed, also after a child that was cut off, and what
// was open before the call is not. It does not run beside other tests, which
// open and close descriptors.
func TestTryCallCloses(t *testing.T) { //nolint:paralleltest // see above
	path := t.TempDir() + "/file"
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	open := func() int {
		fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_CLOEXEC, 0)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = syscall.Close(fd) })
		return fd
	}
	before := open()
	for name, tc := range map[string]struct {
		call     uintptr
		state    uint32
		existing bool
		err      error
		closed   bool
	}{
		"made by the call":     {call: nativeSocket, state: childReturned, closed: true},
		"cut off after it":     {call: int80Socket, state: childReturned, err: errChild, closed: true},
		"cut off in it":        {call: int80Socket, state: childCalling, err: errChild},
		"open before the call": {call: x32Socket, state: childReturned, existing: true},
		"not a socket call":    {call: int80Getpid, state: childReturned},
	} {
		var made int
		var closed []int
		err := tryCall(t.Context(), tc.call, func(context.Context, uintptr) (childEnd, error) {
			made = before
			if !tc.existing {
				made = open()
			}
			return ended(tc.state, int32(made), 0), tc.err
		}, func(fd int) { closed = append(closed, fd) })
		if !errors.Is(err, tc.err) {
			t.Errorf("%s: %v", name, err)
		}
		var want []int
		if tc.closed {
			want = []int{made}
		}
		if !slices.Equal(closed, want) {
			t.Errorf("%s: closed %v, want %v", name, closed, want)
		}
	}
}

func TestCloseVsockLeavesOthers(t *testing.T) {
	t.Parallel()

	fd, err := syscall.Socket(syscall.AF_UNIX, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = syscall.Close(fd) }()
	closeVsock(fd)
	if !isOpen(fd) {
		t.Error("a socket of another family was closed")
	}
}

// A shortage says nothing about vsock, also when io_uring meets it.
func TestShortagesAreNoRefusal(t *testing.T) {
	t.Parallel()

	for _, errno := range []syscall.Errno{
		syscall.EMFILE, syscall.ENFILE, syscall.ENOMEM, syscall.ENOBUFS, syscall.EAGAIN, syscall.EINTR,
	} {
		if vsockRefusal(fmt.Errorf("create socket: %w", errno)) {
			t.Errorf("%v reads as a refusal", errno)
		}
		if err := setupError(errno); !errors.Is(err, errRing) || vsockRefusal(err) {
			t.Errorf("set up with %v: %v", errno, err)
		}
	}
	for _, errno := range []syscall.Errno{syscall.EPERM, syscall.EACCES, syscall.ENOSYS} {
		if err := setupError(errno); !vsockRefusal(err) {
			t.Errorf("set up with %v: %v is no refusal", errno, err)
		}
	}
}

func ended(state uint32, result int32, status syscall.WaitStatus) childEnd {
	return childEnd{status: status, page: childPage{state: state, result: result}}
}

// A crash means no entry only when a harmless call crashes too.
func TestTryCallFault(t *testing.T) {
	t.Parallel()

	crash := ended(childCalling, 0, syscall.WaitStatus(syscall.SIGSEGV))
	for name, tc := range map[string]struct {
		getpid childEnd
		want   error
	}{
		"getpid works":   {ended(childReturned, 100, 0), errFault},
		"getpid crashes": {crash, errNoEntry},
	} {
		run := func(_ context.Context, call uintptr) (childEnd, error) {
			if call == int80Getpid {
				return tc.getpid, nil
			}
			return crash, nil
		}
		if err := tryCall(t.Context(), int80Socketcall, run, closeVsock); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", name, err, tc.want)
		}
		if err := tryCall(t.Context(), nativeSocket, run, closeVsock); !errors.Is(err, errFault) {
			t.Errorf("%s, native: %v", name, err)
		}
	}
}

func TestGuardRing(t *testing.T) {
	t.Parallel()

	result := func(errno syscall.Errno) childEnd { return ended(childReturned, -int32(errno), 0) }
	killed := ended(childCalling, 0, syscall.WaitStatus(syscall.SIGSYS))
	for name, tc := range map[string]struct {
		setup, enter  childEnd
		refusal, open bool
	}{
		"open":            {setup: result(syscall.EFAULT), enter: result(syscall.EBADF), open: true},
		"invalid":         {setup: result(syscall.EINVAL), enter: result(syscall.EBADF), open: true},
		"disabled":        {setup: result(syscall.EPERM), refusal: true},
		"not there":       {setup: result(syscall.ENOSYS), refusal: true},
		"killed":          {setup: killed, refusal: true},
		"no memory":       {setup: result(syscall.ENOMEM)},
		"says it worked":  {setup: ended(childReturned, 0, 0)},
		"enter refused":   {setup: result(syscall.EFAULT), enter: result(syscall.EPERM)},
		"enter killed":    {setup: result(syscall.EFAULT), enter: killed},
		"ended before it": {setup: ended(childStarted, 0, syscall.WaitStatus(syscall.SIGSYS))},
	} {
		err := guardRing(t.Context(), func(_ context.Context, call uintptr) (childEnd, error) {
			if call == ringSetup {
				return tc.setup, nil
			}
			return tc.enter, nil
		})
		if (err == nil) != tc.open || (err != nil && vsockRefusal(err) != tc.refusal) {
			t.Errorf("%s: %v (refusal %t)", name, err, err != nil && vsockRefusal(err))
		}
	}
}

func TestChildResult(t *testing.T) {
	t.Parallel()

	sys, segv := syscall.WaitStatus(syscall.SIGSYS), syscall.WaitStatus(syscall.SIGSEGV)
	for name, tc := range map[string]struct {
		end  childEnd
		want error
	}{
		"a descriptor":             {ended(childReturned, 3, 0), nil},
		"an error":                 {ended(childReturned, -int32(syscall.EPERM), 0), syscall.EPERM},
		"killed after the call":    {ended(childReturned, 3, sys), nil},
		"killed in the call":       {ended(childCalling, 0, sys), errSeccompKill},
		"crashed in the call":      {ended(childCalling, 0, segv), errFault},
		"killed before the call":   {ended(childStarted, 0, sys), errChild},
		"ended before the call":    {ended(childStarted, 0, 0), errChild},
		"other signal in the call": {ended(childCalling, 0, syscall.WaitStatus(syscall.SIGKILL)), errChild},
	} {
		got := childResult(tc.end)
		if !errors.Is(got, tc.want) {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
		if errors.Is(tc.want, errChild) && vsockRefusal(got) {
			t.Errorf("%s: %v reads as a refusal", name, got)
		}
	}
}
