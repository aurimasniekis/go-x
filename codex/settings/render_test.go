package settings_test

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/codex/settings"
)

const home = "/srv/codex-home"

func TestRenderArgv(t *testing.T) {
	t.Parallel()
	snap := []string{"-c", "features.shell_snapshot=false"}
	with := func(args ...string) []string { return append(append([]string{"codex"}, args...), snap...) }
	tests := []struct {
		name string
		p    settings.Profile
		l    settings.Layout
		want []string
	}{
		{"zero profile", settings.Profile{}, settings.Layout{Home: home}, with()},
		{
			"custom binary",
			settings.Profile{},
			settings.Layout{Home: home, Binary: "/opt/codex"},
			append([]string{"/opt/codex"}, snap...),
		},
		{
			"model and flags",
			settings.Profile{Model: "gpt-5", Sandbox: "workspace-write", Approval: "never", AddDirs: []string{"/a b", "/c"}},
			settings.Layout{Home: home},
			append(with(), "-m", "gpt-5", "-s", "workspace-write", "-a", "never", "--add-dir", "/a b", "--add-dir", "/c"),
		},
		{"mcp stdio", settings.Profile{MCPServers: map[string]settings.MCPServer{
			"tools": {
				Command: "/bin/tool", Args: []string{"--x", "a\"b"}, Env: map[string]string{"B": "2", "A": "1"},
				EnvVars: []string{"TOKEN"}, StartupTimeoutSec: 20, ToolTimeoutSec: 60, Disabled: true,
			},
		}}, settings.Layout{Home: home}, with(
			"-c", `mcp_servers.tools.command="/bin/tool"`,
			"-c", `mcp_servers.tools.args=["--x", "a\"b"]`,
			"-c", `mcp_servers.tools.env={ A = "1", B = "2" }`,
			"-c", `mcp_servers.tools.env_vars=["TOKEN"]`,
			"-c", "mcp_servers.tools.startup_timeout_sec=20",
			"-c", "mcp_servers.tools.tool_timeout_sec=60",
			"-c", "mcp_servers.tools.enabled=false")},
		{"mcp url, sorted", settings.Profile{MCPServers: map[string]settings.MCPServer{
			"b": {URL: "https://example.com/mcp", BearerTokenEnv: "B_TOKEN"},
			"a": {Command: "x"},
		}}, settings.Layout{Home: home}, with(
			"-c", `mcp_servers.a.command="x"`,
			"-c", `mcp_servers.b.url="https://example.com/mcp"`,
			"-c", `mcp_servers.b.bearer_token_env_var="B_TOKEN"`)},
		{"custom provider", settings.Profile{Provider: "gw", Providers: map[string]settings.ModelProvider{
			"gw": {
				Name: "Gateway", BaseURL: "https://gw.example.com/v1", EnvKey: "GW_TOKEN", WireAPI: "responses",
				QueryParams: map[string]string{"api-version": "1"}, Headers: map[string]string{"X-A": "b"},
				EnvHeaders: map[string]string{"X-T": "T_ENV"},
			},
		}}, settings.Layout{Home: home}, with(
			"-c", `model_providers.gw.name="Gateway"`,
			"-c", `model_providers.gw.base_url="https://gw.example.com/v1"`,
			"-c", `model_providers.gw.env_key="GW_TOKEN"`,
			"-c", `model_providers.gw.wire_api="responses"`,
			"-c", `model_providers.gw.query_params={ api-version = "1" }`,
			"-c", `model_providers.gw.http_headers={ X-A = "b" }`,
			"-c", `model_providers.gw.env_http_headers={ X-T = "T_ENV" }`,
			"-c", `model_provider="gw"`)},
		{"extra keys quoted and sorted", settings.Profile{Extra: map[string]any{
			"tui.notifications": true, "projects./srv/x.trust_level": "trusted", "a": 1.5,
		}}, settings.Layout{Home: home}, with(
			"-c", "a=1.5",
			"-c", `projects."/srv/x".trust_level="trusted"`,
			"-c", "tui.notifications=true")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			b, err := settings.Render(tt.p, tt.l)
			if err != nil {
				t.Fatal(err)
			}
			l := b.Launch()
			if !slices.Equal(l.Argv, tt.want) {
				t.Errorf("Argv =\n%q\nwant\n%q", l.Argv, tt.want)
			}
			if l.Env["CODEX_HOME"] != home || b.Home() != home {
				t.Errorf("Env = %v, Home = %q", l.Env, b.Home())
			}
			if l.SecretEnv == nil {
				t.Error("SecretEnv is nil")
			}
		})
	}
}

