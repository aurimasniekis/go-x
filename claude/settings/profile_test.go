package settings_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/aurimasniekis/go-x/claude/settings"
)

var update = flag.Bool("update", false, "rewrite the golden files in testdata/golden")

// goldenCases are the profiles TestRenderGolden renders.
func goldenCases() []struct {
	name   string
	layout settings.Layout
	opts   []settings.RenderOption
	p      settings.Profile
} {
	layout := settings.Layout{ConfigDir: "/srv/run/claude", WorkDir: "/srv/work"}
	mcp := settings.MCPConfig{Servers: map[string]settings.MCPServer{
		"bridge": {Type: settings.TransportStdio, Command: "/usr/local/bin/bridge", Args: []string{"serve"}, Env: map[string]string{"TOKEN": "${BRIDGE_TOKEN}"}}, //nolint:gosec // a placeholder variable reference, not a credential
	}}

	// The shape of a -p run that loads no settings files or other MCP
	// servers (rust-wisp's "mind"); plugins need a fresh ConfigDir too.
	headless := settings.Profile{
		Session:             &settings.Settings{DisableAllHooks: new(true), Permissions: &settings.Permissions{DefaultMode: settings.ModeDontAsk}},
		NoFileSettings:      true,
		MCP:                 mcp,
		StrictMCP:           true,
		SystemPrompt:        "You are the mind.\n",
		ReplaceSystemPrompt: true,
		Auth:                settings.Auth{APIKey: "sk-test"},
		SecretEnv:           settings.Secrets{"BRIDGE_TOKEN": "bridge-test"},
	}

	// The shape of an interactive run in a terminal (spaceman's herdr
	// runs): settings in the user file, hooks, a status line, trust.
	hooks := settings.Hooks{}
	hooks.Add(settings.HookStopFailure, "", settings.Hook{Type: settings.HookCommand, Command: "/usr/local/bin/agent report-failure"})
	hooks.Add(settings.HookPermissionRequest, "*", settings.Hook{Type: settings.HookCommand, Command: "/usr/local/bin/agent deny " + settings.ShellQuote("no one is watching")})
	interactive := settings.MergeProfiles(
		settings.Unattended([]string{"/srv/work", "/srv/memory"}, settings.InUserSettings()),
		settings.Profile{
			User: settings.Scope{
				Settings: &settings.Settings{
					Model:      "opus",
					Hooks:      hooks,
					StatusLine: &settings.StatusLine{Command: "/usr/local/bin/agent status-line", RefreshInterval: 5},
					Permissions: &settings.Permissions{
						Deny: []settings.PermissionRule{"AskUserQuestion", "EnterPlanMode"},
					},
					AutoMemoryDirectory: "/srv/memory",
				},
				ClaudeMD: "# Run rules\n\nStay in /srv/work.\n",
				Skills: []settings.Skill{{
					Name: "report", Description: "Report progress", Body: "Run report.sh.",
					Files: map[string]settings.File{"report.sh": {Data: []byte("#!/bin/sh\necho ok\n"), Mode: 0o755}},
				}},
				Agents: []settings.Agent{{Name: "reviewer", Description: "Reviews diffs", Tools: []string{"Read", "Grep"}, Prompt: "Review."}},
			},
			MCP:          mcp,
			StrictMCP:    true,
			AddDirs:      []string{"/srv/memory"},
			SystemPrompt: "Work on the task.",
			Auth:         settings.Auth{OAuthToken: "oauth-test"},
			Env:          map[string]string{"LANG": "C.UTF-8"},
		},
	)

	project := settings.Profile{
		Project: &settings.ProjectScope{
			Settings:      &settings.Settings{Permissions: &settings.Permissions{Allow: []settings.PermissionRule{"Bash(go test *)"}}},
			ClaudeMD:      "Project notes.",
			Rules:         []settings.RuleFile{{Name: "go", Paths: []string{"**/*.go"}, Body: "Use gofumpt."}},
			Commands:      []settings.Command{{Name: "check", Description: "Run checks", Body: "make check"}},
			Files:         map[string]settings.File{"hooks/lint.sh": {Data: []byte("#!/bin/sh\n"), Mode: 0o755}},
			LocalSettings: &settings.Settings{Model: "sonnet"},
			MCP:           &settings.MCPConfig{Servers: map[string]settings.MCPServer{"docs": {Type: settings.TransportHTTP, URL: "https://docs.example/mcp"}}},
		},
		User:           settings.Scope{OutputStyles: []settings.OutputStyle{{Name: "terse", Description: "Short", Body: "Be brief."}}},
		SettingSources: []settings.SettingSource{settings.SourceProject, settings.SourceLocal},
		PluginDirs:     []string{"/opt/plugins/fmt"},
	}

	return []struct {
		name   string
		layout settings.Layout
		opts   []settings.RenderOption
		p      settings.Profile
	}{
		{name: "zero", layout: settings.Layout{ConfigDir: "/srv/run/claude"}},
		{name: "headless", layout: layout, p: headless},
		{name: "interactive", layout: layout, p: interactive},
		{name: "project", layout: layout, p: project},
		{name: "inline", layout: layout, opts: []settings.RenderOption{settings.WithInlineFlags()}, p: headless},
	}
}

