---
title: Launching and secrets
weight: 50
summary: "Start Claude Code with a rendered Launch through hostexec, os/exec, claude/headless or a terminal runtime, and keep credentials out of files, command lines and logs."
---

`Render` returns a `Launch` next to the files: the flags and environment
that make Claude Code use the configuration. It is plain data, so any way
of starting a process can consume it. This guide shows the common ones and
explains how credentials travel.

## What a Launch holds

```go
type Launch struct {
    Args      []string          // configuration flags, in a fixed order
    Env       map[string]string // CLAUDE_CONFIG_DIR and Profile.Env: safe to log
    SecretEnv map[string]string // Auth and Profile.SecretEnv: never log, persist or put on a command line
    Unset     []string          // inherited variables to remove first
}
```

**`Args`** holds only configuration flags, in this order: `--settings`,
`--setting-sources`, `--mcp-config`, `--strict-mcp-config`, the system
prompt flag, `--add-dir` and `--plugin-dir`. Append run flags after them
(`-p`, `--output-format`, `--resume`, `--permission-mode`, ...), then `--`,
then the prompt. The `--` matters: `--add-dir` and `--mcp-config` accept
several values and would take a bare prompt as one of them.

**`Env`** sets `CLAUDE_CONFIG_DIR` to `Layout.ConfigDir`, plus
`Profile.Env` (for example `DISABLE_AUTOUPDATER` from `Unattended`).

**`SecretEnv`** holds the variables of `Profile.Auth` and
`Profile.SecretEnv`, and nothing else. Like `Env`, it is never nil, so
values known only after `Render` can be added to it.

**`Unset`** always names the variables an enclosing Claude Code session
sets (`CLAUDECODE`, `CLAUDE_CODE_ENTRYPOINT`, `CLAUDE_CODE_SSE_PORT`,
`CLAUDE_CODE_CHILD_SESSION`, `CLAUDE_PID`, `CLAUDE_EFFORT`,
`CLAUDE_CODE_SIMPLE`, `CLAUDE_CODE_SAFE_MODE`), so a program that itself
runs inside Claude Code starts an ordinary session rather than a nested
one. With an `Auth` it also names the credential and provider variables
that would override it: `ANTHROPIC_API_KEY`, `ANTHROPIC_AUTH_TOKEN`,
`ANTHROPIC_BASE_URL`, `CLAUDE_CODE_OAUTH_TOKEN` and
`CLAUDE_CODE_USE_BEDROCK`, `_VERTEX` and `_FOUNDRY`.

## Starting it through hostexec

