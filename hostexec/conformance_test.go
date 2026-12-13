package hostexec_test

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"testing/fstest"
	"time"

	"github.com/aurimasniekis/go-x/hostexec"
)

// conformanceCase is a behavior every backend must show.
type conformanceCase struct {
	name string
	run  func(t caseT, w *world, h *hostexec.Host)
}

// caseT is the *testing.T of a conformance case body. Case bodies are
// tests in their own right, not helpers, so failures report their lines.
type caseT struct{ *testing.T }

// TestConformance runs every case against every backend: the local
// machine and the fake ssh, docker and podman clients, which run the realDir
// bootstrap, wrapper and scripts under the local /bin/sh.
func TestConformance(t *testing.T) {
	t.Parallel()
	for _, b := range backends() {
		t.Run(b.name, func(t *testing.T) {
			t.Parallel()
			for _, tc := range conformanceCases() {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					w := newWorld(t)
					tc.run(caseT{t}, w, b.new(t, w))
				})
			}
		})
	}
}

func conformanceCases() []conformanceCase {
	return []conformanceCase{
		{"args", testArgs},
		{"env", testEnv},
		{"dir", testDir},
		{"stdin", testStdin},
		{"exit code", testExitCode},
		{"not found", testNotFound},
		{"combined output", testCombinedOutput},
		{"output copiers", testOutputCopiers},
		{"pipes", testPipes},
		{"signal", testSignal},
		{"cancel", testCancel},
		{"cancel after wait delay", testCancelWaitDelay},
		{"invalid", testInvalid},
		{"mkdirtemp", testMkdirTemp},
		{"mkdirall", testMkdirAll},
		{"writefile", testWriteFile},
		{"writefs", testWriteFS},
		{"writefs hostile names", testWriteFSHostileNames},
		{"readfile", testReadFile},
		{"remove", testRemove},
		{"permission", testPermission},
		{"realpath", testRealPath},
		{"lookpath", testLookPath},
		{"dial command", testDialCommand},
		{"dial unix", testDialUnix},
		{"closed", testClosed},
	}
}

