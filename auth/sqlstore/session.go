package sqlstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/aurimasniekis/go-x/auth/session"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

// SessionStore keeps [session.Session] values in the sessions table. It
// implements [session.Store], [session.ScopeStore] and [session.TxStore], so
// [session.NewManager] accepts it and the manager's transactional methods
// work. Create it with [Sessions].
//
// Only the digest of the session token and the CSRF secret are stored.
// Every plain method is one transaction on the database's single writer
// (reads use the read pool); the Tx methods run in the caller's
// transaction. A SessionStore is safe for concurrent use.
type SessionStore struct{ db *sqlitedb.DB }

var (
	_ session.Store      = SessionStore{}
	_ session.ScopeStore = SessionStore{}
	_ session.TxStore    = SessionStore{}
)

// Sessions returns the session store over db, whose tables must exist (see
// [Install] and [Schema]). It panics if db is nil.
func Sessions(db *sqlitedb.DB) SessionStore {
	if db == nil {
		panic("sqlstore: Sessions: nil database")
	}
	return SessionStore{db: db}
}

const sessionColumns = `id, user_id, method, provider, scope, auth_us, mfa_us, limited, created_us,
	last_seen_us, expires_us, ip, user_agent, data, revoked_us, revoke_reason`

// Create implements [session.Store]. A duplicate digest or ID returns an
// error wrapping [session.ErrDuplicate].
func (st SessionStore) Create(ctx context.Context, s session.Session, digest, csrfSecret []byte) error {
	return write(ctx, st.db, "session.create", func(q querier) error { return createSession(ctx, q, s, digest, csrfSecret) })
}

// CreateTx implements [session.TxStore] in the transaction q.
func (SessionStore) CreateTx(ctx context.Context, q session.Querier, s session.Session, digest, csrfSecret []byte) error {
	return wrap("session.create", createSession(ctx, q, s, digest, csrfSecret))
}

func createSession(ctx context.Context, q querier, s session.Session, digest, csrfSecret []byte) error {
	data, err := json.Marshal(s.Data)
	if err != nil {
		return fmt.Errorf("encode data: %w", err)
	}
	_, err = q.ExecContext(ctx, `INSERT INTO sessions (digest, csrf_secret, `+sessionColumns+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		digest, csrfSecret, s.ID, s.UserID, s.Method, s.Provider, s.Scope, micros(s.AuthAt), micros(s.MFAAt),
		s.Limited, micros(s.CreatedAt), micros(s.LastSeenAt), micros(s.ExpiresAt), s.IP, s.UserAgent,
		string(data), micros(s.RevokedAt), s.RevokeReason)
	if sqlitedb.IsConstraint(err) {
		return fmt.Errorf("%w: %w", session.ErrDuplicate, err)
	}
	return err
}

// scanSession reads the sessionColumns and then any extra destinations.
func scanSession(row rowScanner, extra ...any) (session.Session, error) {
	var (
		s                                          session.Session
		auth, mfa, created, seen, expires, revoked int64
		data                                       string
	)
	dest := append([]any{
		&s.ID, &s.UserID, &s.Method, &s.Provider, &s.Scope, &auth, &mfa, &s.Limited, &created,
		&seen, &expires, &s.IP, &s.UserAgent, &data, &revoked, &s.RevokeReason,
	}, extra...)
	if err := row.Scan(dest...); err != nil {
		return session.Session{}, err
	}
	s.AuthAt, s.MFAAt, s.CreatedAt = fromMicros(auth), fromMicros(mfa), fromMicros(created)
	s.LastSeenAt, s.ExpiresAt, s.RevokedAt = fromMicros(seen), fromMicros(expires), fromMicros(revoked)
	if err := json.Unmarshal([]byte(data), &s.Data); err != nil {
		return session.Session{}, fmt.Errorf("decode data: %w", err)
	}
	return s, nil
}

// ByDigest implements [session.Store]. An unknown digest returns an error
// wrapping [session.ErrNotFound].
func (st SessionStore) ByDigest(ctx context.Context, digest []byte) (session.Session, []byte, error) {
	var (
		s    session.Session
		csrf []byte
	)
	err := read(ctx, st.db, "session.by_digest", func(q querier) error {
		var err error
		s, csrf, err = sessionByDigest(ctx, q, digest)
		return err
	})
	return s, csrf, err
}

// ByDigestTx implements [session.TxStore] in the transaction q, so it sees
// the transaction's own uncommitted writes.
func (SessionStore) ByDigestTx(ctx context.Context, q session.Querier, digest []byte) (session.Session, []byte, error) {
	s, csrf, err := sessionByDigest(ctx, q, digest)
	return s, csrf, wrap("session.by_digest", err)
}

func sessionByDigest(ctx context.Context, q querier, digest []byte) (session.Session, []byte, error) {
	var csrf []byte
	s, err := scanSession(q.QueryRowContext(ctx, `SELECT `+sessionColumns+`, csrf_secret FROM sessions
		WHERE digest = ?`, digest), &csrf)
	if errors.Is(err, sql.ErrNoRows) {
		return session.Session{}, nil, fmt.Errorf("%w: digest", session.ErrNotFound)
	}
	return s, csrf, err
}

// Touch implements [session.Store]: it only ever moves LastSeenAt forward.
func (st SessionStore) Touch(ctx context.Context, digest []byte, at time.Time) error {
	return write(ctx, st.db, "session.touch", func(q querier) error {
		res, err := q.ExecContext(ctx, `UPDATE sessions SET last_seen_us = max(last_seen_us, ?) WHERE digest = ?`,
			micros(at), digest)
		return requireRow(res, err, session.ErrNotFound)
	})
}

