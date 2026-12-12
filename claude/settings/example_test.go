package settings_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"github.com/aurimasniekis/go-x/claude/settings"
)

// An unattended -p run: the settings go to a --settings file, the
// credential to SecretEnv, and the run flags and the prompt go after
// Launch.Args.
func Example() {
	p := settings.MergeProfiles(
		settings.Unattended([]string{"/srv/work"}),
		settings.Profile{
			Session: &settings.Settings{Model: "opus"},
			MCP: settings.MCPConfig{Servers: map[string]settings.MCPServer{
				"tracker": {Command: "/usr/local/bin/tracker-mcp", Env: map[string]string{"TOKEN": "${TRACKER_TOKEN}"}},
			}},
			StrictMCP: true,
			Auth:      settings.Auth{OAuthToken: "token-from-a-secret-store"},
		},
	)
	b, err := p.Render(settings.Layout{ConfigDir: "/srv/run/claude", WorkDir: "/srv/work"})
	if err != nil {
		fmt.Println(err)
		return
	}
	for p := range b.Config.All() {
		fmt.Println("file:", p)
	}
	args := slices.Concat(b.Launch.Args, []string{"-p", "--output-format", "stream-json", "--", "Fix the failing test"})
	fmt.Println("claude", args)
	fmt.Println(b.Launch.Env["CLAUDE_CONFIG_DIR"], b.Launch.Env["DISABLE_AUTOUPDATER"])
	// Start it with b.Launch.Command(host, "claude", ...) from hostexec, or
	// os/exec with cmd.Env = b.Launch.Environ(os.Environ()).
	for name := range b.Launch.SecretEnv {
		fmt.Println("secret:", name)
	}
	// Output:
	// file: .claude.json
	// file: launch/mcp.json
	// file: launch/settings.json
	// claude [--settings /srv/run/claude/launch/settings.json --mcp-config /srv/run/claude/launch/mcp.json --strict-mcp-config -p --output-format stream-json -- Fix the failing test]
	// /srv/run/claude 1
	// secret: CLAUDE_CODE_OAUTH_TOKEN
}

func ExampleProfile_Render() {
	p := settings.Profile{
		User: settings.Scope{
			Settings: &settings.Settings{
				Permissions: &settings.Permissions{
					Allow: []settings.PermissionRule{"Bash(go test *)"},
					Deny:  []settings.PermissionRule{"Read(//etc/**)"},
				},
			},
			ClaudeMD: "Run the tests before you finish.",
			Agents:   []settings.Agent{{Name: "reviewer", Description: "Reviews diffs", Prompt: "Review the diff."}},
		},
		SystemPrompt: "You work on the payments service.",
	}
	b, err := p.Render(settings.Layout{ConfigDir: "/home/agent/.claude-run"})
	if err != nil {
		fmt.Println(err)
		return
	}
	for p, f := range b.Config.All() {
		fmt.Println(p, f.Apply)
	}
	fmt.Println(b.Launch.Args)
	// Output:
	// CLAUDE.md replace
	// agents/reviewer.md replace
	// launch/system-prompt.md replace
	// settings.json own-keys
	// [--append-system-prompt-file /home/agent/.claude-run/launch/system-prompt.md]
}

func ExampleApply() {
	dir, err := os.MkdirTemp("", "claude-config-")
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = os.RemoveAll(dir) }()
	dir, _ = filepath.EvalSymlinks(dir)

	p := settings.Profile{User: settings.Scope{Settings: &settings.Settings{Model: "opus"}}}
	b, err := p.Render(settings.Layout{ConfigDir: dir})
	if err != nil {
		fmt.Println(err)
		return
	}
	// A nil Host is this machine; pass an SSH or container Host from
	// hostexec to write the files there.
	if err := settings.Apply(context.Background(), nil, dir, b.Config); err != nil {
		fmt.Println(err)
		return
	}
	data, _ := os.ReadFile(filepath.Join(dir, "settings.json"))
	fmt.Print(string(data))
	// Output:
	// {
	//   "model": "opus"
	// }
}

