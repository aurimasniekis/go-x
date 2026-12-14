# claude/headless

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/claude/headless.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/claude/headless)

Run Claude Code in print mode (claude -p) locally, over SSH or in containers: one-shot queries, streaming sessions, the control protocol and permission, hook and MCP callbacks.

## Install

```sh
go get github.com/aurimasniekis/go-x/claude/headless@latest
```

## Usage

`Run` sends one prompt and returns the final result. The zero `Client` runs
`claude` from this machine's `PATH`:

```go
var client headless.Client

res, err := client.Run(ctx, "Summarize README.md in one sentence",
    headless.WithModel("haiku"),
    headless.WithAllowedTools("Read"),
    headless.WithMaxTurns(3),
    headless.WithMaxBudgetUSD(0.25),
)
var re *headless.ResultError
if errors.As(err, &re) {
    return fmt.Errorf("%s: %v", re.Subtype, re.Errors) // error_max_turns, ...
} else if err != nil {
    return err // *ExitError, ErrNotFound, ctx.Err(), ...
}
fmt.Println(res.Result, res.TotalCostUSD, res.SessionID)
```

`Query` yields every message as it arrives. Unknown message types decode
to `*headless.Unknown`, and every message keeps its exact line in `Raw()`:

```go
for m, err := range client.Query(ctx, "Fix the failing test", headless.WithPartialMessages()) {
    if err != nil {
        return err // ctx ending or breaking out stops claude gracefully
    }
    switch m := m.(type) {
    case *headless.StreamEvent:
        if text, ok := m.TextDelta(); ok {
            fmt.Print(text)
        }
    case *headless.AssistantMessage:
        for _, use := range m.ToolUses() {
            log.Println("tool:", use.Name)
        }
    case *headless.Result:
        log.Println("cost:", m.TotalCostUSD)
    }
}
```

### Sessions

`Start` keeps claude running for any number of turns and exposes the
control protocol:

```go
s, err := client.Start(ctx, headless.WithPermissionMode(headless.PermissionAcceptEdits))
if err != nil {
    return err
}
defer s.Close()

res, err := s.Ask(ctx, "Create hello.go")       // send and read one turn
err = s.SetModel(ctx, "opus")
s.SendText(ctx, "Now add a test")
for m, err := range s.Turn(ctx) { /* ... */ }    // messages up to the result
turn, err := s.ReadTurn(ctx)                       // messages, text, thinking, timings, turn cost
_, err = s.Interrupt(ctx, false)                 // stop a running turn
servers, err := s.MCPStatus(ctx)
```

Resume later with `WithResume(res.SessionID)`, or fix the ID up front with
`WithSessionID(headless.NewSessionID())`.

### Remote targets

