package interactive_test

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/claude/interactive"
	"github.com/aurimasniekis/go-x/claude/settings"
	"github.com/aurimasniekis/go-x/herdr/core"
	"github.com/aurimasniekis/go-x/herdr/core/coretest"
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
	s, err := cl.Start(t.Context(), interactive.Spec{Name: "r", SessionID: "abc", Resume: true})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	got, _ := fake.Terminal("r")
	if want := []string{"claude", "--resume", "abc"}; !slices.Equal(got.Argv, want) {
		t.Errorf("argv = %q, want %q", got.Argv, want)
	}
	if s.ID() != "abc" {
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
		Name: "u", SessionID: "x",
		Launch: settings.Launch{
			Unset: []string{"ZED", "ALPHA", "KEEP"},
			Env:   map[string]string{"KEEP": "1"}, // set again, so not unset
		},
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	got, _ := fake.Terminal("u")
	want := []string{"env", "-u", "ALPHA", "-u", "ZED", "claude", "--session-id", "x"}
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
	fake := coretest.New(t)
	cl := interactive.New(fake.Client(t.Context()), interactive.WithBinary(claude), interactive.WithShim(shim))
	if _, err := cl.Start(t.Context(), interactive.Spec{
		Name: "s", SessionID: "sid", Prompt: "hi",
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
	want := "secret=" + secretValue + "\nplain=\ninherited=unset\nargs=--session-id sid -- hi\n"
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
	want := "secret=" + secretValue + "\nplain=\ninherited=unset\nargs=--session-id sid -- hi\n"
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
