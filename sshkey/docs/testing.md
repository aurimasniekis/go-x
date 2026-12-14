---
title: Testing git over SSH
weight: 30
summary: "Start an SSH git host for a test with sshtest.GitServer, clone and push through it, confine repository paths, and skip when git is missing."
---

`sshtest.GitServer` starts an SSH server on `127.0.0.1` that runs the system
`git` for the keys you allow. No network is involved.

```go
func TestClone(t *testing.T) {
    if _, err := exec.LookPath("git"); err != nil {
        t.Skip("git not installed")
    }
    pem, signer := sshtest.NewKey(t)
    addr, knownHost := sshtest.GitServer(t, func(k ssh.PublicKey) bool {
        return bytes.Equal(k.Marshal(), signer.PublicKey().Marshal())
    }, sshtest.Root(reposDir))
    // clone ssh://git@<addr>/<path under reposDir> with the key and knownHost
}
```

The easiest client is [`agentsock`](agent.md): parse `knownHost` with
`sshkey.ParseKnownHosts`, serve `signer`, and run git with `a.Env()`.

## Options

- `AllowPush()` also serves `git-receive-pack`. By default only fetch and
  clone work, like a read-only deploy key.
- `Root(dir)` confines paths: one already inside `dir` is used as is, any
  other path is read relative to `dir` (`/repo.git` is `dir/repo.git`), and
  symbolic links are resolved before the check. A path that leaves `dir` is
  refused with exit status 128. Without `Root`, any path on the machine is
  served: only do that in a throwaway environment.

## Notes

- Skip, do not fail, when `git` (or `ssh`, if the test shells out to it) is
  missing.
- The server speaks the classic (version 0) protocol; clients fall back to it
  automatically.
- Use bare repositories as push targets.
