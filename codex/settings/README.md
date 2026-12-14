# codex/settings

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/codex/settings.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/codex/settings)

Generate Codex CLI launch configuration (CODEX_HOME tree, config overrides, auth, skills) and discover sessions.

Describe the run as a `Profile`, `Render` it, write the files with `Apply`
and start Codex with the `Launch`. No dependencies beyond the standard
library, and Codex is never run by this module.

## Install

```sh
go get github.com/aurimasniekis/go-x/codex/settings@latest
```

## Usage

```go
b, err := settings.Render(settings.Profile{
    Model: "gpt-5",
    MCPServers: map[string]settings.MCPServer{
        "tools": {Command: "/usr/local/bin/tools", Args: []string{"serve"}},
    },
    Auth: settings.Auth{APIKey: key}, // auth.json, mode 0600; never argv
}, settings.Layout{Home: "/srv/codex"})
if err != nil {
    return err
}
if err := settings.Apply(ctx, "/srv/codex", b); err != nil {
    return err
}
l := b.Launch()
cmd := exec.CommandContext(ctx, l.Argv[0], append(l.Argv[1:], "exec", "--", prompt)...)
cmd.Env = append(os.Environ(), env(l)...) // CODEX_HOME and SecretEnv

// Later, to resume: Codex picks the session ID itself.
s, err := settings.FindSession(os.DirFS("/srv/codex"), startedAt)
```

## Guides

- [Launching Codex](docs/launch.md): the flags and TOML overrides a profile
  renders, providers, MCP servers and what stays out of argv.
- [Writing CODEX_HOME](docs/apply.md): what `Apply` writes, owns and removes.
- [Finding sessions](docs/sessions.md): discover the session ID to resume.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
