package headless_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/claude/headless"
	"github.com/aurimasniekis/go-x/claude/headless/headlesstest"
)

func TestRun(t *testing.T) {
	t.Parallel()
	f, c := fake(t, turn("4"), headless.WithModel("haiku"))
	res, err := c.Run(t.Context(), "What is 2+2?", headless.WithMaxTurns(1))
	if err != nil {
		t.Fatal(err)
	}
	if res.Result != "4" || res.TotalCostUSD != 0.001 || res.SessionID != headlesstest.SessionID {
		t.Fatalf("result = %+v", res)
	}
	got := calls(t, f)
	if len(got) != 1 {
		t.Fatalf("%d calls", len(got))
	}
	call := got[0]
	for _, want := range []string{"-p", "--verbose", "--model=haiku", "--max-turns=1"} {
		if !slices.Contains(call.Args, want) {
			t.Errorf("args %q lack %q", call.Args, want)
		}
	}
	if v, _ := call.Getenv("DISABLE_AUTOUPDATER"); v != "1" {
		t.Errorf("DISABLE_AUTOUPDATER = %q", v)
	}
	if !stdinHas(call, `"subtype":"initialize"`) || !stdinHas(call, `"type":"user"`, `"content":"What is 2+2?"`, `"uuid":"`) {
		t.Errorf("stdin = %q", call.Stdin)
	}
}

// TestRunUnsetsCLAUDECODE cannot run in parallel: it sets an environment
// variable of this process, which the fake inherits.
func TestRunUnsetsCLAUDECODE(t *testing.T) {
	t.Setenv("CLAUDECODE", "1")
	f, c := fake(t, turn("ok"))
	if _, err := c.Run(t.Context(), "hi"); err != nil {
		t.Fatal(err)
	}
	if v, ok := calls(t, f)[0].Getenv("CLAUDECODE"); ok {
		t.Errorf("CLAUDECODE = %q reached claude", v)
	}
}

// TestRunWithoutEnvKeepsWithEnv cannot run in parallel: it sets an
// environment variable of this process, which the fake inherits.
func TestRunWithoutEnvKeepsWithEnv(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "inherited")
	t.Setenv("ANTHROPIC_BASE_URL", "inherited")
	tests := []struct {
		name string
		opts []headless.Option
	}{
		{"without first", []headless.Option{
			headless.WithoutEnv("ANTHROPIC_API_KEY", "ANTHROPIC_BASE_URL"),
			headless.WithAPIKey("explicit"),
		}},
		{"without last", []headless.Option{
			headless.WithAPIKey("explicit"),
			headless.WithoutEnv("ANTHROPIC_API_KEY", "ANTHROPIC_BASE_URL"),
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f, c := fake(t, turn("ok"), tt.opts...)
			if _, err := c.Run(t.Context(), "hi"); err != nil {
				t.Fatal(err)
			}
			call := calls(t, f)[0]
			if v, _ := call.Getenv("ANTHROPIC_API_KEY"); v != "explicit" {
				t.Errorf("ANTHROPIC_API_KEY = %q, want the WithAPIKey value", v)
			}
			if v, ok := call.Getenv("ANTHROPIC_BASE_URL"); ok {
				t.Errorf("inherited ANTHROPIC_BASE_URL = %q reached claude", v)
			}
		})
	}
}