func TestRenderErrors(t *testing.T) {
	t.Parallel()
	ok := settings.Layout{Home: home}
	tests := []struct {
		name string
		p    settings.Profile
		l    settings.Layout
	}{
		{"relative home", settings.Profile{}, settings.Layout{Home: "rel"}},
		{"unclean home", settings.Profile{}, settings.Layout{Home: "/a/../b"}},
		{"no home", settings.Profile{}, settings.Layout{}},
		{"bad sandbox", settings.Profile{Sandbox: "x"}, ok},
		{"bad approval", settings.Profile{Approval: "x"}, ok},
		{"empty add dir", settings.Profile{AddDirs: []string{""}}, ok},
		{"bad secret env name", settings.Profile{SecretEnv: map[string]string{"A=B": "x"}}, ok},
		{"bad extra key", settings.Profile{Extra: map[string]any{"a..b": 1}}, ok},
		{"empty extra key", settings.Profile{Extra: map[string]any{"": 1}}, ok},
		{"bad extra value", settings.Profile{Extra: map[string]any{"a": struct{}{}}}, ok},
		{"bad mcp name", settings.Profile{MCPServers: map[string]settings.MCPServer{"a b": {Command: "x"}}}, ok},
		{"mcp neither", settings.Profile{MCPServers: map[string]settings.MCPServer{"a": {}}}, ok},
		{"mcp both", settings.Profile{MCPServers: map[string]settings.MCPServer{"a": {Command: "x", URL: "u"}}}, ok},
		{"mcp url with args", settings.Profile{MCPServers: map[string]settings.MCPServer{"a": {URL: "u", Args: []string{"x"}}}}, ok},
		{"mcp command with bearer", settings.Profile{MCPServers: map[string]settings.MCPServer{"a": {Command: "x", BearerTokenEnv: "T"}}}, ok},
		{"mcp negative timeout", settings.Profile{MCPServers: map[string]settings.MCPServer{"a": {Command: "x", ToolTimeoutSec: -1}}}, ok},
		{"mcp bad utf8", settings.Profile{MCPServers: map[string]settings.MCPServer{"a": {Command: "\xff"}}}, ok},
		{"bad provider id", settings.Profile{Providers: map[string]settings.ModelProvider{"a.b": {Name: "n", BaseURL: "u"}}}, ok},
		{"provider missing url", settings.Profile{Providers: map[string]settings.ModelProvider{"a": {Name: "n"}}}, ok},
		{"auth both", settings.Profile{Auth: settings.Auth{APIKey: "k", Clear: true}}, ok},
		{"skill bad name", settings.Profile{Skills: []settings.Skill{{Name: "../x", Description: "d"}}}, ok},
		{"skill no description", settings.Profile{Skills: []settings.Skill{{Name: "x"}}}, ok},
		{"skill duplicate", settings.Profile{Skills: []settings.Skill{{Name: "x", Description: "d"}, {Name: "x", Description: "d"}}}, ok},
		{"skill bad file", settings.Profile{Skills: []settings.Skill{{Name: "x", Description: "d", Files: map[string][]byte{"../y": nil}}}}, ok},
		{"skill overrides SKILL.md", settings.Profile{Skills: []settings.Skill{{Name: "x", Description: "d", Files: map[string][]byte{"SKILL.md": nil}}}}, ok},
		{"skill executable missing", settings.Profile{Skills: []settings.Skill{{Name: "x", Description: "d", Executable: []string{"run.sh"}}}}, ok},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if _, err := settings.Render(tt.p, tt.l); !errors.Is(err, settings.ErrInvalid) {
				t.Fatalf("Render error = %v, want ErrInvalid", err)
			}
		})
	}
}

