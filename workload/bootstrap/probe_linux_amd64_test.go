package bootstrap_test

// On amd64 vsock_any makes each call in a child process. A limit on processes
// stops that child, which must not look like a blocked socket.

import (
	"os"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"unsafe"

	"github.com/aurimasniekis/go-x/workload/isolation"
	"github.com/aurimasniekis/go-x/workload/isolation/probe"
)

// limitedVariable holds the binary that TestHelperNoChildren becomes.
const limitedVariable = "BOOTSTRAP_TEST_NO_CHILDREN"

// refuseChildren makes this thread, and what it executes, get EAGAIN for the
// clone that starts the child of a probe, as at the limit of a cgroup. The
// threads of the Go runtime are started with other flags.
func refuseChildren() syscall.Errno {
	const (
		prSetNoNewPrivs   = 38
		seccompModeFilter = 2
		retAllow          = 0x7fff0000
		retErrno          = 0x00050000
		archX8664         = 0xc000003e
		cloneFiles        = 0x400
		atNumber          = 0 // of struct seccomp_data
		atArch            = 4
		atArg0            = 16
	)
	load := func(at uint32) syscall.SockFilter {
		return syscall.SockFilter{Code: syscall.BPF_LD | syscall.BPF_W | syscall.BPF_ABS, K: at}
	}
	unless := func(value uint32, skip uint8) syscall.SockFilter {
		return syscall.SockFilter{Code: syscall.BPF_JMP | syscall.BPF_JEQ | syscall.BPF_K, Jf: skip, K: value}
	}
	ret := func(value uint32) syscall.SockFilter {
		return syscall.SockFilter{Code: syscall.BPF_RET | syscall.BPF_K, K: value}
	}
	filter := []syscall.SockFilter{
		load(atArch), unless(archX8664, 5),
		load(atNumber), unless(syscall.SYS_CLONE, 3),
		load(atArg0), unless(cloneFiles, 1),
		ret(retErrno | uint32(syscall.EAGAIN)),
		ret(retAllow),
	}
	program := syscall.SockFprog{Len: uint16(len(filter)), Filter: &filter[0]}
	if _, _, errno := syscall.RawSyscall(syscall.SYS_PRCTL, prSetNoNewPrivs, 1, 0); errno != 0 {
		return errno
	}
	_, _, errno := syscall.RawSyscall(syscall.SYS_PRCTL, syscall.PR_SET_SECCOMP, seccompModeFilter,
		uintptr(unsafe.Pointer(&program)))
	return errno
}

// TestHelperNoChildren is not a test: it becomes the binary, under the filter.
func TestHelperNoChildren(t *testing.T) {
	t.Parallel()
	binary := os.Getenv(limitedVariable)
	if binary == "" {
		t.Skip("run by TestProbeBinaryWithoutChildren")
	}
	runtime.LockOSThread() // the filter is that of one thread, and exec keeps it
	if errno := refuseChildren(); errno != 0 {
		t.Fatal("filter:", errno)
	}
	t.Fatal(syscall.Exec(binary, []string{binary, "probe"}, os.Environ())) //nolint:gosec // G702: the test's own binary
}

func TestProbeBinaryWithoutChildren(t *testing.T) {
	t.Parallel()
	input := encoded(t, probe.Input{
		Prohibited: []probe.Target{vsockAny()},
		Control:    []probe.Observation{{Target: vsockAny(), Outcome: probe.Reached, TimeoutMillis: 2000}},
	})
	argv := []string{"/usr/bin/env", limitedVariable + "=" + hostBinary(t), os.Args[0], "-test.run=^TestHelperNoChildren$"}
	got := results(t, input, argv...)
	if len(got) != 1 || got[0].Outcome != probe.Failed || got[0].Level != isolation.Unknown {
		t.Fatalf("results = %+v, want an error", got)
	}
	if !strings.Contains(got[0].Detail, "no answer from the child process: start it") {
		t.Errorf("detail = %q", got[0].Detail)
	}
}
