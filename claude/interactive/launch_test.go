package interactive_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/claude/interactive"
	"github.com/aurimasniekis/go-x/claude/settings"
	"github.com/aurimasniekis/go-x/herdr/core"
	"github.com/aurimasniekis/go-x/herdr/core/coretest"
	"github.com/aurimasniekis/go-x/hostexec"
)

const secretValue = "it's a \"secret\" $HOME\nline two"

func TestStartPlain(t *testing.T) {
	t.Parallel()
	fake := coretest.New(t)
	cl := interactive.New(fake.Client(t.Context()), interactive.WithBinary("/opt/claude"))
	s, err := cl.Start(t.Context(), interactive.Spec{
		Name: "agent", Cwd: "/work", Labels: map[string]string{"role": "dev"},
		Launch: settings.Launch{Args: []string{"--settings", "/cfg/settings.json"}, Env: map[string]string{"CLAUDE_CONFIG_DIR": "/cfg"}},
		Prompt: "hello there",
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	id := s.ID()
	if len(id) != 36 {
		t.Fatalf("session ID %q is not a UUID", id)
	}
	want := []string{"/opt/claude", "--settings", "/cfg/settings.json", "--session-id", id, "--", "hello there"}
	got, _ := fake.Terminal("agent")
	if !slices.Equal(got.Argv, want) {
		t.Errorf("argv = %q, want %q", got.Argv, want)
	}
	if got.Labels["role"] != "dev" || got.Labels[interactive.LabelSession] != id {
		t.Errorf("labels = %v", got.Labels)
	}
	if s.Terminal().Address != got.Address {
		t.Errorf("Terminal().Address = %q, want %q", s.Terminal().Address, got.Address)
	}
}

func TestStartResume(t *testing.T) {
	t.Parallel()
	fake := coretest.New(t)
	cl := interactive.New(fake.Client(t.Context()))
	if _, err := cl.Start(t.Context(), interactive.Spec{Resume: true}); !errors.Is(err, interactive.ErrInvalid) || !errors.Is(err, core.ErrInvalid) {
		t.Errorf("Resume without ID: %v, want ErrInvalid", err)
	}
	s, err := cl.Start(t.Context(), interactive.Spec{Name: "r", SessionID: "11111111-2222-4333-8444-555555555555", Resume: true})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	got, _ := fake.Terminal("r")
	if want := []string{"claude", "--resume", "11111111-2222-4333-8444-555555555555"}; !slices.Equal(got.Argv, want) {
		t.Errorf("argv = %q, want %q", got.Argv, want)
	}
	if s.ID() != "11111111-2222-4333-8444-555555555555" {
		t.Errorf("ID = %q", s.ID())
	}
}

func TestStartInvalidNames(t *testing.T) {
	t.Parallel()
	fake := coretest.New(t)
	cl := interactive.New(fake.Client(t.Context()))
	for name, l := range map[string]settings.Launch{
		"env":    {Env: map[string]string{"A B": "x"}},
		"secret": {SecretEnv: map[string]string{"A=B": "x"}},
		"path":   {SecretEnv: map[string]string{"PATH": "/x"}},
		"ppid":   {SecretEnv: map[string]string{"PPID": "1"}},
		"unset":  {Unset: []string{"1ABC"}},
	} {
		if _, err := cl.Start(t.Context(), interactive.Spec{Launch: l}); !errors.Is(err, interactive.ErrInvalid) {
			t.Errorf("%s: Start = %v, want ErrInvalid", name, err)
		}
	}
}

func TestStartUnsetUsesEnv(t *testing.T) {
	t.Parallel()
	fake := coretest.New(t)
	cl := interactive.New(fake.Client(t.Context()))
	_, err := cl.Start(t.Context(), interactive.Spec{
		Name: "u", SessionID: "11111111-2222-4333-8444-555555555555",
		Launch: settings.Launch{
			Unset: []string{"ZED", "ALPHA", "KEEP"},
			Env:   map[string]string{"KEEP": "1"}, // set again, so not unset
		},
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	got, _ := fake.Terminal("u")
	want := []string{"env", "-u", "ALPHA", "-u", "ZED", "claude", "--session-id", "11111111-2222-4333-8444-555555555555"}
	if !slices.Equal(got.Argv, want) {
		t.Errorf("argv = %q, want %q", got.Argv, want)
	}
}

// fakeClaude is a program that prints what it received, like Claude Code
// would see it.
func fakeClaude(t *testing.T) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "claude")
	script := "#!/bin/sh\nprintf 'secret=%s\\n' \"$TOKEN\"\nprintf 'plain=%s\\n' \"$PLAIN\"\nprintf 'inherited=%s\\n' \"${INHERITED-unset}\"\nprintf 'args=%s\\n' \"$*\"\n"
	if err := os.WriteFile(p, []byte(script), 0o700); err != nil { //nolint:gosec // a test script must be executable
		t.Fatal(err)
	}
	return p
}

// leftovers lists what a shim left in the temporary directory.
func leftovers(t *testing.T, dir string) []string {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range ents {
		names = append(names, e.Name())
	}
	return names
}

func startWithSecret(t *testing.T, shim interactive.Shim, claude string) (argv []string, tmp string) {
	t.Helper()
	tmp = t.TempDir()
	t.Setenv("TMPDIR", tmp)
	t.Setenv("XDG_RUNTIME_DIR", "")
	fake := coretest.New(t)
	cl := interactive.New(fake.Client(t.Context()), interactive.WithBinary(claude), interactive.WithShim(shim))
	if _, err := cl.Start(t.Context(), interactive.Spec{
		Name: "s", SessionID: "11111111-2222-4333-8444-555555555555", Prompt: "hi",
		Launch: settings.Launch{
			Env:       map[string]string{"PLAIN": "visible"},
			SecretEnv: map[string]string{"TOKEN": secretValue},
			Unset:     []string{"INHERITED"},
		},
	}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	got, _ := fake.Terminal("s")
	for _, a := range got.Argv {
		if strings.Contains(a, "secret\"") || strings.Contains(a, "line two") {
			t.Fatalf("argv leaks the secret: %q", got.Argv)
		}
	}
	return got.Argv, tmp
}

// TestPOSIXShim runs the generated command on /bin/sh against a fake claude.
// It sets TMPDIR, so it cannot run in parallel.
func TestPOSIXShim(t *testing.T) { //nolint:paralleltest // startWithSecret sets TMPDIR
	claude := fakeClaude(t)
	argv, tmp := startWithSecret(t, interactive.ShimPOSIX(), claude)
	if len(leftovers(t, tmp)) != 1 {
		t.Fatalf("expected the secrets directory in %s, found %v", tmp, leftovers(t, tmp))
	}
	file := ""
	for _, a := range argv {
		if strings.HasPrefix(a, tmp) {
			file = a
		}
	}
	info, err := os.Stat(file)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("secrets file %q: %v, %v; want mode 0600", file, info, err)
	}
	if dir, err := os.Stat(filepath.Dir(file)); err != nil || dir.Mode().Perm() != 0o700 {
		t.Errorf("secrets dir: %v, %v; want mode 0700", dir, err)
	}

	cmd := exec.CommandContext(t.Context(), argv[0], argv[1:]...) //nolint:gosec // the generated command is what is under test
	cmd.Env = append(os.Environ(), "INHERITED=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("shim: %v\n%s", err, out)
	}
	want := "secret=" + secretValue + "\nplain=\ninherited=unset\nargs=--session-id 11111111-2222-4333-8444-555555555555 -- hi\n"
	if string(out) != want {
		t.Errorf("claude saw:\n%q\nwant:\n%q", out, want)
	}
	if left := leftovers(t, tmp); len(left) != 0 {
		t.Errorf("shim left %v behind", left)
	}
}

// TestPOSIXShimFailsClosed checks that Claude never starts without its
// secrets: a missing file stops the shell.
func TestPOSIXShimFailsClosed(t *testing.T) { //nolint:paralleltest // startWithSecret sets TMPDIR
	claude := fakeClaude(t)
	argv, tmp := startWithSecret(t, interactive.ShimPOSIX(), claude)
	if err := os.RemoveAll(tmp); err != nil {
		t.Fatal(err)
	}
	out, err := exec.CommandContext(t.Context(), argv[0], argv[1:]...).CombinedOutput() //nolint:gosec // the generated command is what is under test
	if err == nil || strings.Contains(string(out), "secret=") {
		t.Errorf("shim without its file ran claude: %v\n%s", err, out)
	}
}

func TestSelfShim(t *testing.T) { //nolint:paralleltest // startWithSecret sets TMPDIR
	claude := fakeClaude(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	argv, tmp := startWithSecret(t, interactive.ShimSelf(self), claude)
	if argv[0] != self || argv[2] != "--" {
		t.Fatalf("argv = %q", argv)
	}
	cmd := exec.CommandContext(t.Context(), argv[0], argv[1:]...) //nolint:gosec // the generated command is what is under test
	cmd.Env = append(os.Environ(), shimEnv+"=1", "INHERITED=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("self shim: %v\n%s", err, out)
	}
	want := "secret=" + secretValue + "\nplain=\ninherited=unset\nargs=--session-id 11111111-2222-4333-8444-555555555555 -- hi\n"
	if string(out) != want {
		t.Errorf("claude saw:\n%q\nwant:\n%q", out, want)
	}
	if left := leftovers(t, tmp); len(left) != 0 {
		t.Errorf("shim left %v behind", left)
	}
}

func TestLaunchShimErrors(t *testing.T) {
	t.Parallel()
	if err := interactive.LaunchShim("/nonexistent/file", []string{"true"}); err == nil {
		t.Error("LaunchShim with a missing file succeeded")
	}
	if err := interactive.LaunchShim("/nonexistent/file", nil); !errors.Is(err, interactive.ErrInvalid) {
		t.Errorf("LaunchShim without a command = %v, want ErrInvalid", err)
	}
	bad := filepath.Join(t.TempDir(), "bad")
	if err := os.WriteFile(bad, []byte("not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := interactive.LaunchShim(bad, []string{"true"}); err == nil || !strings.Contains(err.Error(), "parse") {
		t.Errorf("LaunchShim with a bad file = %v, want a parse error", err)
	}
	if _, err := os.Stat(bad); err == nil {
		t.Error("LaunchShim left the file behind")
	}
}

// TestStartFailureRemovesSecrets sets TMPDIR, so it cannot run in parallel.
func TestStartFailureRemovesSecrets(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	t.Setenv("XDG_RUNTIME_DIR", "")
	fake := coretest.New(t)
	cl := interactive.New(fake.Client(t.Context()))
	fake.FailNext("terminal.run", core.Error{Kind: core.KindNameTaken, Message: "taken"})
	_, err := cl.Start(t.Context(), interactive.Spec{
		Name: "s", Launch: settings.Launch{SecretEnv: map[string]string{"TOKEN": "x"}},
	})
	if core.KindOf(err) != core.KindNameTaken {
		t.Fatalf("Start = %v, want name_taken", err)
	}
	if left := leftovers(t, tmp); len(left) != 0 {
		t.Errorf("failed Start left %v behind", left)
	}
}

func TestStartWithoutCore(t *testing.T) {
	t.Parallel()
	cl := interactive.New(nil)
	if _, err := cl.Start(context.Background(), interactive.Spec{}); !errors.Is(err, interactive.ErrInvalid) {
		t.Errorf("Start = %v, want ErrInvalid", err)
	}
	if _, err := cl.Adopt(context.Background(), "x"); !errors.Is(err, interactive.ErrInvalid) {
		t.Errorf("Adopt = %v, want ErrInvalid", err)
	}
	if _, err := cl.List(context.Background(), nil); !errors.Is(err, interactive.ErrInvalid) {
		t.Errorf("List = %v, want ErrInvalid", err)
	}
}

// TestPOSIXShimCleansUpWhenSourcingFails runs the shim over a secrets file that
// fails when sourced: the file and its directory must still go.
func TestPOSIXShimCleansUpWhenSourcingFails(t *testing.T) { //nolint:paralleltest // startWithSecret sets TMPDIR
	claude := fakeClaude(t)
	argv, tmp := startWithSecret(t, interactive.ShimPOSIX(), claude)
	file := ""
	for _, a := range argv {
		if strings.HasPrefix(a, tmp) {
			file = a
		}
	}
	if err := os.WriteFile(file, []byte("export A=1\nfalse\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := exec.CommandContext(t.Context(), argv[0], argv[1:]...).CombinedOutput() //nolint:gosec // the generated command is what is under test
	if err == nil || strings.Contains(string(out), "secret=") {
		t.Errorf("shim over a failing file ran claude: %v\n%s", err, out)
	}
	if left := leftovers(t, tmp); len(left) != 0 {
		t.Errorf("failed shim left %v behind", left)
	}
}

func TestStartRejectsBinaryWithEquals(t *testing.T) {
	t.Parallel()
	fake := coretest.New(t)
	cl := interactive.New(fake.Client(t.Context()), interactive.WithBinary("/opt/a=b/claude"))
	_, err := cl.Start(t.Context(), interactive.Spec{Launch: settings.Launch{SecretEnv: map[string]string{"TOKEN": "x"}}})
	if !errors.Is(err, interactive.ErrInvalid) {
		t.Errorf("Start = %v, want ErrInvalid", err)
	}
}

func TestSecretsDir(t *testing.T) {
	xdg, tmp, explicit := t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("TMPDIR", tmp)
	t.Setenv("XDG_RUNTIME_DIR", xdg)
	spec := interactive.Spec{Launch: settings.Launch{SecretEnv: map[string]string{"TOKEN": "x"}}}
	for name, tt := range map[string]struct {
		opts []interactive.Option
		in   string
	}{
		"runtime dir by default": {nil, xdg},
		"explicit dir":           {[]interactive.Option{interactive.WithSecretsDir(explicit)}, explicit},
		"host given: temp dir":   {[]interactive.Option{interactive.WithHost(hostexec.Local())}, tmp},
	} {
		fake := coretest.New(t)
		cl := interactive.New(fake.Client(t.Context()), tt.opts...)
		spec.Name = fmt.Sprintf("s%d", len(name))
		if _, err := cl.Start(t.Context(), spec); err != nil {
			t.Fatalf("%s: Start: %v", name, err)
		}
		if got := leftovers(t, tt.in); len(got) != 1 {
			t.Errorf("%s: %s holds %v, want the secrets directory", name, tt.in, got)
		}
	}
}

func TestSweepSecretsKeepsItsRoot(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", "")
	root := filepath.Join(t.TempDir(), "claude-launch-root")
	inner := filepath.Join(root, "claude-launch-old")
	for _, d := range []string{root, inner} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	keep := filepath.Join(root, "unrelated")
	if err := os.WriteFile(keep, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-3 * time.Hour)
	for _, d := range []string{root, inner} {
		if err := os.Chtimes(d, past, past); err != nil {
			t.Fatal(err)
		}
	}
	cl := interactive.New(coretest.New(t).Client(t.Context()), interactive.WithSecretsDir(root))
	if err := cl.SweepSecrets(t.Context(), time.Hour); err != nil {
		t.Fatalf("SweepSecrets: %v", err)
	}
	if _, err := os.Stat(keep); err != nil {
		t.Errorf("the secrets directory itself was swept: %v", err)
	}
	if _, err := os.Stat(inner); err == nil {
		t.Error("the old launch directory inside survived")
	}
}

func TestSweepSecretsThroughSymlink(t *testing.T) {
	t.Setenv("XDG_RUNTIME_DIR", "")
	base := t.TempDir()
	target := filepath.Join(base, "real")
	link := filepath.Join(base, "link")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("no symlinks: %v", err)
	}
	old := filepath.Join(target, "claude-launch-old")
	if err := os.Mkdir(old, 0o700); err != nil {
		t.Fatal(err)
	}
	past := time.Now().Add(-3 * time.Hour)
	if err := os.Chtimes(old, past, past); err != nil {
		t.Fatal(err)
	}
	cl := interactive.New(coretest.New(t).Client(t.Context()), interactive.WithSecretsDir(link))
	if err := cl.SweepSecrets(t.Context(), time.Hour); err != nil {
		t.Fatalf("SweepSecrets: %v", err)
	}
	if _, err := os.Stat(old); err == nil {
		t.Error("the sweep did not descend into the symlinked directory")
	}
}

func TestSweepSecrets(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_RUNTIME_DIR", "")
	old := filepath.Join(dir, "claude-launch-old")
	fresh := filepath.Join(dir, "claude-launch-fresh")
	other := filepath.Join(dir, "unrelated-old")
	for _, d := range []string{old, fresh, other} {
		if err := os.Mkdir(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	past := time.Now().Add(-3 * time.Hour)
	for _, d := range []string{old, other} {
		if err := os.Chtimes(d, past, past); err != nil {
			t.Fatal(err)
		}
	}
	fake := coretest.New(t)
	cl := interactive.New(fake.Client(t.Context()), interactive.WithSecretsDir(dir))
	if err := cl.SweepSecrets(t.Context(), 30*time.Second); !errors.Is(err, interactive.ErrInvalid) {
		t.Errorf("SweepSecrets(30s) = %v, want ErrInvalid", err)
	}
	if err := cl.SweepSecrets(t.Context(), time.Hour); err != nil {
		t.Fatalf("SweepSecrets: %v", err)
	}
	if got := leftovers(t, dir); !slices.Equal(got, []string{"claude-launch-fresh", "unrelated-old"}) {
		t.Errorf("after the sweep: %v, want the fresh and the unrelated directory", got)
	}

	// Without a directory it looks in the temporary directory.
	t.Setenv("TMPDIR", dir)
	if err := os.Chtimes(fresh, past, past); err != nil {
		t.Fatal(err)
	}
	if err := interactive.New(fake.Client(t.Context())).SweepSecrets(t.Context(), time.Hour); err != nil {
		t.Fatalf("SweepSecrets: %v", err)
	}
	if got := leftovers(t, dir); !slices.Equal(got, []string{"unrelated-old"}) {
		t.Errorf("after the default sweep: %v", got)
	}
}
