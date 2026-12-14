//go:build unix

package core_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/herdr/core"
	"github.com/aurimasniekis/go-x/herdr/core/internal/fakecore"
)

// secretCore is a fake core that keeps every request except the input of
// machine.exec, and runs exec and run lines with a real shell.
type secretCore struct {
	mu      sync.Mutex
	kept    [][]byte
	runFail bool
	tmp     string
	// afterExec, when set, runs after each machine.exec, before its reply.
	afterExec func()
}

func (s *secretCore) handler(c *fakecore.Core, r fakecore.Request) bool {
	var p struct {
		Argv  []string `json:"argv"`
		Line  string   `json:"line"`
		Input string   `json:"input"`
	}
	_ = json.Unmarshal(r.Params, &p)
	switch r.Method {
	case "machine.exec":
		in, _ := base64.StdEncoding.DecodeString(p.Input)
		cmd := exec.CommandContext(context.Background(), "sh", "-c", p.Line) //nolint:gosec // test fake runs the line it is given
		if len(p.Argv) > 0 {
			cmd = exec.CommandContext(context.Background(), p.Argv[0], p.Argv[1:]...) //nolint:gosec // test fake
		}
		cmd.Env = append(os.Environ(), "TMPDIR="+s.tmp)
		cmd.Stdin = bytes.NewReader(in)
		var out bytes.Buffer
		cmd.Stdout = &out
		code := 0
		if err := cmd.Run(); err != nil {
			code = 1
		}
		if s.afterExec != nil {
			s.afterExec()
		}
		_ = c.Reply(r, map[string]any{
			"code": code, "stdout": base64.StdEncoding.EncodeToString(out.Bytes()), "stderr": "",
			"truncated": false, "timed_out": false, "ms": 1,
		})
	case "terminal.run":
		s.mu.Lock()
		s.kept = append(s.kept, bytes.Clone(r.Params))
		s.mu.Unlock()
		if s.runFail {
			_ = c.ReplyError(r, fakecore.RPCError{Kind: "spawn_failed", Message: "no"})
			return true
		}
		cmd := exec.CommandContext(context.Background(), "sh", "-c", p.Line) //nolint:gosec // test fake runs the line it is given
		var out bytes.Buffer
		cmd.Stdout = &out
		if err := cmd.Run(); err != nil {
			_ = c.ReplyError(r, fakecore.RPCError{Kind: "spawn_failed", Message: err.Error()})
			return true
		}
		term := core.Terminal{Address: "t1", Argv: []string{"sh", "-c", p.Line}, State: core.StateFinished, Labels: map[string]string{}}
		s.mu.Lock()
		s.kept = append(s.kept, mustMarshal(term))
		s.mu.Unlock()
		_ = c.Reply(r, core.RunResult{Terminal: term, Output: out.String()})
	default:
		return false
	}
	return true
}

