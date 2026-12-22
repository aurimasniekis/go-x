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

// WithUseNumber makes [Store.Query] and [Store.List] decode the numbers in
// Details, at any depth, as [encoding/json.Number]
// ([encoding/json.Decoder.UseNumber]): the number's exact stored text. Use it
// when Details hold integers that may exceed 2^53, such as int64 identifiers
// or nanosecond times, which the default float64 rounds. Read them with
// [encoding/json.Number.Int64], or with strconv or math/big for values outside
// int64. It affects reading only: stored events, hashes and [Store.Verify] are
// the same with and without it.
// The default is off: numbers are float64.
func WithUseNumber() Option {
	return func(st *Store) error {
		st.useNumber = true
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

// WithEventsTable sets the name of the events table. The default is
// [DefaultEventsTable]. A name that is not a plain SQL identifier is
// [ErrInvalidOption].
func WithEventsTable(name string) Option {
	return func(st *Store) error {
		st.tables.Events = name
		return st.tables.check()
	}
}

// WithPruneTable sets the name of the prune anchor table. The default is
// [DefaultPruneTable]. A name that is not a plain SQL identifier is
// [ErrInvalidOption].
func WithPruneTable(name string) Option {
	return func(st *Store) error {
		st.tables.Prune = name
		return st.tables.check()
	}
}

// WithIDFunc sets the function that makes the ID of an event whose ID is
// empty. The default is "evt_" and a lowercase ULID, increasing within a
// Store. The ID must be unique in the table. A nil fn is [ErrInvalidOption].
func WithIDFunc(fn func() string) Option {
	return func(st *Store) error {
		if fn == nil {
			return fmt.Errorf("%w: WithIDFunc: nil function", ErrInvalidOption)
		}
		st.idFn = fn
		return nil
	}
}
