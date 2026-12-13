---
title: Wiring a binary
weight: 10
summary: "Declare the build variables in main, set them with ldflags or GoReleaser, and use the Info for a version command, a --version flag, logs and an HTTP User-Agent."
---

`buildinfo` never receives values from the linker itself. Each program's
`main` package owns three variables, the release build sets them, and
`main` hands them to [`Read`](../buildinfo.go). This keeps build scripts
independent of go-x import paths: moving to a new major version of this
module, or vendoring it, changes nothing in the Makefile.

## Declare the variables

```go
package main

// Set by the release build with -ldflags "-X main.version=...". Leave the
// defaults empty: Read fills empty values from the Go build info.
var (
    version string
    commit  string
    date    string
)
```

Keep the defaults empty. A default such as `"dev"` counts as a passed
value, so `Read` would report it even for `go install tool@v1.2.3`, where
the build info knows the real version. `Read` already reports
`buildinfo.DevVersion` (`dev`) when nothing knows the version.

## Set them at build time

With `go build`:

```sh
go build -ldflags "\
  -X main.version=$(git describe --tags --always) \
  -X main.commit=$(git rev-parse HEAD) \
  -X main.date=$(date -u +%Y-%m-%dT%H:%M:%SZ)" \
  ./cmd/tool
```

`-X` only sets `string` variables that have no initializer other than a
constant string, in the package you name. For a `main` package that is
always `main`, whatever its directory.

With GoReleaser, its default `ldflags` already set `main.version`,
`main.commit` and `main.date`, so the variables above need no extra
configuration:

```yaml
builds:
  - main: ./cmd/tool
    ldflags:
      - -s -w -X main.version={{.Version}} -X main.commit={{.Commit}} -X main.date={{.Date}}
```

GoReleaser's `{{.Version}}` has no leading `v`; use `v{{.Version}}` if your
version command should match the tag.

## Read once, at start-up

`Read` and `ModuleVersion` read the build info on every call. Call `Read`
once in `main` and pass the `Info` value to whatever needs it:

```go
func main() {
    info := buildinfo.Read("tool", version, commit, date)

    logger := slog.New(slog.NewJSONHandler(os.Stderr, nil)).With(
        "version", info.Version,
        "commit", info.Commit,
    )

    run(info, logger)
}
```

Pass the program name explicitly when the binary may be renamed or built
from a package whose directory name differs from the command name; without
it, `Read` uses the last element of the main package path.

## A version command and flag

`Print` writes the one-line form or JSON:

```go
showVersion := flag.Bool("version", false, "print the version and exit")
asJSON := flag.Bool("json", false, "with -version: print JSON")
flag.Parse()

if *showVersion {
    if err := buildinfo.Print(os.Stdout, info, *asJSON); err != nil {
        os.Exit(1)
    }
    return
}
```

```text
$ tool -version
tool v1.2.3 (commit 0123456789ab, 2026-01-02T03:04:05Z, go1.27.1, linux/amd64)
$ tool -version -json
{"name":"tool","version":"v1.2.3","commit":"0123456789abcdef0123456789abcdef01234567","date":"2026-01-02T03:04:05Z","go_version":"go1.27.1","platform":"linux/amd64"}
```

The JSON keys are fixed: `name`, `version`, `commit`, `date`,
`modified`, `go_version` and `platform`. `version`, `go_version` and
`platform` are always present; the others are left out when empty or false.
If an existing tool must keep different keys (for example `go` instead of
`go_version`), copy the fields into a struct of your own with the tags you
need.

## User-Agent

`Info.UserAgent` returns `name/version` with every character that may not
appear in an HTTP product token replaced by `-`. Add a comment with a
contact URL or the versions of libraries that matter:

```go
ua := info.UserAgent() + " (+https://example.com/tool)"

if v := buildinfo.ModuleVersion("example.com/sdk"); v != "" {
    ua += " sdk/" + v
}

req.Header.Set("User-Agent", ua)
```

`ModuleVersion` returns `""` when the module is not linked into the binary,
when it is replaced by a local directory, or when the binary has no build
info; always handle the empty result.

## Tests

`Read` in a test binary reports the test binary's package name and
`dev`. Tests of your own code should not depend on that: build an `Info`
literal and pass it in, as the [examples](examples.md) do.