func TestRunFailures(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		script headlesstest.Script
		opts   []headless.Option
		check  func(t *testing.T, res *headless.Result, err error)
	}{
		{
			name: "error result",
			script: headlesstest.Script{
				headlesstest.Handshake(), headlesstest.Expect("user"),
				headlesstest.Emit(headlesstest.ErrorResult(headless.ResultErrorMaxTurns, "Reached maximum number of turns (1)")),
				headlesstest.WaitEOF(), headlesstest.Exit(1),
			},
			check: func(t *testing.T, res *headless.Result, err error) {
				t.Helper()
				re, ok := errors.AsType[*headless.ResultError](err)
				if !ok || res == nil || re.Result != res || re.Subtype != headless.ResultErrorMaxTurns {
					t.Fatalf("Run = %v, %v", res, err)
				}
			},
		},
		{
			name: "exit without result",
			script: headlesstest.Script{
				headlesstest.Handshake(), headlesstest.Expect("user"),
				headlesstest.Stderr("something broke\n"), headlesstest.Exit(2),
			},
			check: func(t *testing.T, res *headless.Result, err error) {
				t.Helper()
				ee, ok := errors.AsType[*headless.ExitError](err)
				if !ok || ee.Code != 2 || !strings.Contains(ee.Stderr, "something broke") || res != nil {
					t.Fatalf("Run = %v, %v", res, err)
				}
			},
		},
		{
			name:   "no result",
			script: headlesstest.Script{headlesstest.Handshake(), headlesstest.Expect("user"), headlesstest.Exit(0)},
			check: func(t *testing.T, _ *headless.Result, err error) {
				t.Helper()
				if !errors.Is(err, headless.ErrNoResult) {
					t.Fatalf("err = %v, want ErrNoResult", err)
				}
			},
		},
		{
			name:   "unknown option",
			script: headlesstest.Script{headlesstest.Stderr("error: unknown option '--frobnicate'\n"), headlesstest.Exit(1)},
			check: func(t *testing.T, _ *headless.Result, err error) {
				t.Helper()
				if !errors.Is(err, headless.ErrUnsupportedFlag) {
					t.Fatalf("err = %v, want ErrUnsupportedFlag", err)
				}
			},
		},
		{
			name: "decode error",
			script: headlesstest.Script{
				headlesstest.Handshake(), headlesstest.Expect("user"),
				headlesstest.Emit("not json is skipped", `{"type":"assistant"`), headlesstest.Hang(),
			},
			check: func(t *testing.T, _ *headless.Result, err error) {
				t.Helper()
				if _, ok := errors.AsType[*headless.DecodeError](err); !ok {
					t.Fatalf("err = %v, want *DecodeError", err)
				}
			},
		},
		{
			name: "line too long",
			script: headlesstest.Script{
				headlesstest.Handshake(), headlesstest.Expect("user"),
				headlesstest.Emit(headlesstest.Assistant(strings.Repeat("x", 500))), headlesstest.Hang(),
			},
			opts: []headless.Option{headless.WithMaxLineSize(300)},
			check: func(t *testing.T, _ *headless.Result, err error) {
				t.Helper()
				if !errors.Is(err, headless.ErrLineTooLong) {
					t.Fatalf("err = %v, want ErrLineTooLong", err)
				}
			},
		},
		{
			name: "resume failed",
			script: headlesstest.Script{
				headlesstest.Handshake(), headlesstest.Expect("user"),
				headlesstest.Emit(headlesstest.Init(headlesstest.SessionID)), headlesstest.Hang(),
			},
			opts: []headless.Option{headless.WithResume("99999999-2222-4333-8444-555555555555")},
			check: func(t *testing.T, _ *headless.Result, err error) {
				t.Helper()
				if !errors.Is(err, headless.ErrResumeFailed) {
					t.Fatalf("err = %v, want ErrResumeFailed", err)
				}
			},
		},
		{
			name:   "invalid option",
			script: nil,
			opts:   []headless.Option{headless.WithSessionID("x")},
			check: func(t *testing.T, _ *headless.Result, err error) {
				t.Helper()
				if !errors.Is(err, headless.ErrInvalidOption) {
					t.Fatalf("err = %v, want ErrInvalidOption", err)
				}
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, c := fake(t, tt.script)
			res, err := c.Run(t.Context(), "hi", tt.opts...)
			tt.check(t, res, err)
		})
	}
}

