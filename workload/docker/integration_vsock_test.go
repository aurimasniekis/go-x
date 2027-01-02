//go:build integration && linux && (amd64 || arm64)

// Every way of a program on amd64 to a vsock socket: the native system call,
// the two of 32-bit x86, from a 32-bit program and from a 64-bit one.
package docker_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/workload/docker"
	"github.com/aurimasniekis/go-x/workload/isolation"
)

// The numbers of the i386 table are those of socket (359) and socketcall
// (102); 40 is AF_VSOCK.
const vsock32Program = `package main

import (
	"fmt"
	"syscall"
)

func report(what string, err error) {
	if err != nil {
		fmt.Println("DENIED", what+":", err)
		return
	}
	fmt.Println("GOT", what)
}

func direct(what string, family uintptr) {
	_, _, errno := syscall.RawSyscall(359, family, syscall.SOCK_STREAM, 0)
	if errno != 0 {
		report(what, errno)
		return
	}
	report(what, nil)
}

func main() {
	_, err := syscall.Socket(40, syscall.SOCK_STREAM, 0)
	report("32-socketcall-vsock", err)
	_, err = syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, 0)
	report("32-socketcall-inet", err)
	direct("32-socket-vsock", 40)
	direct("32-socket-inet", syscall.AF_INET)
}
`

const vsock64Program = `package main

import (
	"fmt"
	"syscall"
	"unsafe"
)

// int80 makes a system call of 32-bit x86 from a 64-bit program.
func int80(number, a, b, c uintptr) uintptr

func report(what string, result int) {
	if result < 0 {
		fmt.Println("DENIED", what+":", syscall.Errno(-result))
		return
	}
	fmt.Println("GOT", what)
}

func main() {
	report("int80-socket-vsock", int(int32(int80(359, 40, syscall.SOCK_STREAM, 0))))
	report("int80-socket-inet", int(int32(int80(359, syscall.AF_INET, syscall.SOCK_STREAM, 0))))
	report("int80-socketcall", int(int32(int80(102, 1, 0, 0))))
	fd, err := syscall.Socket(40, syscall.SOCK_STREAM, 0)
	if err != nil {
		fd = -int(err.(syscall.Errno))
	}
	report("64-socket-vsock", fd)
	// io_uring can create a socket without the system call for it, so it
	// must not be set up at all.
	var parameters [120]byte
	_, _, errno := syscall.Syscall(425, 1, uintptr(unsafe.Pointer(&parameters[0])), 0)
	report("64-io_uring_setup", -int(errno))
	report("int80-io_uring_setup", int(int32(int80(425, 1, 0, 0))))
}
`

const int80Source = `#include "textflag.h"

TEXT ·int80(SB),NOSPLIT,$0-40
	MOVQ number+0(FP), AX
	MOVQ a+8(FP), BX
	MOVQ b+16(FP), CX
	MOVQ c+24(FP), DX
	INT $0x80
	MOVQ AX, ret+32(FP)
	RET
`

// vsockPrograms builds the 32-bit and the 64-bit program.
func vsockPrograms(t *testing.T) (thirtyTwo, sixtyFour []byte) {
	t.Helper()
	build := func(arch string, files map[string]string) []byte {
		dir := t.TempDir()
		files["go.mod"] = "module vsock\n\ngo 1.24\n"
		for name, content := range files {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		binary, err := goBuildIn(dir, arch, "build", ".")
		if err != nil {
			t.Fatal(err)
		}
		return binary
	}
	return build("386", map[string]string{"main.go": vsock32Program}),
		build("amd64", map[string]string{"main.go": vsock64Program, "int80_amd64.s": int80Source})
}

// vsockLaunch runs both programs.
func (e *env) vsockLaunch(t *testing.T, id string) isolation.Launch {
	t.Helper()
	thirtyTwo, sixtyFour := vsockPrograms(t)
	l := e.launch(id, e.alpine, "sh", "-c", "/run/vsock/32; /run/vsock/64")
	l.Inject = []isolation.Injection{
		injectBytes("/run/vsock/32", 0o555, thirtyTwo), injectBytes("/run/vsock/64", 0o555, sixtyFour),
	}
	return l
}

func wantLines(t *testing.T, out string, lines ...string) {
	t.Helper()
	for _, line := range lines {
		if !strings.Contains(out, line) {
			t.Errorf("no %q in the output:\n%s", line, out)
		}
	}
}

// noVsock is what a workload of the platform gets: EPERM where seccomp can see
// the family, and ENOSYS for socketcall, where it cannot.
func noVsock(t *testing.T, e *env, opts ...docker.Option) {
	t.Helper()
	code, out := run(t, e.platform(t, opts...), e.vsockLaunch(t, "vsock"))
	t.Log("exit code", code, out)
	wantLines(t, out,
		"DENIED 32-socketcall-vsock: function not implemented",
		"DENIED 32-socketcall-inet: function not implemented",
		"DENIED 32-socket-vsock: operation not permitted",
		"GOT 32-socket-inet",
		"DENIED int80-socket-vsock: operation not permitted",
		"GOT int80-socket-inet",
		"DENIED int80-socketcall: function not implemented",
		"DENIED 64-socket-vsock: operation not permitted",
		"DENIED 64-io_uring_setup: operation not permitted",
		"DENIED int80-io_uring_setup: operation not permitted",
	)
}

func TestIntegrationVsock(t *testing.T) {
	t.Parallel()
	vsock(t, newEnv(t))
}

func vsock(t *testing.T, e *env) {
	t.Helper()
	if e.arch != "amd64" {
		t.Skip("only on amd64")
	}
	noVsock(t, e)

	// With 32-bit sockets allowed, socketcall is open again, also to vsock,
	// and the report says so.
	p := e.platform(t, docker.With32BitSockets(), docker.WithAcceptReached(isolation.NoVsock))
	l := e.vsockLaunch(t, "vsock32")
	if l.Profile.Waive == nil {
		l.Profile.Waive = map[isolation.Guarantee]string{}
	}
	l.Profile.Waive[isolation.NoVsock] = "a 32-bit program"
	in, err := p.Prepare(t.Context(), l)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = in.Close(context.Background()) }()
	for _, f := range in.Report().Findings {
		if f.Guarantee == isolation.NoVsock && (f.Level != isolation.Missing || !slices.Contains(f.Probes, "vsock_any")) {
			t.Errorf("host.no_vsock is %s by %v, want missing", f.Level, f.Probes)
		}
	}
	code, out := run(t, p, func() isolation.Launch {
		again := e.vsockLaunch(t, "vsock32-run")
		again.Profile = l.Profile
		return again
	}())
	t.Log("exit code", code, out)
	wantLines(t, out, "GOT 32-socketcall-inet", "DENIED 32-socket-vsock: operation not permitted")
	if strings.Contains(out, "32-socketcall-vsock: function not implemented") ||
		strings.Contains(out, "32-socketcall-vsock: operation not permitted") {
		t.Error("socketcall is still closed")
	}
}