// TestRenderGolden renders each case and compares the trees and launch
// parameters with testdata/golden/<case>. Run with -update to rewrite.
func TestRenderGolden(t *testing.T) {
	t.Parallel()
	for _, tc := range goldenCases() {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b, err := tc.p.Render(tc.layout, tc.opts...)
			if err != nil {
				t.Fatal(err)
			}
			dir := filepath.Join("testdata", "golden", tc.name)
			got := map[string][]byte{"launch.json": launchJSON(t, b)}
			for prefix, tree := range map[string]*settings.Tree{"config/": b.Config, "project/": b.Project} {
				for p, f := range tree.All() {
					got[prefix+p] = f.Data
				}
			}
			if *update {
				if err := os.RemoveAll(dir); err != nil {
					t.Fatal(err)
				}
				for p, data := range got {
					full := filepath.Join(dir, filepath.FromSlash(p))
					if err := os.MkdirAll(filepath.Dir(full), 0o750); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(full, data, 0o600); err != nil {
						t.Fatal(err)
					}
				}
				return
			}
			want := map[string][]byte{}
			golden := os.DirFS(dir)
			err = fs.WalkDir(golden, ".", func(p string, d fs.DirEntry, err error) error {
				if err != nil || d.IsDir() {
					return err
				}
				data, err := fs.ReadFile(golden, p)
				want[p] = data
				return err
			})
			if err != nil {
				t.Fatalf("read golden files (run with -update to create them): %v", err)
			}
			for _, p := range sortedNames(got, want) {
				if !bytes.Equal(got[p], want[p]) {
					t.Errorf("%s differs (run with -update to accept):\n got: %q\nwant: %q", p, got[p], want[p])
				}
			}
		})
	}
}

