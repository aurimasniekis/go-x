// Package bootstrap builds, checks and delivers the helper binary that runs
// inside isolated workloads, and defines the documents that binary reads.
//
// The binary is the command in cmd/bootstrap. It is static and has these roles:
//
//   - exec, the default: read [Config] from a directory, set environment
//     variables and replace itself with the command of the workload. It needs
//     Linux or another system with execve.
//   - hold: do nothing until told to stop, to keep a network namespace alive.
//   - probe: run isolation/probe on its input.
//   - relay: run network/relay as [RelayConfig] says.
//   - pipe: copy a Unix socket to one TCP address, as [PipeConfig] says.
//   - version: print what the binary is.
//
// Build it with the command in cmd/bootstrapbuild, which writes a binary for
// amd64 and for arm64 and a manifest. [FromFS] reads that directory, also one
// embedded with go:embed, and checks every file against the manifest.
// [FromBytes] takes one binary, [First] asks several providers, and
// [Injection] hands a binary to an isolation.Platform. [Verify] says what a
// binary is.
//
// Nothing here isolates a workload. The exec role only prepares the
// environment of a command: leaving it out gives the command less, not more.
//
// # Errors
//
// The sentinels of this package, such as [ErrNoBinary] and [ErrChecksum], are
// wrapped into the errors that functions return: branch on them with
// errors.Is.
//
// # Zero values and concurrency
//
// The zero [Config] is valid and changes nothing. The zero [RelayConfig],
// [PipeConfig] and [Artifact] are not usable. Every function and every [BinaryProvider] of this
// package is safe for concurrent use.
package bootstrap