func TestExtraCannotReenableShellSnapshot(t *testing.T) {
	t.Parallel()
	for name, extra := range map[string]map[string]any{
		"dotted key": {"features.shell_snapshot": true},
		"table":      {"features": map[string]any{"shell_snapshot": true}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			b := render(t, settings.Profile{Extra: extra}, home)
			argv := b.Launch().Argv
			last := ""
			for i, a := range argv {
				if a == "-c" && i+1 < len(argv) && strings.Contains(argv[i+1], "shell_snapshot") {
					last = argv[i+1]
				}
			}
			if last != "features.shell_snapshot=false" {
				t.Fatalf("last shell_snapshot override = %q in %q", last, argv)
			}
		})
	}
}

func TestRenderFiles(t *testing.T) {
	t.Parallel()
	b, err := settings.Render(settings.Profile{
		Auth: settings.Auth{APIKey: "sk-test-secret"},
		Skills: []settings.Skill{{
			Name: "deploy", Description: `Deploy "safely"`, Body: "\n# Deploy\nRun it.",
			Files: map[string][]byte{"scripts/run.sh": []byte("#!/bin/sh\n"), "notes.md": []byte("n")}, Executable: []string{"scripts/run.sh"},
		}},
	}, settings.Layout{Home: home})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, f := range b.Launch().Files {
		got = append(got, fmt.Sprintf("%s %04o %q", f.Path, f.Mode, f.Data))
	}
	want := []string{
		`auth.json 0600 "{\"OPENAI_API_KEY\":\"sk-test-secret\",\"auth_mode\":\"apikey\"}"`,
		`skills/deploy/SKILL.md 0644 "---\nname: \"deploy\"\ndescription: \"Deploy \\\"safely\\\"\"\n---\n\n# Deploy\nRun it.\n"`,
		`skills/deploy/notes.md 0644 "n"`,
		`skills/deploy/scripts/run.sh 0755 "#!/bin/sh\n"`,
	}
	if !slices.Equal(got, want) {
		t.Errorf("files =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestNoSecretInArgvOrString(t *testing.T) {
	t.Parallel()
	const key = "sk-very-secret"
	b, err := settings.Render(settings.Profile{
		Auth:      settings.Auth{APIKey: key},
		SecretEnv: map[string]string{"GW_TOKEN": "tok-secret"},
		Provider:  "gw",
		Providers: map[string]settings.ModelProvider{"gw": {Name: "G", BaseURL: "https://x/v1", EnvKey: "GW_TOKEN"}},
	}, settings.Layout{Home: home})
	if err != nil {
		t.Fatal(err)
	}
	l := b.Launch()
	for _, s := range []string{strings.Join(l.Argv, " "), l.String(), fmt.Sprintf("%#v", l), fmt.Sprintf("%v", l)} {
		if strings.Contains(s, key) || strings.Contains(s, "tok-secret") {
			t.Errorf("secret leaked: %s", s)
		}
	}
	if l.SecretEnv["GW_TOKEN"] != "tok-secret" {
		t.Errorf("SecretEnv = %v", l.SecretEnv)
	}
	if !strings.Contains(l.String(), "GW_TOKEN=<redacted>") || !strings.Contains(l.String(), "auth.json(0600)") {
		t.Errorf("String = %s", l.String())
	}
}

func TestLaunchIsACopy(t *testing.T) {
	t.Parallel()
	b, err := settings.Render(settings.Profile{Auth: settings.Auth{APIKey: "k"}}, settings.Layout{Home: home})
	if err != nil {
		t.Fatal(err)
	}
	l := b.Launch()
	l.Argv[0] = "x"
	l.Env["CODEX_HOME"] = "x"
	l.Files[0].Data[0] = 'X'
	again := b.Launch()
	if again.Argv[0] != "codex" || again.Env["CODEX_HOME"] != home || again.Files[0].Data[0] != '{' {
		t.Errorf("Launch shares state with the bundle: %v", again)
	}
}
