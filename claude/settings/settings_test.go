package settings_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"slices"
	"testing"

	"github.com/aurimasniekis/go-x/claude/settings"
)

// fullSettings is a settings document that sets every typed key and
// unknown keys at every level.
const fullSettings = `{
  "model": "opus",
  "effortLevel": "high",
  "fallbackModel": ["sonnet", "haiku"],
  "outputStyle": "Explanatory",
  "env": {"FOO": "bar"},
  "permissions": {
    "allow": ["Bash(git status)", "mcp__github__*"],
    "ask": ["Bash(git push *)"],
    "deny": ["Read(//etc/**)", "Web*"],
    "additionalDirectories": ["/srv/shared"],
    "defaultMode": "acceptEdits",
    "disableBypassPermissionsMode": "disable",
    "denyInsteadOfPrompting": true,
    "blockReadsOutsideWorkingDirectories": false,
    "blockWritesOutsideWorkingDirectories": true,
    "disableAutoMode": "disable"
  },
  "hooks": {
    "PreToolUse": [{"matcher": "Bash", "hooks": [{"type": "command", "command": "check", "if": "Bash(rm *)", "timeout": 5, "futureHookKey": 1}]}],
    "Stop": [{"hooks": [{"type": "http", "url": "https://example.com/stop", "headers": {"A": "$T"}, "allowedEnvVars": ["T"]}]}]
  },
  "disableAllHooks": false,
  "statusLine": {"type": "command", "command": "status.sh", "padding": 0, "refreshInterval": 5},
  "subagentStatusLine": {"type": "command", "command": "sub.sh"},
  "apiKeyHelper": "print-key",
  "sandbox": {
    "enabled": true,
    "excludedCommands": ["docker"],
    "filesystem": {"allowWrite": ["/tmp/build"], "futureFs": 1},
    "network": {"allowedDomains": ["example.com"], "allowLocalBinding": true},
    "ripgrep": {"command": "rg"}
  },
  "autoMode": {"environment": ["$defaults", "Trusted repo"], "soft_deny": ["$defaults"], "classifyAllShell": true},
  "enableAllProjectMcpServers": false,
  "enabledMcpjsonServers": ["github"],
  "disabledMcpjsonServers": ["slack"],
  "autoMemoryEnabled": true,
  "autoMemoryDirectory": "/srv/memory",
  "skipDangerousModePermissionPrompt": true,
  "skipAutoPermissionPrompt": true,
  "tui": "default",
  "theme": "dark",
  "cleanupPeriodDays": 30,
  "enabledPlugins": {"formatter@market": true},
  "language": "english"
}`

func TestParseSettingsRoundTrip(t *testing.T) {
	t.Parallel()
	s, err := settings.ParseSettings([]byte(fullSettings))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if s.Permissions.DefaultMode != settings.ModeAcceptEdits || *s.StatusLine.Padding != 0 || s.Sandbox.Filesystem.AllowWrite[0] != "/tmp/build" {
		t.Fatalf("decoded %+v", s)
	}
	out, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	if !jsonEqual(t, out, []byte(fullSettings)) {
		t.Fatalf("round trip changed the document:\n%s", out)
	}
}

func TestParseSettingsErrors(t *testing.T) {
	t.Parallel()
	for _, in := range []string{
		``, `[]`, `null`, `{"model":1}`, `{"permissions":[]}`, `{"hooks":{"Stop":{}}}`,
		`{"statusLine":1}`, `{"sandbox":1}`, `{"sandbox":{"filesystem":1}}`, `{"sandbox":{"network":1}}`, `{"autoMode":1}`,
	} {
		if _, err := settings.ParseSettings([]byte(in)); !errors.Is(err, settings.ErrSyntax) {
			t.Errorf("ParseSettings(%q) = %v, want ErrSyntax", in, err)
		}
	}
}