func TestRunNotFound(t *testing.T) {
	t.Parallel()
	c := headless.New(headless.WithBinary(t.TempDir() + "/claude"))
	if _, err := c.Run(t.Context(), "hi"); !errors.Is(err, headless.ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
	if _, err := c.Version(t.Context()); !errors.Is(err, headless.ErrNotFound) {
		t.Fatalf("Version err = %v, want ErrNotFound", err)
	}
}

func TestQuery(t *testing.T) {
	t.Parallel()
	_, c := fake(t, headlesstest.Script{
		headlesstest.Handshake(), headlesstest.Expect("user"),
		headlesstest.Emit(
			"[SandboxDebug] not a message",
			headlesstest.Init(headlesstest.SessionID),
			`{"type":"system","subtype":"session_state_changed","state":"running","sdk_host_only":true}`,
			`{"type":"system","subtype":"session_state_changed","state":"running"}`,
			headlesstest.Assistant("hello"),
			`{"type":"tool_progress","tool_name":"Bash"}`,
			headlesstest.Result("hello"),
		),
		headlesstest.WaitEOF(),
	})
	var types []string
	for m, err := range c.Query(t.Context(), "hi") {
		if err != nil {
			t.Fatal(err)
		}
		types = append(types, m.Type())
	}
	want := []string{"system", "system", "assistant", "tool_progress", "result"}
	if !slices.Equal(types, want) {
		t.Fatalf("types = %q, want %q", types, want)
	}
}

func TestQueryBreakInterrupts(t *testing.T) {
	t.Parallel()
	f, c := fake(t, headlesstest.Script{
		headlesstest.Handshake(), headlesstest.Expect("user"),
		headlesstest.Emit(headlesstest.Init(headlesstest.SessionID), headlesstest.Assistant("working")),
		headlesstest.WaitEOF(),
	})
	for m, err := range c.Query(t.Context(), "hi") {
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := m.(*headless.AssistantMessage); ok {
			break
		}
	}
	if !stdinHas(calls(t, f)[0], `"subtype":"interrupt"`) {
		t.Fatalf("no interrupt sent: %q", calls(t, f)[0].Stdin)
	}
}

func TestQueryCancel(t *testing.T) {
	t.Parallel()
	hang := func(first ...headlesstest.Step) headlesstest.Script {
		return append(first, headlesstest.Handshake(), headlesstest.Expect("user"),
			headlesstest.Emit(headlesstest.Init(headlesstest.SessionID)), headlesstest.Hang())
	}
	tests := []struct {
		name      string
		script    headlesstest.Script
		opts      []headless.Option
		interrupt bool
	}{
		{"sigterm", hang(), nil, true},
		{"sigkill", hang(headlesstest.IgnoreSIGTERM()), nil, true},
		{"no interrupt", hang(), []headless.Option{headless.WithNoInterrupt()}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f, c := fake(t, tt.script, tt.opts...)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var last error
			n := 0
			for m, err := range c.Query(ctx, "hi") {
				if m != nil {
					n++
					cancel()
				}
				last = err
			}
			if n != 1 || !errors.Is(last, context.Canceled) {
				t.Fatalf("got %d messages, last error %v; want 1 and context.Canceled", n, last)
			}
			// The fake hangs without reading, so the interrupt request is
			// never read; it only shows up if the fake reads stdin.
			_ = calls(t, f)
		})
	}
}

func TestRunOrphanHoldsOutput(t *testing.T) {
	t.Parallel()
	_, c := fake(t, headlesstest.Script{
		headlesstest.Handshake(), headlesstest.Expect("user"),
		headlesstest.Orphan(20 * time.Second),
		headlesstest.Emit(headlesstest.Result("done")),
		headlesstest.WaitEOF(),
	})
	start := time.Now()
	res, err := c.Run(t.Context(), "hi")
	if err != nil || res.Result != "done" {
		t.Fatalf("Run = %v, %v", res, err)
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Fatalf("Run took %v: output held by a child was not given up", d)
	}
}

func TestStderrCallback(t *testing.T) {
	t.Parallel()
	_, c := fake(t, headlesstest.Script{
		headlesstest.Stderr("line one\nline two\r\npartial"),
		headlesstest.Handshake(), headlesstest.Expect("user"),
		headlesstest.Emit(headlesstest.Result("ok")), headlesstest.WaitEOF(),
	})
	var mu sync.Mutex
	var lines []string
	_, err := c.Run(t.Context(), "hi", headless.WithStderr(func(l string) {
		mu.Lock()
		lines = append(lines, l)
		mu.Unlock()
	}))
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(lines, []string{"line one", "line two", "partial"}) {
		t.Fatalf("lines = %q", lines)
	}
}

func TestVersion(t *testing.T) {
	t.Parallel()
	f, c := fake(t, append(turn("ok"), headlesstest.Version("2.1.300 (Claude Code)")))
	for range 2 {
		v, err := c.Version(t.Context())
		if err != nil || v.String() != "2.1.300" {
			t.Fatalf("Version = %v, %v", v, err)
		}
	}
	if n := len(calls(t, f)); n != 1 {
		t.Fatalf("claude --version ran %d times, want 1 (cached)", n)
	}
	if _, err := c.Run(t.Context(), "hi", headless.WithMinVersion(headless.Version{Major: 2, Minor: 1, Patch: 259})); err != nil {
		t.Fatal(err)
	}
	_, err := c.Run(t.Context(), "hi", headless.WithMinVersion(headless.Version{Major: 3}))
	ve, ok := errors.AsType[*headless.VersionError](err)
	if !ok || ve.Have.String() != "2.1.300" || ve.Need.Major != 3 {
		t.Fatalf("err = %v, want *VersionError", err)
	}
}

func TestVersionErrors(t *testing.T) {
	t.Parallel()
	_, bad := fake(t, headlesstest.Script{headlesstest.Version("garbage")})
	if _, err := bad.Version(t.Context()); !errors.Is(err, headless.ErrInvalidVersion) {
		t.Fatalf("err = %v, want ErrInvalidVersion", err)
	}
	if _, err := bad.Run(t.Context(), "hi", headless.WithMinVersion(headless.Version{Major: 1})); !errors.Is(err, headless.ErrInvalidVersion) {
		t.Fatalf("Run err = %v, want ErrInvalidVersion", err)
	}
}
