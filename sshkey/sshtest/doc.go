// Package sshtest is an SSH git host for tests. It listens on 127.0.0.1,
// authenticates clients by public key and serves git over SSH by running
// the system git (git upload-pack, and git receive-pack when pushes are
// allowed), so a test can clone and push to a temporary repository without
// network access.
//
// [GitServer] starts a host and returns its address and the known_hosts
// line pinning its host key. [NewKey] makes a client key. Options: [AllowPush]
// enables git-receive-pack and [Root] confines the repository paths a client
// may name; without Root any path on the machine is served, which is only
// acceptable in a throwaway test environment.
//
// Tests that run git should skip when it is missing:
// `if _, err := exec.LookPath("git"); err != nil { t.Skip("git not installed") }`.
//
// # Concurrency
//
// A server handles connections concurrently and is stopped, with its
// connections, by the test's cleanup.
package sshtest
