// Package dist resolves, downloads, verifies and caches Claude Code release binaries.
//
// A [Manager] keeps a cache directory of verified versions. A version is an exact X.Y.Z, or a channel ([ChannelLatest],
// [ChannelStable]) whose pointer is fetched from {base}/{channel} and memoised for the refresh interval, in memory and
// on disk. Every URL and path is built only from a validated version and the platform ([Platform]: GOOS/GOARCH, plus a
// musl check of /bin/sh's ELF interpreter on Linux), never from response text.
//
// # Installing
//
// [Manager.Ensure] fetches {base}/{v}/manifest.json, requires its version to equal v, then streams
// {base}/{v}/{platform}/claude through SHA-256 with a hard size cap (the manifest size) into a private temporary
// directory. Only after size and checksum match is the binary synced and made executable (0555), the manifest and
// verified.json written beside it (0400), and the directory made read-only (0500) and renamed to <dir>/<v>. A version
// directory is never modified after that rename, so nothing partial is ever executable. Concurrent calls share one
// download, and an flock on <dir>/.<v>.lock keeps other processes on the same directory out. The verification is
// checksum-only: the manifest's signature is not checked.
//
// # Holding and the tamper policy
//
// [Manager.Acquire] resolves a request to a cached version and holds it until the returned release function is called;
// [Manager.GC] never removes a held, pinned or in-use version, nor a channel's current and previous target. Acquire
// re-hashes the binary only when its stat fingerprint (device, inode, size, mode, ctime) differs from the one recorded
// when this manager last hashed it. The read-only modes only stop accidental changes: runs share the user's uid, so the
// check finds a binary changed before it, not one replaced between the check and the exec. A hold also protects the
// version from GC in other processes on the same directory: it keeps a shared flock on <dir>/.<v>.hold, which GC
// respects.
//
// # Directory layout
//
// A cache directory belongs to one platform: a manager for another platform treats the first one's installs as
// unusable and replaces them. The empty lock files <dir>/.<v>.lock and <dir>/.<v>.hold stay behind (one pair per version
// ever seen); they are harmless and neither GC nor [Manager.Clean] removes them. A target version whose install fails is
// not fetched again by [Manager.Prefetch], [Manager.Acquire] or [Manager.Run] until a backoff window (one refresh
// interval, doubling up to eight) has passed; [Manager.Ensure] always tries.
//
// # Concurrency and zero values
//
// A Manager is safe for concurrent use and must be made with [New]; the zero value is not usable. [Manager.Close] stops
// background installs. The cache directory must be absolute, owned by the user and not writable by others.
//
// The package [github.com/aurimasniekis/go-x/claude/dist/disttest] has a fake TLS release host for tests; the real host
// is never contacted by tests.
package dist