// launchJSON describes b's launch parameters and file metadata, with
// secret values redacted.
func launchJSON(t *testing.T, b *settings.Bundle) []byte {
	t.Helper()
	secrets := map[string]string{}
	for k := range b.Launch.SecretEnv {
		secrets[k] = "<redacted>"
	}
	files := map[string]string{}
	for prefix, tree := range map[string]*settings.Tree{"config/": b.Config, "project/": b.Project} {
		for p, f := range tree.All() {
			files[prefix+p] = f.Mode.String() + " " + f.Apply.String()
		}
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false) // "<redacted>", not "\u003credacted\u003e"
	enc.SetIndent("", "  ")
	err := enc.Encode(map[string]any{
		"args": b.Launch.Args, "env": b.Launch.Env, "secretEnv": secrets, "unset": b.Launch.Unset, "files": files,
	})
	if err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// sortedNames returns the keys of both maps, sorted and unique.
func sortedNames(a, b map[string][]byte) []string {
	var names []string
	for k := range a {
		names = append(names, k)
	}
	for k := range b {
		if _, ok := a[k]; !ok {
			names = append(names, k)
		}
	}
	slices.Sort(names)
	return names
}

func TestRenderSecretsStayOutOfFilesAndArgs(t *testing.T) {
	t.Parallel()
	for _, tc := range goldenCases() {
		b, err := tc.p.Render(tc.layout, tc.opts...)
		if err != nil {
			t.Fatal(err)
		}
		for _, secret := range []string{"sk-test", "oauth-test", "bridge-test"} {
			for _, a := range b.Launch.Args {
				if strings.Contains(a, secret) {
					t.Errorf("%s: secret in args", tc.name)
				}
			}
			for _, tree := range []*settings.Tree{b.Config, b.Project} {
				for p, f := range tree.All() {
					if bytes.Contains(f.Data, []byte(secret)) {
						t.Errorf("%s: secret in %s", tc.name, p)
					}
				}
			}
			for _, v := range b.Launch.Env {
				if strings.Contains(v, secret) {
					t.Errorf("%s: secret in Env", tc.name)
				}
			}
		}
	}
}

func TestRenderErrors(t *testing.T) {
	t.Parallel()
	good := settings.Layout{ConfigDir: "/cfg", WorkDir: "/work"}
	tests := []struct {
		name     string
		p        settings.Profile
		layout   settings.Layout
		wantErr  error
		wantPath string
	}{
		{name: "relative config dir", layout: settings.Layout{ConfigDir: "cfg"}, wantErr: settings.ErrLayout},
		{name: "unclean config dir", layout: settings.Layout{ConfigDir: "/cfg/"}, wantErr: settings.ErrLayout},
		{name: "relative work dir", layout: settings.Layout{ConfigDir: "/cfg", WorkDir: "work"}, wantErr: settings.ErrLayout},
		{name: "project without work dir", p: settings.Profile{Project: &settings.ProjectScope{}}, layout: settings.Layout{ConfigDir: "/cfg"}, wantErr: settings.ErrLayout},
		{name: "user settings", p: settings.Profile{User: settings.Scope{Settings: &settings.Settings{TUI: "x"}}}, wantErr: settings.ErrInvalid, wantPath: "user.settings.tui"},
		{name: "session settings", p: settings.Profile{Session: &settings.Settings{EffortLevel: "x"}}, wantErr: settings.ErrInvalid, wantPath: "session.effortLevel"},
		{name: "project settings", p: settings.Profile{Project: &settings.ProjectScope{Settings: &settings.Settings{TUI: "x"}}}, wantErr: settings.ErrInvalid, wantPath: "project.settings.tui"},
		{name: "local settings", p: settings.Profile{Project: &settings.ProjectScope{LocalSettings: &settings.Settings{TUI: "x"}}}, wantErr: settings.ErrInvalid, wantPath: "project.localSettings.tui"},
		{name: "project mcp", p: settings.Profile{Project: &settings.ProjectScope{MCP: &settings.MCPConfig{Servers: map[string]settings.MCPServer{"s": {}}}}}, wantErr: settings.ErrInvalid, wantPath: "project.mcp.mcpServers.s.command"},
		{name: "mcp", p: settings.Profile{MCP: settings.MCPConfig{Servers: map[string]settings.MCPServer{"s": {}}}}, wantErr: settings.ErrInvalid, wantPath: "mcp.mcpServers.s.command"},
		{name: "agent", p: settings.Profile{User: settings.Scope{Agents: []settings.Agent{{Name: "a"}}}}, wantErr: settings.ErrInvalid, wantPath: "user.agents[0].description"},
		{name: "duplicate agent", p: settings.Profile{User: settings.Scope{Agents: []settings.Agent{{Name: "a", Description: "d"}, {Name: "a", Description: "d"}}}}, wantErr: settings.ErrConflict, wantPath: "user.agents[1].name"},
		{name: "duplicate rule", p: settings.Profile{User: settings.Scope{Rules: []settings.RuleFile{{Name: "r"}, {Name: "r"}}}}, wantErr: settings.ErrConflict, wantPath: "user.rules[1].name"},
		{name: "duplicate command", p: settings.Profile{User: settings.Scope{Commands: []settings.Command{{Name: "c"}, {Name: "c"}}}}, wantErr: settings.ErrConflict, wantPath: "user.commands[1].name"},
		{name: "duplicate skill", p: settings.Profile{User: settings.Scope{Skills: []settings.Skill{{Name: "s"}, {Name: "s"}}}}, wantErr: settings.ErrConflict, wantPath: "user.skills[1].name"},
		{name: "duplicate style", p: settings.Profile{User: settings.Scope{OutputStyles: []settings.OutputStyle{{Name: "o"}, {Name: "o"}}}}, wantErr: settings.ErrConflict, wantPath: "user.outputStyles[1].name"},
		{name: "file path", p: settings.Profile{User: settings.Scope{Files: map[string]settings.File{"../x": {}}}}, wantErr: settings.ErrPath, wantPath: `user.files["../x"]`},
		{name: "file collides", p: settings.Profile{User: settings.Scope{ClaudeMD: "x", Files: map[string]settings.File{"CLAUDE.md": {}}}}, wantErr: settings.ErrConflict, wantPath: `user.files["CLAUDE.md"]`},
		{name: "file under launch", p: settings.Profile{SystemPrompt: "x", User: settings.Scope{Files: map[string]settings.File{"launch/system-prompt.md": {}}}}, wantErr: settings.ErrConflict, wantPath: `user.files["launch/system-prompt.md"]`},
		{name: "setting source", p: settings.Profile{SettingSources: []settings.SettingSource{"managed"}}, wantErr: settings.ErrInvalid, wantPath: "settingSources[0]"},
		{name: "duplicate setting source", p: settings.Profile{SettingSources: []settings.SettingSource{"user", "user"}}, wantErr: settings.ErrConflict, wantPath: "settingSources[1]"},
		{name: "no file settings and sources", p: settings.Profile{NoFileSettings: true, SettingSources: []settings.SettingSource{}}, wantErr: settings.ErrConflict, wantPath: "settingSources"},
		{name: "replace without prompt", p: settings.Profile{ReplaceSystemPrompt: true}, wantErr: settings.ErrInvalid, wantPath: "systemPrompt"},
		{name: "add dir", p: settings.Profile{AddDirs: []string{"rel"}}, wantErr: settings.ErrPath, wantPath: "addDirs[0]"},
		{name: "plugin dir", p: settings.Profile{PluginDirs: []string{"/a/../b"}}, wantErr: settings.ErrPath, wantPath: "pluginDirs[0]"},
		{name: "trusted path", p: settings.Profile{State: settings.UnattendedState("rel")}, wantErr: settings.ErrPath, wantPath: "state.projects.rel"},
		{name: "two credentials", p: settings.Profile{Auth: settings.Auth{APIKey: "a", OAuthToken: "b"}}, wantErr: settings.ErrAuth, wantPath: "auth"},
		{name: "credential NUL", p: settings.Profile{Auth: settings.Auth{APIKey: "a\x00"}}, wantErr: settings.ErrInvalid, wantPath: "auth.APIKey"},
		{name: "env config dir", p: settings.Profile{Env: map[string]string{"CLAUDE_CONFIG_DIR": "/x"}}, wantErr: settings.ErrConflict, wantPath: "env.CLAUDE_CONFIG_DIR"},
		{name: "env credential", p: settings.Profile{Env: map[string]string{"ANTHROPIC_API_KEY": "x"}}, wantErr: settings.ErrConflict, wantPath: "env.ANTHROPIC_API_KEY"},
		{name: "env name", p: settings.Profile{Env: map[string]string{"": "x"}}, wantErr: settings.ErrInvalid, wantPath: `env[""]`},
		{name: "project deny instead of prompting", p: settings.Profile{Project: &settings.ProjectScope{Settings: &settings.Settings{Permissions: &settings.Permissions{DenyInsteadOfPrompting: new(true)}}}}, wantErr: settings.ErrInvalid, wantPath: "project.settings.permissions.denyInsteadOfPrompting"},
		{name: "local deny instead of prompting", p: settings.Profile{Project: &settings.ProjectScope{LocalSettings: &settings.Settings{Permissions: &settings.Permissions{DenyInsteadOfPrompting: new(false)}}}}, wantErr: settings.ErrInvalid, wantPath: "project.localSettings.permissions.denyInsteadOfPrompting"},
		{name: "project auto mode", p: settings.Profile{Project: &settings.ProjectScope{Settings: &settings.Settings{AutoMode: &settings.AutoMode{Allow: []string{"x"}}}}}, wantErr: settings.ErrInvalid, wantPath: "project.settings.autoMode"},
		{name: "local auto mode", p: settings.Profile{Project: &settings.ProjectScope{LocalSettings: &settings.Settings{AutoMode: &settings.AutoMode{}}}}, wantErr: settings.ErrInvalid, wantPath: "project.localSettings.autoMode"},
		{name: "project mode auto", p: settings.Profile{Project: &settings.ProjectScope{Settings: &settings.Settings{Permissions: &settings.Permissions{DefaultMode: settings.ModeAuto}}}}, wantErr: settings.ErrInvalid, wantPath: "project.settings.permissions.defaultMode"},
		{name: "local mode bypass", p: settings.Profile{Project: &settings.ProjectScope{LocalSettings: &settings.Settings{Permissions: &settings.Permissions{DefaultMode: settings.ModeBypassPermissions}}}}, wantErr: settings.ErrInvalid, wantPath: "project.localSettings.permissions.defaultMode"},
		{name: "project skip dangerous prompt", p: settings.Profile{Project: &settings.ProjectScope{Settings: &settings.Settings{SkipDangerousModePermissionPrompt: new(true)}}}, wantErr: settings.ErrInvalid, wantPath: "project.settings.skipDangerousModePermissionPrompt"},
		{name: "settings env credential", p: settings.Profile{Session: &settings.Settings{Env: map[string]string{"ANTHROPIC_API_KEY": "x"}}}, wantErr: settings.ErrConflict, wantPath: "session.env.ANTHROPIC_API_KEY"},
		{name: "secret env credential", p: settings.Profile{SecretEnv: settings.Secrets{"CLAUDE_CODE_OAUTH_TOKEN": "x"}}, wantErr: settings.ErrConflict, wantPath: "secretEnv.CLAUDE_CODE_OAUTH_TOKEN"},
		{name: "secret env config dir", p: settings.Profile{SecretEnv: settings.Secrets{"CLAUDE_CONFIG_DIR": "/x"}}, wantErr: settings.ErrConflict, wantPath: "secretEnv.CLAUDE_CONFIG_DIR"},
		{name: "secret env in env", p: settings.Profile{Env: map[string]string{"TOKEN": "a"}, SecretEnv: settings.Secrets{"TOKEN": "b"}}, wantErr: settings.ErrConflict, wantPath: "secretEnv.TOKEN"},
		{name: "secret env name", p: settings.Profile{SecretEnv: settings.Secrets{"A=B": "x"}}, wantErr: settings.ErrInvalid, wantPath: `secretEnv["A=B"]`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			l := tt.layout
			if l == (settings.Layout{}) {
				l = good
			}
			_, err := tt.p.Render(l)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("Render = %v, want %v", err, tt.wantErr)
			}
			if tt.wantPath == "" {
				return
			}
			ps := settings.Problems(err)
			if len(ps) != 1 || ps[0].Path != tt.wantPath {
				t.Fatalf("problems = %v, want one at %q", ps, tt.wantPath)
			}
		})
	}
}

