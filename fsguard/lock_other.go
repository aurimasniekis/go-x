//go:build !unix

package fsguard

// AcquireLock is not available on this platform; it returns [ErrUnsupported].
func AcquireLock(string) (*Lock, error) { return nil, ErrUnsupported }

// Close releases the lock. It never holds anything on this platform.
func (l *Lock) Close() error { return nil }
