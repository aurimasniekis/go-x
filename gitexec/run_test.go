package gitexec_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/gitexec"
	"github.com/aurimasniekis/go-x/redact"
)

// TestNew uses "sh" as a stand-in binary so it runs without git installed.
func TestNew(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		bin  string
		opts []gitexec.Option
		want error
	}{
		{"missing binary", "/nonexistent/git-binary", nil, gitexec.ErrNotFound},
		{"zero kill delay", "sh", []gitexec.Option{gitexec.WithKillDelay(0)}, gitexec.ErrInvalidOption},
		{"zero guard timeout", "sh", []gitexec.Option{gitexec.WithGuardTimeout(-1)}, gitexec.ErrInvalidOption},
		{"empty identity", "sh", []gitexec.Option{gitexec.WithIdentity("", "a@b")}, gitexec.ErrInvalidOption},
		{"newline in identity", "sh", []gitexec.Option{gitexec.WithIdentity("a\nb", "a@b")}, gitexec.ErrInvalidOption},
		{"nil clock", "sh", []gitexec.Option{gitexec.WithClock(nil)}, gitexec.ErrInvalidOption},
		{"nil redactor", "sh", []gitexec.Option{gitexec.WithRedactor(nil)}, gitexec.ErrInvalidOption},
		{"relative home", "sh", []gitexec.Option{gitexec.WithHome("rel")}, gitexec.ErrInvalidOption},
		{"env without equals", "sh", []gitexec.Option{gitexec.WithEnv("FOO")}, gitexec.ErrInvalidOption},
		{"env HOME", "sh", []gitexec.Option{gitexec.WithEnv("HOME=/x")}, gitexec.ErrInvalidOption},
		{"env lower-case xdg_config_home", "sh", []gitexec.Option{gitexec.WithEnv("xdg_config_home=/x")}, gitexec.ErrInvalidOption},
		{"env PATH", "sh", []gitexec.Option{gitexec.WithEnv("PATH=/x")}, gitexec.ErrInvalidOption},
		{"env GIT_DIR", "sh", []gitexec.Option{gitexec.WithEnv("GIT_DIR=/x")}, gitexec.ErrInvalidOption},
		{"env lower-case git_work_tree", "sh", []gitexec.Option{gitexec.WithEnv("git_work_tree=/x")}, gitexec.ErrInvalidOption},
		{"env GIT_CONFIG_COUNT", "sh", []gitexec.Option{gitexec.WithEnv("GIT_CONFIG_COUNT=1")}, gitexec.ErrInvalidOption},
		{"env GIT_CONFIG_GLOBAL", "sh", []gitexec.Option{gitexec.WithEnv("GIT_CONFIG_GLOBAL=/x")}, gitexec.ErrInvalidOption},
		{"valid", "sh", []gitexec.Option{gitexec.WithEnv("SSH_AUTH_SOCK=/x"), nil, gitexec.WithHome(t.TempDir())}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			g, err := gitexec.New(tt.bin, tt.opts...)
			if !errors.Is(err, tt.want) {
				t.Fatalf("New error = %v, want %v", err, tt.want)
			}
			if err == nil {
				if err := g.Close(); err != nil {
					t.Errorf("Close: %v", err)
				}
			}
		})
	}
}

func TestRunArguments(t *testing.T) {
	t.Parallel()
	g := newGit(t)
	dir := t.TempDir()
	tests := []struct {
		name string
		dir  string
		args []string
	}{
		{"empty dir", "", []string{"status"}},
		{"no args", dir, nil},
		{"empty subcommand", dir, []string{""}},
		{"-c option", dir, []string{"-c", "core.sshCommand=x", "status"}},
		{"-C option", dir, []string{"-C", "/", "status"}},
		{"--git-dir option", dir, []string{"--git-dir=/x", "status"}},
		{"NUL argument", dir, []string{"status", "a\x00b"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if _, err := g.Run(t.Context(), tt.dir, tt.args...); !errors.Is(err, gitexec.ErrInvalidArgument) {
				t.Fatalf("error = %v, want ErrInvalidArgument", err)
			}
		})
	}
}

func TestRunBasics(t *testing.T) {
	t.Parallel()
	g := newGit(t)
	dir := newRepo(t, g)
	out, err := g.RunInput(t.Context(), dir, []byte("hello\n"), "hash-object", "--stdin")
	if err != nil || len(strings.TrimSpace(string(out))) < 40 {
		t.Fatalf("hash-object = %q, %v", out, err)
	}
	if out := must(t, g, dir, "--version"); !strings.HasPrefix(out, "git version") {
		t.Errorf("--version = %q", out)
	}
	_, err = g.Run(t.Context(), dir, "no-such-subcommand")
	var ge *gitexec.Error
	if !errors.As(err, &ge) || ge.Op != "no-such-subcommand" || ge.ExitCode == 0 || ge.Stderr == "" {
		t.Fatalf("error = %#v, want a *gitexec.Error with stderr", err)
	}
	if !strings.HasPrefix(err.Error(), "git no-such-subcommand: ") {
		t.Errorf("Error() = %q", err.Error())
	}
}

