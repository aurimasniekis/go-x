package headless_test

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/aurimasniekis/go-x/claude/headless"
	"github.com/aurimasniekis/go-x/claude/settings"
)

func testLaunch() settings.Launch {
	return settings.Launch{
		Args:      []string{"--mcp-config", "/cfg/mcp.json", "--strict-mcp-config", "--add-dir", "/extra"},
		Env:       map[string]string{"CLAUDE_CONFIG_DIR": "/cfg", "SHARED": "plain"},
		SecretEnv: map[string]string{"ANTHROPIC_API_KEY": "sk-launch-secret", "SHARED": "secret"},
		Unset:     []string{"ANTHROPIC_BASE_URL", "ANTHROPIC_API_KEY"},
	}
}

// TestWithLaunchCommand checks the flags and variables without a process.
func TestWithLaunchCommand(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		opts     []headless.Option
		wantArgs []string // must be the tail of Args, in order
		wantEnv  []string
		wantErr  bool
	}{
		{
			name:     "args after every flag",
			opts:     []headless.Option{headless.WithArgs("--first"), headless.WithLaunch(testLaunch()), headless.WithModel("haiku")},
			wantArgs: []string{"--model=haiku", "--first", "--mcp-config", "/cfg/mcp.json", "--strict-mcp-config", "--add-dir", "/extra"},
			wantEnv:  []string{"CLAUDE_CONFIG_DIR=/cfg", "SHARED=secret", "ANTHROPIC_API_KEY=sk-launch-secret"},
		},
		{
			name:    "config dir: later WithConfigDir wins",
			opts:    []headless.Option{headless.WithLaunch(testLaunch()), headless.WithConfigDir("/other")},
			wantEnv: []string{"CLAUDE_CONFIG_DIR=/other"},
		},
		{
			name:    "config dir: later WithLaunch wins",
			opts:    []headless.Option{headless.WithConfigDir("/other"), headless.WithLaunch(testLaunch())},
			wantEnv: []string{"CLAUDE_CONFIG_DIR=/cfg"},
		},
		{
			name:    "invalid variable name",
			opts:    []headless.Option{headless.WithLaunch(settings.Launch{Env: map[string]string{"A=B": "x"}})},
			wantErr: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cmd, err := headless.New().Command(tt.opts...)
			if tt.wantErr {
				if !errors.Is(err, headless.ErrInvalidOption) {
					t.Fatalf("error = %v, want ErrInvalidOption", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if n := len(tt.wantArgs); n > 0 && !slices.Equal(cmd.Args[len(cmd.Args)-n:], tt.wantArgs) {
				t.Errorf("args = %q, want the tail %q", cmd.Args, tt.wantArgs)
			}
			for _, e := range tt.wantEnv {
				if !slices.Contains(cmd.Env, e) {
					t.Errorf("env %q lacks %q", cmd.Env, e)
				}
			}
			if !slices.Contains(cmd.Unset, "ANTHROPIC_BASE_URL") {
				t.Errorf("unset = %q lacks ANTHROPIC_BASE_URL", cmd.Unset)
			}
		})
	}
}

// TestWithLaunchRun cannot run in parallel: it sets variables of this
// process, which the fake inherits.
func TestWithLaunchRun(t *testing.T) {
	t.Setenv("ANTHROPIC_BASE_URL", "inherited")
	t.Setenv("ANTHROPIC_API_KEY", "inherited")
	var buf syncBuffer
	log := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	f, c := fake(t, turn("ok"), headless.WithLogger(log))
	if _, err := c.Run(t.Context(), "hi", headless.WithModel("haiku"), headless.WithLaunch(testLaunch())); err != nil {
		t.Fatal(err)
	}
	call := calls(t, f)[0]

	model := slices.Index(call.Args, "--model=haiku")
	mcp := slices.Index(call.Args, "--mcp-config")
	if model < 0 || mcp < model {
		t.Errorf("args = %q: the Launch flags must come after headless's own", call.Args)
	}
	if got := call.Args[mcp:]; !slices.Equal(got, testLaunch().Args) {
		t.Errorf("args from --mcp-config = %q, want exactly the Launch args", got)
	}
	if v, _ := call.Getenv("CLAUDE_CONFIG_DIR"); v != "/cfg" {
		t.Errorf("CLAUDE_CONFIG_DIR = %q", v)
	}
	if v, _ := call.Getenv("SHARED"); v != "secret" {
		t.Errorf("SHARED = %q, want the SecretEnv value", v)
	}
	if v, _ := call.Getenv("ANTHROPIC_API_KEY"); v != "sk-launch-secret" {
		t.Errorf("ANTHROPIC_API_KEY = %q, want SecretEnv's, not the inherited one", v)
	}
	if v, ok := call.Getenv("ANTHROPIC_BASE_URL"); ok {
		t.Errorf("inherited ANTHROPIC_BASE_URL = %q reached claude", v)
	}
	for _, a := range call.Args {
		if strings.Contains(a, "sk-launch-secret") {
			t.Errorf("secret on the command line: %q", a)
		}
	}
	if strings.Contains(buf.String(), "sk-launch-secret") {
		t.Errorf("secret in the log: %s", buf.String())
	}
}

func TestWithLaunchSDKMCPServer(t *testing.T) {
	t.Parallel()
	h := headless.MCPHandlerFunc(func(_ context.Context, msg json.RawMessage) (json.RawMessage, error) { return nil, nil })
	f, c := fake(t, turn("ok"))
	if _, err := c.Run(t.Context(), "hi", headless.WithSDKMCPServer("clock", h), headless.WithLaunch(testLaunch())); err != nil {
		t.Fatal(err)
	}
	args := calls(t, f)[0].Args
	var values []string
	for i, a := range args {
		if a == "--mcp-config" && i+1 < len(args) {
			values = append(values, args[i+1])
		}
	}
	if len(values) != 2 || !strings.Contains(values[0], `"type":"sdk"`) || values[1] != "/cfg/mcp.json" {
		t.Errorf("--mcp-config values = %q, want the SDK server's, then the Launch's", values)
	}
	if !slices.Contains(args, "--strict-mcp-config") {
		t.Errorf("args = %q lack --strict-mcp-config", args)
	}
}

func TestWithLaunchConfigFS(t *testing.T) {
	t.Parallel()
	_, err := headless.New().Command(headless.WithLaunch(testLaunch()), headless.WithConfigFS(fstest.MapFS{"a": {Data: []byte("x")}}, "/cfg"))
	if !errors.Is(err, headless.ErrInvalidOption) {
		t.Errorf("error = %v, want ErrInvalidOption", err)
	}
}
