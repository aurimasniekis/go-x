package hostexec_test

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/hostexec"
)

// controlPath replaces the private control path in args with "<ctl>" and
// returns it.
func controlPath(args []string) (string, []string) {
	var ctl string
	out := slices.Clone(args)
	for i, a := range out {
		if p, ok := strings.CutPrefix(a, "ControlPath="); ok && p != "none" {
			ctl, out[i] = p, "ControlPath=<ctl>"
		}
	}
	return ctl, out
}

// sshDefaults are the options every ssh invocation gets with the default
// settings.
var sshDefaults = []string{
	"-T", "-e", "none", "-x", "-a",
	"-o", "BatchMode=yes",
	"-o", "StrictHostKeyChecking=yes",
	"-o", "ConnectTimeout=10",
	"-o", "ServerAliveInterval=15",
	"-o", "ServerAliveCountMax=4",
	"-o", "ClearAllForwardings=yes",
	"-o", "LogLevel=ERROR",
}

const login = `exec /bin/sh -c 'IFS= read -r n && s=$(dd bs=1 count="$n" 2>/dev/null) && eval "$s"'`

func TestSSHArgv(t *testing.T) {
	t.Parallel()
	custom := slices.Concat([]string{"-o", "ProxyJump=bastion"}, []string{
		"-T", "-e", "none", "-x", "-a",
		"-o", "BatchMode=yes",
		"-o", "StrictHostKeyChecking=accept-new",
		"-o", "ConnectTimeout=2",
		"-o", "ServerAliveInterval=0",
		"-o", "ServerAliveCountMax=4",
		"-o", "ClearAllForwardings=yes",
		"-o", "LogLevel=ERROR",
		"-F", "/dev/null",
		"-l", "me",
		"-p", "2222",
		"-i", "/keys/id", "-o", "IdentitiesOnly=yes",
		"-o", `UserKnownHostsFile=/kh "/with space/kh"`, "-o", "GlobalKnownHostsFile=/dev/null",
	})
	tests := []struct {
		name    string
		opts    []hostexec.SSHOption
		base    []string
		persist string
	}{
		{"defaults", nil, sshDefaults, "60"},
		{"options", []hostexec.SSHOption{
			hostexec.WithSSHOption("ProxyJump", "bastion"),
			hostexec.WithConfigFile("/dev/null"),
			hostexec.WithUser("me"),
			hostexec.WithPort(2222),
			hostexec.WithIdentityFile("/keys/id"),
			hostexec.WithKnownHostsFile("/kh", "/with space/kh"),
			hostexec.WithHostKeyPolicy(hostexec.HostKeyAcceptNew),
			hostexec.WithConnectTimeout(1500 * time.Millisecond),
			hostexec.WithConnectTimeout(0), // keeps the previous value
			hostexec.WithKeepAlive(0, 0),
			hostexec.WithControlPersist(90 * time.Second),
			hostexec.WithControlPersist(-1),
		}, custom, "90"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			h := w.ssh(t, tt.opts...)
			cmd := h.Command("true")
			cmd.Env = []string{"SECRET=hx-secret-value"}
			if err := cmd.Run(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := h.Close(); err != nil {
				t.Fatal(err)
			}
			logged := w.logged(t, "ssh")
			if len(logged) != 3 {
				t.Fatalf("ssh ran %d times: %q", len(logged), logged)
			}
			want := [][]string{
				slices.Concat(tt.base, []string{"-o", "ControlMaster=yes", "-o", "ControlPersist=" + tt.persist, "-o", "ControlPath=<ctl>", "-f", "-N", "--", "box"}),
				slices.Concat(tt.base, []string{"-o", "ControlMaster=no", "-o", "ControlPath=<ctl>", "--", "box", login}),
				slices.Concat(tt.base, []string{"-o", "ControlPath=<ctl>", "-O", "exit", "--", "box"}),
			}
			var ctl string
			for i, args := range logged {
				var got []string
				ctl, got = controlPath(args)
				if !slices.Equal(got, want[i]) {
					t.Errorf("call %d:\ngot  %q\nwant %q", i, got, want[i])
				}
				if strings.Contains(strings.Join(args, " "), "hx-secret-value") {
					t.Errorf("call %d leaks an environment value: %q", i, args)
				}
			}
			if len(ctl) > 90 {
				t.Errorf("control path too long for a socket: %q", ctl)
			}
			if _, err := os.Stat(filepath.Dir(ctl)); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("control directory left after Close: %v", err)
			}
			via, err := h.Via()
			if err != nil || !strings.HasSuffix(via, " -- box") || strings.Contains(via, "Control") {
				t.Errorf("Via = %q, %v", via, err)
			}
		})
	}
}

