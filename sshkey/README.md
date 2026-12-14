# sshkey

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/sshkey.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/sshkey)

SSH key material for git automation: Ed25519 key generation, known_hosts parsing, a signing-only ephemeral ssh-agent and a git-over-SSH test server.

It has three packages in one module:

| Package | Purpose |
| ------- | ------- |
| `sshkey` | `Generate` Ed25519 keys, `Fingerprint`, `ParseKnownHosts` with limits, `KnownHostLine` |
| `sshkey/agentsock` | `Serve` a signer from a private signing-only ssh-agent socket; `Env` gives git the `GIT_SSH_COMMAND` |
| `sshkey/sshtest` | `GitServer`: an SSH git host for tests (clone, optionally push) |

## Install

```sh
go get github.com/aurimasniekis/go-x/sshkey@latest
```

This is a feature module: it depends on `golang.org/x/crypto` (`ssh`, `ssh/agent`, `ssh/knownhosts`).

## Usage

```go
pair, err := sshkey.Generate("deploy@example") // Ed25519
// pair.PrivatePEM: keep secret; pair.Authorized: give to the git host;
// pair.Fingerprint: show to a person.

pinned, err := sshkey.ParseKnownHosts(userText, sshkey.Limits{}) // 32 entries, 16 KiB
signer, err := ssh.ParsePrivateKey(pair.PrivatePEM)

a, err := agentsock.Serve(ctx, signer, pinned)
if err != nil { /* ... */ }
defer a.Close()

cmd := exec.CommandContext(ctx, "git", "clone", url)
cmd.Env = append(os.Environ(), a.Env()...) // ssh uses only this agent and the pinned host keys
```

The private key stays in memory and is never written to disk or placed on a
command line. In a test, `sshtest.GitServer` serves a local repository
over SSH to the keys you allow; see the guides.

## Guides

- [Keys and known_hosts](docs/keys.md): generating keys, fingerprints, validating pinned host keys.
- [Git over SSH with an ephemeral agent](docs/agent.md): what `agentsock` guarantees and how to run git with it.
- [Testing git over SSH](docs/testing.md): `sshtest.GitServer`, pushes, confining paths.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