func TestRenderAllowUnknown(t *testing.T) {
	t.Parallel()
	unknown := map[string]json.RawMessage{"brandNewKey": json.RawMessage(`{"a":1}`)}
	hooks := settings.Hooks{}
	hooks.Add("FutureEvent", "", settings.Hook{Type: settings.HookCommand, Command: "x"})
	layout := settings.Layout{ConfigDir: "/cfg", WorkDir: "/work"}
	tests := []struct {
		name         string
		p            settings.Profile
		wantErr      []string // paths of the problems that still fail Render
		wantWarnings []string
	}{
		{
			name: "unknown keys and events",
			p: settings.Profile{
				User:    settings.Scope{Settings: &settings.Settings{Extra: unknown}},
				Project: &settings.ProjectScope{LocalSettings: &settings.Settings{Hooks: hooks}},
				Session: &settings.Settings{Permissions: &settings.Permissions{Extra: map[string]json.RawMessage{"newRuleList": json.RawMessage(`[]`)}}},
			},
			wantWarnings: []string{"project.localSettings.hooks.FutureEvent", "session.permissions.newRuleList", "user.settings.brandNewKey"},
		},
		{
			name: "other problems still fail",
			p: settings.Profile{
				User: settings.Scope{Settings: &settings.Settings{TUI: "x", Extra: map[string]json.RawMessage{"brandNewKey": json.RawMessage(`{`)}}},
			},
			wantErr: []string{"user.settings.tui", "user.settings.brandNewKey"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if _, err := tt.p.Render(layout); err == nil {
				t.Fatal("strict Render accepted unknown keys")
			}
			b, err := tt.p.Render(layout, settings.AllowUnknown())
			var got []string
			for _, p := range settings.Problems(err) {
				if errors.Is(p, settings.ErrUnknownKey) || errors.Is(p, settings.ErrUnknownHookEvent) {
					t.Errorf("unknown problem still fails Render: %v", p)
				}
				got = append(got, p.Path)
			}
			if !slices.Equal(got, tt.wantErr) {
				t.Fatalf("problems = %q, want %q", got, tt.wantErr)
			}
			if err != nil {
				return
			}
			got = nil
			for _, w := range b.Warnings {
				got = append(got, w.Path)
			}
			slices.Sort(got)
			if !slices.Equal(got, tt.wantWarnings) {
				t.Fatalf("warnings = %q, want %q", got, tt.wantWarnings)
			}
			data, err := b.Config.ReadFile("settings.json")
			if err != nil || !bytes.Contains(data, []byte(`"brandNewKey"`)) {
				t.Fatalf("settings.json = %s, %v", data, err)
			}
		})
	}
	var zero settings.Profile
	b, err := zero.Render(layout, settings.AllowUnknown())
	if err != nil || b.Warnings != nil {
		t.Fatalf("Warnings without AllowUnknown = %v, %v", b.Warnings, err)
	}
}

