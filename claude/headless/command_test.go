package headless_test

import (
	"encoding/json"
	"errors"
	"math"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/claude/headless"
)

// render formats a Command for a golden file: one argument per line.
func render(c headless.Command) []byte {
	var b strings.Builder
	b.WriteString("path: " + c.Path + "\n")
	if c.Dir != "" {
		b.WriteString("dir: " + c.Dir + "\n")
	}
	for _, a := range c.Args {
		b.WriteString("arg: " + a + "\n")
	}
	for _, e := range c.Env {
		b.WriteString("env: " + e + "\n")
	}
	for _, u := range c.Unset {
		b.WriteString("unset: " + u + "\n")
	}
	return []byte(b.String())
}

func TestCommandGolden(t *testing.T) {
	t.Parallel()
	groups := []struct {
		name string
		opts []headless.Option
	}{
		{"default", nil},
		{"prompt", []headless.Option{
			headless.WithSystemPrompt("You are terse."),
			headless.WithSystemPromptFile("/etc/prompt.md"),
			headless.WithAppendSystemPrompt("-starts with a dash"),
			headless.WithAppendSystemPromptFile("/etc/append.md"),
			headless.WithAppendSubagentSystemPrompt("Be brief."),
			headless.WithAppendSubagentSystemPromptFile("/etc/sub.md"),
			headless.WithSystemPromptSnapshot(false),
			headless.WithExcludeDynamicSections(),
		}},
		{"empty-system-prompt", []headless.Option{
			headless.WithSystemPrompt(""),
			headless.WithSystemPromptSnapshot(true),
		}},
		{"tools", []headless.Option{
			headless.WithTools("Read", "Grep"),
			headless.WithAllowedTools("Read", "Bash(git log *)"),
			headless.WithAllowedTools("Grep"),
			headless.WithDisallowedTools("WebFetch"),
			headless.WithPermissionMode(headless.PermissionAcceptEdits),
			headless.WithPermissionPromptTool("mcp__approver__check"),
			headless.WithPermissionPrompts(headless.PromptsNone),
			headless.WithRestricted(),
			headless.WithDisableSlashCommands(),
		}},
		{"no-tools", []headless.Option{headless.WithTools()}},
		{"default-tools", []headless.Option{headless.WithTools("Bash"), headless.WithDefaultTools()}},
		{"session", []headless.Option{
			headless.WithResume("5f0e2b4c-1d3a-4c8e-9b7a-2e6f1c0d9a11"),
			headless.WithForkSession(),
			headless.WithSessionID("aaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee"),
			headless.WithNoSessionPersistence(),
			headless.WithName("nightly review"),
			headless.WithAllowAccountSwitch(),
			headless.WithResumeSessionAt("00000000-0000-4000-8000-000000000002"),
			headless.WithResumeDropsTurn(""),
			headless.WithAwaitInitialize(),
		}},
		{"continue", []headless.Option{headless.WithContinue()}},
		{"model", []headless.Option{
			headless.WithModel("sonnet"),
			headless.WithFallbackModels("haiku", "opus"),
			headless.WithEffort(headless.EffortXHigh),
			headless.WithBetas("context-1m-2025-08-07"),
			headless.WithAutocompact("auto"),
			headless.WithThinking(headless.ThinkingAdaptive),
			headless.WithMaxThinkingTokens(8000),
			headless.WithThinkingDisplay("summarized"),
			headless.WithTaskBudget(50000),
		}},
		{"config", []headless.Option{
			headless.WithSettings("/srv/settings.json"),
			headless.WithSettingsJSON(map[string]any{"model": "haiku"}),
			headless.WithSettingSources(headless.SourceUser, headless.SourceProject),
			headless.WithMCPConfig("/srv/mcp.json", "-odd.json"),
			headless.WithMCPServers(map[string]headless.MCPServer{
				"docs": {Command: "docs-mcp", Args: []string{"--stdio"}, Env: map[string]string{"A": "1"}},
				"web":  {Type: "http", URL: "https://mcp.example.com", Headers: map[string]string{"X": "y"}},
			}),
			headless.WithStrictMCPConfig(),
			headless.WithAgent("reviewer"),
			headless.WithPluginDir("/srv/plugins/a", "/srv/plugins/b.zip"),
			headless.WithPluginURL("https://example.com/p.zip"),
			headless.WithAddDir("/srv/shared"),
			headless.WithBare(),
			headless.WithSafeMode(),
		}},
		{"settings-dash", []headless.Option{headless.WithSettings("-weird.json"), headless.WithSettingSources()}},
		{"output", []headless.Option{
			headless.WithJSONSchema(json.RawMessage(`{"type":"object"}`)),
			headless.WithPartialMessages(),
			headless.WithHookEvents(),
			headless.WithReplayUserMessages(),
			headless.WithForwardSubagentText(),
			headless.WithPromptSuggestions(),
		}},
		{"limits", []headless.Option{headless.WithMaxTurns(3), headless.WithMaxBudgetUSD(0.25)}},
		{"diagnostics", []headless.Option{
			headless.WithDebug("hooks,mcp"),
			headless.WithDebugFile("/tmp/claude-debug.log"),
			headless.WithInit(),
			headless.WithMaintenance(),
		}},
		{"debug-all", []headless.Option{headless.WithDebug("")}},
		{"process", []headless.Option{
			headless.WithBinary("/opt/claude/bin/claude"),
			headless.WithDir("/work/project"),
			headless.WithEnv("LANG", "C.UTF-8"),
			headless.WithEnv("LANG", "en_US.UTF-8"),
			headless.WithAPIKey("sk-test"),
			headless.WithOAuthToken("oat-test"),
			headless.WithConfigDir("/srv/claude"),
			headless.WithoutEnv("DISABLE_AUTOUPDATER", "HTTP_PROXY"),
			headless.WithEnv("CLAUDECODE", "1"),
			headless.WithArgs("--brief", "--future-flag=x"),
			nil,
		}},
	}
	for _, g := range groups {
		t.Run(g.name, func(t *testing.T) {
			t.Parallel()
			cmd, err := headless.New(g.opts...).Command()
			if err != nil {
				t.Fatal(err)
			}
			golden(t, filepath.Join("args", g.name+".golden"), render(cmd))
		})
	}
}