func testArgs(t caseT, w *world, h *hostexec.Host) {
	args := []string{"plain", "with space", "it's", `"double"`, "$HOME", "`id`", "a\nb", "\xff\xfe", "", "-n", "*", "~", "A=b", "if"}
	out, err := h.Command(w.helper, append([]string{"args"}, args...)...).Output(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
	if !slices.Equal(got, args) {
		t.Errorf("args\ngot  %q\nwant %q", got, args)
	}
}

func testEnv(t caseT, w *world, h *hostexec.Host) {
	cmd := h.Command(w.helper, "env", "HX_INHERITED", "HX_VALUE", "HX_OVERRIDE", "PATH")
	cmd.Env = []string{"HX_VALUE=multi\nline 'quoted' $x", "HX_OVERRIDE=first", "HX_OVERRIDE=second"}
	cmd.Unset = []string{"HX_INHERITED"}
	out, err := cmd.Output(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Split(string(out), "\x00")
	want := []string{"HX_INHERITED=<unset>", "HX_VALUE=multi\nline 'quoted' $x", "HX_OVERRIDE=second"}
	if !slices.Equal(got[:3], want) {
		t.Errorf("env\ngot  %q\nwant %q", got[:3], want)
	}
	if got[3] == "PATH=<unset>" {
		t.Error("PATH was not inherited")
	}

	// Env wins over Unset for the same name.
	cmd = h.Command(w.helper, "env", "HX_INHERITED")
	cmd.Unset = []string{"HX_INHERITED"}
	cmd.Env = []string{"HX_INHERITED=again"}
	if out, err := cmd.Output(t.Context()); err != nil || string(out) != "HX_INHERITED=again\x00" {
		t.Errorf("Env over Unset: %q, %v", out, err)
	}
}

func testDir(t caseT, w *world, h *hostexec.Host) {
	dir := w.dir
	cmd := h.Command(w.helper, "pwd")
	cmd.Dir = dir
	if out, err := cmd.Output(t.Context()); err != nil || string(out) != dir {
		t.Errorf("pwd = %q, %v; want %q", out, err, dir)
	}
	cmd = h.Command(w.helper, "pwd")
	cmd.Dir = filepath.Join(dir, "missing")
	if err := cmd.Run(t.Context()); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("missing dir: %v", err)
	}
}

func testStdin(t caseT, w *world, h *hostexec.Host) {
	data := bytes.Repeat([]byte("binary\x00\xff\n"), 100_000)
	cmd := h.Command(w.helper, "echo")
	cmd.Stdin = bytes.NewReader(data)
	out, err := cmd.Output(t.Context())
	if err != nil || !bytes.Equal(out, data) {
		t.Errorf("echo: %d bytes, %v; want %d bytes", len(out), err, len(data))
	}

	// Nil Stdin is empty input.
	if out, err := h.Command(w.helper, "echo").Output(t.Context()); err != nil || len(out) != 0 {
		t.Errorf("nil stdin: %q, %v", out, err)
	}

	// An *os.File is passed through.
	f, err := os.Open(w.helper)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	cmd = h.Command(w.helper, "echo")
	cmd.Stdin = f
	var buf bytes.Buffer
	cmd.Stdout = &buf
	if err := cmd.Run(t.Context()); err != nil || buf.Len() == 0 {
		t.Errorf("file stdin: %d bytes, %v", buf.Len(), err)
	}
}

func testExitCode(t caseT, w *world, h *hostexec.Host) {
	out, err := h.Command(w.helper, "exit", "3").Output(t.Context())
	ee, ok := errors.AsType[*hostexec.ExitError](err)
	if !ok || ee.Code != 3 || string(ee.Stderr) != "err" || string(out) != "out" {
		t.Fatalf("exit 3: out %q, err %v", out, err)
	}
	if !strings.Contains(ee.Error(), "exit status 3") {
		t.Errorf("Error() = %q", ee.Error())
	}

	// Stderr to a writer is not captured in the error.
	cmd := h.Command(w.helper, "exit", "4")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	_, err = cmd.Output(t.Context())
	if ee, ok := errors.AsType[*hostexec.ExitError](err); !ok || ee.Code != 4 || ee.Stderr != nil || stderr.String() != "err" {
		t.Errorf("exit 4: %v, stderr %q", err, stderr.String())
	}
}

func testNotFound(t caseT, _ *world, h *hostexec.Host) {
	// Shell builtins and keywords are not programs: no backend finds them.
	for _, name := range []string{"hostexec-no-such-program", "/hostexec/no/such/program", "cd", "export", "if"} {
		err := h.Command(name).Run(t.Context())
		if !errors.Is(err, hostexec.ErrNotFound) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func testCombinedOutput(t caseT, w *world, h *hostexec.Host) {
	out, err := h.Command(w.helper, "exit", "0").CombinedOutput(t.Context())
	if err != nil || (string(out) != "outerr" && string(out) != "errout") {
		t.Errorf("CombinedOutput = %q, %v", out, err)
	}
}

// testOutputCopiers checks that Output, CombinedOutput and Run are done
// with the caller's writers when they return, whether the program ran or
// was never found, and that a program that never started never read its
// Stdin: under -race, a copier still running would be reported.
func testOutputCopiers(t caseT, w *world, h *hostexec.Host) {
	missing := filepath.Join(w.dir, "missing")
	tests := []struct {
		name    string
		args    []string
		want    string
		wantErr error
	}{
		{"ran", []string{w.helper, "exit", "0"}, "out", nil},
		{"missing path", []string{missing}, "", hostexec.ErrNotFound},
		{"missing name", []string{"hostexec-no-such-program"}, "", hostexec.ErrNotFound},
	}
	for _, tc := range tests {
		out, err := h.Command(tc.args[0], tc.args[1:]...).Output(t.Context())
		if !errors.Is(err, tc.wantErr) || string(out) != tc.want {
			t.Errorf("%s: Output = %q, %v", tc.name, out, err)
		}

		out, err = h.Command(tc.args[0], tc.args[1:]...).CombinedOutput(t.Context())
		if !errors.Is(err, tc.wantErr) || !strings.HasPrefix(strings.TrimPrefix(string(out), "err"), tc.want) {
			t.Errorf("%s: CombinedOutput = %q, %v", tc.name, out, err)
		}

		// Plain, unsynchronized buffers: Run must not touch them after
		// returning.
		var stdout, stderr bytes.Buffer
		cmd := h.Command(tc.args[0], tc.args[1:]...)
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		// Wait does not wait for a Stdin copy, so only a program that
		// never started gets one to check.
		stdin := strings.NewReader("input")
		if tc.wantErr != nil {
			cmd.Stdin = stdin
		}
		err = cmd.Run(t.Context())
		stdout.WriteString("|")
		stderr.WriteString("|")
		if !errors.Is(err, tc.wantErr) || stdout.String() != tc.want+"|" {
			t.Errorf("%s: Run = %v, stdout %q", tc.name, err, stdout.String())
		}
		if stdin.Len() != len("input") {
			t.Errorf("%s: Run read %d bytes of Stdin", tc.name, len("input")-stdin.Len())
		}
	}
}

func testPipes(t caseT, w *world, h *hostexec.Host) {
	cmd := h.Command(w.helper, "echo")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	r := bufio.NewReader(stdout)
	for _, line := range []string{"one\n", "two\n"} {
		if _, err := io.WriteString(stdin, line); err != nil {
			t.Fatal(err)
		}
		got, err := r.ReadString('\n')
		if err != nil || got != line {
			t.Fatalf("read %q, %v; want %q", got, err, line)
		}
	}
	if err := stdin.Close(); err != nil {
		t.Fatal(err)
	}
	if rest, err := io.ReadAll(r); err != nil || len(rest) != 0 {
		t.Errorf("after EOF: %q, %v", rest, err)
	}
	if errOut, err := io.ReadAll(stderr); err != nil || len(errOut) != 0 {
		t.Errorf("stderr: %q, %v", errOut, err)
	}
	if err := cmd.Wait(); err != nil {
		t.Error(err)
	}
}

// startReady starts the helper in mode and waits for its "ready" line.
// Calling cancel ends Start's context.
func startReady(t *testing.T, w *world, h *hostexec.Host, mode string, setup func(*hostexec.Cmd)) (cmd *hostexec.Cmd, r *bufio.Reader, cancel context.CancelFunc) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	cmd = h.Command(w.helper, mode)
	if setup != nil {
		setup(cmd)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if mode == "ignore" {
		stdin, err := cmd.StdinPipe()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = stdin.Close() })
	}
	if err := cmd.Start(ctx); err != nil {
		t.Fatal(err)
	}
	r = bufio.NewReader(stdout)
	if line, err := r.ReadString('\n'); err != nil || line != "ready\n" {
		t.Fatalf("waiting for ready: %q, %v", line, err)
	}
	return cmd, r, cancel
}

func testSignal(t caseT, w *world, h *hostexec.Host) {
	for _, sig := range []os.Signal{syscall.SIGTERM, syscall.SIGUSR1, syscall.SIGHUP} {
		cmd, r, _ := startReady(t.T, w, h, "signal", nil)
		if err := cmd.Signal(t.Context(), sig); err != nil {
			t.Fatal(err)
		}
		line, _ := r.ReadString('\n')
		if line != sig.String()+"\n" {
			t.Errorf("program got %q, want %q", line, sig.String())
		}
		if err := cmd.Wait(); err == nil {
			t.Error("want exit status 3")
		}
		if err := cmd.Signal(t.Context(), sig); !errors.Is(err, os.ErrProcessDone) {
			t.Errorf("Signal after Wait: %v", err)
		}
	}
	cmd, _, _ := startReady(t.T, w, h, "signal", nil)
	if err := cmd.Signal(t.Context(), syscall.SIGWINCH); !errors.Is(err, errors.ErrUnsupported) {
		t.Errorf("SIGWINCH: %v", err)
	}
	if err := cmd.Signal(t.Context(), os.Interrupt); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
}

func testCancel(t caseT, w *world, h *hostexec.Host) {
	cmd, r, cancel := startReady(t.T, w, h, "signal", func(c *hostexec.Cmd) { c.CancelSignal = syscall.SIGTERM })
	cancel()
	if line, _ := r.ReadString('\n'); line != "terminated\n" {
		t.Errorf("program got %q", line)
	}
	err := cmd.Wait()
	if !errors.Is(err, context.Canceled) {
		t.Errorf("Wait = %v, want context.Canceled", err)
	}
	if ee, ok := errors.AsType[*hostexec.ExitError](err); !ok || ee.Code != 3 {
		t.Errorf("Wait = %v, want exit status 3", err)
	}
}

func testCancelWaitDelay(t caseT, w *world, h *hostexec.Host) {
	cmd, _, cancel := startReady(t.T, w, h, "ignore", func(c *hostexec.Cmd) {
		c.CancelSignal = syscall.SIGTERM
		c.WaitDelay = 50 * time.Millisecond
	})
	cancel()
	if err := cmd.Wait(); !errors.Is(err, context.Canceled) {
		t.Errorf("Wait = %v, want context.Canceled", err)
	}
}

func testInvalid(t caseT, w *world, h *hostexec.Host) {
	tests := []struct {
		name  string
		setup func(*hostexec.Cmd)
	}{
		{"empty args", func(c *hostexec.Cmd) { c.Args = nil }},
		{"empty name", func(c *hostexec.Cmd) { c.Args = []string{""} }},
		{"dash name", func(c *hostexec.Cmd) { c.Args = []string{"-x"} }},
		{"nul arg", func(c *hostexec.Cmd) { c.Args = append(c.Args, "a\x00b") }},
		{"env without =", func(c *hostexec.Cmd) { c.Env = []string{"NAME"} }},
		{"bad env name", func(c *hostexec.Cmd) { c.Env = []string{"1X=1"} }},
		{"reserved env name", func(c *hostexec.Cmd) { c.Env = []string{"_hx_m=1"} }},
		{"nul env value", func(c *hostexec.Cmd) { c.Env = []string{"X=a\x00"} }},
		{"bad unset name", func(c *hostexec.Cmd) { c.Unset = []string{"A-B"} }},
		{"relative dir", func(c *hostexec.Cmd) { c.Dir = "relative" }},
	}
	for _, tt := range tests {
		cmd := h.Command(w.helper, "exit", "0")
		tt.setup(cmd)
		if err := cmd.Run(t.Context()); !errors.Is(err, fs.ErrInvalid) {
			t.Errorf("%s: %v", tt.name, err)
		}
	}
	cmd := h.Command(w.helper, "exit", "0")
	cmd.CancelSignal = syscall.SIGWINCH
	if err := cmd.Run(t.Context()); !errors.Is(err, errors.ErrUnsupported) {
		t.Errorf("cancel signal: %v", err)
	}
}

// mode returns the permission bits of p.
func mode(t *testing.T, p string) fs.FileMode {
	t.Helper()
	fi, err := os.Lstat(p)
	if err != nil {
		t.Fatal(err)
	}
	return fi.Mode().Perm()
}

func testMkdirTemp(t caseT, w *world, h *hostexec.Host) {
	ctx := t.Context()
	dir, err := h.MkdirTemp(ctx, w.dir, "cfg-*.d")
	if err != nil {
		t.Fatal(err)
	}
	base := filepath.Base(dir)
	if filepath.Dir(dir) != w.dir || !strings.HasPrefix(base, "cfg-") || !strings.HasSuffix(base, ".d") || mode(t.T, dir) != 0o700 {
		t.Errorf("MkdirTemp = %q, mode %o", dir, mode(t.T, dir))
	}
	other, err := h.MkdirTemp(ctx, w.dir+"/", "cfg-")
	if err != nil || other == dir || !strings.HasPrefix(filepath.Base(other), "cfg-") {
		t.Errorf("second MkdirTemp = %q, %v", other, err)
	}
	tmp, err := h.MkdirTemp(ctx, "", "hostexec-test-")
	if err != nil || !filepath.IsAbs(tmp) {
		t.Fatalf("MkdirTemp in default dir = %q, %v", tmp, err)
	}
	_ = os.Remove(tmp)
	if _, err := h.MkdirTemp(ctx, filepath.Join(w.dir, "missing"), "x"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("missing dir: %v", err)
	}
	for _, bad := range [][2]string{{"relative", "x"}, {w.dir, "a/b"}} {
		if _, err := h.MkdirTemp(ctx, bad[0], bad[1]); !errors.Is(err, fs.ErrInvalid) {
			t.Errorf("MkdirTemp(%q, %q): %v", bad[0], bad[1], err)
		}
	}
}

func testMkdirAll(t caseT, w *world, h *hostexec.Host) {
	ctx := t.Context()
	p := filepath.Join(w.dir, "a", "b", "c")
	if err := h.MkdirAll(ctx, p, 0o750); err != nil {
		t.Fatal(err)
	}
	if mode(t.T, p) != 0o750 || mode(t.T, filepath.Dir(p)) != 0o750 {
		t.Errorf("modes %o %o, want 750", mode(t.T, p), mode(t.T, filepath.Dir(p)))
	}
	if err := h.MkdirAll(ctx, p, 0o700); err != nil || mode(t.T, p) != 0o750 {
		t.Errorf("existing: %v, mode %o", err, mode(t.T, p))
	}
	if err := h.MkdirAll(ctx, filepath.Join(w.dir, "x", "y"), 0o500); err != nil {
		t.Fatal(err)
	}
	if got := mode(t.T, filepath.Join(w.dir, "x")); got != 0o700 {
		t.Errorf("parent of read-only dir: %o, want 700", got)
	}
	if got := mode(t.T, filepath.Join(w.dir, "x", "y")); got != 0o500 {
		t.Errorf("read-only dir: %o, want 500", got)
	}
	if err := h.MkdirAll(ctx, w.helper, 0o700); !errors.Is(err, syscall.ENOTDIR) {
		t.Errorf("file in the way: %v", err)
	}
	if err := h.MkdirAll(ctx, filepath.Join(w.helper, "sub"), 0o700); err == nil {
		t.Error("file as parent: no error")
	}
}

func testWriteFile(t caseT, w *world, h *hostexec.Host) {
	ctx := t.Context()
	p := filepath.Join(w.dir, "creds.json")
	if err := h.WriteFile(ctx, p, []byte("secret\x00\xff"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(p); string(got) != "secret\x00\xff" || mode(t.T, p) != 0o600 {
		t.Errorf("content %q mode %o", got, mode(t.T, p))
	}
	if err := h.WriteFile(ctx, p, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(p); len(got) != 0 || mode(t.T, p) != 0o644 {
		t.Errorf("replaced: content %q mode %o", got, mode(t.T, p))
	}
	entries, _ := os.ReadDir(w.dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".hostexec") {
			t.Errorf("temporary file left: %s", e.Name())
		}
	}
	if err := h.WriteFile(ctx, filepath.Join(w.dir, "missing", "f"), nil, 0o600); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("missing parent: %v", err)
	}
	if err := h.WriteFile(ctx, w.dir, nil, 0o600); !errors.Is(err, syscall.EISDIR) {
		t.Errorf("directory: %v", err)
	}
	if err := h.WriteFile(ctx, "rel", nil, 0o600); !errors.Is(err, fs.ErrInvalid) {
		t.Errorf("relative: %v", err)
	}
}

// hostTarExtractsNested skips the test when the tar on this machine can't
// extract a nested tree. The fake ssh and container clients run the real
// scripts under the local tar, and some sandboxes break it (GNU tar needs
// openat2 for directories below the first level, which seccomp filters can
// answer with ENOSYS).
func hostTarExtractsNested(t caseT) {
	t.Helper()
	tarBin, err := exec.LookPath("tar")
	if err != nil {
		t.Skipf("no tar on this machine: %v", err)
	}
	src, dst := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(src, "a", "b"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(src, "a", "b", "f"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(t.TempDir(), "t.tar")
	if out, err := exec.CommandContext(t.Context(), tarBin, "-cf", archive, "-C", src, ".").CombinedOutput(); err != nil {
		t.Skipf("host tar can't create an archive: %v: %s", err, out)
	}
	if out, err := exec.CommandContext(t.Context(), tarBin, "-xf", archive, "-C", dst).CombinedOutput(); err != nil {
		t.Skipf("host tar can't extract nested directories (environment problem, not hostexec): %v: %s", err, out)
	}
}

func testWriteFS(t caseT, w *world, h *hostexec.Host) {
	if h.String() != "local" {
		hostTarExtractsNested(t)
	}
	ctx := t.Context()
	fsys := fstest.MapFS{
		"settings.json":         {Data: []byte(`{"a":1}`), Mode: 0o644},
		".credentials.json":     {Data: []byte("token"), Mode: 0o600},
		"skills/x/SKILL.md":     {Data: []byte("# x\n")},
		"bin/run":               {Data: []byte("#!/bin/sh\n"), Mode: 0o755},
		"shared":                {Mode: fs.ModeDir | 0o755},
		"name with space/é 'q'": {Data: []byte("odd")},
	}
	dir := filepath.Join(w.dir, "cfg")
	if err := h.WriteFS(ctx, dir, fsys); err != nil {
		t.Fatal(err)
	}
	want := map[string]fs.FileMode{
		".":                     0o700,
		"settings.json":         0o644,
		".credentials.json":     0o600,
		"skills":                0o700,
		"skills/x/SKILL.md":     0o600,
		"bin/run":               0o755,
		"shared":                0o755,
		"name with space/é 'q'": 0o600,
	}
	for name, perm := range want {
		if got := mode(t.T, filepath.Join(dir, name)); got != perm {
			t.Errorf("%s: mode %o, want %o", name, got, perm)
		}
	}
	for name, f := range fsys {
		if f.Mode.IsDir() {
			continue
		}
		if got, _ := os.ReadFile(filepath.Join(dir, name)); !bytes.Equal(got, f.Data) {
			t.Errorf("%s: %q, want %q", name, got, f.Data)
		}
	}
	if err := h.WriteFS(ctx, dir, fsys); !errors.Is(err, fs.ErrExist) {
		t.Errorf("existing dir: %v", err)
	}
	if err := h.WriteFS(ctx, filepath.Join(w.dir, "missing", "cfg"), fsys); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("missing parent: %v", err)
	}
	link := fstest.MapFS{"link": {Data: []byte("target"), Mode: fs.ModeSymlink}}
	if err := h.WriteFS(ctx, filepath.Join(w.dir, "links"), link); !errors.Is(err, fs.ErrInvalid) {
		t.Errorf("symlink: %v", err)
	}
	if _, err := os.Stat(filepath.Join(w.dir, "links")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("rejected tree was written: %v", err)
	}
	if err := h.WriteFS(ctx, filepath.Join(w.dir, "empty"), fstest.MapFS{}); err != nil {
		t.Errorf("empty fs: %v", err)
	}
	entries, _ := os.ReadDir(w.dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".hostexec") {
			t.Errorf("temporary directory left: %s", e.Name())
		}
	}
}

func testReadFile(t caseT, w *world, h *hostexec.Host) {
	ctx := t.Context()
	p := filepath.Join(w.dir, "f")
	if err := os.WriteFile(p, []byte("data\x00"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := h.ReadFile(ctx, p); err != nil || string(got) != "data\x00" {
		t.Errorf("ReadFile = %q, %v", got, err)
	}
	if _, err := h.ReadFile(ctx, filepath.Join(w.dir, "missing")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("missing: %v", err)
	}
	if _, err := h.ReadFile(ctx, w.dir); err == nil {
		t.Error("directory: no error")
	}
}

func testRemove(t caseT, w *world, h *hostexec.Host) {
	ctx := t.Context()
	tree := filepath.Join(w.dir, "tree")
	if err := os.MkdirAll(filepath.Join(tree, "a", "b"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tree, "a", "f"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := h.Remove(ctx, filepath.Join(tree, "a")); err == nil {
		t.Error("Remove of a non-empty directory: no error")
	}
	if err := h.Remove(ctx, filepath.Join(tree, "a", "f")); err != nil {
		t.Error(err)
	}
	if err := h.Remove(ctx, filepath.Join(tree, "a", "b")); err != nil {
		t.Error(err)
	}
	if err := h.Remove(ctx, filepath.Join(tree, "missing")); err != nil {
		t.Errorf("missing: %v", err)
	}
	if err := h.RemoveAll(ctx, tree); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(tree); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("tree still there: %v", err)
	}
	if err := h.RemoveAll(ctx, tree); err != nil {
		t.Errorf("missing: %v", err)
	}
	if err := h.RemoveAll(ctx, "/"); !errors.Is(err, fs.ErrInvalid) {
		t.Errorf("RemoveAll(/): %v", err)
	}
	if err := h.RemoveAll(ctx, "/tmp/.."); !errors.Is(err, fs.ErrInvalid) {
		t.Errorf("RemoveAll(/tmp/..): %v", err)
	}
}

// testPermission checks that permission failures match fs.ErrPermission
// on every backend, as the os package's errors do locally.
func testPermission(t caseT, w *world, h *hostexec.Host) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses permission checks")
	}
	ctx := t.Context()
	ro := filepath.Join(w.dir, "ro")
	keep := filepath.Join(ro, "keep")
	if err := os.Mkdir(ro, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keep, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(w.dir, "secret")
	if err := os.WriteFile(secret, []byte("x"), 0o000); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(ro, 0o500); err != nil { //nolint:gosec // a read-only directory, searchable so that keep can be reached
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(ro, 0o700) }) //nolint:gosec // writable again, so that the test's directory can be removed

	_, mkdirTempErr := h.MkdirTemp(ctx, ro, "t-")
	_, readErr := h.ReadFile(ctx, secret)
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"mkdirtemp", mkdirTempErr},
		{"mkdirall", h.MkdirAll(ctx, filepath.Join(ro, "a", "b"), 0o700)},
		{"writefile", h.WriteFile(ctx, filepath.Join(ro, "f"), []byte("x"), 0o600)},
		{"writefs", h.WriteFS(ctx, filepath.Join(ro, "tree"), fstest.MapFS{"f": {Data: []byte("x")}})},
		{"readfile", readErr},
		{"remove", h.Remove(ctx, keep)},
		{"removeall", h.RemoveAll(ctx, keep)},
	} {
		if !errors.Is(tc.err, fs.ErrPermission) {
			t.Errorf("%s: %v, want fs.ErrPermission", tc.name, tc.err)
		}
		if _, ok := errors.AsType[*fs.PathError](tc.err); !ok {
			t.Errorf("%s: %v is not a *fs.PathError", tc.name, tc.err)
		}
	}
	if _, err := os.Stat(keep); err != nil {
		t.Errorf("keep: %v", err)
	}
}

func testRealPath(t caseT, w *world, h *hostexec.Host) {
	ctx := t.Context()
	realDir := filepath.Join(w.dir, "real")
	if err := os.MkdirAll(filepath.Join(realDir, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(realDir, "sub", "f"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	links := map[string]string{
		"dirlink":  realDir,
		"filelink": "real/sub/f",
		"chain":    "filelink",
	}
	for name, target := range links {
		if err := os.Symlink(target, filepath.Join(w.dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	tests := map[string]string{
		filepath.Join(w.dir, "dirlink"):          realDir,
		filepath.Join(w.dir, "dirlink", "sub"):   filepath.Join(realDir, "sub"),
		filepath.Join(w.dir, "filelink"):         filepath.Join(realDir, "sub", "f"),
		filepath.Join(w.dir, "chain"):            filepath.Join(realDir, "sub", "f"),
		w.dir + "/dirlink/sub/f":                 filepath.Join(realDir, "sub", "f"),
		filepath.Join(w.dir, "real", "sub", "f"): filepath.Join(realDir, "sub", "f"),
		"/":                                      "/",
	}
	for in, want := range tests {
		if got, err := h.RealPath(ctx, in); err != nil || got != want {
			t.Errorf("RealPath(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	if _, err := h.RealPath(ctx, filepath.Join(w.dir, "missing")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("missing: %v", err)
	}
}

func testLookPath(t caseT, w *world, h *hostexec.Host) {
	ctx := t.Context()
	if p, err := h.LookPath(ctx, "sh"); err != nil || !filepath.IsAbs(p) || filepath.Base(p) != "sh" {
		t.Errorf("LookPath(sh) = %q, %v", p, err)
	}
	if p, err := h.LookPath(ctx, w.helper); err != nil || p != w.helper {
		t.Errorf("LookPath(helper) = %q, %v", p, err)
	}
	for _, name := range []string{"hostexec-no-such-program", filepath.Join(w.dir, "missing")} {
		if _, err := h.LookPath(ctx, name); !errors.Is(err, hostexec.ErrNotFound) {
			t.Errorf("LookPath(%q): %v", name, err)
		}
	}
	if _, err := h.LookPath(ctx, ""); !errors.Is(err, fs.ErrInvalid) {
		t.Errorf("empty: %v", err)
	}
}

func testDialCommand(t caseT, w *world, h *hostexec.Host) {
	conn, err := h.DialCommand(t.Context(), w.helper, "echo")
	if err != nil {
		t.Fatal(err)
	}
	msg := []byte("frame\x00\xff\n")
	if _, err := conn.Write(msg); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, len(msg))
	if _, err := io.ReadFull(conn, got); err != nil || !bytes.Equal(got, msg) {
		t.Fatalf("read %q, %v", got, err)
	}
	if err := conn.SetReadDeadline(time.Now().Add(10 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Read(got); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Errorf("read past deadline: %v", err)
	}
	if err := conn.SetDeadline(time.Time{}); err != nil {
		t.Fatal(err)
	}
	if err := conn.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	if rest, err := io.ReadAll(conn); err != nil || len(rest) != 0 {
		t.Errorf("after CloseWrite: %q, %v", rest, err)
	}
	if conn.LocalAddr().String() != "local" || !strings.Contains(conn.RemoteAddr().String(), "echo") || conn.RemoteAddr().Network() != "hostexec" {
		t.Errorf("addrs %v %v", conn.LocalAddr(), conn.RemoteAddr())
	}
	if err := conn.Close(); err != nil {
		t.Error(err)
	}
	if err := conn.Close(); err != nil {
		t.Errorf("second Close: %v", err)
	}

	// A bridge that fails reports its exit status on Close.
	conn, err = h.DialCommand(t.Context(), w.helper, "exit", "5")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.ReadAll(conn)
	if ee, ok := errors.AsType[*hostexec.ExitError](conn.Close()); !ok || ee.Code != 5 || string(ee.Stderr) != "err" {
		t.Errorf("Close = %v", ee)
	}
	if _, err := h.DialCommand(t.Context(), "hostexec-no-such-program"); !errors.Is(err, hostexec.ErrNotFound) {
		t.Errorf("not found: %v", err)
	}
}

func testDialUnix(t caseT, w *world, h *hostexec.Host) {
	sock := shortSocket(t.T)
	ln, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer func() { _ = c.Close() }()
		_, _ = io.Copy(c, c)
	}()
	conn, err := h.DialUnix(t.Context(), sock)
	if strings.HasPrefix(h.String(), "docker:") || strings.HasPrefix(h.String(), "podman:") {
		if !errors.Is(err, errors.ErrUnsupported) {
			t.Errorf("containers: %v", err)
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Write([]byte("ping")); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, 4)
	if _, err := io.ReadFull(conn, got); err != nil || string(got) != "ping" {
		t.Errorf("read %q, %v", got, err)
	}
	if err := conn.Close(); err != nil {
		t.Error(err)
	}
	if _, err := h.DialUnix(t.Context(), sock+".missing"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("missing socket: %v", err)
	}
	if _, err := h.DialUnix(t.Context(), "relative.sock"); !errors.Is(err, fs.ErrInvalid) {
		t.Errorf("relative: %v", err)
	}
}

// shortSocket returns a socket path short enough for sun_path.
func shortSocket(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "hx") //nolint:usetesting // t.TempDir paths can exceed the 104-byte socket limit
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return filepath.Join(dir, "s")
}

func testClosed(t caseT, w *world, h *hostexec.Host) {
	ctx := t.Context()
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	if err := h.Close(); err != nil {
		t.Errorf("second Close: %v", err)
	}
	checks := map[string]error{
		"run":       h.Command(w.helper, "exit", "0").Run(ctx),
		"connect":   h.Connect(ctx),
		"writefile": h.WriteFile(ctx, filepath.Join(w.dir, "f"), nil, 0o600),
		"mkdirall":  h.MkdirAll(ctx, filepath.Join(w.dir, "d"), 0o700),
	}
	_, checks["readfile"] = h.ReadFile(ctx, w.helper)
	_, checks["lookpath"] = h.LookPath(ctx, "sh")
	_, checks["dialcommand"] = h.DialCommand(ctx, w.helper, "echo")
	_, checks["dialunix"] = h.DialUnix(ctx, "/tmp/x.sock")
	for name, err := range checks {
		if !errors.Is(err, hostexec.ErrClosed) {
			t.Errorf("%s after Close: %v", name, err)
		}
	}
}
