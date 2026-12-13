package keyring

import (
	"context"
	"slices"
	"time"
)

// KeyStore persists the wrapped data keys and the canary of a [Keyring].
// Implement it over the application's database; [MemoryStore] is an
// in-memory implementation for tests and examples, and the keyringtest
// package checks an implementation against this contract.
//
// The store never sees plaintext key material: [Key.Wrapped] and
// [Canary.Wrapped] are encrypted by the [KeyWrapper]. Implementations must
// be safe for concurrent use, must not retain the byte slices they are
// given, and must return copies.
//
// Every method must honor ctx: when ctx is done it returns an error that
// wraps ctx.Err() (so errors.Is(err, context.Canceled) holds) and leaves
// the store unchanged. [keyringtest.Run] checks this.
type KeyStore interface {
	// Keys returns every key, retired ones included, in any order.
	Keys(ctx context.Context) ([]Key, error)
	// CreateKey stores a new key. It returns [ErrConflict] when a key with
	// the same purpose and version exists, retired or not.
	CreateKey(ctx context.Context, k Key) error
	// RetireKey sets RetiredAt to at and deletes the wrapped key material
	// of a key, so that it can never be loaded again. It returns
	// [ErrNotFound] when the key does not exist, and nil without changes
	// when it is already retired.
	RetireKey(ctx context.Context, p Purpose, version uint32, at time.Time) error
	// RewrapKey replaces the WrapperID and Wrapped of a key, if its current
	// WrapperID is fromWrapperID and it is not retired. It returns
	// [ErrNotFound] when the key does not exist and [ErrConflict] when the
	// key is retired or its WrapperID differs.
	RewrapKey(ctx context.Context, p Purpose, version uint32, fromWrapperID, wrapperID string, wrapped []byte) error
	// Canary returns the canary, or [ErrNotFound] when there is none.
	Canary(ctx context.Context) (Canary, error)
	// PutCanary stores c. With an empty fromWrapperID it creates the
	// canary and returns [ErrConflict] if one exists; otherwise it replaces
	// the canary only if the current one's WrapperID is fromWrapperID, and
	// returns [ErrConflict] if not (or if there is none).
	PutCanary(ctx context.Context, c Canary, fromWrapperID string) error
}

// Key is one stored data key: a version of a purpose, wrapped by a key
// wrapper. The newest version of a purpose that is not retired is its
// active version.
type Key struct {
	// Purpose is the purpose the key belongs to.
	Purpose Purpose
	// Version numbers the keys of a purpose from 1; a rotation adds the
	// next version.
	Version uint32
	// WrapperID is the [KeyWrapper.ID] of the wrapper that wrapped the key.
	// It is not secret.
	WrapperID string
	// Wrapped is the data key encrypted by the wrapper. It is nil once the
	// key is retired.
	Wrapped []byte
	// CreatedAt is when the key was created.
	CreatedAt time.Time
	// RetiredAt is when the key was retired; zero while it is in use.
	RetiredAt time.Time
}

// Retired reports whether the key has been retired.
func (k Key) Retired() bool { return !k.RetiredAt.IsZero() }

// clone returns k with its own copy of Wrapped.
func (k Key) clone() Key {
	k.Wrapped = slices.Clone(k.Wrapped)
	return k
}

// Canary is a known value wrapped by the key wrapper next to the keys. On
// [Load] it proves that the configured wrapper is the one the keys were
// created with, and its presence without keys reveals lost keys.
type Canary struct {
	// WrapperID is the [KeyWrapper.ID] of the wrapper that wrapped it.
	WrapperID string
	// Wrapped is the canary value encrypted by the wrapper.
	Wrapped []byte
}