func TestSettingsValidate(t *testing.T) {
	t.Parallel()
	cmd := func(c string) settings.Hook { return settings.Hook{Type: settings.HookCommand, Command: c} }
	tests := []struct {
		name     string
		s        settings.Settings
		wantPath string
		wantErr  error
	}{
		{name: "effort", s: settings.Settings{EffortLevel: "huge"}, wantPath: "effortLevel", wantErr: settings.ErrInvalid},
		{name: "fallback count", s: settings.Settings{FallbackModel: []string{"a", "b", "c", "d"}}, wantPath: "fallbackModel", wantErr: settings.ErrInvalid},
		{name: "fallback empty", s: settings.Settings{FallbackModel: []string{""}}, wantPath: "fallbackModel[0]", wantErr: settings.ErrInvalid},
		{name: "env name", s: settings.Settings{Env: map[string]string{"A=B": "x"}}, wantPath: `env["A=B"]`, wantErr: settings.ErrInvalid},
		{name: "env value", s: settings.Settings{Env: map[string]string{"A": "\x00"}}, wantPath: "env.A", wantErr: settings.ErrInvalid},
		{name: "env api key", s: settings.Settings{Env: map[string]string{"ANTHROPIC_API_KEY": "sk"}}, wantPath: "env.ANTHROPIC_API_KEY", wantErr: settings.ErrConflict},
		{name: "env oauth token", s: settings.Settings{Env: map[string]string{"CLAUDE_CODE_OAUTH_TOKEN": "t"}}, wantPath: "env.CLAUDE_CODE_OAUTH_TOKEN", wantErr: settings.ErrConflict},
		{name: "env auth token", s: settings.Settings{Env: map[string]string{"ANTHROPIC_AUTH_TOKEN": "t"}}, wantPath: "env.ANTHROPIC_AUTH_TOKEN", wantErr: settings.ErrConflict},
		{name: "env base url", s: settings.Settings{Env: map[string]string{"ANTHROPIC_BASE_URL": "https://x"}}, wantPath: "env.ANTHROPIC_BASE_URL", wantErr: settings.ErrConflict},
		{name: "rule syntax", s: settings.Settings{Permissions: &settings.Permissions{Deny: []settings.PermissionRule{"Bash(x"}}}, wantPath: "permissions.deny[0]", wantErr: settings.ErrRuleSyntax},
		{name: "mcp rule specifier", s: settings.Settings{Permissions: &settings.Permissions{Ask: []settings.PermissionRule{"mcp__a__b(x)"}}}, wantPath: "permissions.ask[0]", wantErr: settings.ErrRuleSyntax},
		{name: "allow glob", s: settings.Settings{Permissions: &settings.Permissions{Allow: []settings.PermissionRule{"Web*"}}}, wantPath: "permissions.allow[0]", wantErr: settings.ErrRuleSyntax},
		{name: "allow glob server", s: settings.Settings{Permissions: &settings.Permissions{Allow: []settings.PermissionRule{"mcp__*__x"}}}, wantPath: "permissions.allow[0]", wantErr: settings.ErrRuleSyntax},
		{name: "additional dir", s: settings.Settings{Permissions: &settings.Permissions{AdditionalDirectories: []string{""}}}, wantPath: "permissions.additionalDirectories[0]", wantErr: settings.ErrPath},
		{name: "mode", s: settings.Settings{Permissions: &settings.Permissions{DefaultMode: "yolo"}}, wantPath: "permissions.defaultMode", wantErr: settings.ErrInvalid},
		{name: "disable bypass", s: settings.Settings{Permissions: &settings.Permissions{DisableBypassPermissionsMode: "yes"}}, wantPath: "permissions.disableBypassPermissionsMode", wantErr: settings.ErrInvalid},
		{name: "permissions unknown key", s: settings.Settings{Permissions: &settings.Permissions{Extra: map[string]json.RawMessage{"nope": json.RawMessage(`1`)}}}, wantPath: "permissions.nope", wantErr: settings.ErrUnknownKey},
		{name: "permissions typed key in extra", s: settings.Settings{Permissions: &settings.Permissions{Extra: map[string]json.RawMessage{"allow": json.RawMessage(`[]`)}}}, wantPath: "permissions.allow", wantErr: settings.ErrConflict},
		{name: "unknown event", s: settings.Settings{Hooks: settings.Hooks{"Later": {{Hooks: []settings.Hook{cmd("x")}}}}}, wantPath: "hooks.Later", wantErr: settings.ErrUnknownHookEvent},
		{name: "ignored matcher", s: settings.Settings{Hooks: settings.Hooks{settings.HookStop: {{Matcher: "x", Hooks: []settings.Hook{cmd("x")}}}}}, wantPath: "hooks.Stop[0].matcher", wantErr: settings.ErrInvalid},
		{name: "empty group", s: settings.Settings{Hooks: settings.Hooks{settings.HookStop: {{}}}}, wantPath: "hooks.Stop[0].hooks", wantErr: settings.ErrInvalid},
		{name: "hook type missing", s: settings.Settings{Hooks: settings.Hooks{settings.HookStop: {{Hooks: []settings.Hook{{}}}}}}, wantPath: "hooks.Stop[0].hooks[0].type", wantErr: settings.ErrInvalid},
		{name: "hook type unknown", s: settings.Settings{Hooks: settings.Hooks{settings.HookStop: {{Hooks: []settings.Hook{{Type: "x"}}}}}}, wantPath: "hooks.Stop[0].hooks[0].type", wantErr: settings.ErrInvalid},
		{name: "command required", s: settings.Settings{Hooks: settings.Hooks{settings.HookStop: {{Hooks: []settings.Hook{{Type: settings.HookCommand}}}}}}, wantPath: "hooks.Stop[0].hooks[0].command", wantErr: settings.ErrInvalid},
		{name: "url required", s: settings.Settings{Hooks: settings.Hooks{settings.HookStop: {{Hooks: []settings.Hook{{Type: settings.HookHTTP}}}}}}, wantPath: "hooks.Stop[0].hooks[0].url", wantErr: settings.ErrInvalid},
		{name: "server required", s: settings.Settings{Hooks: settings.Hooks{settings.HookStop: {{Hooks: []settings.Hook{{Type: settings.HookMCPTool, Tool: "t"}}}}}}, wantPath: "hooks.Stop[0].hooks[0].server", wantErr: settings.ErrInvalid},
		{name: "prompt required", s: settings.Settings{Hooks: settings.Hooks{settings.HookStop: {{Hooks: []settings.Hook{{Type: settings.HookAgent}}}}}}, wantPath: "hooks.Stop[0].hooks[0].prompt", wantErr: settings.ErrInvalid},
		{name: "foreign field", s: settings.Settings{Hooks: settings.Hooks{settings.HookStop: {{Hooks: []settings.Hook{{Type: settings.HookCommand, Command: "x", URL: "u"}}}}}}, wantPath: "hooks.Stop[0].hooks[0].url", wantErr: settings.ErrConflict},
		{name: "if on non-tool event", s: settings.Settings{Hooks: settings.Hooks{settings.HookStop: {{Hooks: []settings.Hook{{Type: settings.HookCommand, Command: "x", If: "Bash"}}}}}}, wantPath: "hooks.Stop[0].hooks[0].if", wantErr: settings.ErrInvalid},
		{name: "if syntax", s: settings.Settings{Hooks: settings.Hooks{settings.HookPreToolUse: {{Hooks: []settings.Hook{{Type: settings.HookCommand, Command: "x", If: "Bash("}}}}}}, wantPath: "hooks.PreToolUse[0].hooks[0].if", wantErr: settings.ErrRuleSyntax},
		{name: "timeout", s: settings.Settings{Hooks: settings.Hooks{settings.HookStop: {{Hooks: []settings.Hook{{Type: settings.HookCommand, Command: "x", Timeout: -1}}}}}}, wantPath: "hooks.Stop[0].hooks[0].timeout", wantErr: settings.ErrInvalid},
		{name: "onFailure", s: settings.Settings{Hooks: settings.Hooks{settings.HookStop: {{Hooks: []settings.Hook{{Type: settings.HookCommand, Command: "x", OnFailure: "retry"}}}}}}, wantPath: "hooks.Stop[0].hooks[0].onFailure", wantErr: settings.ErrInvalid},
		{name: "shell", s: settings.Settings{Hooks: settings.Hooks{settings.HookStop: {{Hooks: []settings.Hook{{Type: settings.HookCommand, Command: "x", Shell: "zsh"}}}}}}, wantPath: "hooks.Stop[0].hooks[0].shell", wantErr: settings.ErrInvalid},
		{name: "input", s: settings.Settings{Hooks: settings.Hooks{settings.HookStop: {{Hooks: []settings.Hook{{Type: settings.HookMCPTool, Server: "s", Tool: "t", Input: json.RawMessage(`[1]`)}}}}}}, wantPath: "hooks.Stop[0].hooks[0].input", wantErr: settings.ErrInvalid},
		{name: "status type", s: settings.Settings{StatusLine: &settings.StatusLine{Type: "static", Command: "x"}}, wantPath: "statusLine.type", wantErr: settings.ErrInvalid},
		{name: "status command", s: settings.Settings{SubagentStatusLine: &settings.StatusLine{}}, wantPath: "subagentStatusLine.command", wantErr: settings.ErrInvalid},
		{name: "status padding", s: settings.Settings{StatusLine: &settings.StatusLine{Command: "x", Padding: new(-1)}}, wantPath: "statusLine.padding", wantErr: settings.ErrInvalid},
		{name: "status refresh", s: settings.Settings{StatusLine: &settings.StatusLine{Command: "x", RefreshInterval: -1}}, wantPath: "statusLine.refreshInterval", wantErr: settings.ErrInvalid},
		{name: "sandbox extra conflict", s: settings.Settings{Sandbox: &settings.Sandbox{Extra: map[string]json.RawMessage{"enabled": json.RawMessage(`true`)}}}, wantPath: "sandbox.enabled", wantErr: settings.ErrConflict},
		{name: "sandbox fs conflict", s: settings.Settings{Sandbox: &settings.Sandbox{Filesystem: &settings.SandboxFilesystem{Extra: map[string]json.RawMessage{"allowWrite": json.RawMessage(`[]`)}}}}, wantPath: "sandbox.filesystem.allowWrite", wantErr: settings.ErrConflict},
		{name: "sandbox net conflict", s: settings.Settings{Sandbox: &settings.Sandbox{Network: &settings.SandboxNetwork{Extra: map[string]json.RawMessage{"allowedDomains": json.RawMessage(`[]`)}}}}, wantPath: "sandbox.network.allowedDomains", wantErr: settings.ErrConflict},
		{name: "auto mode empty", s: settings.Settings{AutoMode: &settings.AutoMode{SoftDeny: []string{"$defaults", ""}}}, wantPath: "autoMode.soft_deny[1]", wantErr: settings.ErrInvalid},
		{name: "mcp list name", s: settings.Settings{EnabledMCPJSONServers: []string{"a b"}}, wantPath: "enabledMcpjsonServers[0]", wantErr: settings.ErrInvalid},
		{name: "mcp list duplicate", s: settings.Settings{DisabledMCPJSONServers: []string{"a", "a"}}, wantPath: "disabledMcpjsonServers[1]", wantErr: settings.ErrConflict},
		{name: "tui", s: settings.Settings{TUI: "classic"}, wantPath: "tui", wantErr: settings.ErrInvalid},
		{name: "theme", s: settings.Settings{Theme: "custom:"}, wantPath: "theme", wantErr: settings.ErrInvalid},
		{name: "cleanup", s: settings.Settings{CleanupPeriodDays: new(-1)}, wantPath: "cleanupPeriodDays", wantErr: settings.ErrInvalid},
		{name: "unknown key", s: settings.Settings{Extra: map[string]json.RawMessage{"mdl": json.RawMessage(`"x"`)}}, wantPath: "mdl", wantErr: settings.ErrUnknownKey},
		{name: "typed key in extra", s: settings.Settings{Extra: map[string]json.RawMessage{"model": json.RawMessage(`"x"`)}}, wantPath: "model", wantErr: settings.ErrConflict},
		{name: "invalid extra JSON", s: settings.Settings{Extra: map[string]json.RawMessage{"language": json.RawMessage(`{`)}}, wantPath: "language", wantErr: settings.ErrSyntax},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := tt.s.Validate()
			ps := settings.Problems(err)
			if len(ps) != 1 {
				t.Fatalf("Validate() = %v, want exactly one problem", err)
			}
			if ps[0].Path != tt.wantPath || !errors.Is(ps[0], tt.wantErr) || !errors.Is(err, settings.ErrInvalid) {
				t.Fatalf("problem = %q (%v), want path %q wrapping %v", ps[0].Path, ps[0], tt.wantPath, tt.wantErr)
			}
		})
	}
}