func TestCommandPerCallOverridesClient(t *testing.T) {
	t.Parallel()
	c := headless.New(headless.WithModel("opus"), headless.WithAllowedTools("Read"))
	cmd, err := c.Command(headless.WithModel("haiku"), headless.WithAllowedTools("Grep"))
	if err != nil {
		t.Fatal(err)
	}
	s := cmd.String()
	if !strings.Contains(s, "--model=haiku") || strings.Contains(s, "opus") || !strings.Contains(s, "--allowedTools=Read,Grep") {
		t.Fatalf("Command = %s", s)
	}
	var zero headless.Client
	if cmd, err := zero.Command(); err != nil || cmd.Path != headless.DefaultBinary {
		t.Fatalf("zero Client Command = %v, %v", cmd, err)
	}
}

func TestCommandEnvOrder(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		opts      []headless.Option
		wantEnv   []string
		wantUnset []string
	}{
		{
			name:      "defaults",
			wantEnv:   []string{"DISABLE_AUTOUPDATER=1"},
			wantUnset: []string{"CLAUDECODE"},
		},
		{
			name: "without then with",
			opts: []headless.Option{
				headless.WithoutEnv("ANTHROPIC_API_KEY"),
				headless.WithAPIKey("sk-test"),
			},
			wantEnv:   []string{"DISABLE_AUTOUPDATER=1", "ANTHROPIC_API_KEY=sk-test"},
			wantUnset: []string{"CLAUDECODE", "ANTHROPIC_API_KEY"},
		},
		{
			name: "with then without",
			opts: []headless.Option{
				headless.WithAPIKey("sk-test"),
				headless.WithoutEnv("ANTHROPIC_API_KEY"),
			},
			wantEnv:   []string{"DISABLE_AUTOUPDATER=1", "ANTHROPIC_API_KEY=sk-test"},
			wantUnset: []string{"CLAUDECODE", "ANTHROPIC_API_KEY"},
		},
		{
			name:      "without drops default",
			opts:      []headless.Option{headless.WithoutEnv("DISABLE_AUTOUPDATER")},
			wantEnv:   []string{},
			wantUnset: []string{"CLAUDECODE", "DISABLE_AUTOUPDATER"},
		},
		{
			name: "with replaces default",
			opts: []headless.Option{
				headless.WithEnv("DISABLE_AUTOUPDATER", "0"),
				headless.WithoutEnv("DISABLE_AUTOUPDATER"),
			},
			wantEnv:   []string{"DISABLE_AUTOUPDATER=0"},
			wantUnset: []string{"CLAUDECODE", "DISABLE_AUTOUPDATER"},
		},
		{
			name: "with undoes default unset",
			opts: []headless.Option{headless.WithEnv("CLAUDECODE", "1")},
			wantEnv: []string{
				"DISABLE_AUTOUPDATER=1", "CLAUDECODE=1",
			},
			wantUnset: []string{"CLAUDECODE"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cmd, err := headless.New(tt.opts...).Command()
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(cmd.Env, tt.wantEnv) || !slices.Equal(cmd.Unset, tt.wantUnset) {
				t.Fatalf("Env = %q, Unset = %q; want %q, %q", cmd.Env, cmd.Unset, tt.wantEnv, tt.wantUnset)
			}
		})
	}
}