// TestRenderScopeKeys checks that keys Claude Code reads only outside
// project and local settings pass where they are read.
func TestRenderScopeKeys(t *testing.T) {
	t.Parallel()
	s := func() *settings.Settings {
		return &settings.Settings{
			AutoMode:    &settings.AutoMode{Allow: []string{"x"}},
			Permissions: &settings.Permissions{DenyInsteadOfPrompting: new(true), DefaultMode: settings.ModeBypassPermissions},
		}
	}
	p := settings.Profile{
		User:    settings.Scope{Settings: s()},
		Session: s(),
		Project: &settings.ProjectScope{
			Settings:      &settings.Settings{Permissions: &settings.Permissions{DefaultMode: settings.ModeAcceptEdits}},
			LocalSettings: &settings.Settings{SkipDangerousModePermissionPrompt: new(true)},
		},
	}
	if _, err := p.Render(settings.Layout{ConfigDir: "/cfg", WorkDir: "/work"}); err != nil {
		t.Fatal(err)
	}
	// Standalone validation does not know the scope.
	if err := s().Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestRenderSecretEnv(t *testing.T) {
	t.Parallel()
	layout := settings.Layout{ConfigDir: "/cfg"}
	var zero settings.Profile
	b, err := zero.Render(layout)
	if err != nil {
		t.Fatal(err)
	}
	if b.Launch.Env == nil || b.Launch.SecretEnv == nil || len(b.Launch.SecretEnv) != 0 {
		t.Fatalf("zero profile: Env = %v, SecretEnv = %v; want non-nil, SecretEnv empty", b.Launch.Env, b.Launch.SecretEnv)
	}
	b.Launch.SecretEnv["LATE"] = "added after Render" // must not panic

	p := settings.MergeProfiles(
		settings.Profile{SecretEnv: settings.Secrets{"TRACKER_TOKEN": "old", "BRIDGE_TOKEN": "bridge"}},
		settings.Profile{SecretEnv: settings.Secrets{"TRACKER_TOKEN": "tracker"}, Auth: settings.Auth{APIKey: "key"}},
	)
	b, err = p.Render(layout)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"TRACKER_TOKEN": "tracker", "BRIDGE_TOKEN": "bridge", "ANTHROPIC_API_KEY": "key"}
	if !maps.Equal(b.Launch.SecretEnv, want) {
		t.Fatalf("SecretEnv = %v, want %v", b.Launch.SecretEnv, want)
	}
	if _, set := b.Launch.Env["TRACKER_TOKEN"]; set {
		t.Fatal("secret in Env")
	}

	// Printing, logging and encoding a Profile keep the values out.
	var logged bytes.Buffer
	slog.New(slog.NewTextHandler(&logged, nil)).Info("profile", "secrets", p.SecretEnv)
	data, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	for _, out := range []string{fmt.Sprint(p), fmt.Sprintf("%+v", p), fmt.Sprintf("%#v", p), b.Launch.String(), logged.String(), string(data)} {
		if strings.Contains(out, "tracker") || strings.Contains(out, "bridge") {
			t.Errorf("secret value printed: %s", out)
		}
	}
	if got := p.SecretEnv.String(); got != "settings.Secrets{BRIDGE_TOKEN:<redacted> TRACKER_TOKEN:<redacted>}" {
		t.Errorf("String = %q", got)
	}
}