func TestSSHMultiplexing(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	h := w.ssh(t)
	if err := h.Connect(t.Context()); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := h.Command("true").Run(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	// The master went away (ControlPersist expired): the next command
	// starts a new one.
	ctl, _ := controlPath(w.logged(t, "ssh")[0])
	if err := os.Remove(ctl); err != nil {
		t.Fatal(err)
	}
	if err := h.Command("true").Run(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	var events []string
	for _, e := range w.logged(t, "ssh-events") {
		events = append(events, e[0])
	}
	want := []string{"master", "mux", "mux", "master", "mux", "exit"}
	if !slices.Equal(events, want) {
		t.Errorf("events %q, want %q", events, want)
	}
}

func TestSSHWithoutMultiplexing(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	h := w.ssh(t, hostexec.WithoutMultiplexing())
	if err := h.Connect(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	logged := w.logged(t, "ssh")
	if len(logged) != 1 || !slices.Equal(logged[0][len(sshDefaults):], []string{"-o", "ControlMaster=no", "-o", "ControlPath=none", "--", "box", login}) {
		t.Errorf("ssh calls: %q", logged)
	}
}

func TestSSHFailures(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		sw     string
		opts   []hostexec.SSHOption
		cause  error
		op     string
		stderr string
	}{
		{"auth", "auth-fail", nil, hostexec.ErrAuth, "connect", "Permission denied"},
		{"auth nomux", "auth-fail", []hostexec.SSHOption{hostexec.WithoutMultiplexing()}, hostexec.ErrAuth, "start", "Permission denied"},
		{"host key", "hostkey-fail", nil, hostexec.ErrHostKey, "connect", "Host key verification failed"},
		{"host key nomux", "hostkey-fail", []hostexec.SSHOption{hostexec.WithoutMultiplexing()}, hostexec.ErrHostKey, "start", "Host key"},
		{"unreachable", "unreachable", nil, nil, "connect", "Connection refused"},
		{"unreachable nomux", "unreachable", []hostexec.SSHOption{hostexec.WithoutMultiplexing()}, nil, "start", "Connection refused"},
		{"master", "master-fail", nil, nil, "connect", "master failed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			w := newWorld(t)
			w.set(t, tt.sw)
			h := w.ssh(t, tt.opts...)
			_, readErr := h.ReadFile(t.Context(), "/etc/hosts")
			for _, err := range []error{h.Connect(t.Context()), h.Command("true").Run(t.Context()), readErr} {
				te, ok := errors.AsType[*hostexec.TransportError](err)
				if !ok {
					t.Fatalf("got %v, want a TransportError", err)
				}
				// ssh's own exit status is not the program's.
				if _, ok := errors.AsType[*hostexec.ExitError](err); ok {
					t.Errorf("%v matches ExitError", err)
				}
				if te.Host != "ssh:box" || te.Op != tt.op || !strings.Contains(te.Stderr, tt.stderr) || !strings.Contains(te.Error(), tt.stderr) {
					t.Errorf("TransportError %+v", te)
				}
				if tt.cause != nil && !errors.Is(err, tt.cause) {
					t.Errorf("%v is not %v", err, tt.cause)
				}
				for _, other := range []error{hostexec.ErrAuth, hostexec.ErrHostKey, hostexec.ErrNotFound} {
					if !errors.Is(tt.cause, other) && errors.Is(err, other) {
						t.Errorf("%v is %v", err, other)
					}
				}
			}
		})
	}
}

func TestSSHMissingClient(t *testing.T) {
	t.Parallel()
	h, err := hostexec.SSH("box", hostexec.WithSSHBinary("/hostexec/no/ssh"), hostexec.WithoutMultiplexing())
	if err != nil {
		t.Fatal(err)
	}
	err = h.Command("true").Run(t.Context())
	if _, ok := errors.AsType[*hostexec.TransportError](err); !ok || errors.Is(err, hostexec.ErrNotFound) {
		t.Errorf("missing ssh: %v", err)
	}
	h, err = hostexec.SSH("box", hostexec.WithSSHBinary("hostexec-no-ssh"))
	if err != nil {
		t.Fatal(err)
	}
	err = h.Connect(t.Context())
	if _, ok := errors.AsType[*hostexec.TransportError](err); !ok || errors.Is(err, hostexec.ErrNotFound) {
		t.Errorf("missing ssh: %v", err)
	}
}

func TestSSHLoginNoise(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	w.set(t, "motd")
	h := w.ssh(t)
	cmd := h.Command(w.helper, "exit", "0")
	out, err := cmd.CombinedOutput(t.Context())
	if err != nil || (string(out) != "outerr" && string(out) != "errout") {
		t.Errorf("output %q, %v", out, err)
	}
	conn, err := h.DialCommand(t.Context(), w.helper, "echo")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write([]byte("x")); err != nil {
		t.Fatal(err)
	}
	b := make([]byte, 1)
	if _, err := conn.Read(b); err != nil || b[0] != 'x' {
		t.Errorf("first byte %q, %v", b, err)
	}
	_ = conn.Close()
}

// TestStartCancelKillsStartedProgram cancels the context as soon as the
// program has started. The fake ssh runs the program in its own session, as
// sshd does, so killing the ssh client does not stop it: Start must signal
// it on the target, whichever way it returns.
func TestStartCancelKillsStartedProgram(t *testing.T) {
	t.Parallel()
	for i := range 30 {
		w := newWorld(t)
		h := w.ssh(t, hostexec.WithoutMultiplexing())
		pidFile := filepath.Join(w.dir, "pid")
		ctx, cancel := context.WithCancel(t.Context())
		cmd := h.Command("/bin/sh", "-c", "echo $$ > \"$1.tmp\" && mv \"$1.tmp\" \"$1\" && exec \"$2\" hold", "x", pidFile, w.helper)
		// Cancel as soon as the fake ssh has started: usually before
		// Start has read the program's status line, so Start returns
		// with the context's error while the program may be running.
		logFile := filepath.Join(w.dir, "ssh.log")
		stop := make(chan struct{})
		go func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				if _, err := os.Stat(logFile); err == nil {
					cancel()
					return
				}
				runtime.Gosched()
			}
		}()
		err := cmd.Start(ctx)
		close(stop)
		if err == nil {
			cancel()
			_ = cmd.Wait()
		}
		cancel()
		data, rerr := os.ReadFile(pidFile)
		if rerr != nil {
			continue // canceled before the program ran
		}
		pid, perr := strconv.Atoi(strings.TrimSpace(string(data)))
		if perr != nil {
			t.Fatalf("round %d: pid file %q", i, data)
		}
		deadline := time.Now().Add(10 * time.Second)
		for syscall.Kill(pid, 0) == nil && time.Now().Before(deadline) {
			runtime.Gosched()
		}
		if syscall.Kill(pid, 0) == nil {
			_ = syscall.Kill(-pid, syscall.SIGKILL)
			t.Fatalf("round %d: program %d still runs after Start returned %v", i, pid, err)
		}
	}
}

