---
title: Launching Codex
weight: 10
summary: "What a Profile renders: -c overrides for providers and MCP servers, flags, environment, skills, and why no secret reaches the command line."
---

`Render` does no I/O. It returns a `Bundle`; `Bundle.Launch()` is the plain
data a process runner needs: `Argv`, `Env`, `SecretEnv` and `Files`.

## Command line

`Argv` starts with the binary (`Layout.Binary`, default `codex`) followed by
the configuration, always in this order:

1. `Profile.Extra` as `-c <dotted.key>=<value>`, sorted by key.
2. `model_providers.<id>.*` for each entry of `Profile.Providers`.
3. `mcp_servers.<name>.*` for each entry of `Profile.MCPServers`.
4. `-c model_provider="<id>"`.
5. `-c features.shell_snapshot=false`: Codex's shell snapshot would copy the
   run's whole environment, tokens included, into `CODEX_HOME/shell_snapshots`.
   It comes after `Extra` so nothing in `Extra` can turn it back on.
6. `-m`, `-s`, `-a` and `--add-dir`.

Append subcommands and run flags after it: `resume <id>`, `exec`, and the
prompt after `--`. The values are TOML: strings are quoted and escaped, and a
key segment with characters outside letters, digits, `_` and `-` is quoted
(`projects."/srv/x".trust_level`). Codex parses each `-c` value as TOML.

## Providers and MCP servers

```go
settings.Profile{
    Provider: "gw",
    Providers: map[string]settings.ModelProvider{
        "gw": {Name: "Gateway", BaseURL: "https://gw.example.com/v1",
            WireAPI: "responses", EnvKey: "GW_TOKEN"},
    },
    SecretEnv: map[string]string{"GW_TOKEN": token},
    Auth:      settings.Auth{Clear: true},
}
```

With a provider whose `EnvKey` carries the credential, Codex needs no
`auth.json`; `Auth.Clear` makes `Apply` remove a leftover one. An MCP server
is either a stdio `Command` or a `URL`. A stdio server inherits secrets by
variable name (`EnvVars`), a URL server reads its bearer token from
`BearerTokenEnv`; neither puts the value on the command line.

## What stays out of argv

- `Auth.APIKey` is written to `auth.json` (`{"auth_mode":"apikey",...}`,
  mode 0600), as `codex login --with-api-key` does. Interactive Codex ignores
  `OPENAI_API_KEY` in its environment, so a file is required.
- `Profile.SecretEnv` goes to `Launch.SecretEnv`.
- `Launch.String` and `%#v` redact secrets and show only file paths.

Values in `Extra`, `MCPServer.Env` and provider `Headers` are on the command
line (visible in the process list): keep them non-secret.

## Skills

Each `Skill` becomes `skills/<name>/SKILL.md` with `name` and `description`
front matter, plus its extra `Files` (mode 0644, or 0755 when listed in
`Executable`).

## Errors

Invalid input (a bad name, both `Command` and `URL`, an unsupported `Extra`
value) returns an error wrapping `ErrInvalid`.