func TestTreeFS(t *testing.T) {
	t.Parallel()
	b, err := goldenCases()[2].p.Render(settings.Layout{ConfigDir: "/cfg", WorkDir: "/work"})
	if err != nil {
		t.Fatal(err)
	}
	if err := fstest.TestFS(b.Config, "settings.json", ".claude.json", "skills/report/SKILL.md", "skills/report/report.sh", "launch/mcp.json"); err != nil {
		t.Fatal(err)
	}
	var empty settings.Tree
	if err := fstest.TestFS(&empty); err != nil {
		t.Fatal(err)
	}
	if empty.Len() != 0 {
		t.Fatal("zero Tree is not empty")
	}
	if _, err := b.Config.ReadFile("skills"); !errors.Is(err, fs.ErrInvalid) {
		t.Fatalf("ReadFile(dir) = %v", err)
	}
	if _, err := b.Config.ReadFile("nope"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("ReadFile(missing) = %v", err)
	}
	for _, bad := range []string{"/abs", "a/../b"} {
		if _, err := b.Config.Open(bad); !errors.Is(err, fs.ErrInvalid) {
			t.Errorf("Open(%q) = %v", bad, err)
		}
		if _, err := b.Config.ReadFile(bad); !errors.Is(err, fs.ErrInvalid) {
			t.Errorf("ReadFile(%q) = %v", bad, err)
		}
		if _, err := b.Config.ReadDir(bad); !errors.Is(err, fs.ErrInvalid) {
			t.Errorf("ReadDir(%q) = %v", bad, err)
		}
		if _, err := b.Config.Stat(bad); !errors.Is(err, fs.ErrInvalid) {
			t.Errorf("Stat(%q) = %v", bad, err)
		}
	}
	if _, err := b.Config.ReadDir("nope"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("ReadDir(missing) = %v", err)
	}
	if _, err := b.Config.Stat("nope"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("Stat(missing) = %v", err)
	}
	info, err := b.Config.Stat("skills/report/report.sh")
	if err != nil || info.Mode() != 0o755 {
		t.Fatalf("Stat = %v, %v", info, err)
	}
	for range b.Config.All() {
		break // stops early
	}
}

