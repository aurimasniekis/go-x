// Package disttest is an httptest stand-in for the Claude Code release host, for tests of code that uses
// [github.com/aurimasniekis/go-x/claude/dist]. It serves {base}/{channel}, {base}/{v}/manifest.json and
// {base}/{v}/{platform}/claude over TLS and never contacts the real host.
//
// Start a [Server] with [New] (or [Start] without a *testing.T), publish versions with [Server.Add] and [Server.SetPointer], and open a manager on a
// temporary directory with [Server.Manager] ([Server.NewManager] without a *testing.T). [Server.SetBinary] and [Server.SetManifest] tamper with what is served;
// [Server.Hold] and [Server.Release] stall binary downloads to test concurrency. A Server is safe for concurrent use.
//
// There is no conformance suite: the package fakes a server and implements no interface.
package disttest