func TestSettingsValidateValid(t *testing.T) {
	t.Parallel()
	var nilSettings *settings.Settings
	if err := nilSettings.Validate(); err != nil {
		t.Fatalf("nil Validate = %v", err)
	}
	s := settings.Settings{
		Theme: "custom:mine",
		Hooks: settings.Hooks{
			settings.HookPreToolUse: {{Matcher: "Bash", Hooks: []settings.Hook{{Type: settings.HookCommand, Command: "x", If: "Bash(rm *)", OnFailure: "block", Shell: "bash"}}}},
			settings.HookStop:       {{Matcher: "*", Hooks: []settings.Hook{{Type: settings.HookPrompt, Prompt: "ok?", Model: "haiku"}}}},
			settings.HookPostToolUse: {{Hooks: []settings.Hook{
				{Type: settings.HookMCPTool, Server: "s", Tool: "t", Input: json.RawMessage(`{"a":1}`), OnFailure: "continue"},
			}}},
		},
	}
	if err := s.Validate(); err != nil {
		t.Fatalf("Validate = %v", err)
	}
}

func TestProblemsFilter(t *testing.T) {
	t.Parallel()
	s := settings.Settings{
		Extra: map[string]json.RawMessage{"newKey": json.RawMessage(`1`)},
		Hooks: settings.Hooks{"NewEvent": {{Hooks: []settings.Hook{{Type: settings.HookCommand, Command: "x"}}}}},
		TUI:   "bad",
	}
	var kept []string
	for _, p := range settings.Problems(s.Validate()) {
		if errors.Is(p, settings.ErrUnknownKey) || errors.Is(p, settings.ErrUnknownHookEvent) {
			continue
		}
		kept = append(kept, p.Path)
	}
	if !slices.Equal(kept, []string{"tui"}) {
		t.Fatalf("kept %v, want [tui]", kept)
	}
}

