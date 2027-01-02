package probe

import (
	"errors"
	"os"
	"os/exec"
	"strings"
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

// rule refuses a call, when arg0 is not negative only with that first argument.
type rule struct {
	arch   uint32
	nr     uint32
	arg0   int
	action uint32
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
		if r.arg0 >= 0 {
			block = append(block, syscall.SockFilter{Code: load, K: 16}, syscall.SockFilter{Code: equal, K: uint32(r.arg0)})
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

func refused(action uint32) []rule {
	return []rule{
		{auditX86_64, syscall.SYS_SOCKET, familyVsock, action},
		{auditI386, 359, familyVsock, action},
		{auditI386, 102, -1, action},
	}
}

func seccompRules() map[string][]rule {
	gap := refused(retErrno | uint32(syscall.EPERM))
	// An errno of 0 makes socketcall say that it worked, whatever vsock this
	// machine has.
	gap[2].action = retErrno
	return map[string][]rule{
		"gap":   gap,
		"errno": refused(retErrno | uint32(syscall.EPERM)),
		"kill":  refused(retKill),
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
	if name != "kill" {
		old := system().attempt(t.Context(), Target{Kind: Vsock}, time.Second)
		t.Log("vsock", old.Outcome, old.Detail)
	}
	o := system().attempt(t.Context(), Target{Kind: VsockAny}, 5*time.Second)
	t.Log("vsock_any", o.Outcome, o.Detail)
}

func TestVsockUnderSeccomp(t *testing.T) {
	t.Parallel()

	if err := tryCall(int80Getpid, 5*time.Second); err != nil {
		t.Skip("this machine has no usable int 0x80: ", err)
	}
	for name, want := range map[string][]string{
		"gap":   {"vsock blocked", "vsock_any reached a socket was created by int 0x80 socketcall"},
		"errno": {"vsock blocked", "vsock_any blocked", "int 0x80 socketcall: create socket: operation not permitted"},
		"kill":  {"vsock_any blocked", "int 0x80 socketcall: probe: killed by a system call filter"},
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

func TestChildResult(t *testing.T) {
	t.Parallel()

	// Wait statuses of Linux: the signal, or the exit status shifted by 8.
	for status, want := range map[syscall.WaitStatus]error{
		0:                                   nil,
		syscall.WaitStatus(1 << 8):          syscall.EPERM,
		syscall.WaitStatus(syscall.SIGSYS):  errSeccompKill,
		syscall.WaitStatus(syscall.SIGSEGV): errFault,
	} {
		if got := childResult(status); !errors.Is(got, want) {
			t.Errorf("%#x: %v, want %v", int(status), got, want)
		}
	}
	for _, status := range []syscall.WaitStatus{int80NoMemory << 8, syscall.WaitStatus(syscall.SIGKILL)} {
		if err := childResult(status); err == nil || vsockRefusal(err) {
			t.Errorf("%#x: %v, want an error that is no refusal", int(status), err)
		}
	}
}
