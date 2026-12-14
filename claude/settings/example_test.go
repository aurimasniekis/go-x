package settings_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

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

// Render turns a profile into the files of the config directory and the
// launch flags. User settings become settings.json, written with
// [ApplyOwnKeys] so the keys Claude Code keeps there survive; everything
// else is replaced whole. The system prompt is a file under launch/ that a
// flag points at.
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

// A profile with a [ProjectScope] renders a second tree for the work
// directory: CLAUDE.md and .mcp.json at the project root, everything else
// under .claude/. Apply it to Layout.WorkDir. Servers in .mcp.json still
// need approval, here through the local project settings.
func ExampleProfile_Render_project() {
	p := settings.Profile{
		Project: &settings.ProjectScope{
			ClaudeMD:      "This repository uses Go 1.27.",
			Rules:         []settings.RuleFile{{Name: "go", Paths: []string{"**/*.go"}, Body: "Wrap errors with %w."}},
			Commands:      []settings.Command{{Name: "check", Description: "Runs the checks", Body: "Run make check."}},
			LocalSettings: &settings.Settings{EnabledMCPJSONServers: []string{"docs"}},
			MCP: &settings.MCPConfig{Servers: map[string]settings.MCPServer{
				"docs": {Type: settings.TransportHTTP, URL: "https://docs.example.com/mcp"},
			}},
		},
	}
	b, err := p.Render(settings.Layout{ConfigDir: "/srv/run/claude", WorkDir: "/srv/work"})
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println("config files:", b.Config.Len())
	for p, f := range b.Project.All() {
		fmt.Println(p, f.Apply)
	}
	// Output:
	// config files: 0
	// .claude/commands/check.md replace
	// .claude/rules/go.md replace
	// .claude/settings.local.json own-keys
	// .mcp.json replace
	// CLAUDE.md replace
}

// [WithInlineFlags] passes the session settings, the MCP configuration
// and the system prompt as flag values instead of files under launch/.
// Command lines are visible to other users of the target, so keep secrets
// out of these values: reference them as ${VAR} instead.
func ExampleWithInlineFlags() {
	p := settings.Profile{
		Session:      &settings.Settings{Model: "opus"},
		SystemPrompt: "Answer in one paragraph.",
	}
	b, err := p.Render(settings.Layout{ConfigDir: "/srv/run/claude"}, settings.WithInlineFlags())
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println("files:", b.Config.Len())
	fmt.Printf("%q\n", b.Launch.Args)
	// Output:
	// files: 0
	// ["--settings" "{\"model\":\"opus\"}" "--append-system-prompt" "Answer in one paragraph."]
}

// [AllowUnknown] lets Render accept settings keys and hook events newer
// than this package: they are written unchanged and reported in
// Bundle.Warnings, while every other problem still fails Render.
func ExampleAllowUnknown() {
	hooks := settings.Hooks{}
	hooks.Add("FutureEvent", "", settings.Hook{Type: settings.HookCommand, Command: "/usr/local/bin/notify"})
	p := settings.Profile{
		Session: &settings.Settings{
			Hooks: hooks,
			Extra: map[string]json.RawMessage{"brandNewKey": json.RawMessage(`true`)},
		},
	}
	layout := settings.Layout{ConfigDir: "/srv/run/claude"}
	if _, err := p.Render(layout); err != nil {
		fmt.Println("strict:", len(settings.Problems(err)), "problems")
	}

	b, err := p.Render(layout, settings.AllowUnknown())
	if err != nil {
		fmt.Println(err)
		return
	}
	for _, w := range b.Warnings {
		fmt.Println("accepted:", w.Path)
	}
	data, _ := b.Config.ReadFile("launch/settings.json")
	fmt.Println(strings.Contains(string(data), "brandNewKey"))
	// Output:
	// strict: 2 problems
	// accepted: session.hooks.FutureEvent
	// accepted: session.brandNewKey
	// true
}

