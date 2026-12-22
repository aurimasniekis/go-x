package session

import (
	"context"
	"time"
)

// RetentionStore is a [Store] that can keep ended sessions for a while.
// It is optional, and required by [WithRetention]. [MemoryStore]
// implements it.
type RetentionStore interface {
	Store
	// PurgeRetained deletes every session whose RevokedAt is set and not
	// after revokedBefore, whose ExpiresAt is not after expiredBefore,
	// or whose LastSeenAt is not after idleBefore, and returns how many
	// it deleted. Unlike [Store.Purge] it keeps sessions revoked after
	// revokedBefore.
	PurgeRetained(ctx context.Context, revokedBefore, expiredBefore, idleBefore time.Time) (int64, error)
}

// WithRetention makes [Manager.Purge] keep a session for d after it
// ended (was revoked or rotated, went idle or reached its absolute
// lifetime, whichever came first), such as 30*24*time.Hour to keep a
// history of sign-ins for 30 days. Kept sessions stay refused. Default:
// 0, ended sessions are deleted by the next purge.
//
// A positive d needs a store that implements [RetentionStore].
// [NewManager] fails with [ErrInvalidOption] for one that does not, and
// for a negative d.
func WithRetention(d time.Duration) Option { return func(c *config) { c.retention = d } }
