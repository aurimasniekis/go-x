---
title: Keys and known_hosts
weight: 10
summary: "Generate Ed25519 deploy keys, fingerprint authorized_keys lines, and validate or format pinned known_hosts text with limits."
---

## Generate a key

[`sshkey.Generate`](../sshkey.go) returns a `Pair`:

- `PrivatePEM`: the OpenSSH private key (`ssh.ParsePrivateKey` reads it).
  Store it sealed; never log it.
- `Authorized`: one `authorized_keys` line, ending in the comment. Give it
  to the git host as a deploy key.
- `Fingerprint`: `SHA256:...`, what hosts and `ssh-keygen -l` display.

The comment must not contain a line break (`ErrAuthorizedKey`).
`WithRand` injects the entropy source for tests.

## Fingerprint a stored key

`sshkey.Fingerprint(line)` returns the fingerprint of an `authorized_keys`
line, or an error wrapping `ErrAuthorizedKey`. Unlike a function that
returns `""` for bad input, you cannot confuse "invalid" with "empty".

## Validate pinned host keys

Let users paste the host keys of their git server and check them before
saving:

```go
keys, err := sshkey.ParseKnownHosts(text, sshkey.Limits{})
switch {
case errors.Is(err, sshkey.ErrLimit):    // too long or too many entries
case errors.Is(err, sshkey.ErrKnownHosts): // a malformed line; the message names the line number
}
```

The zero `Limits` allow 32 entries and 16 KiB (`DefaultMaxLines`,
`DefaultMaxBytes`); set a field negative to lift that limit. Comments and
blank lines are free. Markers such as `@revoked` and `@cert-authority` are
kept in `HostKey.Marker`. Error messages never include the offending text.

## Pin a host you just met

`sshkey.KnownHostLine("git.example.com:2222", pub)` formats
`[git.example.com]:2222 ssh-ed25519 AAAA...`; port 22 is written without
brackets. `KnownHostLine` returns an empty string, and `HostKey.Line` does
too, for a host with whitespace, a comma or a control character, an unknown
marker or a comment with a line break, so text built from untrusted input
cannot add known_hosts entries.
