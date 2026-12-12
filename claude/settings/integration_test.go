//go:build integration

package settings_test

// Integration tests against an installed Claude Code. They run only with
// -tags integration and only when CLAUDE_SETTINGS_IT=1 is set, so that a
// plain -tags integration run in CI does not need Claude Code:
//
//	CLAUDE_SETTINGS_IT=1 go test -tags integration -run Integration .
//
// CLAUDE_SETTINGS_IT_BIN names the claude binary (default "claude" in
// PATH). The tests use a fresh config directory in a temporary
// directory, never the user's own, and run only commands that read
// configuration: no prompts, no model calls, no login.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/claude/settings"
)

// claudeBin returns the claude binary to test, or skips the test.
func claudeBin(t *testing.T) string {
	t.Helper()
	if os.Getenv("CLAUDE_SETTINGS_IT") != "1" {
		t.Skip("set CLAUDE_SETTINGS_IT=1 to run Claude Code integration tests")
	}
	if bin := os.Getenv("CLAUDE_SETTINGS_IT_BIN"); bin != "" {
		return bin
	}
	return "claude"
}

// TestIntegrationVersion starts claude --version with a rendered launch.
func TestIntegrationVersion(t *testing.T) {
	t.Parallel()
	bin := claudeBin(t)
	cfg := realTempDir(t)
	b := render(t, settings.Unattended(nil), cfg)
	if err := settings.Apply(t.Context(), nil, cfg, b.Config); err != nil {
		t.Fatal(err)
	}
	out, err := b.Launch.Command(nil, bin, "--version").Output(t.Context())
	if err != nil {
		t.Fatalf("claude --version: %v", err)
	}
	if !strings.Contains(string(out), "Claude Code") {
		t.Fatalf("output %q", out)
	}
}

// TestIntegrationAutoModeConfig checks that Claude Code reads the user
// settings Apply wrote: its effective auto mode config holds our rule.
func TestIntegrationAutoModeConfig(t *testing.T) {
	t.Parallel()
	bin := claudeBin(t)
	cfg := realTempDir(t)
	const rule = "The go-x integration test repository is trusted"
	p := settings.Profile{User: settings.Scope{Settings: &settings.Settings{
		AutoMode: &settings.AutoMode{Environment: []string{settings.AutoModeDefaults, rule}},
	}}}
	b := render(t, p, cfg)
	if err := settings.Apply(t.Context(), nil, cfg, b.Config); err != nil {
		t.Fatal(err)
	}
	cmd := b.Launch.Command(nil, bin, "auto-mode", "config")
	cmd.Dir = cfg
	out, err := cmd.Output(t.Context())
	if err != nil {
		t.Fatalf("claude auto-mode config: %v", err)
	}
	var got struct {
		Environment []string `json:"environment"`
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("output %q: %v", out, err)
	}
	if !strings.Contains(strings.Join(got.Environment, "\n"), rule) {
		t.Fatalf("environment %q lacks our rule", got.Environment)
	}
}

// TestIntegrationProjectMCP checks that Claude Code lists the project
// .mcp.json server Apply wrote. Unapproved project servers are listed
// as pending and never contacted.
func TestIntegrationProjectMCP(t *testing.T) {
	t.Parallel()
	bin := claudeBin(t)
	cfg, work := realTempDir(t), realTempDir(t)
	p := settings.Profile{Project: &settings.ProjectScope{MCP: &settings.MCPConfig{Servers: map[string]settings.MCPServer{
		"gox-it-docs": {Type: settings.TransportHTTP, URL: "https://mcp.invalid/mcp"},
	}}}}
	b, err := p.Render(settings.Layout{ConfigDir: cfg, WorkDir: work})
	if err != nil {
		t.Fatal(err)
	}
	if err := settings.Apply(t.Context(), nil, cfg, b.Config); err != nil {
		t.Fatal(err)
	}
	if err := settings.Apply(t.Context(), nil, work, b.Project); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(work, ".mcp.json")); err != nil {
		t.Fatal(err)
	}
	cmd := b.Launch.Command(nil, bin, "mcp", "list")
	cmd.Dir = work
	out, err := cmd.CombinedOutput(t.Context())
	if err != nil {
		t.Fatalf("claude mcp list: %v\n%s", err, out)
	}
	if !strings.Contains(string(out), "gox-it-docs") {
		t.Fatalf("claude mcp list does not show the project server:\n%s", out)
	}
}
