---
title: Running git safely
weight: 10
summary: What gitexec guards on every call, the configuration denylist, kill behaviour, errors and the limits.
---

## One Git, many calls

```go
g, err := gitexec.New("", // "" finds git on PATH
    gitexec.WithIdentity("Agent", "agent@example.com"), // commits
    gitexec.WithKillDelay(5*time.Second),
    gitexec.WithEnv("SSH_AUTH_SOCK="+sock),             // fixed, trusted extras
)
if err != nil {
    return err // gitexec.ErrNotFound, gitexec.ErrInvalidOption
}
defer g.Close() // removes the private HOME
```

`Run(ctx, dir, args...)` runs git in `dir` and returns standard output. The
first argument must be a subcommand: `-c`, `-C` and `--git-dir` before it are
refused with `ErrInvalidArgument`, because they would add configuration or
move git.

## The three layers

1. **Environment.** Built from scratch: `PATH`, `HOME` and `XDG_CONFIG_HOME`
   (a private empty folder, or `WithHome`), `GIT_CONFIG_NOSYSTEM`,
   `GIT_CONFIG_GLOBAL=/dev/null`, `GIT_TERMINAL_PROMPT=0`, `LC_ALL=C`,
   `GIT_NO_REPLACE_OBJECTS`, `GIT_NO_LAZY_FETCH`, a no-op editor, `cat` as
   pager, `GIT_CEILING_DIRECTORIES` (git never searches above the folder it
   was given) and the identity. `WithEnv` adds fixed variables; ones that
   move git (`GIT_DIR`, `GIT_WORK_TREE`, `GIT_INDEX_FILE`, `GIT_CONFIG_*`,
   `GIT_EXEC_PATH`, ...) are refused.
2. **Forced options.** `core.hooksPath=/dev/null`, `core.fsmonitor=false`,
   `core.excludesFile` and `core.attributesFile` at `/dev/null`,
   `protocol.ext.allow=never`, `protocol.fd.allow=never`,
   `transfer.fsckObjects`, no signing, no submodule recursion
   (`submodule.recurse`, `fetch.recurseSubmodules`, `push.recurseSubmodules`,
   `diff.ignoreSubmodules`, `status.submoduleSummary`) and no detached
   housekeeping (`gc.autoDetach`, `maintenance.autoDetach`).
3. **Configuration guard.** Before every subcommand except `init`, `clone`,
   `config` and `version`, the repository's local and worktree configuration
   is read (`git config --list --show-scope -z`, includes followed) and
   refused when it sets a key that runs a program.

## The guarded keys

`CheckConfig` refuses these keys in the repository's own configuration:
`filter.*.clean|smudge|process`, `merge.*.driver`, `diff.*.command|textconv`,
`diff.external`, `core.sshCommand|gitProxy|askPass|pager|editor|alternateRefsCommand|worktree|hooksPath`,
`core.fsmonitor` (unless explicitly off), `sequence.editor`, `include.path`,
`includeIf.*.path`, `credential.*`, `uploadpack.packObjectsHook`, `gc.*hook`,
`remote.*.uploadpack|receivepack|vcs`, `gpg.*program`, `protocol.*allow`,
`url.*.insteadOf|pushInsteadOf`, `ssh.variant`, `hook.*`,
`trailer.*.cmd|command`, `interactive.diffFilter`, `difftool|mergetool.*.cmd|path`,
`browser|man.*.cmd|path`, `web.browser`, `gpg.ssh.defaultKeyCommand`,
`tar.*.command`, `imap.tunnel`, `sendemail.*cmd|smtpServer`, `guitool.*.cmd`,
`instaweb.httpd`, every `http.*` key (proxy, TLS verification, CA files,
cookies, resolver overrides: a repository that sets them could send HTTPS
credentials through its own proxy) and `remote.*.proxy`; and by
value `submodule.*.update` and `alias.*` starting with `!`, and `pager.<cmd>`
that is not a boolean.

The error is an `*UnsafeConfigError` with the `Key`, and matches
`ErrUnsafeConfig`. `config` is never guarded, so a caller can repair the
repository with `g.Run(ctx, dir, "config", "--unset", key)`.

**This is a denylist.** A key git adds tomorrow is not on it. It is defence in
depth. Hooks and fsmonitor are protected by the forced options, which hold
even when the guard is skipped (the module's tests show this with marker
files); filter drivers, external diff and SSH commands are protected only by
the guard, so do not skip it. Command-line, global and system configuration
are not judged: a Git ignores the last two.

## Stopping git

When the context ends, git's process group gets SIGTERM, so git can remove
`index.lock`; after the kill delay (`WithKillDelay`, default 5s) the whole
group, git's children included (ssh, filters, remote helpers), is killed. The delay also
bounds how long a grandchild holding the output pipes can block the call. The
guard's own git calls have a separate bound (`WithGuardTimeout`, default 30s),
because a FIFO named by an include would block git for ever.

## Errors

A failing git returns `*Error`: `Op` (subcommand), `ExitCode` (-1 when git
did not exit by itself), `Stderr` (the beginning and end of git's stderr,
4 KiB, with URL credentials, query strings and fragments removed, and with
`WithRedactor` applied) and `Err`. A call stopped by its context matches
`errors.Is(err, context.Canceled)`.

## Limits

- The checks happen before git starts. An agent that keeps writing the
  repository while git runs can still plant files in that window.
- Submodules and embedded repositories: a repository whose index has a
  gitlink is refused with `ErrGitlink` before work-tree commands, because
  `git add -A` would run the nested repository's own filters
  (`Git.Gitlinks` is the same check on demand). `WithAllowGitlinks` turns the
  check off; do that only when nobody untrusted can write the nested
  repositories.
- Remote names: `remote.<name>.url`, `pushurl`, `branch.*.remote` and
  `remote.pushDefault` are writable by the agent, so `fetch origin` or
  `push origin` goes wherever it pointed them. Pass the URL you validated
  with `ParseRemote`, never a remote name (see remotes.md).
- gitexec does not check that `.git` is a plain directory: a symlink or a
  `gitdir:` file can point git at another repository. Check that before you
  hand a folder over, or keep the checkout where the agent cannot replace
  `.git`.
