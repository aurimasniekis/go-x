---
title: Launching and garbage collection
weight: 20
summary: "Resolve channels, Acquire a held version for a launch, understand the fallbacks, GC safely and the tamper policy."
---

## Channels

`Resolve(ctx, "stable")` reads `{base}/stable` and returns the exact version, memoised for the refresh interval in
memory and in `<dir>/channels.json`. An exact version is only validated. `""` means `latest`.

`Run(ctx, channels...)` re-resolves channels every refresh interval and installs the targets in the background, so
launches rarely wait for a download. It blocks until `ctx` ends; a failing refresh is logged and retried at the next
interval.

## Acquire

```go
res, release, err := m.Acquire(ctx, dist.Request{Target: "stable"})
if err != nil { return err }
defer release()
cmd := exec.CommandContext(ctx, res.Path, "--version")
```

`Acquire` decides from the cache and takes a hold in one step under GC's lock, so no GC runs between resolving the
version and the launch. Call `release` (idempotent) once the run is recorded where `GC`'s `inUse` callback reads it.

An exact version that is not cached is installed first. For a channel whose target is not cached yet, the launch does not
wait: an older version runs while the target downloads. `Resolution.Fallback` says why:

| Fallback | Meaning |
| -------- | ------- |
| `FallbackPreviousTarget` | The channel's previous target runs while the new one downloads |
| `FallbackOlderCached` | The newest cached version not newer than the target runs |
| `FallbackLastTarget` | The pointer is unreachable; the last known target runs |
| `FallbackNewestCached` | The pointer is unreachable and no target was ever known |

A fallback is never newer than the target. When nothing may run, `Acquire` waits for the target's install; with the
pointer unreachable and nothing cached it returns `ErrNoVersion`.

## GC

```go
removed, err := m.GC(ctx, pinned, func(ctx context.Context) ([]dist.Version, error) { return runningVersions(ctx) })
```

`GC` removes versions beyond the newest `WithKeep` count except: the `pinned` versions, those `inUse` returns, those
held by an unreleased `Acquire` (in this process or another one on the directory: a hold keeps a shared flock on `.<v>.hold`, which GC respects), and each channel's current and previous target. `inUse` runs under GC's lock. A
version another process is installing or removing is skipped.

## Tamper policy

The read-only modes only stop accidental changes: runs share the user's uid. `Acquire` therefore checks the binary at
launch: when its stat fingerprint (device, inode, size, mode, ctime) is the one recorded when this manager last hashed
it, it runs as is; otherwise it is hashed again and, if that fails, removed and resolved again. This finds a binary
changed before the check; a replacement between the check and the exec by something running as the same user is not
detected.

## Close

`Close` cancels background installs and waits for them. It is idempotent. An `Ensure` or `Acquire` waiting on an
install returns an error wrapping `context.Canceled`; cached versions still resolve.