`WithHost` runs claude through a
[hostexec](https://pkg.go.dev/github.com/aurimasniekis/go-x/hostexec) Host:
over SSH, or in a Docker or Podman container. Secrets travel in the
environment, never on a command line, and stopping reaches the remote
process group:

```go
h, err := hostexec.SSH("build-1")                  // or hostexec.Docker("agent")
if err != nil {
    return err
}
defer h.Close()

client := headless.New(
    headless.WithHost(h),
    headless.WithAPIKey(key),                      // or WithOAuthToken
    headless.WithDir("/srv/project"),
)
res, err := client.Run(ctx, "Run the tests and report failures")
```

`WithConfigFS` copies a configuration directory (settings, `CLAUDE.md`,
agents, skills) to the target and points `CLAUDE_CONFIG_DIR` at it;
`WithFiles` copies a workspace. An empty target means a temporary
directory, removed when claude exits:

```go
res, err := client.Run(ctx, "Review main.go",
    headless.WithConfigFS(configFS, ""),
    headless.WithFiles("", workspaceFS),           // claude runs in it
    headless.WithSettingSources(headless.SourceUser),
)
```

Sessions are stored in the configuration directory, so resuming needs the
same directory on the same target: give `WithConfigFS` a path, then use
`WithConfigDir` for later runs.

### Permissions, hooks and MCP servers

Callbacks run in this process while claude works:

```go
res, err := client.Run(ctx, "Clean up the build",
    headless.WithPermissionHandler(func(ctx context.Context, r headless.PermissionRequest) (headless.PermissionDecision, error) {
        if r.ToolName == "Bash" && strings.Contains(string(r.Input), "rm -rf") {
            return headless.Deny("Do not delete files.", false), nil
        }
        return headless.Allow(nil), nil
    }),
    headless.WithHook(headless.HookPostToolUse, "Write|Edit", func(ctx context.Context, in headless.HookInput) (headless.HookOutput, error) {
        log.Printf("%s changed %s", in.ToolName, in.ToolInput)
        return headless.HookOutput{}, nil
    }),
    headless.WithSDKMCPServer("tickets", ticketsHandler), // raw JSON-RPC, tools appear as mcp__tickets__*
)
```

`WithSDKMCPServer` shares one handler between every session the option
applies to. A handler that also implements `MCPSessionFactory` gets a
handler of its own per session instead: `NewMCPSession` runs on the
session's first message for the server, receives a function that sends the
server's notifications to the CLI, and its result is closed (if it is an
`io.Closer`) when the session ends. The
[mcpbridge](https://pkg.go.dev/github.com/aurimasniekis/go-x/mcpbridge)
module serves a server built with the official MCP Go SDK this way:

```go
server := mcp.NewServer(&mcp.Implementation{Name: "app", Version: "v1"}, nil)
mcp.AddTool(server, &mcp.Tool{Name: "lookup", Description: "Look up a ticket"}, lookup)
res, err := client.Run(ctx, "What is ticket 42 about?",
    headless.WithSDKMCPServer("app", mcpbridge.New(server)), // tools appear as mcp__app__*
)
```

### Testing

The `headlesstest` package is a scripted fake claude, so code using this
package is tested without a CLI, network or costs:

```go
func TestMain(m *testing.M) {
    headlesstest.Main()
    os.Exit(m.Run())
}

func TestSummary(t *testing.T) {
    fake, err := headlesstest.New(headlesstest.Script{headlesstest.Serve()})
    if err != nil {
        t.Fatal(err)
    }
    defer fake.Close()
    client := headless.New(headless.WithBinary(fake.Path()))
    res, err := client.Run(t.Context(), "hi") // res.Result == "echo: hi"
}
```

### CLI versions

The package needs Claude Code 2.1.259 or later (`MinimumVersion`) and is
tested against 2.1.346 (`TestedVersion`). Nothing checks the version unless
you ask with `WithMinVersion`. By default claude runs with
`DISABLE_AUTOUPDATER=1` and without `CLAUDECODE`.

| Option | Flag | Since |
| ------ | ---- | ----- |
| `WithSystemPrompt`, `WithSystemPromptFile` | `--system-prompt`, `--system-prompt-file` | 2.1.259 |
| `WithAppendSystemPrompt`, `WithAppendSystemPromptFile` | `--append-system-prompt`, `--append-system-prompt-file` | 2.1.259 |
| `WithAppendSubagentSystemPrompt`, `...File` | `--append-subagent-system-prompt`, `...-file` | 2.1.259 |
| `WithSystemPromptSnapshot`, `WithExcludeDynamicSections` | `--system-prompt-snapshot`, `--exclude-dynamic-system-prompt-sections` | 2.1.259 |
| `WithTools`, `WithDefaultTools` | `--tools` | 2.1.259 |
| `WithAllowedTools`, `WithDisallowedTools` | `--allowedTools`, `--disallowedTools` | 2.1.259 |
| `WithPermissionMode` | `--permission-mode` | 2.1.259 |
| `WithPermissionPromptTool`, `WithPermissionHandler` | `--permission-prompt-tool` | 2.1.259 |
| `WithPermissionPrompts` | `--permission-prompts` | 2.1.259 |
| `WithRestricted`, `WithDisableSlashCommands` | `--restricted`, `--disable-slash-commands` | 2.1.259 |
| `WithResume`, `WithContinue`, `WithForkSession` | `--resume`, `--continue`, `--fork-session` | 2.1.259 |
| `WithSessionID`, `WithNoSessionPersistence`, `WithName` | `--session-id`, `--no-session-persistence`, `--name` | 2.1.259 |
| `WithAllowAccountSwitch` | `--allow-account-switch` | 2.1.341 |
| `WithModel`, `WithFallbackModels`, `WithEffort` | `--model`, `--fallback-model`, `--effort` | 2.1.259 |
| `WithBetas`, `WithAutocompact` | `--betas`, `--autocompact` | 2.1.259 |
| `WithSettings`, `WithSettingsJSON`, `WithSettingSources` | `--settings`, `--setting-sources` | 2.1.259 |
| `WithMCPConfig`, `WithMCPServers`, `WithSDKMCPServer`, `WithStrictMCPConfig` | `--mcp-config`, `--strict-mcp-config` | 2.1.259 |
| `WithAgent`, `WithPluginDir`, `WithPluginURL`, `WithAddDir` | `--agent`, `--plugin-dir`, `--plugin-url`, `--add-dir` | 2.1.259 |
| `WithBare`, `WithSafeMode` | `--bare`, `--safe-mode` | 2.1.259 |
| `WithJSONSchema`, `WithPartialMessages`, `WithHookEvents` | `--json-schema`, `--include-partial-messages`, `--include-hook-events` | 2.1.259 |
| `WithReplayUserMessages`, `WithForwardSubagentText`, `WithPromptSuggestions` | `--replay-user-messages`, `--forward-subagent-text`, `--prompt-suggestions` | 2.1.259 |
| `WithMaxTurns`, `WithMaxBudgetUSD` | `--max-turns`, `--max-budget-usd` | 2.1.259 |
| `WithDebug`, `WithDebugFile`, `WithInit`, `WithMaintenance` | `--debug`, `--debug-file`, `--init`, `--maintenance` | 2.1.259 |
| Experimental: `WithResumeSessionAt`, `WithResumeDropsTurn`, `WithAwaitInitialize` | `--resume-session-at`, `--resume-drops-turn`, `--await-initialize` | undocumented |
| Experimental: `WithThinking`, `WithMaxThinkingTokens`, `WithThinkingDisplay`, `WithTaskBudget` | `--thinking`, `--max-thinking-tokens`, `--thinking-display`, `--task-budget` | undocumented |

"2.1.259" means the flag works with every supported CLI; older
introductions are not tracked. Experimental options use flags the official
SDKs pass but `claude --help` does not list; they may change with any CLI
release. `WithArgs` passes any other flag. Interrupt receipts need the
`interrupt_receipt_v1` capability (2.1.205). `WithAgents` and hooks travel
in the initialize request rather than as flags.

## Links

- [API reference](https://pkg.go.dev/github.com/aurimasniekis/go-x/claude/headless)
- [Claude Code CLI reference](https://code.claude.com/docs/en/cli-reference)
- [Headless mode](https://code.claude.com/docs/en/headless)
- [hostexec](https://pkg.go.dev/github.com/aurimasniekis/go-x/hostexec)

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
