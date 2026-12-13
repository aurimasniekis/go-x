# buildinfo

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/buildinfo.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/buildinfo)

One way for every Go program to report what it is and how it was built:
name, version, commit, build date, Go version and platform, as a
`--version` line, JSON or an HTTP User-Agent. Standard library only.

## Install

```sh
go get github.com/aurimasniekis/go-x/buildinfo@latest
```

## Usage

The main package owns the variables the release build sets, and passes them
in. Leave a value empty when you don't know it:

```go
package main

// Set by the release build:
// go build -ldflags "-X main.version=v1.2.3 -X main.commit=$(git rev-parse HEAD) -X main.date=..."
var version, commit, date string

func main() {
    info := buildinfo.Read("tool", version, commit, date)

    if *showVersion {
        _ = buildinfo.Print(os.Stdout, info, *asJSON)
        return
    }

    client.UserAgent = info.UserAgent() // "tool/v1.2.3"
}
```

`buildinfo.Read` fills every blank value from the build info the Go
toolchain embeds in the binary, so a plain `go build` or
`go install example.com/tool@v1.2.3` reports sensible values without any
flags:

| Field | Passed in | Fallback |
| ----- | --------- | -------- |
| `Name` | `name` | last element of the main package path (`tool` for `example.com/app/cmd/tool`) |
| `Version` | `version` | main module version (`go install …@v1.2.3`, or derived from VCS tags), else `dev` |
| `Commit` | `commit` | `vcs.revision` |
| `Date` | `date` | `vcs.time` (RFC 3339, UTC), only when the reported commit is `vcs.revision` |
| `Modified` | | `vcs.modified`, when its revision is the reported commit |
| `GoVersion` | | `runtime.Version()` |
| `Platform` | | `GOOS/GOARCH` |

Outputs:

```text
tool v1.2.3 (commit 0123456789ab, 2026-01-02T03:04:05Z, go1.27.1, linux/amd64)
{"name":"tool","version":"v1.2.3","commit":"0123456789abcdef0123456789abcdef01234567","date":"2026-01-02T03:04:05Z","go_version":"go1.27.1","platform":"linux/amd64"}
tool/v1.2.3
```

`buildinfo.ModuleVersion("example.com/lib")` reports the version of a module
linked into the binary, following `replace` directives.

## Behavior

- **Nothing is linked into go-x**: `-X` flags target your own `main`
  package, so the import path of this module never appears in a build
  script.
- **Passed values win** and are used as given; only empty strings are filled.
- **Never fails**: a binary without build info reports the passed values,
  `dev` and the runtime fields.
- **JSON keys** are `name`, `version`, `commit`, `date`, `modified`,
  `go_version` and `platform`; empty optional fields are left out.
- **User-Agent** values are valid RFC 9110 product tokens: invalid characters
  become `-`.
- **Concurrency**: no state; every function is safe for concurrent use.

## Guides

- [Wiring a binary](docs/wiring.md): variables in `main`, ldflags,
  GoReleaser, a version command and flag, User-Agent.
- [Where the values come from](docs/fallbacks.md): what the Go build info
  holds for each way of building, and how to make it complete.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md). See the repository's
[versioning policy](https://aurimasniekis.github.io/go-x/docs/versioning/).