func TestNewTree(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		files   map[string]settings.File
		wantErr error
	}{
		{name: "absolute", files: map[string]settings.File{"/a": {}}, wantErr: settings.ErrPath},
		{name: "dot dot", files: map[string]settings.File{"../a": {}}, wantErr: settings.ErrPath},
		{name: "unclean", files: map[string]settings.File{"a//b": {}}, wantErr: settings.ErrPath},
		{name: "manifest", files: map[string]settings.File{"launch/manifest.json": {}}, wantErr: settings.ErrPath},
		{name: "file is parent", files: map[string]settings.File{"a": {}, "a/b": {}}, wantErr: settings.ErrPath},
		{name: "mode bits", files: map[string]settings.File{"a": {Mode: fs.ModeSymlink}}, wantErr: settings.ErrInvalid},
		{name: "apply mode", files: map[string]settings.File{"a": {Apply: 9}}, wantErr: settings.ErrInvalid},
		{name: "own keys not object", files: map[string]settings.File{"a": {Apply: settings.ApplyOwnKeys, Data: []byte(`[]`)}}, wantErr: settings.ErrNotObject},
		{name: "merge not object", files: map[string]settings.File{"a": {Apply: settings.ApplyMergeObject}}, wantErr: settings.ErrNotObject},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if _, err := settings.NewTree(tt.files); !errors.Is(err, tt.wantErr) {
				t.Fatalf("NewTree = %v, want %v", err, tt.wantErr)
			}
		})
	}
	data := []byte("x")
	tree, err := settings.NewTree(map[string]settings.File{"a/b": {Data: data, Mode: 0o755}})
	if err != nil {
		t.Fatal(err)
	}
	data[0] = 'y'
	got, _ := tree.ReadFile("a/b")
	if string(got) != "x" || tree.Len() != 1 {
		t.Fatalf("NewTree did not copy: %q", got)
	}
	if settings.ApplyMode(7).String() != "ApplyMode(7)" {
		t.Fatal(settings.ApplyMode(7).String())
	}
}