`Launch.Command` returns a `hostexec.Cmd` for the same host the files were
written to. `Env` and `SecretEnv` go to `Cmd.Env`, which hostexec never
puts on a command line (over SSH and into containers the values travel on
the transport's standard input), and `Unset` goes to `Cmd.Unset`:

```go
func review(ctx context.Context, host *hostexec.Host, b *settings.Bundle, work, prompt string) ([]byte, error) {
    cmd := b.Launch.Command(host, "claude",
        "-p", "--output-format", "json", "--max-turns", "30",
        "--", prompt)
    cmd.Dir = work
    var stderr bytes.Buffer
    cmd.Stderr = &stderr
    out, err := cmd.Output(ctx)
    if err != nil {
        return nil, fmt.Errorf("claude: %w: %s", err, stderr.Bytes())
    }
    return out, nil
}
```

A nil host is this machine. Printing the command (`cmd.String()`) shows
only its arguments, never the environment.

## Starting it with os/exec

`Launch.Environ` builds a complete environment from a base: it drops the
`Unset` names and any name `Env` or `SecretEnv` sets, then appends `Env`
and `SecretEnv` (a `SecretEnv` value wins over an `Env` value of the same
name):

```go
args := append(slices.Clone(b.Launch.Args), "-p", "--", prompt)
cmd := exec.CommandContext(ctx, "claude", args...)
cmd.Dir = work
cmd.Env = b.Launch.Environ(os.Environ())
out, err := cmd.Output()
```

## Starting it with claude/headless

[claude/headless](/modules/claude/headless/_index.md) speaks Claude Code's
stream-json protocol. Map the launch onto its options. Like `Environ`,
`WithoutEnv` removes inherited variables only and `WithEnv` values always
apply, so the order of the options does not matter:

```go
opts := []headless.Option{
    headless.WithHost(host),
    headless.WithDir(work),
    headless.WithoutEnv(b.Launch.Unset...),
    headless.WithArgs(b.Launch.Args...),
}
for name, value := range b.Launch.Env {
    opts = append(opts, headless.WithEnv(name, value))
}
for name, value := range b.Launch.SecretEnv {
    opts = append(opts, headless.WithEnv(name, value))
}
res, err := headless.New(opts...).Run(ctx, prompt)
```

## Terminal runtimes

A terminal runtime such as herdr-core usually stores a terminal's
environment, so `SecretEnv` must not go there. The glue, and how to deliver
the credential instead, is in
[Using herdr/core with claude/settings](/docs/herdr-core-with-claude-settings.md).

## Credentials

`Auth` holds at most one credential; setting two is an `ErrAuth`:

| Field | Variable | Notes |
| ----- | -------- | ----- |
| `OAuthToken` | `CLAUDE_CODE_OAUTH_TOKEN` | a long-lived token from `claude setup-token`; `--bare` runs ignore it |
| `APIKey` | `ANTHROPIC_API_KEY` | interactive sessions ask once before using it; `-p` runs use it directly |
| `AuthToken` | `ANTHROPIC_AUTH_TOKEN` | a bearer token, for example for a gateway |
| `BaseURL` | `ANTHROPIC_BASE_URL` | the API origin; kept in `SecretEnv` so a gateway address is not persisted either |

The zero `Auth` sets nothing, and Claude Code falls back to a login stored
in the config directory, if there is one. Do not copy a login from another
config directory: OAuth refresh tokens rotate, so two directories using
one login invalidate each other, and on macOS the login lives in a
Keychain entry per directory. Give each automated launch a token from
`claude setup-token` or an API key instead.

## Why secrets never leave SecretEnv

Every other place a value can go is visible to someone:

- **Files.** Settings files, `launch/*` and `.claude.json` sit on the
  target's disk, outlive the session, and a session can read them with its
  own tools. Never put a credential in `Settings.Env` or a server
  definition; validation rejects the `Auth` variables in `Settings.Env`
  with an `ErrConflict`.
- **Command lines.** Any user on the target can list them (`ps`). This is
  why the session settings, MCP configuration and system prompt are files
  by default.
- **`Launch.Env`.** It is meant to be logged and stored, by you or by a
  runtime. `Render` rejects the credential variables in `Profile.Env` with
  an `ErrConflict`.

`Auth`, `Secrets` and `Launch` redact themselves: `String` and `GoString`
(so `%v` and `%#v`, also inside a printed `Profile`) print `<redacted>` for
every secret, `Auth.LogValue` and `Secrets.LogValue` keep them out of
`slog`, and encoding a `Profile` as JSON leaves `Auth` and `SecretEnv`
out. Avoid
logging a `hostexec.Cmd`'s `Env` field or the result of `Environ`, which
hold the values.

Secrets other than the credential, such as an MCP server's token, follow
the same path: reference them as `${NAME}` in the configuration and put
the value in `Profile.SecretEnv`, which `Render` copies to
`Launch.SecretEnv`. `MergeProfiles` merges it per key, like `Env`.
[MCP servers](mcp.md) shows the code.

## Inline flags

`WithInlineFlags()` makes `Render` pass the session settings, the MCP
configuration and the system prompt as flag values (`--settings <json>`,
`--mcp-config <json>`, `--system-prompt` or `--append-system-prompt`)
instead of files under `launch/`:

```go
b, err := p.Render(layout, settings.WithInlineFlags())
```

When the profile has nothing else to write (`b.Config.Len() == 0` and no
`Project`), the launch then needs no `Apply` at all, which saves the
round trips of writing files to a remote target. Everything in those values is
visible on the target's command line, so they must hold only `${NAME}`
references, never secrets.

## Gateway-only auth

When a launch must talk only to a gateway, set `GatewayOnly` next to the
gateway's `BaseURL` and `AuthToken`:

```go
p := settings.Profile{
    Auth: settings.Auth{GatewayOnly: true, BaseURL: gatewayURL, AuthToken: childToken},
}
```

`Render` then checks the whole profile. It requires both values (the URL
must be http or https, with a host and no credentials), and refuses, with
a `*ValidationError` that wraps `ErrGateway` and names the path:

- `OAuthToken` and `APIKey` in the same `Auth`;
- settings keys that add a credential source: `apiKeyHelper`,
  `proxyAuthHelper`, `awsCredentialExport`, `awsAuthRefresh`,
  `gcpAuthRefresh`, `forceLoginMethod`, in the user, project, local and
  session settings;
- environment variables, in `Env`, `SecretEnv` and the `env` of those
  settings: everything that starts with `ANTHROPIC_`, every
  `CLAUDE_CODE_` variable except a short list of output, UI and
  behavior switches (`CLAUDE_CODE_DISABLE_THINKING`,
  `CLAUDE_CODE_TMPDIR`, ...), and the proxy and TLS variables
  (`HTTPS_PROXY`, `NODE_EXTRA_CA_CERTS`, `NODE_OPTIONS`, ...);
- a login in `State` (`oauthAccount`, `primaryApiKey`).

```go
if errors.Is(err, settings.ErrGateway) {
    // the profile tried to add a second credential or endpoint
}
```

Without `GatewayOnly`, none of this applies: `BaseURL` and `AuthToken` are
the same variables, only the extra checks are off. Like every credential,
the token and URL go to `Launch.SecretEnv` only, and the inherited
credential variables are unset.
