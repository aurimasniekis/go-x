// Package fsguard protects the data directory of a service: a single-owner
// lock, private permissions, a refusal of network filesystems and durable
// writes.
//
// Typical start-up:
//
//	if err := fsguard.PrepareDir(dir, "backups", "tmp"); err != nil { ... }
//	if err := fsguard.CheckLocal(dir); err != nil { ... }
//	lock, err := fsguard.AcquireLock(filepath.Join(dir, "LOCK"))
//	if err != nil { ... } // errors.Is(err, fsguard.ErrLocked) names the holder PID
//	defer lock.Close()
//
// Entry points: [AcquireLock], [PrepareDir], [CheckPrivate], [CheckLocal],
// [FsyncDir] and [WriteFileSync].
//
// Every function does local file I/O only, so none takes a context. They are
// safe to call from several goroutines; the usual file system races between
// processes apply. Locks and the ownership check need a Unix system;
// elsewhere [AcquireLock] returns [ErrUnsupported] and [CheckPrivate] checks
// mode bits only. [CheckLocal] detects network filesystems on Linux and
// macOS and accepts everything elsewhere.
package fsguard