// Revoke implements [session.Store]: one conditional UPDATE, so of several
// concurrent calls exactly one succeeds and the rest get
// [session.ErrRevoked].
func (st SessionStore) Revoke(ctx context.Context, digest []byte, reason string, at time.Time) error {
	return write(ctx, st.db, "session.revoke", func(q querier) error { return revokeSession(ctx, q, digest, reason, at) })
}

// RevokeTx implements [session.TxStore] in the transaction q.
func (SessionStore) RevokeTx(ctx context.Context, q session.Querier, digest []byte, reason string, at time.Time) error {
	return wrap("session.revoke", revokeSession(ctx, q, digest, reason, at))
}

func revokeSession(ctx context.Context, q querier, digest []byte, reason string, at time.Time) error {
	n, err := execCount(ctx, q, `UPDATE sessions SET revoked_us = ?, revoke_reason = ?
		WHERE digest = ? AND revoked_us = 0`, micros(at), reason, digest)
	if err != nil {
		return err
	}
	if n > 0 {
		return nil
	}
	found, err := exists(ctx, q, `SELECT 1 FROM sessions WHERE digest = ?`, digest)
	if err != nil {
		return err
	}
	if !found {
		return session.ErrNotFound
	}
	return session.ErrRevoked
}

// RevokeID implements [session.Store]; an already revoked session keeps its
// first revocation and is not an error.
func (st SessionStore) RevokeID(ctx context.Context, userID, id, reason string, at time.Time) error {
	return write(ctx, st.db, "session.revoke_id", func(q querier) error { return revokeSessionID(ctx, q, userID, id, reason, at) })
}

// RevokeIDTx implements [session.TxStore] in the transaction q.
func (SessionStore) RevokeIDTx(ctx context.Context, q session.Querier, userID, id, reason string, at time.Time) error {
	return wrap("session.revoke_id", revokeSessionID(ctx, q, userID, id, reason, at))
}

func revokeSessionID(ctx context.Context, q querier, userID, id, reason string, at time.Time) error {
	n, err := execCount(ctx, q, `UPDATE sessions SET revoked_us = ?, revoke_reason = ?
		WHERE id = ? AND user_id = ? AND revoked_us = 0`, micros(at), reason, id, userID)
	if err != nil || n > 0 {
		return err
	}
	found, err := exists(ctx, q, `SELECT 1 FROM sessions WHERE id = ? AND user_id = ?`, id, userID)
	if err != nil {
		return err
	}
	if !found {
		return session.ErrNotFound
	}
	return nil
}

// RevokeUser implements [session.Store].
func (st SessionStore) RevokeUser(ctx context.Context, userID, exceptID, reason string, at time.Time) (int64, error) {
	var n int64
	err := write(ctx, st.db, "session.revoke_user", func(q querier) error {
		var err error
		n, err = revokeSessionUser(ctx, q, userID, exceptID, reason, at)
		return err
	})
	return n, err
}

// RevokeUserTx implements [session.TxStore] in the transaction q.
func (SessionStore) RevokeUserTx(ctx context.Context, q session.Querier, userID, exceptID, reason string, at time.Time) (int64, error) {
	n, err := revokeSessionUser(ctx, q, userID, exceptID, reason, at)
	return n, wrap("session.revoke_user", err)
}

func revokeSessionUser(ctx context.Context, q querier, userID, exceptID, reason string, at time.Time) (int64, error) {
	return execCount(ctx, q, `UPDATE sessions SET revoked_us = ?, revoke_reason = ?
		WHERE user_id = ? AND id <> ? AND revoked_us = 0`, micros(at), reason, userID, exceptID)
}

// RevokeScope implements [session.ScopeStore]. An empty scope returns an
// error wrapping [session.ErrInvalidInput].
func (st SessionStore) RevokeScope(ctx context.Context, scope, reason string, at time.Time) (int64, error) {
	if scope == "" {
		return 0, fmt.Errorf("sqlstore: session.revoke_scope: %w: empty scope", session.ErrInvalidInput)
	}
	var n int64
	err := write(ctx, st.db, "session.revoke_scope", func(q querier) error {
		var err error
		n, err = execCount(ctx, q, `UPDATE sessions SET revoked_us = ?, revoke_reason = ?
			WHERE scope = ? AND revoked_us = 0`, micros(at), reason, scope)
		return err
	})
	return n, err
}

// List implements [session.Store]: the user's sessions that are not revoked,
// by creation time and ID.
func (st SessionStore) List(ctx context.Context, userID string) ([]session.Session, error) {
	var out []session.Session
	err := read(ctx, st.db, "session.list", func(q querier) error {
		rows, err := q.QueryContext(ctx, `SELECT `+sessionColumns+` FROM sessions
			WHERE user_id = ? AND revoked_us = 0 ORDER BY created_us, id`, userID)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			s, err := scanSession(rows)
			if err != nil {
				return err
			}
			out = append(out, s)
		}
		return rows.Err()
	})
	return out, err
}

// Purge implements [session.Store]: it deletes every revoked session, every
// session whose expiry is not after expiredBefore and every session last
// seen at or before idleBefore, and returns how many it deleted. Run it
// from a periodic job (see [Purge]).
func (st SessionStore) Purge(ctx context.Context, expiredBefore, idleBefore time.Time) (int64, error) {
	var n int64
	err := write(ctx, st.db, "session.purge", func(q querier) error {
		var err error
		n, err = execCount(ctx, q, `DELETE FROM sessions
			WHERE revoked_us <> 0 OR expires_us <= ? OR last_seen_us <= ?`, micros(expiredBefore), micros(idleBefore))
		return err
	})
	return n, err
}
