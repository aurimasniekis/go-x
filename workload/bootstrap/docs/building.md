---
title: Building and delivering the binary
weight: 10
summary: "Build the bootstrap for amd64 and arm64, embed it, and hand the right one to a platform."
---

## Build

The binary is built from this module's sources, by you. Run the build command
in a Go module that requires it:

```sh
go get -tool github.com/aurimasniekis/go-x/workload/bootstrap/cmd/bootstrapbuild
go tool bootstrapbuild -out bin
```

In a module with a `vendor` directory the binary itself has to be vendored
too, or the build fails with "cannot find module providing package". Add it as
a tool as well, and vendor again:

```sh
go get -tool github.com/aurimasniekis/go-x/workload/bootstrap/cmd/bootstrap
go mod vendor
```

It needs the Go toolchain, and writes into `bin`:

| File | What it is |
| ---- | ---------- |
| `bootstrap-linux-amd64` | static binary, built without cgo |
| `bootstrap-linux-arm64` | the same for arm64 |
| `manifest.json` | module version, protocol, and size and SHA-256 of each file |

The flags are fixed (`-trimpath`, no version control stamp, no build ID, the
baseline of each architecture, no cgo, no FIPS module, and the default
experiments of the toolchain). Of `GOFLAGS` in your environment only `-p` is
used, to limit the load; `GOEXPERIMENT` is not used. The same module versions and the same Go version then give the same
bytes in every directory. Builds from modules with other versions of the
dependencies, or with another module path, need not be identical: compare
builds of one module. The version in the manifest is `(devel)` for a build
from a checkout or a `replace` directive.

## Deliver

`FromFS` takes the directory, also embedded:

```go
//go:embed bin
var bin embed.FS

sub, err := fs.Sub(bin, "bin")
provider, err := bootstrap.FromFS(sub)
```

It reads every file of the manifest at once and refuses:

| What is wrong | Error |
| ------------- | ----- |
| Size or checksum differ from the manifest | `ErrChecksum` |
| The file is for another platform than the manifest says | `ErrTargetMismatch` |
| Not a static bootstrap binary of amd64 or arm64 | `ErrInvalidBinary` |
| Another protocol | `ErrProtocol` |

The other ways are `FromBytes` for one binary, `First` to ask several
providers in turn, and your own `BinaryProvider`, for example for downloads.
A provider returns `ErrNoBinary` for a target it lacks.

A target is the platform of the **workload's image**, not of your program. The
binaries are built for the baseline of their architecture, so any variant of
amd64 (`v1` to `v4`) and arm64 (`v8`, `v9`) runs them.

`Injection` wraps a provider into the `isolation.Injection` that a platform
asks with the image's platform. It returns `ErrTargetMismatch` when a
provider answers with another architecture, and the transfer of the blob
checks size and checksum.

## Check a file

`Verify` reads target, version, protocol, size and checksum from a file: the
ELF header and the build information, which must agree. It tells what a file
claims to be. Signed official binaries do not exist yet; until then, trust a
binary as far as you trust where it came from.
