---
title: Guarding a data directory
weight: 10
summary: "Start-up order for a service that owns a directory: private permissions, local filesystem, single-owner lock, and how to handle each error."
---

A service that keeps a database or state in a directory needs three
guarantees before it touches it: nobody else can read it, it is not on
storage where locking and fsync lie, and no second copy of the service runs
against it. `fsguard` checks each one.

## Start-up order

```go
dir := "/var/lib/myservice"

if err := fsguard.PrepareDir(dir, "backups", "tmp"); err != nil {
    return err
}
if err := fsguard.CheckLocal(dir); err != nil {
    return err
}
lock, err := fsguard.AcquireLock(filepath.Join(dir, "LOCK"))
if err != nil {
    return err
}
defer lock.Close()
```

Check permissions first (cheap, and a loose directory is a configuration
error), then the filesystem, then take the lock last so a failed start never
holds it.

## Errors

| Error | Meaning | Typical action |
| ----- | ------- | -------------- |
| `ErrNotPrivate` | Mode has group/other bits, or another user owns the path | Fix with `chmod 0700` / `chown`; `PrepareDir` never changes an existing directory |
| `ErrInvalidPath` | A subdirectory is empty, absolute or contains `..` | Fix the caller |
| `ErrNetworkFS` | The directory is on NFS, SMB, FUSE, 9p or a cluster filesystem | Move it, or let the operator override by skipping `CheckLocal` |
| `ErrLocked` | Another process holds the lock | Exit, telling the user the PID |
| `ErrUnsupported` | No `flock` on this platform | Run on Unix |

```go
var locked *fsguard.LockedError
if errors.As(err, &locked) {
    log.Fatalf("already running as process %d", locked.PID)
}
```

`PID` is 0 when the holder has locked the file but not yet written its PID,
or when the lock is on a directory.

## The lock

- It is an advisory `flock`: it only stops processes that also use it.
- The kernel releases it when the process exits or crashes, so there are no
  stale locks to clean up. The lock file stays; do not delete it.
- Each `AcquireLock` opens its own file description, so locking the same
  path twice in one process also fails with `ErrLocked`.
- Pass a directory to lock the directory itself (no PID is written). The lock
  follows the directory when it is renamed, which suits staging directories
  that are published by rename.
- `flock` is unreliable on network filesystems, which is one more reason to
  run `CheckLocal`.

## FUSE

`CheckLocal` treats every FUSE mount as network storage. A local FUSE
filesystem will be refused; move the directory or skip the check there.
