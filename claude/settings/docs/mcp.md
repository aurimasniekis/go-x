---
title: MCP servers
weight: 30
summary: "Give a launch MCP servers: session and project configuration, transports, approval, secrets as variable references, and permission rules for their tools."
---

`MCPServer` and `MCPConfig` describe MCP servers the way `.mcp.json` and
`--mcp-config` files do. A profile can carry them in two places, and the
choice decides who else sees them and whether they need approval.

## Session servers or project servers

```go
p := settings.Profile{
    // launch/mcp.json, passed with --mcp-config: this launch only.
    MCP: settings.MCPConfig{Servers: map[string]settings.MCPServer{
        "tracker": {
            Type:    settings.TransportHTTP,
            URL:     "https://tracker.example.com/mcp",
            Headers: map[string]string{"Authorization": "Bearer ${TRACKER_TOKEN}"},
        },
    }},
    // Only the servers above load; every other MCP configuration is ignored.
    StrictMCP: true,
}
```

- **`Profile.MCP`** is written to `launch/mcp.json` in the config
  directory and passed with `--mcp-config`. These servers load without a
  prompt. An empty `MCP` writes no file and passes no flag.
- **`StrictMCP`** passes `--strict-mcp-config`, so servers from settings
  and `.mcp.json` files do not load, only the `--mcp-config` ones. Use it
  whenever the target may have servers configured that this launch should
  not see. Plugins installed in the config directory still load; a new,
  empty `ConfigDir` keeps them out.
- **`Project.MCP`** becomes `.mcp.json` at the project root, replacing the
  file. Claude Code treats project servers as untrusted: they are listed as
  pending and never started until approved. Approve them with
  `EnabledMCPJSONServers` (by name) or `EnableAllProjectMCPServers` in a
  scope you control, such as `Project.LocalSettings` or `Session`;
  `DisabledMCPJSONServers` rejects them.

```go
p.Project = &settings.ProjectScope{
    MCP: &settings.MCPConfig{Servers: map[string]settings.MCPServer{
        "docs": {Type: settings.TransportHTTP, URL: "https://docs.example.com/mcp"},
    }},
    LocalSettings: &settings.Settings{EnabledMCPJSONServers: []string{"docs"}},
}
```

Like a project `CLAUDE.md`, a project `.mcp.json` is written whole and
removed when the profile drops it, which matters in a repository that
tracks its own `.mcp.json`. Prefer `Profile.MCP` there.

## Transports

`Type` selects the transport, and each transport has its own fields.
Setting a field of the other kind is an `ErrConflict`:

| Type | Required | Optional |
| ---- | -------- | -------- |
| `TransportStdio` or empty | `Command` | `Args`, `Env` |
| `TransportHTTP`, `TransportSSE`, `TransportWS` | `URL` | `Headers`, `HeadersHelper` |

Every server also takes `Timeout` (tool-call timeout in milliseconds) and
`AlwaysLoad` (load its tools up front instead of on demand). Keys without a
typed field, such as `oauth`, go in `Extra`.

The most common mistake is a remote server without a `Type`: an empty type
means stdio, so `{URL: "https://..."}` reports both a missing `command` and
a `url` that stdio servers do not have.

Server names are letters, digits, `_` and `-`. `MergeProfiles` replaces a
server whole by name, so an overlay can swap one definition for another
but not change a single field of it.

## Secrets: reference, do not embed

Claude Code expands `${VAR}` and `${VAR:-default}` in `Command`, `Args`,
`Env`, `URL` and `Headers` from its own environment when it starts a
server. Write the reference into the configuration and deliver the value
through the process environment, so it never lands in a file, a command
line or a log:

```go
p.MCP.Servers["tracker"] = settings.MCPServer{
    Command: "tracker-mcp",
    Env:     map[string]string{"TOKEN": "${TRACKER_TOKEN}"},
}
p.SecretEnv = settings.Secrets{"TRACKER_TOKEN": trackerToken}
```

`Render` puts `Profile.SecretEnv` into `Launch.SecretEnv`, next to the
`Auth` credential, and checks the names like `Auth`'s: a credential
variable, `CLAUDE_CONFIG_DIR` or a name also in `Profile.Env` is an
`ErrConflict`. `Launch.Command` and `Launch.Environ` pass `SecretEnv` like
`Env`, and a printed `Profile`, `Secrets` or `Launch` redacts the values.
`Launch.SecretEnv` is never nil, so a secret known only after `Render` can
be added to it directly. Do not put the value in `Profile.Env` instead:
`Launch.Env` is meant to be logged and persisted. See
[Launching and secrets](launch.md).

A stdio server's own `Env` takes references too:

```go
bridge := settings.MCPServer{
    Command: "/usr/local/bin/bridge",
    Args:    []string{"serve", "--workspace", "/srv/work"},
    Env:     map[string]string{"BRIDGE_TOKEN": "${BRIDGE_TOKEN}"},
}
```

`HeadersHelper` is the alternative for headers that change: a shell command
that prints the headers as a JSON object when Claude Code connects.

## Allowing the tools

MCP tools are named `mcp__<server>__<tool>`. Allow rules may use a tool-name
glob after the server, and nowhere else:

```go
s.Permissions = &settings.Permissions{
    Allow: []settings.PermissionRule{
        "mcp__tracker__*",   // every tool of the tracker server
        "mcp__docs__search", // one tool
    },
    Deny: []settings.PermissionRule{"mcp__tracker__delete_issue"},
}
```

`mcp__*` and `mcp__tracker*` are rejected (`ErrRuleSyntax`), and so is an
`mcp__` rule with a specifier in parentheses, which settings files ignore.

## Servers for one agent

An `Agent` can bring its own servers in `MCPServers`: each entry is raw
JSON, either the name of a server configured elsewhere or an object holding
one definition. Agents and hooks can also reach servers by name: a hook of
type `HookMCPTool` names its `Server` and `Tool`.

```go
triager := settings.Agent{
    Name:        "triager",
    Description: "Triages new issues",
    MCPServers: []json.RawMessage{
        json.RawMessage(`"tracker"`),
        json.RawMessage(`{"search":{"type":"http","url":"https://search.example.com/mcp"}}`),
    },
    Prompt: "Label and prioritize the issue.",
}
```

## Reading and checking existing files

`ParseMCPConfig` reads an `.mcp.json`, keeping unknown keys, and
`MCPConfig.Validate` checks one on its own. Validation returns every
problem joined, with paths such as `mcpServers.docs.url`; see
[Validation and errors](validation.md).

```go
c, err := settings.ParseMCPConfig(data)
if err != nil {
    return err // wraps ErrSyntax
}
for _, problem := range settings.Problems(c.Validate()) {
    log.Printf("%s: %v", problem.Path, problem.Err)
}
```
