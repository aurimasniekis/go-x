package sqlstore

import (
	"context"
	"fmt"
	"time"

	"github.com/aurimasniekis/go-x/ratelimit"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

// PurgeOptions says what [Purge] deletes. The zero value deletes revoked and
// expired sessions, expired sign-in flows and decayed backoff states, and
// keeps API tokens. With Stores it works on the selected stores only.
type PurgeOptions struct {
	// SessionIdle, when positive, also deletes sessions not seen for this
	// long. Set it to the manager's idle timeout (session.WithIdleTimeout).
	// Zero deletes no session for idleness alone.
	SessionIdle time.Duration
	// SessionRetention, when positive, keeps a session for this long after
	// it was revoked, reached its expiry or (with SessionIdle) went idle. Set
	// it to the manager's session.WithRetention, or Purge deletes the history
	// that option is meant to keep. Zero deletes ended sessions at once.
	SessionRetention time.Duration
	// BackoffDecay is how long a backoff state is kept after its last
	// failure or attempt. Zero means [ratelimit.DefaultDecay]; set it to the
	// decay the [ratelimit.Backoff] uses.
	BackoffDecay time.Duration
	// TokenGrace, when positive, deletes API tokens that expired or were
	// revoked more than this long ago. Zero keeps every token record.
	TokenGrace time.Duration
	// Tables names the tables to purge; zero fields mean the defaults (see
	// [WithTables]).
	Tables Tables
	// Stores selects the stores to purge, as [WithStores] does for
	// [Install]: `Stores: sqlstore.NewStoreSet(sqlstore.StoreOIDCStates)`.
	// The zero value means all of them. The tables of the others are not
	// touched and need not exist, and their counts stay zero.
	Stores StoreSet
}

// PurgeReport counts what [Purge] deleted.
type PurgeReport struct {
	Sessions int64
	Tokens   int64
	States   int64
	Backoff  int64
}

// Purge deletes the rows that can no longer matter, at time now, in this
// order: sessions, API tokens, sign-in flows, backoff states. It stops at the
// first error and returns the counts so far with it. Call it from a
// periodic job, for example every few minutes; it is safe to run
// concurrently with the stores and in several processes. Each table is
// purged in its own transaction, so a long backlog never holds the writer
// for the whole run. It returns an error wrapping [ErrInvalidOption] for a
// nil db, an invalid table name or an invalid PurgeOptions.Stores, before
// deleting anything.
func Purge(ctx context.Context, db *sqlitedb.DB, now time.Time, opts PurgeOptions) (PurgeReport, error) {
	var rep PurgeReport
	if db == nil {
		return rep, fmt.Errorf("sqlstore: purge: nil database: %w", ErrInvalidOption)
	}
	if _, err := resolveTables([]Option{WithTables(opts.Tables)}); err != nil {
		return rep, fmt.Errorf("sqlstore: purge: %w", err)
	}
	if err := opts.Stores.check(); err != nil {
		return rep, fmt.Errorf("sqlstore: purge: %w", err)
	}
	var err error
	if opts.Stores.has(StoreSessions) {
		if rep.Sessions, err = purgeSessions(ctx, Sessions(db, WithTables(opts.Tables)), now, opts); err != nil {
			return rep, err
		}
	}
	if opts.TokenGrace > 0 && opts.Stores.has(StoreAPITokens) {
		if rep.Tokens, err = Tokens[struct{}](db, WithTables(opts.Tables)).Purge(ctx, now.Add(-opts.TokenGrace)); err != nil {
			return rep, err
		}
	}
	if opts.Stores.has(StoreOIDCStates) {
		if rep.States, err = OIDCStates(db, WithTables(opts.Tables)).Purge(ctx, now); err != nil {
			return rep, err
		}
	}
	if !opts.Stores.has(StoreLoginThrottle) {
		return rep, nil
	}
	decay := opts.BackoffDecay
	if decay <= 0 {
		decay = ratelimit.DefaultDecay
	}
	rep.Backoff, err = Backoff(db, WithTables(opts.Tables)).Prune(ctx, now.Add(-decay))
	return rep, err
}

// purgeSessions deletes the sessions that ended more than the retention
// period before now.
func purgeSessions(ctx context.Context, st SessionStore, now time.Time, opts PurgeOptions) (int64, error) {
	kept := now.Add(-max(opts.SessionRetention, 0))
	var idleBefore time.Time // the zero time never matches a session that was seen
	if opts.SessionIdle > 0 {
		idleBefore = kept.Add(-opts.SessionIdle)
	}
	if opts.SessionRetention > 0 {
		return st.PurgeRetained(ctx, kept, kept, idleBefore)
	}
	return st.Purge(ctx, kept, idleBefore)
}