func mustMarshal(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

func TestRunSecretEnv(t *testing.T) {
	t.Parallel()
	const secret = //nolint:gosec // test value, not a credential
	"s3cr'et \"$HOME\" `x`\nline2"
	s := &secretCore{tmp: t.TempDir()}
	c, _ := newClient(t, fakecore.Hello{}, s.handler)
	out := filepath.Join(t.TempDir(), "out")

	r, err := c.Run(t.Context(), core.RunRequest{
		Argv:      []string{"sh", "-c", "printf %s \"$API_TOKEN|$OTHER\" > \"$1\"", "sh", out},
		Env:       map[string]string{"OTHER": "plain"},
		SecretEnv: map[string]string{"API_TOKEN": secret},
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if want := secret + "|"; string(got) != want {
		t.Fatalf("program saw %q, want %q", got, want)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.kept) != 2 {
		t.Fatalf("kept %d records", len(s.kept))
	}
	for _, k := range s.kept {
		for _, needle := range []string{secret, "s3cr", base64.StdEncoding.EncodeToString([]byte(secret))} {
			if bytes.Contains(k, []byte(needle)) || bytes.Contains(k, mustMarshal(needle)[1:len(mustMarshal(needle))-1]) {
				t.Fatalf("secret kept in %s", k)
			}
		}
	}
	if strings.Contains(r.Output, "s3cr") || strings.Contains(strings.Join(r.Argv, " "), "s3cr") {
		t.Fatalf("secret in result %+v", r)
	}
	entries, err := os.ReadDir(s.tmp)
	if err != nil || len(entries) != 0 {
		t.Fatalf("staged files left: %v %v", entries, err)
	}
}

func TestRunSecretEnvLineAndCleanup(t *testing.T) {
	t.Parallel()
	s := &secretCore{tmp: t.TempDir(), runFail: true}
	c, _ := newClient(t, fakecore.Hello{}, s.handler)
	_, err := c.Run(t.Context(), core.RunRequest{Line: "true", SecretEnv: map[string]string{"A": "b"}})
	if core.KindOf(err) != core.KindSpawnFailed {
		t.Fatalf("err = %v", err)
	}
	entries, _ := os.ReadDir(s.tmp)
	if len(entries) != 0 {
		t.Fatalf("staged files left after failed run: %v", entries)
	}

	s.runFail = false
	out := filepath.Join(t.TempDir(), "out")
	if _, err := c.Run(t.Context(), core.RunRequest{Line: "printf %s \"$A\" > " + out, SecretEnv: map[string]string{"A": "b"}}); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(out); string(got) != "b" {
		t.Fatalf("got %q", got)
	}
}

func TestRunSecretEnvInvalid(t *testing.T) {
	t.Parallel()
	s := &secretCore{tmp: t.TempDir()}
	c, _ := newClient(t, fakecore.Hello{}, s.handler)
	for name, req := range map[string]core.RunRequest{
		"bad name":  {Argv: []string{"x"}, SecretEnv: map[string]string{"A-B": "v"}},
		"nul":       {Argv: []string{"x"}, SecretEnv: map[string]string{"A": "a\x00"}},
		"duplicate": {Argv: []string{"x"}, Env: map[string]string{"A": "1"}, SecretEnv: map[string]string{"A": "2"}},
		"PATH":      {Argv: []string{"x"}, SecretEnv: map[string]string{"PATH": "/nowhere"}},
		"IFS":       {Argv: []string{"x"}, SecretEnv: map[string]string{"IFS": "x"}},
		"BASH_ENV":  {Argv: []string{"x"}, SecretEnv: map[string]string{"BASH_ENV": "x"}},
		"both":      {Argv: []string{"x"}, Line: "y", SecretEnv: map[string]string{"A": "2"}},
	} {
		if _, err := c.Run(t.Context(), req); !errors.Is(err, core.ErrInvalid) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	entries, _ := os.ReadDir(s.tmp)
	if len(entries) != 0 {
		t.Fatalf("staged files left: %v", entries)
	}
}

func TestRunSecretEnvCanceledAfterStaging(t *testing.T) {
	t.Parallel()
	s := &secretCore{tmp: t.TempDir()}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	// The caller gives up after the file exists but before the reply.
	s.afterExec = cancel
	c, _ := newClient(t, fakecore.Hello{}, s.handler)
	_, err := c.Run(ctx, core.RunRequest{Line: "true", SecretEnv: map[string]string{"A": "b"}})
	if err == nil {
		t.Fatal("Run succeeded after cancel")
	}
	entries, _ := os.ReadDir(s.tmp)
	if len(entries) != 0 {
		t.Fatalf("staged files left after cancel: %v", entries)
	}
}

func TestRunSecretEnvStaleSweep(t *testing.T) {
	t.Parallel()
	s := &secretCore{tmp: t.TempDir()}
	c, _ := newClient(t, fakecore.Hello{}, s.handler)
	stale := filepath.Join(s.tmp, "herdr-secret.OLD123")
	fresh := filepath.Join(s.tmp, "herdr-secret.NEW123")
	other := filepath.Join(s.tmp, "unrelated")
	for _, p := range []string{stale, fresh, other} {
		if err := os.Mkdir(p, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().Add(-3 * time.Hour)
	if err := os.Chtimes(stale, old, old); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(other, old, old); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Run(t.Context(), core.RunRequest{Line: "true", SecretEnv: map[string]string{"A": "b"}}); err != nil {
		t.Fatal(err)
	}
	for p, want := range map[string]bool{stale: false, fresh: true, other: true} {
		if _, err := os.Stat(p); (err == nil) != want {
			t.Errorf("%s exists = %v, want %v", filepath.Base(p), err == nil, want)
		}
	}
}

// The file is deleted before the program starts, not after: the program
// finds the staging folder empty.
func TestRunSecretEnvFileGoneAtStart(t *testing.T) {
	t.Parallel()
	s := &secretCore{tmp: t.TempDir()}
	c, _ := newClient(t, fakecore.Hello{}, s.handler)
	out := filepath.Join(t.TempDir(), "out")
	_, err := c.Run(t.Context(), core.RunRequest{
		Line:      "[ -z \"$(ls -A " + s.tmp + ")\" ] && printf %s \"$MY_VAR\" > " + out,
		SecretEnv: map[string]string{"MY_VAR": "v"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(out); string(got) != "v" {
		t.Fatalf("program saw %q (staging folder not empty at start?)", got)
	}
}