// MergeProfiles layers profiles: settings merge like Claude Code's scopes
// (set scalars win, rule lists concatenate), ClaudeMD texts are joined
// with a blank line, and named definitions such as agents are replaced
// whole by name. A shared base profile and a per-run overlay is the usual
// shape.
func ExampleMergeProfiles() {
	team := settings.Profile{
		User: settings.Scope{
			Settings: &settings.Settings{
				Model:       "sonnet",
				Permissions: &settings.Permissions{Deny: []settings.PermissionRule{"Bash(git push *)"}},
			},
			ClaudeMD: "Follow the team style guide.",
			Agents:   []settings.Agent{{Name: "reviewer", Description: "Reviews diffs", Prompt: "Be strict."}},
		},
	}
	run := settings.Profile{
		User: settings.Scope{
			Settings: &settings.Settings{
				Model:       "opus",
				Permissions: &settings.Permissions{Allow: []settings.PermissionRule{"Bash(go test *)"}},
			},
			ClaudeMD: "Today: fix the flaky test.",
			Agents:   []settings.Agent{{Name: "reviewer", Description: "Reviews diffs", Prompt: "Be brief."}},
		},
	}
	p := settings.MergeProfiles(team, run)
	out, _ := json.Marshal(p.User.Settings)
	fmt.Println(string(out))
	fmt.Printf("%q\n", p.User.ClaudeMD)
	fmt.Println(len(p.User.Agents), p.User.Agents[0].Prompt)
	// Output:
	// {"model":"opus","permissions":{"allow":["Bash(go test *)"],"deny":["Bash(git push *)"]}}
	// "Follow the team style guide.\n\nToday: fix the flaky test."
	// 1 Be brief.
}

// Unattended returns the base profile for sessions nobody watches: tool
// calls that would wait on a permission prompt are denied, updates are
// off, and the first-run and trust dialogs are pre-answered in
// .claude.json. Layer your own profile over it with [MergeProfiles].
func ExampleUnattended() {
	p := settings.Unattended([]string{"/srv/work"})
	session, _ := json.Marshal(p.Session)
	state, _ := json.Marshal(p.State)
	fmt.Println(string(session))
	fmt.Println(string(state))
	fmt.Println(p.Env)
	// Output:
	// {"permissions":{"denyInsteadOfPrompting":true},"tui":"default"}
	// {"autoModeEnvSetup":{"dismissed":true},"hasCompletedOnboarding":true,"lspRecommendationDisabled":true,"projects":{"/srv/work":{"hasTrustDialogAccepted":true}},"theme":"dark"}
	// map[DISABLE_AUTOUPDATER:1 DISABLE_UPDATES:1]
}

// Problems lists every [*ValidationError] in an error from Render or a
// Validate method. Each has a path into the profile, and errors.Is
// matches its sentinel, so callers can report problems precisely or
// accept some classes of them.
func ExampleProblems() {
	p := settings.Profile{
		Session: &settings.Settings{EffortLevel: "maximum"},
		MCP: settings.MCPConfig{Servers: map[string]settings.MCPServer{
			"docs": {URL: "https://docs.example.com/mcp"}, // no Type: read as stdio
		}},
		Auth: settings.Auth{OAuthToken: "a", APIKey: "b"},
	}
	_, err := p.Render(settings.Layout{ConfigDir: "/srv/run/claude"})
	for _, problem := range settings.Problems(err) {
		fmt.Println(problem.Path, errors.Is(problem, settings.ErrAuth))
	}
	fmt.Println(errors.Is(err, settings.ErrInvalid))
	// Output:
	// session.effortLevel false
	// mcp.mcpServers.docs.command false
	// mcp.mcpServers.docs.url false
	// auth true
	// true
}

// ParseSettings keeps every key it does not know in Extra, so a document
// can be read, changed and written back without losing anything.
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

// Validate reports what Claude Code would reject or silently skip. Here a
// rule without its closing parenthesis and an http hook without a URL are
// errors, while an unknown key is accepted by filtering out
// [ErrUnknownKey].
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

// MergeSettings follows Claude Code's layering: the overlay's model wins
// and rule lists are concatenated without duplicates.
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

// ParsePermissionRule checks a rule from user input; NewPermissionRule
// builds one from a tool and a specifier. Tool and Specifier take a rule
// apart.
func ExampleParsePermissionRule() {
	r, err := settings.ParsePermissionRule("Bash(git push *)")
	if err != nil {
		fmt.Println(err)
		return
	}
	spec, _ := r.Specifier()
	fmt.Println(r.Tool(), spec)

	_, err = settings.ParsePermissionRule("Bash(git push")
	fmt.Println(errors.Is(err, settings.ErrRuleSyntax))

	fmt.Println(settings.NewPermissionRule("Read", "//srv/secrets/**"))
	// Output:
	// Bash git push *
	// true
	// Read(//srv/secrets/**)
}