func TestMergeProfiles(t *testing.T) {
	t.Parallel()
	base := settings.Profile{
		User: settings.Scope{
			Settings: &settings.Settings{Model: "sonnet"},
			ClaudeMD: "base\n",
			Agents:   []settings.Agent{{Name: "a", Description: "old", Tools: []string{"Read"}}, {Name: "b", Description: "keep"}},
			Skills:   []settings.Skill{{Name: "s", Files: map[string]settings.File{"f": {Data: []byte("1")}}, UserInvocable: new(true)}},
			Rules:    []settings.RuleFile{{Name: "r", Paths: []string{"*"}}},
			Commands: []settings.Command{{Name: "c", AllowedTools: []string{"Bash"}}},
			Files:    map[string]settings.File{"x": {Data: []byte("1")}},
		},
		MCP:          settings.MCPConfig{Servers: map[string]settings.MCPServer{"one": {Command: "a"}}},
		AddDirs:      []string{"/a"},
		SystemPrompt: "first",
		Auth:         settings.Auth{APIKey: "k"},
		Env:          map[string]string{"A": "1"},
		State:        settings.UnattendedState("/w"),
	}
	overlay := settings.Profile{
		User: settings.Scope{
			Settings:     &settings.Settings{EffortLevel: "high"},
			ClaudeMD:     "overlay",
			Agents:       []settings.Agent{{Name: "a", Description: "new"}, {Name: "c", Description: "added"}},
			OutputStyles: []settings.OutputStyle{{Name: "o"}},
		},
		Project: &settings.ProjectScope{
			LocalSettings: &settings.Settings{Model: "haiku"},
			MCP:           &settings.MCPConfig{Servers: map[string]settings.MCPServer{"p": {Command: "p"}}},
		},
		Session:        &settings.Settings{TUI: "default"},
		MCP:            settings.MCPConfig{Servers: map[string]settings.MCPServer{"two": {Command: "b"}}},
		StrictMCP:      true,
		SettingSources: []settings.SettingSource{settings.SourceUser},
		AddDirs:        []string{"/a", "/b"},
		PluginDirs:     []string{"/p"},
		SystemPrompt:   "second",
		Auth:           settings.Auth{OAuthToken: "t"},
		Env:            map[string]string{"B": "2"},
	}
	got := settings.MergeProfiles(base, overlay)
	if got.User.Settings.Model != "sonnet" || got.User.Settings.EffortLevel != "high" {
		t.Errorf("settings = %+v", got.User.Settings)
	}
	if got.User.ClaudeMD != "base\n\noverlay" || got.SystemPrompt != "first\n\nsecond" {
		t.Errorf("text = %q, %q", got.User.ClaudeMD, got.SystemPrompt)
	}
	if len(got.User.Agents) != 3 || got.User.Agents[0].Description != "new" || got.User.Agents[1].Name != "b" || got.User.Agents[2].Name != "c" {
		t.Errorf("agents = %+v", got.User.Agents)
	}
	if len(got.MCP.Servers) != 2 || !got.StrictMCP || !slices.Equal(got.AddDirs, []string{"/a", "/b"}) {
		t.Errorf("mcp/flags = %+v", got)
	}
	if got.Auth != (settings.Auth{OAuthToken: "t"}) {
		t.Errorf("auth = %v", got.Auth)
	}
	if got.Env["A"] != "1" || got.Env["B"] != "2" || got.Project.LocalSettings.Model != "haiku" || got.Session.TUI != "default" {
		t.Errorf("env/project/session = %+v", got)
	}
	if got.State.Projects["/w"].HasTrustDialogAccepted == nil {
		t.Errorf("state = %+v", got.State)
	}
	got.User.Skills[0].Files["f"].Data[0] = 'X'
	got.User.Rules[0].Paths[0] = "X"
	got.User.Commands[0].AllowedTools[0] = "X"
	got.User.Files["x"].Data[0] = 'X'
	got.Env["A"] = "X"
	if string(base.User.Skills[0].Files["f"].Data) != "1" || base.User.Rules[0].Paths[0] != "*" ||
		base.User.Commands[0].AllowedTools[0] != "Bash" || string(base.User.Files["x"].Data) != "1" || base.Env["A"] != "1" {
		t.Fatal("MergeProfiles result shares memory with base")
	}
}

func TestProtectRules(t *testing.T) {
	t.Parallel()
	rules, err := settings.ProtectRules(settings.Layout{ConfigDir: "/cfg", WorkDir: "/work"})
	if err != nil {
		t.Fatal(err)
	}
	want := []settings.PermissionRule{
		"Edit(//cfg/launch/**)", "Edit(//cfg/settings.json)", "Edit(//cfg/.claude.json)",
		"Edit(//work/.claude/settings.json)", "Edit(//work/.claude/settings.local.json)", "Edit(//work/.claude/launch/**)",
		"Write(//cfg/launch/**)", "Write(//cfg/settings.json)", "Write(//cfg/.claude.json)",
		"Write(//work/.claude/settings.json)", "Write(//work/.claude/settings.local.json)", "Write(//work/.claude/launch/**)",
	}
	if !slices.Equal(rules, want) {
		t.Fatalf("ProtectRules = %q", rules)
	}
	s := settings.Settings{Permissions: &settings.Permissions{Deny: rules}}
	if err := s.Validate(); err != nil {
		t.Fatalf("rules do not validate: %v", err)
	}
	root, err := settings.ProtectRules(settings.Layout{ConfigDir: "/"})
	if err != nil || root[0] != "Edit(//launch/**)" {
		t.Fatalf("root = %q, %v", root, err)
	}
	if _, err := settings.ProtectRules(settings.Layout{ConfigDir: "/a*b"}); !errors.Is(err, settings.ErrPath) {
		t.Fatalf("glob dir = %v", err)
	}
	if _, err := settings.ProtectRules(settings.Layout{ConfigDir: "/cfg", WorkDir: "/w{x}"}); !errors.Is(err, settings.ErrPath) {
		t.Fatalf("glob work dir = %v", err)
	}
	if _, err := settings.ProtectRules(settings.Layout{ConfigDir: "rel"}); !errors.Is(err, settings.ErrLayout) {
		t.Fatalf("relative = %v", err)
	}
}

func TestCommandKeys(t *testing.T) {
	t.Parallel()
	keys := settings.CommandKeys()
	for _, k := range []string{"hooks", "*Helper", "permissions", "env"} {
		if !slices.Contains(keys, k) {
			t.Errorf("CommandKeys lacks %q", k)
		}
	}
	keys[0] = "x"
	if settings.CommandKeys()[0] == "x" {
		t.Fatal("CommandKeys shares its slice")
	}
}