func TestMergeSettings(t *testing.T) {
	t.Parallel()
	base := &settings.Settings{
		Model:         "sonnet",
		FallbackModel: []string{"a", "b"},
		Env:           map[string]string{"A": "1", "B": "1"},
		Permissions:   &settings.Permissions{Allow: []settings.PermissionRule{"Read"}, DefaultMode: settings.ModePlan},
		Hooks:         settings.Hooks{settings.HookStop: {{Hooks: []settings.Hook{{Type: settings.HookCommand, Command: "one"}}}}},
		StatusLine:    &settings.StatusLine{Command: "old", Padding: new(1)},
		Sandbox: &settings.Sandbox{
			ExcludedCommands: []string{"docker"},
			Filesystem:       &settings.SandboxFilesystem{AllowWrite: []string{"/a"}},
			Network:          &settings.SandboxNetwork{AllowedDomains: []string{"a.com"}},
		},
		AutoMode: &settings.AutoMode{SoftDeny: []string{settings.AutoModeDefaults}},
		Extra:    map[string]json.RawMessage{"enabledPlugins": json.RawMessage(`{"a@m":true}`)},
	}
	overlay := &settings.Settings{
		Model:         "opus",
		FallbackModel: []string{"c"},
		Env:           map[string]string{"B": "2"},
		Permissions:   &settings.Permissions{Allow: []settings.PermissionRule{"Read", "Grep"}, DenyInsteadOfPrompting: new(true)},
		Hooks: settings.Hooks{settings.HookStop: {
			{Hooks: []settings.Hook{{Type: settings.HookCommand, Command: "one"}, {Type: settings.HookCommand, Command: "two"}}},
			{Matcher: "x", Hooks: []settings.Hook{{Type: settings.HookCommand, Command: "three"}}, Extra: map[string]json.RawMessage{"k": json.RawMessage(`1`)}},
		}},
		StatusLine: &settings.StatusLine{Command: "new"},
		Sandbox: &settings.Sandbox{
			Enabled:          new(true),
			ExcludedCommands: []string{"docker", "podman"},
			Filesystem:       &settings.SandboxFilesystem{AllowWrite: []string{"/b"}},
			Network:          &settings.SandboxNetwork{AllowedDomains: []string{"b.com"}, AllowLocalBinding: new(false)},
		},
		AutoMode: &settings.AutoMode{SoftDeny: []string{settings.AutoModeDefaults, "no deploys"}, ClassifyAllShell: new(true)},
		Extra:    map[string]json.RawMessage{"enabledPlugins": json.RawMessage(`{"b@m":true}`)},
	}
	before, _ := json.Marshal(base)
	got := settings.MergeSettings(base, nil, overlay)
	after, _ := json.Marshal(base)
	if !bytes.Equal(before, after) {
		t.Fatal("MergeSettings modified base")
	}
	want := `{
  "model": "opus",
  "fallbackModel": ["c"],
  "env": {"A": "1", "B": "2"},
  "permissions": {"allow": ["Read", "Grep"], "defaultMode": "plan", "denyInsteadOfPrompting": true},
  "hooks": {"Stop": [
    {"hooks": [{"type": "command", "command": "one"}, {"type": "command", "command": "two"}]},
    {"matcher": "x", "k": 1, "hooks": [{"type": "command", "command": "three"}]}
  ]},
  "statusLine": {"type": "command", "command": "new"},
  "sandbox": {"enabled": true, "excludedCommands": ["docker", "podman"],
    "filesystem": {"allowWrite": ["/a", "/b"]},
    "network": {"allowedDomains": ["a.com", "b.com"], "allowLocalBinding": false}},
  "autoMode": {"soft_deny": ["$defaults", "no deploys"], "classifyAllShell": true},
  "enabledPlugins": {"a@m": true, "b@m": true}
}`
	out, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if !jsonEqual(t, out, []byte(want)) {
		t.Fatalf("MergeSettings =\n%s", out)
	}
	got.Permissions.Allow[0] = "changed"
	got.Hooks[settings.HookStop][0].Hooks[0].Command = "changed"
	*got.Sandbox.Network.AllowLocalBinding = true
	if overlay.Permissions.Allow[0] != "Read" || overlay.Hooks[settings.HookStop][0].Hooks[0].Command != "one" || *overlay.Sandbox.Network.AllowLocalBinding {
		t.Fatal("result shares memory with the overlay")
	}
}

