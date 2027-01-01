package roles_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/workload/bootstrap"
	"github.com/aurimasniekis/go-x/workload/bootstrap/internal/roles"
	"github.com/aurimasniekis/go-x/workload/isolation"
	"github.com/aurimasniekis/go-x/workload/isolation/probe"
)

// process runs a role with args and returns what it wrote.
func process(ctx context.Context, p roles.Process, args ...string) (code int, stdout, stderr string) {
	var out, errOut bytes.Buffer
	p.Args, p.Stdout, p.Stderr = args, &out, &errOut
	code = roles.Main(ctx, p)
	return code, out.String(), errOut.String()
}

func writeFile(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestHoldRole(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan int, 1)
	go func() {
		code, _, _ := process(ctx, roles.Process{}, "hold")
		done <- code
	}()
	select {
	case code := <-done:
		t.Fatalf("hold ended by itself with %d", code)
	default:
	}
	cancel()
	if code := <-done; code != 0 {
		t.Errorf("exit = %d", code)
	}
	if code, _, _ := process(t.Context(), roles.Process{}, "hold", "now"); code != bootstrap.ExitError {
		t.Errorf("with an argument: %d", code)
	}
}

// probeInput asks for a target that answers, and for one that refuses.
func probeInput(t *testing.T) string {
	t.Helper()
	open, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = open.Close() })
	gone, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	if err := gone.Close(); err != nil {
		t.Fatal(err)
	}
	prohibited := probe.Target{Name: "closed", Kind: probe.TCP, Address: gone.Addr().String(), Guarantee: isolation.NoHost}
	content, err := json.Marshal(probe.Input{
		Required:   []probe.Target{{Name: "gateway", Kind: probe.TCP, Address: open.Addr().String(), Guarantee: isolation.GatewayReachable}},
		Prohibited: []probe.Target{prohibited},
		Control:    []probe.Observation{{Target: prohibited, Outcome: probe.Reached, TimeoutMillis: 2000}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(content)
}

func TestProbeRole(t *testing.T) {
	t.Parallel()
	input := probeInput(t)
	file := writeFile(t, t.TempDir(), "input.json", input)
	runs := map[string]struct {
		stdin string
		args  []string
	}{
		"standard input": {input, []string{"probe"}},
		"file":           {"", []string{"probe", "--input", file}},
	}
	for name, run := range runs {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			code, out, errOut := process(t.Context(), roles.Process{Stdin: strings.NewReader(run.stdin)}, run.args...)
			if code != 0 {
				t.Fatalf("exit = %d: %s", code, errOut)
			}
			var result probe.Output
			if err := json.Unmarshal([]byte(out), &result); err != nil {
				t.Fatal(err)
			}
			// A refused connection shows nothing.
			want := []isolation.Level{isolation.Enforced, isolation.Unknown}
			if len(result.Results) != len(want) {
				t.Fatalf("results = %+v", result.Results)
			}
			for i, level := range want {
				if result.Results[i].Level != level {
					t.Errorf("%s: %s (%s), want %s", result.Results[i].Target.Name, result.Results[i].Level, result.Results[i].Reason, level)
				}
			}
		})
	}
	for name, args := range map[string][]string{
		"invalid input": {"probe"},
		"missing file":  {"probe", "--input", filepath.Join(t.TempDir(), "none")},
		"argument":      {"probe", "input.json"},
		"flag alone":    {"probe", "--input"},
	} {
		code, out, _ := process(t.Context(), roles.Process{Stdin: strings.NewReader("no")}, args...)
		if code != bootstrap.ExitError || out != "" {
			t.Errorf("%s: exit = %d, output %q", name, code, out)
		}
	}
}

// A probe that was given nothing to check does not succeed.
func TestProbeRoleWithoutTargets(t *testing.T) {
	t.Parallel()
	for _, input := range []string{"{}", "null", `{"required":[]}`, `{"required":[],"prohibited":[]}`} {
		code, out, errOut := process(t.Context(), roles.Process{Stdin: strings.NewReader(input)}, "probe")
		if code != bootstrap.ExitError || out != "" || !strings.Contains(errOut, "no targets") {
			t.Errorf("%s: exit = %d, output %q, errors %q", input, code, out, errOut)
		}
	}
}

func TestVersionRole(t *testing.T) {
	t.Parallel()
	code, out, errOut := process(t.Context(), roles.Process{}, "version")
	if code != 0 {
		t.Fatalf("exit = %d: %s", code, errOut)
	}
	var v struct {
		Version  string
		Protocol int
		OS, Arch string
	}
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		t.Fatal(err)
	}
	if v.Protocol != bootstrap.Protocol || v.Version == "" || v.OS == "" || v.Arch == "" {
		t.Errorf("version = %+v", v)
	}
	if code, _, _ := process(t.Context(), roles.Process{}, "version", "--json"); code != bootstrap.ExitError {
		t.Errorf("with a flag: %d", code)
	}
}

func missing(path string) bool {
	_, err := os.Stat(path)
	return errors.Is(err, fs.ErrNotExist)
}
