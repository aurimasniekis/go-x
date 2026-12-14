//go:build !unix

package dist

import "os"

// tryLockFile is a no-op where flock is unavailable: only the in-process singleflight applies.
func tryLockFile(string) (func(), bool, error) { return func() {}, true, nil }

// tryLockShared is a no-op where flock is unavailable.
func tryLockShared(string) (func(), bool, error) { return func() {}, true, nil }

// ownedByMe can't check ownership here: the mode checks apply alone.
func ownedByMe(os.FileInfo) bool { return true }
