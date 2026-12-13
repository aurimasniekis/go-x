package hooks_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/claude/hooks"
)

func TestPermissionFallbackPrintsOneObject(t *testing.T) {
	t.Parallel()
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	// A fake binary that prints output and then fails.
	bin := filepath.Join(t.TempDir(), "agent")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nprintf '{\"partial\":true}'\nexit 3\n"), 0o700); err != nil { //nolint:gosec // a test script must be executable
		t.Fatal(err)
	}
	s := &hooks.Server{Network: "unix", Address: "/run/app/h.sock"}
	s.OnHook(hooks.HookPermissionRequest, func(context.Context, string, hooks.HookInput) (hooks.HookOutput, error) {
		return hooks.HookOutput{}, nil
	})
	reg, _ := s.Register("f")
	st, _, err := reg.Settings(bin)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(st)
	var doc struct {
		Hooks map[string][]struct {
			Hooks []struct {
				Command string `json:"command"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	cmd := doc.Hooks["PermissionRequest"][0].Hooks[0].Command
	out, _ := exec.CommandContext(t.Context(), sh, "-c", cmd).Output()
	if got := string(out); strings.Count(got, "hookSpecificOutput") != 1 || strings.Contains(got, "partial") || !strings.Contains(got, `"behavior":"deny"`) {
		t.Errorf("output = %q, want only the static deny", got)
	}
}

func TestRegistrationSettings(t *testing.T) {
	t.Parallel()
	s := &hooks.Server{Network: "unix", Address: "/run/app/h.sock"}
	nop := func(context.Context, string, hooks.HookInput) (hooks.HookOutput, error) {
		return hooks.HookOutput{}, nil
	}
	s.OnHook(hooks.HookPermissionRequest, nop)
	s.OnHook(hooks.HookStopFailure, nop)
	s.OnStatusLine(func(context.Context, string, hooks.StatusSnapshot) string { return "" })
	s.OnMCP("tools", &echoFactory{})
	reg, err := s.Register("w")
	if err != nil {
		t.Fatal(err)
	}
	st, mcp, err := reg.Settings("/opt/my app/agent", "claude")
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Validate(); err != nil {
		t.Errorf("settings invalid: %v", err)
	}
	if err := mcp.Validate(); err != nil {
		t.Errorf("mcp invalid: %v", err)
	}
	b, _ := json.Marshal(st)
	js := string(b)
	for _, want := range []string{
		`"PermissionRequest"`, `"StopFailure"`, `'/opt/my app/agent' claude hook`, `behavior`, `statusLine`, `claude statusline`,
	} {
		if !strings.Contains(js, want) {
			t.Errorf("settings lack %s: %s", want, js)
		}
	}
	// Only the permission hook carries the static deny fallback.
	if n := strings.Count(js, "||"); n != 1 {
		t.Errorf("fallbacks = %d, want 1", n)
	}
	srv := mcp.Servers["tools"]
	if srv.Command != "/opt/my app/agent" || strings.Join(srv.Args, " ") != "claude mcp tools" {
		t.Errorf("mcp server = %+v", srv)
	}
	if len(srv.Env) != 0 {
		t.Errorf("mcp env = %v, want none: the token comes from Claude's environment", srv.Env)
	}
	if mj, _ := json.Marshal(mcp); strings.Contains(string(mj), reg.Token) {
		t.Error("token leaked into the MCP config")
	}
	if !strings.Contains(js, `"timeout":305`) || !strings.Contains(js, `"timeout":65`) {
		t.Errorf("hook timeouts missing: %s", js)
	}
	env, err := reg.Env()
	if err != nil || env[hooks.EnvToken] != reg.Token {
		t.Errorf("Env = %v, %v", env, err)
	}
	if strings.Contains(js, reg.Token) {
		t.Error("token leaked into hook settings")
	}
}

func TestRegistrationNeedsAddress(t *testing.T) {
	t.Parallel()
	s := &hooks.Server{}
	reg, _ := s.Register("w")
	if _, err := reg.Env(); !errors.Is(err, hooks.ErrNotServing) {
		t.Errorf("Env: %v", err)
	}
	if _, _, err := reg.Settings("x"); !errors.Is(err, hooks.ErrNotServing) {
		t.Errorf("Settings: %v", err)
	}
}

func TestEnvFromLookup(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		vars map[string]string
		want hooks.Env
		err  error
	}{
		{"ok", map[string]string{hooks.EnvAddr: "unix:/a:b", hooks.EnvToken: "t"}, hooks.Env{Network: "unix", Address: "/a:b", Token: "t"}, nil},
		{"no token", map[string]string{hooks.EnvAddr: "unix:/a"}, hooks.Env{}, hooks.ErrNoEnv},
		{"no network", map[string]string{hooks.EnvAddr: "/a", hooks.EnvToken: "t"}, hooks.Env{}, hooks.ErrNoEnv},
		{"empty", nil, hooks.Env{}, hooks.ErrNoEnv},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := hooks.EnvFromLookup(func(k string) (string, bool) { v, ok := tc.vars[k]; return v, ok })
			if !errors.Is(err, tc.err) || got.Network != tc.want.Network || got.Address != tc.want.Address || got.Token != tc.want.Token {
				t.Errorf("got %+v, %v", got, err)
			}
		})
	}
}

func TestParseHookInput(t *testing.T) {
	t.Parallel()
	in, err := hooks.ParseHookInput([]byte(`{"hook_event_name":"PreToolUse","tool_name":"Bash","extra":1}`))
	if err != nil || in.Event != hooks.HookPreToolUse || in.ToolName != "Bash" || !strings.Contains(string(in.Raw), "extra") {
		t.Errorf("got %+v, %v", in, err)
	}
	if _, err := hooks.ParseHookInput([]byte("[")); !errors.Is(err, hooks.ErrMalformed) {
		t.Errorf("err = %v", err)
	}
}