// MCPConfig is an .mcp.json or --mcp-config document. Reference secrets
// as ${VAR}: Claude Code expands them from its environment when it starts
// the server, so the file never holds them.
func ExampleMCPConfig() {
	c := settings.MCPConfig{Servers: map[string]settings.MCPServer{
		"tracker": {
			Type:    settings.TransportHTTP,
			URL:     "https://tracker.example.com/mcp",
			Headers: map[string]string{"Authorization": "Bearer ${TRACKER_TOKEN}"},
		},
		"files": {Command: "files-mcp", Args: []string{"--root", "/srv/work"}},
	}}
	if err := c.Validate(); err != nil {
		fmt.Println(err)
		return
	}
	out, _ := json.Marshal(c)
	fmt.Println(string(out))
	// Output:
	// {"mcpServers":{"files":{"args":["--root","/srv/work"],"command":"files-mcp"},"tracker":{"headers":{"Authorization":"Bearer ${TRACKER_TOKEN}"},"type":"http","url":"https://tracker.example.com/mcp"}}}
}

// Hooks.Add puts a handler in the group of its event and matcher and
// skips one that is already there, so building hooks is idempotent.
// Quote values that go into a hook's shell command with [ShellQuote].
func ExampleHooks_Add() {
	h := settings.Hooks{}
	lint := settings.Hook{Type: settings.HookCommand, Command: "make -C " + settings.ShellQuote("/srv/my repo") + " lint"}
	h.Add(settings.HookPostToolUse, "Edit|Write", lint)
	h.Add(settings.HookPostToolUse, "Edit|Write", lint) // already there: skipped
	out, _ := json.Marshal(h)
	fmt.Println(string(out))
	// Output:
	// {"PostToolUse":[{"hooks":[{"command":"make -C '/srv/my repo' lint","type":"command"}],"matcher":"Edit|Write"}]}
}

// ShellQuote leaves plain words alone and single-quotes everything else,
// for hook and status line commands.
func ExampleShellQuote() {
	fmt.Println(settings.ShellQuote("/srv/work"))
	fmt.Println(settings.ShellQuote("it's here"))
	fmt.Println(settings.ShellQuote(""))
	// Output:
	// /srv/work
	// 'it'\''s here'
	// ''
}

// Agent renders a subagent file: YAML frontmatter, written as JSON values,
// followed by the system prompt.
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

// Skill renders SKILL.md. Supporting files go in Files and are written
// next to it when the skill is part of a profile.
func ExampleSkill_Render() {
	s := settings.Skill{
		Name:         "release-notes",
		Description:  "Drafts release notes from the git log",
		AllowedTools: []string{"Bash(git log *)"},
		Body:         "Run scripts/notes.sh and edit its output.",
		Files: map[string]settings.File{
			"scripts/notes.sh": {Data: []byte("#!/bin/sh\ngit log --oneline\n"), Mode: 0o755},
		},
	}
	out, err := s.Render()
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Print(string(out))
	// Output:
	// ---
	// name: "release-notes"
	// description: "Drafts release notes from the git log"
	// allowed-tools: ["Bash(git log *)"]
	// ---
	// Run scripts/notes.sh and edit its output.
}

// Command renders a custom slash command. A Name with a slash places the
// file in a subdirectory of commands/.
func ExampleCommand_Render() {
	out, err := settings.Command{
		Name:         "git/fixup",
		Description:  "Creates a fixup commit",
		ArgumentHint: "<commit>",
		AllowedTools: []string{"Bash(git commit *)"},
		Body:         "Create a fixup commit for $ARGUMENTS.",
	}.Render()
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Print(string(out))
	// Output:
	// ---
	// description: "Creates a fixup commit"
	// argument-hint: "<commit>"
	// allowed-tools: ["Bash(git commit *)"]
	// ---
	// Create a fixup commit for $ARGUMENTS.
}

// RuleFile renders a memory rule. With Paths it loads only while Claude
// works on matching files.
func ExampleRuleFile_Render() {
	out, err := settings.RuleFile{
		Name:  "go",
		Paths: []string{"**/*.go"},
		Body:  "Wrap errors with fmt.Errorf and %w.",
	}.Render()
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Print(string(out))
	// Output:
	// ---
	// paths: ["**/*.go"]
	// ---
	// Wrap errors with fmt.Errorf and %w.
}

// Environ builds the environment for os/exec: the inherited variables
// minus Unset, then Env and SecretEnv. Printing a Launch redacts
// SecretEnv.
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

