package settings_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/claude/settings"
)

func TestAgentRender(t *testing.T) {
	t.Parallel()
	hooks := settings.Hooks{}
	hooks.Add(settings.HookPreToolUse, "Bash", settings.Hook{Type: settings.HookCommand, Command: "check"})
	a := settings.Agent{
		Name:            "reviewer",
		Description:     "Reviews code: diffs & tests",
		Tools:           []string{"Read", "Grep"},
		DisallowedTools: []string{"Bash(git push *)"},
		Model:           "opus",
		PermissionMode:  settings.ModePlan,
		MaxTurns:        5,
		Skills:          []string{"style"},
		MCPServers:      []json.RawMessage{json.RawMessage(`"github"`), json.RawMessage(`{"local":{"command":"srv"}}`)},
		Hooks:           hooks,
		Memory:          "project",
		Effort:          "high",
		Isolation:       "worktree",
		Color:           "blue",
		InitialPrompt:   "start",
		Background:      true,
		OmitClaudeMD:    true,
		Frontmatter:     map[string]any{"experimental": map[string]string{"cacheTtl": "1h"}},
		Prompt:          "You review code.",
	}
	got, err := a.Render()
	if err != nil {
		t.Fatal(err)
	}
	want := `---
name: "reviewer"
description: "Reviews code: diffs & tests"
tools: ["Read","Grep"]
disallowedTools: ["Bash(git push *)"]
model: "opus"
permissionMode: "plan"
maxTurns: 5
skills: ["style"]
mcpServers: ["github",{"local":{"command":"srv"}}]
hooks: {"PreToolUse":[{"hooks":[{"command":"check","type":"command"}],"matcher":"Bash"}]}
memory: "project"
effort: "high"
isolation: "worktree"
color: "blue"
initialPrompt: "start"
background: true
omitClaudeMd: true
experimental: {"cacheTtl":"1h"}
---
You review code.
`
	if string(got) != want {
		t.Fatalf("Render =\n%s\nwant\n%s", got, want)
	}
}

func TestMarkdownRender(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		render func() ([]byte, error)
		want   string
	}{
		{
			name: "skill",
			render: settings.Skill{
				Name: "deploy", Description: "Deploys", WhenToUse: "ship it", ArgumentHint: "[env]", Model: "sonnet",
				AllowedTools: []string{"Bash(make *)"}, DisableModelInvocation: true, UserInvocable: new(false),
				Paths: []string{"deploy/**"}, Frontmatter: map[string]any{"license": "MIT"}, Body: "Run make deploy.",
			}.Render,
			want: "---\nname: \"deploy\"\ndescription: \"Deploys\"\nwhen_to_use: \"ship it\"\nargument-hint: \"[env]\"\nmodel: \"sonnet\"\nallowed-tools: [\"Bash(make *)\"]\ndisable-model-invocation: true\nuser-invocable: false\npaths: [\"deploy/**\"]\nlicense: \"MIT\"\n---\nRun make deploy.\n",
		},
		{
			name:   "command",
			render: settings.Command{Name: "git/commit", Description: "Commit", ArgumentHint: "[msg]", Model: "haiku", AllowedTools: []string{"Bash(git *)"}, Body: "Commit $ARGUMENTS"}.Render,
			want:   "---\ndescription: \"Commit\"\nargument-hint: \"[msg]\"\nmodel: \"haiku\"\nallowed-tools: [\"Bash(git *)\"]\n---\nCommit $ARGUMENTS\n",
		},
		{
			// JSON strings are YAML double-quoted scalars: <, > and & stay as
			// they are, without \u escapes.
			name:   "command with angle brackets",
			render: settings.Command{Name: "fixup", ArgumentHint: "<commit> [--amend] & <msg>", Body: "Fix up $1."}.Render,
			want:   "---\nargument-hint: \"<commit> [--amend] & <msg>\"\n---\nFix up $1.\n",
		},
		{
			name:   "output style",
			render: settings.OutputStyle{Name: "terse", Description: "Short answers", KeepCodingInstructions: true, Body: "Be brief."}.Render,
			want:   "---\nname: \"terse\"\ndescription: \"Short answers\"\nkeep-coding-instructions: true\n---\nBe brief.\n",
		},
		{
			name:   "rule with paths",
			render: settings.RuleFile{Name: "go/style", Paths: []string{"**/*.go"}, Body: "Use gofumpt."}.Render,
			want:   "---\npaths: [\"**/*.go\"]\n---\nUse gofumpt.\n",
		},
		{
			name:   "rule without paths",
			render: settings.RuleFile{Name: "always", Body: "Be careful."}.Render,
			want:   "Be careful.\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := tt.render()
			if err != nil {
				t.Fatal(err)
			}
			if string(got) != tt.want {
				t.Fatalf("Render =\n%q\nwant\n%q", got, tt.want)
			}
		})
	}
}

