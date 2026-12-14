---
title: Repository addresses and names
weight: 30
summary: Validate clone URLs, branches and relative paths before they reach git, and redact credentials for display.
---

## Clone addresses

```go
r, err := gitexec.ParseRemote("git@github.com:org/repo.git")
// r.Scheme == "scp", r.User == "git", r.Host == "github.com", r.SSH() == true
```

Accepted: `https://`, `ssh://` (also `git+ssh`, `ssh+git`) and scp-like
addresses. With `gitexec.AllowLocal()` also `http://`, `git://`, `file://` and
absolute paths, for development and tests.

Refused with an error that matches `ErrInvalidRemote` (the message never
repeats the address): credentials (an SSH user name alone is fine), git's
`transport::address` helpers such as `ext::` (they run programs), values or
hosts that start with `-` (option injection into ssh), whitespace and control
characters, query strings and fragments, a missing host, unknown schemes and
anything over 2000 bytes.

## Pass the address, not a remote name

The repository's own configuration (`remote.<name>.url`, `pushurl`,
`branch.<name>.remote`, `remote.pushDefault`) is written by whoever writes
the repository. `fetch origin` or `push origin` therefore goes wherever the
agent pointed `origin`: a local path to another private repository, or any
GitHub repository your SSH key can write. Run
`g.Run(ctx, dir, "fetch", r.String(), refspec)` with the address you
validated with `ParseRemote`, never a remote name or a bare `push`.

## Showing an address

`RedactURL` removes user information (an SSH user name without a password
stays, it is not a credential) and any query or fragment, for logs and
messages. `Remote.String` is the redacted form. `IsSSH` tells whether an SSH
key applies.

## Names

- `ValidBranch`: 1 to 100 characters of letters, digits, `.`, `_`, `-`, `/`,
  starting with a letter or digit; no `..`, `//`, trailing `/` or `.`, no segment
  starting with `.` or ending in `.lock`.
- `ValidRelPath`: a clean, relative, slash-separated path of at most 256
  bytes with no `..`, no `.git` segment, no segment starting with `-`, no
  backslash and no control characters.