func TestClone(t *testing.T) {
	t.Parallel()
	var nilSettings *settings.Settings
	if nilSettings.Clone() != nil {
		t.Fatal("nil Clone != nil")
	}
	s, err := settings.ParseSettings([]byte(fullSettings))
	if err != nil {
		t.Fatal(err)
	}
	c := s.Clone()
	if !reflect.DeepEqual(s, c) {
		t.Fatalf("Clone differs:\n%+v\n%+v", s, c)
	}
	c.Env["FOO"] = "changed"
	*c.StatusLine.Padding = 9
	c.Extra["language"][1] = 'X'
	if s.Env["FOO"] != "bar" || *s.StatusLine.Padding != 0 || string(s.Extra["language"]) != `"english"` {
		t.Fatal("Clone shares memory")
	}
}

// TestSchemaSnapshot checks the typed keys and hook events against a
// snapshot of Claude Code's settings schema and settings reference.
// Refresh testdata/schema/claude-code-settings-keys.json when Claude Code
// adds keys; the test then names what this package lacks.
func TestSchemaSnapshot(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("testdata/schema/claude-code-settings-keys.json")
	if err != nil {
		t.Fatal(err)
	}
	var snap struct {
		SchemaSettings    []string `json:"schemaSettings"`
		DocsSettings      []string `json:"docsSettings"`
		SchemaPermissions []string `json:"schemaPermissions"`
		SchemaHookEvents  []string `json:"schemaHookEvents"`
	}
	if err := json.Unmarshal(data, &snap); err != nil {
		t.Fatal(err)
	}
	known := append(slices.Clone(snap.SchemaSettings), snap.DocsSettings...)
	typed := jsonKeys(t, settings.Settings{})
	for _, k := range typed {
		if !slices.Contains(known, k) {
			t.Errorf("typed settings key %q is in neither the schema nor the docs", k)
		}
	}
	for _, k := range known {
		s := settings.Settings{Extra: map[string]json.RawMessage{k: json.RawMessage(`null`)}}
		for _, p := range settings.Problems(s.Validate()) {
			if errors.Is(p, settings.ErrUnknownKey) {
				t.Errorf("documented key %q is reported unknown", k)
			}
		}
	}
	docPermissions := []string{"denyInsteadOfPrompting", "blockReadsOutsideWorkingDirectories"}
	for _, k := range jsonKeys(t, settings.Permissions{}) {
		if !slices.Contains(snap.SchemaPermissions, k) && !slices.Contains(docPermissions, k) {
			t.Errorf("typed permissions key %q is not documented", k)
		}
	}
	events := settings.KnownHookEvents()
	for _, e := range snap.SchemaHookEvents {
		if !slices.Contains(events, settings.HookEvent(e)) {
			t.Errorf("schema hook event %q is missing from KnownHookEvents", e)
		}
	}
}