func TestSSHSignalExit(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	h := w.ssh(t)
	cmd, _, _ := startReady(t, w, h, "signal", nil)
	if err := cmd.Signal(t.Context(), syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	// OpenSSH reports death by signal as 255.
	if ee, ok := errors.AsType[*hostexec.ExitError](cmd.Wait()); !ok || ee.Code != 255 || ee.Signal != "" {
		t.Errorf("Wait = %v", ee)
	}
}

func TestSSHInvalid(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		dest string
		opts []hostexec.SSHOption
	}{
		{"empty", "", nil},
		{"option", "-oProxyCommand=x", nil},
		{"space", "a b", nil},
		{"newline", "a\nb", nil},
		{"port", "box", []hostexec.SSHOption{hostexec.WithPort(70000)}},
		{"binary", "box", []hostexec.SSHOption{hostexec.WithSSHBinary("")}},
		{"user", "box", []hostexec.SSHOption{hostexec.WithUser("-x")}},
		{"identity", "box", []hostexec.SSHOption{hostexec.WithIdentityFile("a\nb")}},
		{"known hosts", "box", []hostexec.SSHOption{hostexec.WithKnownHostsFile(`a"b`)}},
		{"option key", "box", []hostexec.SSHOption{hostexec.WithSSHOption("Bad Key", "v")}},
		{"option value", "box", []hostexec.SSHOption{hostexec.WithSSHOption("Key", "a\nb")}},
		{"policy", "box", []hostexec.SSHOption{hostexec.WithHostKeyPolicy(7)}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if _, err := hostexec.SSH(tt.dest, tt.opts...); !errors.Is(err, fs.ErrInvalid) {
				t.Errorf("SSH(%q) = %v", tt.dest, err)
			}
		})
	}
	h, err := hostexec.SSH("user@box", nil)
	if err != nil || h.String() != "ssh:user@box" {
		t.Errorf("String = %q, %v", h, err)
	}
}