func TestMarkdownValidate(t *testing.T) {
	t.Parallel()
	ok := settings.Agent{Name: "a", Description: "d"}
	agent := func(f func(*settings.Agent)) func() ([]byte, error) {
		a := ok
		f(&a)
		return a.Render
	}
	tests := []struct {
		name     string
		render   func() ([]byte, error)
		wantPath string
		wantErr  error
	}{
		{name: "agent name required", render: agent(func(a *settings.Agent) { a.Name = "" }), wantPath: "name", wantErr: settings.ErrInvalid},
		{name: "agent name colon", render: agent(func(a *settings.Agent) { a.Name = "p:r" }), wantPath: "name", wantErr: settings.ErrInvalid},
		{name: "agent name dash", render: agent(func(a *settings.Agent) { a.Name = "-r" }), wantPath: "name", wantErr: settings.ErrInvalid},
		{name: "agent name long", render: agent(func(a *settings.Agent) { a.Name = strings.Repeat("a", 257) }), wantPath: "name", wantErr: settings.ErrInvalid},
		{name: "agent description", render: agent(func(a *settings.Agent) { a.Description = " " }), wantPath: "description", wantErr: settings.ErrInvalid},
		{name: "agent mode", render: agent(func(a *settings.Agent) { a.PermissionMode = "x" }), wantPath: "permissionMode", wantErr: settings.ErrInvalid},
		{name: "agent turns", render: agent(func(a *settings.Agent) { a.MaxTurns = -1 }), wantPath: "maxTurns", wantErr: settings.ErrInvalid},
		{name: "agent memory", render: agent(func(a *settings.Agent) { a.Memory = "global" }), wantPath: "memory", wantErr: settings.ErrInvalid},
		{name: "agent color", render: agent(func(a *settings.Agent) { a.Color = "black" }), wantPath: "color", wantErr: settings.ErrInvalid},
		{name: "agent mcp json", render: agent(func(a *settings.Agent) { a.MCPServers = []json.RawMessage{json.RawMessage(`{`)} }), wantPath: "mcpServers[0]", wantErr: settings.ErrSyntax},
		{name: "agent mcp shape", render: agent(func(a *settings.Agent) { a.MCPServers = []json.RawMessage{json.RawMessage(`1`)} }), wantPath: "mcpServers[0]", wantErr: settings.ErrInvalid},
		{name: "agent hooks", render: agent(func(a *settings.Agent) { a.Hooks = settings.Hooks{"Nope": nil} }), wantPath: "hooks.Nope", wantErr: settings.ErrUnknownHookEvent},
		{name: "agent frontmatter typed", render: agent(func(a *settings.Agent) { a.Frontmatter = map[string]any{"model": "x"} }), wantPath: "frontmatter.model", wantErr: settings.ErrConflict},
		{name: "agent frontmatter key", render: agent(func(a *settings.Agent) { a.Frontmatter = map[string]any{"a b": 1} }), wantPath: `frontmatter["a b"]`, wantErr: settings.ErrInvalid},
		{name: "agent frontmatter value", render: agent(func(a *settings.Agent) { a.Frontmatter = map[string]any{"x": make(chan int)} }), wantPath: "frontmatter.x", wantErr: settings.ErrInvalid},
		{name: "skill name", render: settings.Skill{Name: "Deploy"}.Render, wantPath: "name", wantErr: settings.ErrInvalid},
		{name: "skill file", render: settings.Skill{Name: "d", Files: map[string]settings.File{"../x": {}}}.Render, wantPath: `files["../x"]`, wantErr: settings.ErrPath},
		{name: "skill reserved file", render: settings.Skill{Name: "d", Files: map[string]settings.File{"SKILL.md": {}}}.Render, wantPath: `files["SKILL.md"]`, wantErr: settings.ErrPath},
		{name: "skill file apply", render: settings.Skill{Name: "d", Files: map[string]settings.File{"x": {Apply: settings.ApplyOwnKeys}}}.Render, wantPath: "files.x", wantErr: settings.ErrInvalid},
		{name: "command name", render: settings.Command{Name: "x.md"}.Render, wantPath: "name", wantErr: settings.ErrPath},
		{name: "output style name", render: settings.OutputStyle{Name: "a/b"}.Render, wantPath: "name", wantErr: settings.ErrPath},
		{name: "rule name", render: settings.RuleFile{Name: "/abs"}.Render, wantPath: "name", wantErr: settings.ErrPath},
		{name: "rule glob", render: settings.RuleFile{Name: "r", Paths: []string{""}}.Render, wantPath: "paths[0]", wantErr: settings.ErrInvalid},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := tt.render()
			ps := settings.Problems(err)
			if len(ps) != 1 || ps[0].Path != tt.wantPath || !errors.Is(ps[0], tt.wantErr) {
				t.Fatalf("Render error = %v, want one problem at %q wrapping %v", err, tt.wantPath, tt.wantErr)
			}
		})
	}
}
