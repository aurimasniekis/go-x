---
title: Git over SSH with an ephemeral agent
weight: 20
summary: "Serve a private key to one git clone or fetch through a signing-only ssh-agent socket, with pinned host keys and no key on disk."
---

`agentsock.Serve` is for a service that holds a deploy key and runs git on
its behalf. It never writes the key to a file or a command line.

```go
signer, _ := ssh.ParsePrivateKey(privatePEM)
pinned, err := sshkey.ParseKnownHosts(knownHosts, sshkey.Limits{})
a, err := agentsock.Serve(ctx, signer, pinned)
if err != nil { return err }
defer a.Close()

cmd := exec.CommandContext(ctx, "git", "-C", dir, "fetch")
cmd.Env = append(os.Environ(), a.Env()...)
```

## What it does

- Creates a fresh `0700` folder (under `os.TempDir()`, or `WithDir`) with the
  socket and a `known_hosts` file.
- `Env()` returns `GIT_SSH_VARIANT=ssh` and a `GIT_SSH_COMMAND` that runs ssh
  with `-F /dev/null` (no configuration), `IdentityAgent` set to the socket,
  only your host keys (`StrictHostKeyChecking=yes`, no global known_hosts),
  `BatchMode=yes` and no password authentication. `IdentityFile` points at
  a path with no key, so ssh does not offer the default `~/.ssh` identities.
  Folder names with spaces, quotes or `%` are quoted for the shell and ssh.
- RSA keys sign with SHA-2 (SHA-512 when asked, else SHA-256), never SHA-1.
- If the accept loop fails for a reason other than `Close`, it logs the
  error (see `WithLogger`) and stops serving.
- The agent lists its one key and signs. Add, remove, remove all, lock,
  unlock and extension requests are refused, and the agent protocol cannot
  return a private key.
- `Close` stops serving, disconnects clients and removes the folder;
  cancelling the `Serve` context does the same.

## Limits to know

- Other processes of the same Unix user can connect to the socket and ask for
  signatures while it is open. Keep the agent open only for the operation, and
  use read-only deploy keys where you can.
- `Serve` returns `ErrNoHostKeys` without pinned host keys: strict checking
  would make every connection fail anyway.
- Host key failures surface in git's own error output ("Host key verification
  failed", "REMOTE HOST IDENTIFICATION HAS CHANGED"); match on those if you
  want to give users a friendlier message.
- The system `ssh` and `git` binaries do the work; the module does not run them.