// Command prepares a hostexec command (a nil Host is this machine):
// Launch.Args, then the run flags and the prompt after "--". Env and
// SecretEnv travel in Cmd.Env, which hostexec never puts on a command
// line, so the printed command holds no secret.
func ExampleLaunch_Command() {
	p := settings.Profile{
		Session: &settings.Settings{Model: "opus"},
		Auth:    settings.Auth{OAuthToken: "token-from-a-secret-store"},
	}
	b, err := p.Render(settings.Layout{ConfigDir: "/srv/run/claude"})
	if err != nil {
		fmt.Println(err)
		return
	}
	cmd := b.Launch.Command(nil, "claude", "-p", "--output-format", "json", "--", "Summarize the diff")
	cmd.Dir = "/srv/work"
	// cmd.Output(ctx) would run it.
	fmt.Println(cmd)
	for _, kv := range cmd.Env {
		name, _, _ := strings.Cut(kv, "=")
		fmt.Println("env:", name)
	}
	// Output:
	// claude --settings /srv/run/claude/launch/settings.json -p --output-format json -- 'Summarize the diff'
	// env: CLAUDE_CODE_OAUTH_TOKEN
	// env: CLAUDE_CONFIG_DIR
}

// An Auth goes to Launch.SecretEnv only, never into a file or onto a
// command line, and redacts its values when printed or logged. Setting it
// also unsets inherited credential and provider variables that would
// override it.
func ExampleAuth() {
	a := settings.Auth{AuthToken: "gateway-token", BaseURL: "https://llm-gateway.internal"}
	fmt.Println(a)

	b, err := (&settings.Profile{Auth: a}).Render(settings.Layout{ConfigDir: "/srv/run/claude"})
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(b.Config.Len(), len(b.Launch.SecretEnv))
	fmt.Println(slices.Contains(b.Launch.Unset, "ANTHROPIC_API_KEY"))
	// Output:
	// settings.Auth{AuthToken:<redacted> BaseURL:<redacted>}
	// 0 2
	// true
}

// Secrets other than the credential, such as an MCP server's token, go
// in Profile.SecretEnv: the configuration references them as ${NAME},
// and Render delivers the values through Launch.SecretEnv only. Printing
// Secrets redacts the values.
func ExampleSecrets() {
	p := settings.Profile{
		MCP: settings.MCPConfig{Servers: map[string]settings.MCPServer{
			"tracker": {Command: "/usr/local/bin/tracker-mcp", Env: map[string]string{"TOKEN": "${TRACKER_TOKEN}"}},
		}},
		SecretEnv: settings.Secrets{"TRACKER_TOKEN": "token-from-a-secret-store"},
	}
	b, err := p.Render(settings.Layout{ConfigDir: "/srv/run/claude"})
	if err != nil {
		fmt.Println(err)
		return
	}
	mcp, _ := b.Config.ReadFile("launch/mcp.json")
	fmt.Println(strings.Contains(string(mcp), "token-from-a-secret-store"))
	fmt.Println(p.SecretEnv)
	fmt.Println(b.Launch.SecretEnv["TRACKER_TOKEN"] != "")
	// Output:
	// false
	// settings.Secrets{TRACKER_TOKEN:<redacted>}
	// true
}

// ProjectKey names the directory under $CLAUDE_CONFIG_DIR/projects where
// Claude Code keeps a project's transcripts.
func ExampleProjectKey() {
	fmt.Println(settings.ProjectKey("/srv/my app/v1.2"))
	// Output: -srv-my-app-v1-2
}

// DenyTerminalPrompts and CodeMode extend [Unattended] for sessions that
// nobody watches: questions to a person are refused, and the Code Mode
// opt-in dialog is pre-answered.
func ExampleDenyTerminalPrompts() {
	p := settings.Unattended(nil, settings.DenyTerminalPrompts(), settings.CodeMode())
	fmt.Println(p.Session.Permissions.Deny)
	fmt.Println(p.Env[settings.CodeModeEnv])
	// Output:
	// [AskUserQuestion EnterPlanMode]
	// 1
}

// Wrap keeps a status line command and runs it through a wrapper.
func ExampleStatusLine_Wrap() {
	l := &settings.StatusLine{Command: "my-status --short"}
	fmt.Println(l.Wrap("/usr/bin/env", "FOO=1").Command)
	// Output: /usr/bin/env FOO=1 'my-status --short'
}

// A gateway-only profile points Claude Code at one gateway with one token
// and refuses anything that would add another credential or endpoint.
func ExampleAuth_gatewayOnly() {
	p := settings.Profile{
		Auth: settings.Auth{GatewayOnly: true, BaseURL: "https://gateway.example", AuthToken: "child-token"},
		User: settings.Scope{Settings: &settings.Settings{APIKeyHelper: "print-key"}},
		Env:  map[string]string{"HTTPS_PROXY": "http://proxy.example"},
	}
	_, err := p.Render(settings.Layout{ConfigDir: "/srv/run/claude"})
	for _, problem := range settings.Problems(err) {
		fmt.Println(problem.Path, errors.Is(problem, settings.ErrGateway))
	}
	// Output:
	// user.settings.apiKeyHelper true
	// env.HTTPS_PROXY true
}
