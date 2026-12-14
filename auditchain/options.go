package auditchain

import (
	"fmt"
	"time"
)

// Sealer seals and opens the details of events. It has the method set of
// keyring.Sealer, so a keyring purpose plugs in directly:
// kr.Sealer("audit"). Implementations must be safe for concurrent use.
type Sealer interface {
	// Seal encrypts plaintext and authenticates aad with it.
	Seal(aad, plaintext []byte) ([]byte, error)
	// Open decrypts a value from Seal with the same aad.
	Open(aad, sealed []byte) ([]byte, error)
}

// Option configures a [Store]. See [New] for the defaults.
type Option func(*Store) error

// WithSealer seals the Details of every event with s before it is stored:
// the database holds ciphertext only, the hash chain covers the ciphertext
// and [Store.Verify] needs no key. [Store.Query] opens the details with s.
// The default is no sealer: details are stored as plain JSON. A nil s is
// [ErrInvalidOption].
func WithSealer(s Sealer) Option {
	return func(st *Store) error {
		if s == nil {
			return fmt.Errorf("%w: WithSealer: nil sealer", ErrInvalidOption)
		}
		st.sealer = s
		return nil
	}
}

// WithClock sets the clock used to time events whose Time is zero and
// the audit.pruned events [Store.Prune] writes. The default is time.Now. A
// nil now is [ErrInvalidOption].
func WithClock(now func() time.Time) Option {
	return func(st *Store) error {
		if now == nil {
			return fmt.Errorf("%w: WithClock: nil clock", ErrInvalidOption)
		}
		st.now = now
		return nil
	}
}
