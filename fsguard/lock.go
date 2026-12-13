package fsguard

import (
	"os"
	"sync"
)

// Lock is an exclusive advisory lock (flock) on a file or directory, held
// until [Lock.Close] or until the process exits: the kernel drops it when the
// process dies, so a crash never leaves a stale lock. A Lock is safe for
// concurrent use; Close is idempotent.
type Lock struct {
	mu   sync.Mutex
	f    *os.File
	path string
}

// Path returns the path the lock was taken on.
func (l *Lock) Path() string { return l.path }
