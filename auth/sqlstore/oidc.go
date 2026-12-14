package sqlstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/aurimasniekis/go-x/auth/oidc"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

// OIDCStateStore keeps [oidc.FlowState] records in the oidc_states table. It
// implements [oidc.StateStore]: a flow is stored by Put when a sign-in
// starts and removed by Take when the callback arrives, so a state is
// single use even across processes sharing the database. Create it with
// [OIDCStates].
//
// Expired records are not removed by Put or Take (Take does not judge
// expiry, the client does): call [OIDCStateStore.Purge] from a periodic job
// (see [Purge]). Because starting a sign-in needs no authentication, rate
// limit the endpoint that does it. An OIDCStateStore is safe for concurrent
// use.
type OIDCStateStore struct{ db *sqlitedb.DB }

var _ oidc.StateStore = OIDCStateStore{}

// OIDCStates returns the sign-in flow store over db, whose tables must exist
// (see [Install] and [Schema]). It panics if db is nil.
func OIDCStates(db *sqlitedb.DB) OIDCStateStore {
	if db == nil {
		panic("sqlstore: OIDCStates: nil database")
	}
	return OIDCStateStore{db: db}
}

const stateColumns = `state_digest, nonce_digest, binding_digest, verifier, provider_id, purpose, return_to,
	user_id, session_id, redirect_uri, reauth, started_us, expires_us`

// Put implements [oidc.StateStore]. It returns an error for an empty digest
// and for a digest that is already stored.
func (st OIDCStateStore) Put(ctx context.Context, fs oidc.FlowState) error {
	if len(fs.StateDigest) == 0 {
		return fmt.Errorf("sqlstore: oidc.put: empty state digest: %w", ErrInvalidOption)
	}
	return write(ctx, st.db, "oidc.put", func(q querier) error {
		_, err := q.ExecContext(ctx, `INSERT INTO oidc_states (`+stateColumns+`)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			fs.StateDigest, orEmpty(fs.NonceDigest), orEmpty(fs.BindingDigest), orEmpty(fs.Verifier), fs.ProviderID,
			fs.Purpose, fs.ReturnTo, fs.UserID, fs.SessionID, fs.RedirectURI, fs.Reauth,
			micros(fs.StartedAt), micros(fs.ExpiresAt))
		if sqlitedb.IsConstraint(err) {
			return fmt.Errorf("duplicate flow: %w", err)
		}
		return err
	})
}

// orEmpty stores a nil slice as an empty BLOB, never as NULL.
func orEmpty(b []byte) []byte {
	if b == nil {
		return []byte{}
	}
	return b
}

// Take implements [oidc.StateStore]: one DELETE ... RETURNING, so of
// concurrent calls exactly one gets the record and the others get an error
// wrapping [oidc.ErrStateNotFound].
func (st OIDCStateStore) Take(ctx context.Context, stateDigest []byte) (oidc.FlowState, error) {
	var fs oidc.FlowState
	err := write(ctx, st.db, "oidc.take", func(q querier) error {
		var started, expires int64
		err := q.QueryRowContext(ctx, `DELETE FROM oidc_states WHERE state_digest = ? RETURNING `+stateColumns, stateDigest).
			Scan(&fs.StateDigest, &fs.NonceDigest, &fs.BindingDigest, &fs.Verifier, &fs.ProviderID, &fs.Purpose,
				&fs.ReturnTo, &fs.UserID, &fs.SessionID, &fs.RedirectURI, &fs.Reauth, &started, &expires)
		if errors.Is(err, sql.ErrNoRows) {
			return oidc.ErrStateNotFound
		}
		fs.StartedAt, fs.ExpiresAt = fromMicros(started), fromMicros(expires)
		return err //nolint:wrapcheck // wrapped by write
	})
	if err != nil {
		return oidc.FlowState{}, err
	}
	return fs, nil
}

// Purge deletes every flow that expired before now and returns how many it
// deleted.
func (st OIDCStateStore) Purge(ctx context.Context, now time.Time) (int64, error) {
	var n int64
	err := write(ctx, st.db, "oidc.purge", func(q querier) error {
		var err error
		n, err = execCount(ctx, q, `DELETE FROM oidc_states WHERE expires_us < ?`, micros(now))
		return err
	})
	return n, err
}
