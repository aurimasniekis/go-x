//go:build integration && unix

package interactive_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/claude/interactive"
	"github.com/aurimasniekis/go-x/claude/settings"
	"github.com/aurimasniekis/go-x/herdr/core"
	"github.com/aurimasniekis/go-x/hostexec"
)

// The integration test runs a real herdr-core, given by HERDR_CORE_BIN, in a
// session of its own (its own HOME, XDG directories, socket and session name,
// with every HC_ variable of the calling environment removed), and a stub
// that stands in for Claude Code: a shell script that reports its status with
// OSC 7501 and echoes what it is sent. No model is contacted and no real
// claude runs. The core is stopped when the test ends, also when it fails.
//
//	HERDR_CORE_BIN=$(command -v herdr-core) go test -tags integration -run Integration ./claude/interactive

const stubScript = `#!/bin/sh
report() { printf '%b' "$1"; }
report '@IDLE@'
printf 'TOKEN=%s\n' "$TOKEN"
while IFS= read -r line; do
	report '@WORKING@'
	printf 'echo: %s\n' "$line"
	report '@IDLE@'
done
`

func oscEscape(s string) string {
	return strings.NewReplacer("\x1b", "\\033", "\\", "\\\\").Replace(s)
}

func TestIntegration(t *testing.T) { //nolint:paralleltest // one real core
	bin := os.Getenv("HERDR_CORE_BIN")
	if bin == "" {
		t.Skip("HERDR_CORE_BIN is not set")
	}
	// /tmp, not t.TempDir: Unix socket paths are short.
	dir, err := os.MkdirTemp("/tmp", "hci") //nolint:usetesting // t.TempDir is too long for a Unix socket path
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	home := core.Home{Dir: dir, Session: "gox-interactive-itest"}
	env, err := home.Env()
	if err != nil {
		t.Fatal(err)
	}
	unset := home.Unset()
	for _, kv := range os.Environ() {
		if name, _, _ := strings.Cut(kv, "="); strings.HasPrefix(name, "HC_") {
			unset = append(unset, name)
		}
	}
	env = append(env, "HOME="+dir, "SHELL=/bin/sh", "PATH="+filepath.Dir(bin)+":/usr/bin:/bin", "HC_QUIET_MS=100", "HC_SETTLE_MS=0")
	host := hostexec.Local(hostexec.WithEnv(env...), hostexec.WithUnset(unset...))
	cli := core.CLI{Host: host, Path: bin}

	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	if err := home.Write(ctx, host, core.Config{Shell: []string{"/bin/sh"}}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		if _, err := cli.StopServer(ctx); err != nil {
			t.Errorf("stop the test core: %v", err)
		}
	})
	if _, err := cli.StartServer(ctx); err != nil {
		t.Fatal(err)
	}
	c, err := home.Dial(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	idle, _ := core.Report{State: core.StatusIdle}.Append(nil)
	working, _ := core.Report{State: core.StatusWorking}.Append(nil)
	script := strings.NewReplacer("@IDLE@", oscEscape(string(idle)), "@WORKING@", oscEscape(string(working))).Replace(stubScript)
	stub := filepath.Join(dir, "claude")
	if err := os.WriteFile(stub, []byte(script), 0o700); err != nil { //nolint:gosec // a test script must be executable
		t.Fatal(err)
	}

	cl := interactive.New(c, interactive.WithBinary(stub), interactive.WithHost(hostexec.Local()))
	s, err := cl.Start(ctx, interactive.Spec{
		Name: "stub", Cwd: dir, NoParent: true,
		Launch: settings.Launch{SecretEnv: map[string]string{"TOKEN": "s3cret"}},
	})
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	if _, err := s.Wait(ctx, interactive.PhaseIdle); err != nil {
		t.Fatalf("Wait idle: %v", err)
	}
	if _, err := s.Send(ctx, "ping", interactive.GateIdle); err != nil {
		t.Fatalf("Send: %v", err)
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		scr, err := s.Screen(ctx, 20)
		if err == nil && strings.Contains(scr.Text, "echo: ping") {
			if !strings.Contains(scr.Text, "TOKEN=s3cret") {
				t.Errorf("the stub did not receive the secret:\n%s", scr.Text)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no echo on the screen: %v\n%v", err, scr.Text)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if left, _ := filepath.Glob(filepath.Join(os.TempDir(), "claude-launch-*")); len(left) != 0 {
		t.Errorf("secrets left behind: %v", left)
	}
	if end, err := s.Stop(ctx, 2*time.Second); err != nil {
		t.Fatalf("Stop: %v", err)
	} else {
		t.Logf("ended: %+v", end)
	}
}
