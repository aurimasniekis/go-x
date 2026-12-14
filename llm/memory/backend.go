package memory

import (
	"context"
	"fmt"
	"iter"
	"time"
)

// Blobs stores immutable content by SHA-256, separately per scope: notes,
// and the store's snapshot and revision objects. Implementations must be safe
// for concurrent use.
//
// The store only calls Put with the SHA-256 of data. Put of a sum that is
// already stored is a no-op and must succeed. Get returns an error wrapping
// [ErrNotFound] for a missing sum; it should verify the content against sum
// and return an error wrapping [ErrCorrupt] on a mismatch. A canceled
// context should fail the call.
//
// Scopes passed to a backend are valid [Scope] values, except that the store
// may append one final segment starting with "." for its own bookkeeping; a
// backend must store any scope it is given without validating segments
// further than refusing "", "." and ".." and segments containing "/".
type Blobs interface {
	// Put stores data under its SHA-256 in scope.
	Put(ctx context.Context, scope Scope, sum [32]byte, data []byte) error
	// Get returns the content stored under sum in scope.
	Get(ctx context.Context, scope Scope, sum [32]byte) ([]byte, error)
}

// BlobLister is implemented by [Blobs] that can enumerate and delete content.
// [Collection.Maintain] needs it to garbage-collect; without it, Maintain
// only shortens history.
//
// Touch and Delete form the write barrier that keeps garbage collection from
// removing content a commit has just started to use again: before a commit
// moves the head, the store touches every object it wrote (with the store's
// clock), and Maintain deletes only objects not touched since its cutoff.
// The two must be atomic with respect to each other: once Touch(sum, at) has
// returned nil, no Delete(sum, before) with before <= at may remove sum, and
// Touch of a sum that is not stored (or that a Delete is removing) must
// return an error wrapping [ErrNotFound], after which the store puts it
// again. On [ObjstoreBlobs], a Get racing a Delete that ends up keeping
// the object can fail once with [ErrNotFound]; Memory, Dir and SQL never
// fail that way.
type BlobLister interface {
	// List yields every sum stored in scope, in any order. A failure is
	// yielded as the last element.
	List(ctx context.Context, scope Scope) iter.Seq2[[32]byte, error]
	// Touch records that sum is in use as of at. Touching with an older time than
	// the recorded one keeps the newer time. It returns an error wrapping [ErrNotFound] when sum is not
	// stored.
	Touch(ctx context.Context, scope Scope, sum [32]byte, at time.Time) error
	// Delete removes sum from scope unless it was touched at or after
	// before, and reports whether it removed it. Deleting a missing sum
	// succeeds and reports false.
	Delete(ctx context.Context, scope Scope, sum [32]byte, before time.Time) (bool, error)
}

// Heads holds each collection's current revision: a mutable pointer updated
// only by compare-and-swap. Implementations must be safe for concurrent use,
// and Swap must be atomic across every process sharing the backend.
type Heads interface {
	// Head returns the current revision of scope, or "" when it has none.
	Head(ctx context.Context, scope Scope) (string, error)
	// Swap sets the revision of scope to next if it is currently old (""
	// meaning none) and returns an error wrapping [ErrHeadMoved] otherwise.
	// next is never "".
	Swap(ctx context.Context, scope Scope, old, next string) error
}

// checkBackendScope applies the scope rules every backend shares.
func checkBackendScope(scope Scope) error {
	if len(scope) == 0 {
		return fmt.Errorf("%w: empty scope", ErrInvalidScope)
	}
	for _, seg := range scope {
		if seg == "" || seg == "." || seg == ".." || containsSlash(seg) {
			return fmt.Errorf("%w: segment %q", ErrInvalidScope, seg)
		}
	}
	return nil
}

func containsSlash(s string) bool {
	for i := range len(s) {
		if s[i] == '/' || s[i] == '\\' || s[i] == 0 {
			return true
		}
	}
	return false
}