func TestCommandInvalidOptions(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		opt  []headless.Option
	}{
		{"session id", []headless.Option{headless.WithSessionID("nope")}},
		{"session id bad hex", []headless.Option{headless.WithSessionID("gaaaaaaa-bbbb-4ccc-8ddd-eeeeeeeeeeee")}},
		{"session id bad dash", []headless.Option{headless.WithSessionID("aaaaaaaa_bbbb-4ccc-8ddd-eeeeeeeeeeee")}},
		{"binary", []headless.Option{headless.WithBinary("")}},
		{"env name", []headless.Option{headless.WithEnv("A=B", "x")}},
		{"empty env name", []headless.Option{headless.WithEnv("", "x")}},
		{"line size", []headless.Option{headless.WithMaxLineSize(0)}},
		{"grace", []headless.Option{headless.WithShutdownGrace(0)}},
		{"buffer", []headless.Option{headless.WithMessageBuffer(0)}},
		{"turns", []headless.Option{headless.WithMaxTurns(0)}},
		{"budget", []headless.Option{headless.WithMaxBudgetUSD(-1)}},
		{"budget nan", []headless.Option{headless.WithMaxBudgetUSD(math.NaN())}},
		{"budget inf", []headless.Option{headless.WithMaxBudgetUSD(math.Inf(1))}},
		{"thinking tokens", []headless.Option{headless.WithMaxThinkingTokens(0)}},
		{"task budget", []headless.Option{headless.WithTaskBudget(-5)}},
		{"schema", []headless.Option{headless.WithJSONSchema(json.RawMessage(`{`))}},
		{"settings json", []headless.Option{headless.WithSettingsJSON(make(chan int))}},
		{"continue and resume", []headless.Option{headless.WithContinue(), headless.WithResume("x")}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := headless.New().Command(tt.opt...)
			if !errors.Is(err, headless.ErrInvalidOption) {
				t.Fatalf("Command error = %v, want ErrInvalidOption", err)
			}
		})
	}
}

func TestNewSessionID(t *testing.T) {
	t.Parallel()
	seen := map[string]bool{}
	for range 100 {
		id := headless.NewSessionID()
		if _, err := headless.New().Command(headless.WithSessionID(id)); err != nil {
			t.Fatalf("NewSessionID() = %q is not accepted: %v", id, err)
		}
		if id[14] != '4' || !strings.ContainsRune("89ab", rune(id[19])) {
			t.Fatalf("NewSessionID() = %q is not a version 4 UUID", id)
		}
		if seen[id] {
			t.Fatalf("duplicate %q", id)
		}
		seen[id] = true
	}
}
