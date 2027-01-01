package integration_test

import (
	"cmp"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/scripts/internal/integration"
)

func writeFile(t *testing.T, dir, name, content string) {
	t.Helper()
	path := filepath.Join(dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// engine is a fake of docker and go for the Runner.
type engine struct {
	fail    string // a command prefix that fails
	leak    bool   // the tests leave a network behind
	skip    bool
	tested  bool
	version string // of the engine, "28.0.4" when empty
	calls   []string
	testEnv []string
}

func (e *engine) exec(_ context.Context, c integration.Command) error {
	line := strings.Join(c.Args, " ")
	e.calls = append(e.calls, line)
	if e.fail != "" && strings.HasPrefix(line, e.fail) {
		_, _ = io.WriteString(c.Stderr, "boom\n")
		return errors.New("exit status 1")
	}
	switch {
	case strings.HasPrefix(line, "docker version"):
		_, _ = io.WriteString(c.Stdout, cmp.Or(e.version, "28.0.4")+"\n")
	case strings.HasPrefix(line, "docker network ls"):
		_, _ = io.WriteString(c.Stdout, "bridge\n")
		if e.leak && e.tested {
			_, _ = io.WriteString(c.Stdout, "left\n")
		}
	case strings.HasPrefix(line, "go test"):
		e.tested, e.testEnv = true, c.Env
		action := "pass"
		if e.skip {
			action = "skip"
		}
		_, _ = io.WriteString(c.Stdout, stream("run TestIntegration", action+" TestIntegration", "pass -"))
	}
	return nil
}

func suite() integration.Suite {
	return integration.Suite{
		Module: "m", Name: "docker", Run: "^TestIntegration", MinEngine: "28.0", Require: []string{"TestIntegration"},
		Images:     map[string]string{"IMG": "alpine" + digest},
		Containers: map[string]string{"CTR": "alpine" + digest},
	}
}

func TestRun(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		engine engine
		ok     bool
		want   string
	}{
		{"pass", engine{}, true, "verified"},
		{"newer engine", engine{version: "29.7.2-rc.1"}, true, "Docker engine 29.7.2-rc.1"},
		{"old engine", engine{version: "27.5.1"}, false, "older than 28.0"},
		{"unreadable engine", engine{version: "dev"}, false, "older than 28.0"},
		{"skip", engine{skip: true}, false, "not verified"},
		{"no engine", engine{fail: "docker version"}, false, "no Docker engine: exit status 1: boom"},
		{"pull", engine{fail: "docker pull"}, false, "pull alpine"},
		{"start", engine{fail: "docker run"}, false, "start a container"},
		{"list", engine{fail: "docker ps"}, false, "list Docker objects"},
		{"go test exit status", engine{fail: "go test"}, false, "go test: exit status 1"},
		{"remove", engine{fail: "docker rm"}, false, "remove container"},
		{"left behind", engine{leak: true}, false, "network left behind: left"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := tt.engine
			report := integration.Runner{Root: t.TempDir(), Out: io.Discard, Exec: e.exec, Race: true}.Run(t.Context(), suite())
			if report.OK() != tt.ok {
				t.Errorf("OK = %v, want %v", report.OK(), tt.ok)
			}
			if md := report.Markdown("t"); !strings.Contains(md, tt.want) {
				t.Errorf("report lacks %q:\n%s", tt.want, md)
			}
			started := slices.ContainsFunc(e.calls, func(c string) bool { return strings.HasPrefix(c, "docker run") })
			removed := slices.ContainsFunc(e.calls, func(c string) bool { return strings.HasPrefix(c, "docker rm") })
			if started && !removed {
				t.Errorf("container not removed: %q", e.calls)
			}
			if tt.ok && (len(e.testEnv) != 2 || e.testEnv[0] != "IMG=alpine"+digest || !strings.HasPrefix(e.testEnv[1], "CTR=gox-it-")) {
				t.Errorf("test environment = %q", e.testEnv)
			}
		})
	}
}

// TestRunGoTest runs the real go command on a module whose opt-in test skips:
// go test itself succeeds, the suite does not.
func TestRunGoTest(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for name, content := range map[string]string{
		"m/go.mod": "module example.com/m\n\ngo 1.25\n",
		"m/x_test.go": "//go:build integration\n\npackage m\n\nimport \"testing\"\n\n" +
			"func TestIntegrationSkips(t *testing.T) { t.Skip(\"nothing configured\") }\n" +
			"func TestIntegrationPasses(t *testing.T) {}\n",
	} {
		writeFile(t, dir, name, content)
	}
	var exitErr error
	runner := integration.Runner{Root: dir, Out: io.Discard, Exec: func(ctx context.Context, c integration.Command) error {
		cmd := exec.CommandContext(ctx, c.Args[0], c.Args[1:]...) //nolint:gosec // G204: the go command.
		cmd.Dir, cmd.Stdout, cmd.Stderr = c.Dir, c.Stdout, c.Stderr
		cmd.Env = append(os.Environ(), "GOWORK=off", "GOFLAGS=")
		exitErr = cmd.Run()
		return exitErr
	}}
	report := runner.Run(t.Context(), integration.Suite{Module: "m", Run: "^TestIntegration", Require: []string{"TestIntegrationPasses"}})
	if exitErr != nil {
		t.Fatalf("go test: %v", exitErr)
	}
	md := report.Markdown("m")
	if report.OK() || !strings.Contains(md, "### m: not verified") ||
		!strings.Contains(md, "| `TestIntegrationSkips` | not verified | skipped |") ||
		!strings.Contains(md, "| `TestIntegrationPasses` | verified |") {
		t.Errorf("report:\n%s", md)
	}
}