// The environment is built from scratch: variables that would point git at
// another repository or index are not inherited, and HOME is not the repository.
func TestRunScrubsEnvironment(t *testing.T) {
	g := newGit(t)
	dir := newRepo(t, g)
	t.Setenv("GIT_DIR", "/nonexistent")
	t.Setenv("GIT_INDEX_FILE", "/nonexistent/index")
	t.Setenv("GIT_CONFIG_COUNT", "1")
	t.Setenv("GIT_CONFIG_KEY_0", "core.sshCommand")
	t.Setenv("GIT_CONFIG_VALUE_0", "/bin/false")
	t.Setenv("GIT_EXTERNAL_DIFF", "/bin/false")
	if got := must(t, g, dir, "rev-parse", "--is-inside-work-tree"); strings.TrimSpace(got) != "true" {
		t.Fatalf("rev-parse = %q", got)
	}
	if got := must(t, g, dir, "config", "--list", "--show-origin"); strings.Contains(got, "sshcommand") || strings.Contains(strings.ToLower(got), "sshcommand") {
		t.Errorf("injected configuration was read: %s", got)
	}
}

// A .gitconfig planted in the checkout is not read: HOME is a private empty folder.
func TestHomeIsNotTheRepository(t *testing.T) {
	t.Parallel()
	g := newGit(t)
	dir := newRepo(t, g)
	if err := os.WriteFile(filepath.Join(dir, ".gitconfig"), []byte("[user]\n\tname = Mallory\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, ".config", "git"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".config", "git", "config"), []byte("[user]\n\tname = Mallory\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := g.Run(t.Context(), dir, "config", "--get", "user.name")
	if err == nil {
		t.Fatalf("user.name = %q, want it unset", out)
	}
	g2 := newGit(t, gitexec.WithEnv("GIT_AUTHOR_DATE=2020-01-01T00:00:00Z"))
	if _, err := g2.Run(t.Context(), dir, "status"); err != nil {
		t.Fatal(err)
	}
}

func TestWithHomeIsKept(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	g := newGit(t, gitexec.WithHome(home))
	if err := g.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(home); err != nil {
		t.Errorf("Close removed a caller's home: %v", err)
	}
}

func TestClosePrivateHome(t *testing.T) {
	t.Parallel()
	g := newGit(t)
	dir := t.TempDir()
	out := must(t, g, dir, "config", "--show-origin", "--list")
	_ = out
	if err := g.Close(); err != nil {
		t.Fatal(err)
	}
	if err := g.Close(); err != nil {
		t.Errorf("second Close: %v", err)
	}
}

func TestPlantedHookNeverRuns(t *testing.T) {
	t.Parallel()
	g := newGit(t)
	dir := newRepo(t, g)
	marker := filepath.Join(t.TempDir(), "hook-ran")
	script := "#!/bin/sh\ntouch '" + marker + "'\n"
	for _, hook := range []string{"pre-commit", "commit-msg", "post-commit", "pre-merge-commit", "post-checkout", "reference-transaction"} {
		if err := os.WriteFile(filepath.Join(dir, ".git", "hooks", hook), []byte(script), 0o700); err != nil { //nolint:gosec // test hook
			t.Fatal(err)
		}
	}
	commitFile(t, g, dir, "b.txt", "two\n", "second")
	must(t, g, dir, "checkout", "--quiet", "-b", "other")
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("a planted hook ran")
	}
}

func TestStderrIsRedacted(t *testing.T) {
	t.Parallel()
	red := redact.New()
	red.Add("secret-value-77")
	tests := []struct {
		name string
		opts []gitexec.Option
		must string
	}{
		{"built-in URL redaction", nil, "secret-value-77"},
		{"redactor", []gitexec.Option{gitexec.WithRedactor(red)}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			g, err := gitexec.New(filepath.Join(fakeDir, "fake-err"), tt.opts...)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = g.Close() }()
			_, err = g.Run(t.Context(), t.TempDir(), "version")
			var ge *gitexec.Error
			if !errors.As(err, &ge) || ge.ExitCode != 3 {
				t.Fatalf("error = %v, want exit code 3", err)
			}
			for _, leak := range []string{"hunter2", "bob", "abc123"} {
				if strings.Contains(err.Error(), leak) {
					t.Errorf("error leaks %q: %s", leak, err)
				}
			}
			if tt.must != "" && !strings.Contains(ge.Stderr, tt.must) {
				t.Errorf("stderr lost its text: %s", ge.Stderr)
			}
			if tt.must == "" && strings.Contains(ge.Stderr, "secret-value-77") {
				t.Errorf("redactor secret leaks: %s", ge.Stderr)
			}
		})
	}
}

// A git that ignores SIGTERM is killed after the kill delay; one that handles
// SIGTERM sees it first.
func TestKillEscalation(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	fifo := filepath.Join(tmp, "ready")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skipf("mkfifo: %v", err)
	}
	mark := filepath.Join(tmp, "term")
	g, err := gitexec.New(filepath.Join(fakeDir, "fake-term"), gitexec.WithKillDelay(50*time.Millisecond),
		gitexec.WithEnv("MARK="+mark, "READY="+fifo))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = g.Close() }()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go func() {
		_, _ = os.ReadFile(fifo)
		cancel()
	}()
	_, err = g.Run(ctx, tmp, "version")
	var ge *gitexec.Error
	if !errors.As(err, &ge) || !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want a *gitexec.Error wrapping context.Canceled", err)
	}
	if ge.ExitCode != -1 {
		t.Errorf("ExitCode = %d, want -1 for a killed process", ge.ExitCode)
	}
	if b, err := os.ReadFile(mark); err != nil || strings.TrimSpace(string(b)) != "got" {
		t.Errorf("SIGTERM was not delivered before the kill: %q, %v", b, err)
	}
}
