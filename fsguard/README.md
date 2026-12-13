# fsguard

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/fsguard.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/fsguard)

Filesystem safety for services that own a data directory: a single-owner
lock that names the holder, private permissions, a refusal of network
filesystems and durable writes. Standard library only.

## Install

```sh
go get github.com/aurimasniekis/go-x/fsguard@latest
```

## Usage

```go
if err := fsguard.PrepareDir(dir, "backups"); err != nil { // 0700, or verify
    return err
}
if err := fsguard.CheckLocal(dir); err != nil { // errors.Is(err, fsguard.ErrNetworkFS)
    return err
}
lock, err := fsguard.AcquireLock(filepath.Join(dir, "LOCK"))
if err != nil { // errors.As(err, &lockedErr) gives the holder's PID
    return err
}
defer lock.Close()

err = fsguard.WriteFileSync(filepath.Join(dir, "state.json"), data, 0o600)
```

| Function | Does |
| -------- | ---- |
| `AcquireLock` | Non-blocking `flock`; the lock file holds the owner's PID; `*LockedError` names the holder |
| `PrepareDir` | Creates a directory and subdirectories with mode 0700, or verifies existing ones are private |
| `CheckPrivate` | No group/other bits and owned by the current user |
| `CheckLocal` | Refuses NFS, SMB, FUSE, 9p and cluster filesystems (`ErrNetworkFS`) |
| `WriteFileSync`, `FsyncDir` | Atomic, durable file replacement |

Locks and the ownership check need a Unix system; detection of network
filesystems covers Linux and macOS.

## Guides

- [Guarding a data directory](docs/data-directory.md): start-up order, lock
  files, handling each error.
- [Durable writes](docs/durable-writes.md): what `WriteFileSync` guarantees
  and when to call `FsyncDir`.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
