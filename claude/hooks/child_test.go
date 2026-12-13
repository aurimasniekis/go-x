package hooks_test

import (
	"bytes"
	"context"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/claude/hooks"
)

// TestMain turns the test binary into the host's own binary when
// HOOKS_TEST_CHILD names a subcommand, the way an application routes
// "hook" and "statusline" to this package.
func TestMain(m *testing.M) {
	if mode := os.Getenv("HOOKS_TEST_CHILD"); mode != "" {
		env, err := hooks.EnvFromOS()
		if err != nil {
			_, _ = os.Stderr.WriteString(err.Error())
			os.Exit(3)
		}
		switch mode {
		case "hook":
			err = hooks.RunHook(context.Background(), env, os.Stdin, os.Stdout)
		case "statusline":
			err = hooks.RunStatusLine(context.Background(), env, os.Stdin, os.Stdout, "")
		}
		if err != nil {
			_, _ = os.Stderr.WriteString(err.Error())
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// TestChildOverUnixSocket drives the client functions from a real child
// process against a server on a Unix socket.
func TestChildOverUnixSocket(t *testing.T) {
	t.Parallel()
	dir, err := os.MkdirTemp("", "hk") //nolint:usetesting // short path: short: socket paths are limited to ~100 bytes
	if err != nil {
		t.Skip("no temp dir:", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	sock := filepath.Join(dir, "s")
	l, err := (&net.ListenConfig{}).Listen(t.Context(), "unix", sock)
	if err != nil {
		t.Skip("unix sockets unavailable:", err)
	}
	s := &hooks.Server{Network: "unix", Address: sock}
	s.OnHook(hooks.HookPermissionRequest, func(context.Context, string, hooks.HookInput) (hooks.HookOutput, error) {
		return hooks.AllowPermission(), nil
	})
	s.OnStatusLine(func(_ context.Context, session string, snap hooks.StatusSnapshot) string {
		return session + ":" + snap.SessionID
	})
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- s.Serve(ctx, l) }()
	reg, err := s.Register("sess")
	if err != nil {
		t.Fatal(err)
	}
	env, err := reg.Env()
	if err != nil {
		t.Fatal(err)
	}

	run := func(mode, stdin string, extra ...string) (string, error) {
		cmd := exec.CommandContext(t.Context(), os.Args[0]) //nolint:gosec // re-executes this test binary
		cmd.Env = append(os.Environ(), "HOOKS_TEST_CHILD="+mode)
		for k, v := range env {
			cmd.Env = append(cmd.Env, k+"="+v)
		}
		cmd.Env = append(cmd.Env, extra...)
		cmd.Stdin = strings.NewReader(stdin)
		var out bytes.Buffer
		cmd.Stdout = &out
		err := cmd.Run()
		return out.String(), err
	}
	out, err := run("hook", permissionInput)
	if err != nil || !strings.Contains(out, `"behavior":"allow"`) {
		t.Errorf("hook: %q, %v", out, err)
	}
	out, err = run("statusline", `{"session_id":"c9"}`)
	if err != nil || out != "sess:c9\n" {
		t.Errorf("statusline: %q, %v", out, err)
	}
	// A wrong token fails closed for permissions.
	out, err = run("hook", permissionInput, hooks.EnvToken+"=bad")
	if err != nil || !strings.Contains(out, `"behavior":"deny"`) {
		t.Errorf("bad token: %q, %v", out, err)
	}
	cancel()
	if err := <-done; err != nil {
		t.Errorf("Serve: %v", err)
	}
}