func ExampleParseSettings() {
	s, err := settings.ParseSettings([]byte(`{"model":"sonnet","permissions":{"allow":["Read"]},"language":"german"}`))
	if err != nil {
		fmt.Println(err)
		return
	}
	s.Permissions.Allow = append(s.Permissions.Allow, "Grep")
	out, _ := json.Marshal(s)
	fmt.Println(string(out))
	// Output:
	// {"language":"german","model":"sonnet","permissions":{"allow":["Read","Grep"]}}
}

func ExampleSettings_Validate() {
	s := settings.Settings{
		Permissions: &settings.Permissions{Allow: []settings.PermissionRule{"Bash(git push"}},
		Hooks: settings.Hooks{
			"PreToolUse": {{Matcher: "Bash", Hooks: []settings.Hook{{Type: settings.HookHTTP}}}},
		},
		Extra: map[string]json.RawMessage{"futureKey": json.RawMessage(`true`)},
	}
	for _, p := range settings.Problems(s.Validate()) {
		if errors.Is(p, settings.ErrUnknownKey) {
			continue // accept keys newer than this package
		}
		fmt.Println(p.Path)
	}
	// Output:
	// permissions.allow[0]
	// hooks.PreToolUse[0].hooks[0].url
}

func ExampleMergeSettings() {
	base := &settings.Settings{
		Model:       "sonnet",
		Permissions: &settings.Permissions{Allow: []settings.PermissionRule{"Read"}},
	}
	overlay := &settings.Settings{
		Model:       "opus",
		Permissions: &settings.Permissions{Allow: []settings.PermissionRule{"Read", "Grep"}},
	}
	out, _ := json.Marshal(settings.MergeSettings(base, overlay))
	fmt.Println(string(out))
	// Output:
	// {"model":"opus","permissions":{"allow":["Read","Grep"]}}
}

func ExampleHooks_Add() {
	h := settings.Hooks{}
	lint := settings.Hook{Type: settings.HookCommand, Command: "make lint FILE=" + settings.ShellQuote("$CLAUDE_FILE")}
	h.Add(settings.HookPostToolUse, "Edit|Write", lint)
	h.Add(settings.HookPostToolUse, "Edit|Write", lint) // already there: skipped
	out, _ := json.Marshal(h)
	fmt.Println(string(out))
	// Output:
	// {"PostToolUse":[{"hooks":[{"command":"make lint FILE='$CLAUDE_FILE'","type":"command"}],"matcher":"Edit|Write"}]}
}

func ExampleAgent_Render() {
	out, err := settings.Agent{
		Name:        "reviewer",
		Description: "Reviews diffs for bugs",
		Tools:       []string{"Read", "Grep"},
		Model:       "opus",
		Prompt:      "Review the diff and list bugs.",
	}.Render()
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Print(string(out))
	// Output:
	// ---
	// name: "reviewer"
	// description: "Reviews diffs for bugs"
	// tools: ["Read","Grep"]
	// model: "opus"
	// ---
	// Review the diff and list bugs.
}

func ExampleLaunch_Environ() {
	l := settings.Launch{
		Env:       map[string]string{"CLAUDE_CONFIG_DIR": "/srv/run/claude"},
		SecretEnv: map[string]string{"CLAUDE_CODE_OAUTH_TOKEN": "secret"},
		Unset:     []string{"CLAUDECODE"},
	}
	env := l.Environ([]string{"PATH=/usr/bin", "CLAUDECODE=1"})
	fmt.Println(len(env), env[0], env[2])
	fmt.Println(l)
	// Output:
	// 3 PATH=/usr/bin CLAUDE_CONFIG_DIR=/srv/run/claude
	// settings.Launch{Args:[] Env:[CLAUDE_CONFIG_DIR=/srv/run/claude] SecretEnv:[CLAUDE_CODE_OAUTH_TOKEN=<redacted>] Unset:[CLAUDECODE]}
}