// jsonKeys returns the JSON names of v's tagged fields.
func jsonKeys(t *testing.T, v any) []string {
	t.Helper()
	var keys []string
	rt := reflect.TypeOf(v)
	for f := range rt.Fields() {
		name := f.Tag.Get("json")
		for i, c := range name {
			if c == ',' {
				name = name[:i]
				break
			}
		}
		if name != "" && name != "-" {
			keys = append(keys, name)
		}
	}
	return keys
}

// jsonEqual reports whether a and b are the same JSON value.
func jsonEqual(t *testing.T, a, b []byte) bool {
	t.Helper()
	var va, vb any
	if err := json.Unmarshal(a, &va); err != nil {
		t.Fatalf("invalid JSON %s: %v", a, err)
	}
	if err := json.Unmarshal(b, &vb); err != nil {
		t.Fatalf("invalid JSON %s: %v", b, err)
	}
	return reflect.DeepEqual(va, vb)
}

// FuzzParseSettings checks that ParseSettings never panics and that
// parse, marshal, parse reaches a fixpoint.
func FuzzParseSettings(f *testing.F) {
	f.Add(fullSettings)
	f.Add(`{}`)
	f.Add(`{"hooks":{"X":[{"hooks":[{"type":"command"}]}]},"permissions":{"allow":[]}}`)
	f.Add(`{"statusLine":{"command":"x"},"Model":"y"}`)
	f.Fuzz(func(t *testing.T, in string) {
		s, err := settings.ParseSettings([]byte(in))
		if err != nil {
			return
		}
		_ = s.Validate()
		once, err := json.Marshal(s)
		if err != nil {
			t.Fatalf("Marshal: %v", err)
		}
		s2, err := settings.ParseSettings(once)
		if err != nil {
			t.Fatalf("reparse %s: %v", once, err)
		}
		twice, err := json.Marshal(s2)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(once, twice) {
			t.Fatalf("not a fixpoint:\n%s\n%s", once, twice)
		}
	})
}

// FuzzMerge checks that merging a document with itself changes nothing
// once it has been merged once: lists and maps are idempotent.
func FuzzMerge(f *testing.F) {
	f.Add(fullSettings)
	f.Add(`{"permissions":{"allow":["A","A"]},"env":{"X":"1"}}`)
	f.Fuzz(func(t *testing.T, in string) {
		s, err := settings.ParseSettings([]byte(in))
		if err != nil {
			return
		}
		once := settings.MergeSettings(s)
		twice := settings.MergeSettings(once, once)
		a, errA := json.Marshal(once)
		b, errB := json.Marshal(twice)
		if errA != nil || errB != nil {
			return
		}
		if !jsonEqual(t, a, b) {
			t.Fatalf("merge with self changed the document:\n%s\n%s", a, b)
		}
	})
}
