---
title: Worktrees, bundles and locks
weight: 20
summary: Add and remove linked worktrees without losing work, move commits between repositories as bundles, clear a stale index.lock.
---

## Adding a worktree

```go
err := g.WorktreeAdd(ctx, repoDir, "/work/feature-x", "feature/x", "main")
```

The path must be absolute. A missing branch is created from the base (empty:
`HEAD`), an existing one is checked out as it is, and a folder that already is
a worktree of the repository is reused. Any other existing path is
`ErrExists`; nothing is reset, forced or overwritten. The branch must pass
`ValidBranch`.

## Removing one without losing work

```go
err := g.WorktreeRemove(ctx, repoDir, "/work/feature-x",
    gitexec.RequireReachableFrom(tips...)) // optional
var refusal *gitexec.RefusalError
if errors.As(err, &refusal) {
    log.Println(refusal.Code, refusal.Reason) // the worktree is untouched
}
```

The worktree is removed only when it is a linked worktree of that repository
(never the main folder, never reached through a symlink), is not locked and
has nothing to lose:

| Code | Refused because |
| ---- | --------------- |
| `invalid` | relative path, bad tip |
| `outside` | the path is a symlink or not a folder |
| `not_worktree` | not a linked worktree of the repository, or missing |
| `locked` | `git worktree lock` |
| `dirty` | staged or changed files (hashed, not judged by stat data), files hidden by assume-unchanged, skip-worktree or sparse checkout |
| `untracked` | untracked files (only committed `.gitignore` files hide files; `info/exclude` is agent-writable and ignored), or a repository inside the tree |
| `unpushed` | with `RequireReachableFrom`: HEAD is not contained in the given remote tips, no tips, no HEAD, or the repository has grafts |
| `git_error` | a git command failed, so the state is unknown |

`RequireReachableFrom` takes the commits the remote's branches point at; the
caller fetches and lists them (for example with `git ls-remote`). Without it
the removal does not look at the remote, so unpushed commits on the branch
survive only because the branch is kept: removing a worktree deletes a
checkout, never a ref. Removal never forces; git's own `worktree remove` is the
last check. If the prune after the removal fails, the error wraps the git
error and the worktree is already gone.

## Bundles

```go
bundle, err := g.Bundle(ctx, srcDir, baseCommit, "HEAD", 8<<20) // ErrTooLarge over 8 MiB
commit, err := g.Unbundle(ctx, dstDir, bundle, "HEAD", "refs/heads/imported")
// errors.Is(err, gitexec.ErrMissingBase): dstDir lacks the commits the bundle builds on
```

An empty base bundles every commit of the ref. `Unbundle` verifies the bundle,
fetches it into the target reference (forced, no tags) and returns the commit.
References are checked: option-like or empty names, glob, range and revision
syntax (`*`, `:`, `^`, `~`, `..`, `@{`) and a target that is not a full `refs/...`
name are `ErrInvalidArgument`. The size limit is checked after git wrote the
bundle to a temporary file: it bounds memory, not disk space or time.

## Stale index.lock

```go
removed, err := g.ClearStaleIndexLock(checkoutDir, 2*time.Minute)
```

For a git that was killed in the middle of a write. Call it only when nothing
can hold the lock: no git of yours and no agent git runs in the checkout. It
removes `.git/index.lock` only when it is a regular file at least that old
(by the clock of `WithClock`), reaching the files without following links.
