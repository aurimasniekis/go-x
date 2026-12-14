//nolint:wrapcheck // driver errors pass through unchanged, so sqlitedb classifiers and errors.Is keep working
package main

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

// micros and fromMicros map the zero time to 0, the "never" of the schema.
func micros(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return sqlitedb.Micros(t)
}

func fromMicros(us int64) time.Time {
	if us == 0 {
		return time.Time{}
	}
	return sqlitedb.FromMicros(us)
}

// sessionStore implements session.Store (and session.ScopeStore) on SQLite.
// session.Manager keeps no state of its own; sessiontest checks this file
// against the store contract.
type sessionStore struct{ db *sqlitedb.DB }

const sessionColumns = `id, user_id, method, provider, scope, auth_us, mfa_us, limited, created_us,
	last_seen_us, expires_us, ip, user_agent, data, revoked_us, revoke_reason`

func (st sessionStore) Create(ctx context.Context, s session.Session, digest, csrfSecret []byte) error {
	data, err := json.Marshal(s.Data)
	if err != nil {
		return err
	}
	err = st.db.Tx(ctx, "session.create", func(tx *sqlitedb.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO sessions (digest, csrf_secret, `+sessionColumns+`)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			digest, csrfSecret, s.ID, s.UserID, s.Method, s.Provider, s.Scope, micros(s.AuthAt), micros(s.MFAAt),
			s.Limited, micros(s.CreatedAt), micros(s.LastSeenAt), micros(s.ExpiresAt), s.IP, s.UserAgent,
			string(data), micros(s.RevokedAt), s.RevokeReason)
		return err
	})
	if sqlitedb.IsConstraint(err) {
		return fmt.Errorf("%w: %w", session.ErrDuplicate, err)
	}
	return err
}

type rowScanner interface{ Scan(dest ...any) error }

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
	err := row.Scan(dest...)
	if err != nil {
		return session.Session{}, err
	}
	s.AuthAt, s.MFAAt, s.CreatedAt = fromMicros(auth), fromMicros(mfa), fromMicros(created)
	s.LastSeenAt, s.ExpiresAt, s.RevokedAt = fromMicros(seen), fromMicros(expires), fromMicros(revoked)
	if err := json.Unmarshal([]byte(data), &s.Data); err != nil {
		return session.Session{}, err
	}
	return s, nil
}

func (st sessionStore) ByDigest(ctx context.Context, digest []byte) (session.Session, []byte, error) {
	var (
		s    session.Session
		csrf []byte
	)
	err := st.db.ReadTx(ctx, "session.by_digest", func(tx *sqlitedb.Tx) error {
		var err error
		s, err = scanSession(tx.QueryRowContext(ctx, `SELECT `+sessionColumns+`, csrf_secret FROM sessions
			WHERE digest = ?`, digest), &csrf)
		return err
	})
	if errors.Is(err, sql.ErrNoRows) {
		return session.Session{}, nil, fmt.Errorf("%w: digest", session.ErrNotFound)
	}
	return s, csrf, err
}

func (st sessionStore) Touch(ctx context.Context, digest []byte, at time.Time) error {
	return st.db.Tx(ctx, "session.touch", func(tx *sqlitedb.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE sessions SET last_seen_us = max(last_seen_us, ?) WHERE digest = ?`,
			micros(at), digest)
		return requireRow(res, err, session.ErrNotFound)
	})
}

// requireRow turns "no row changed" into the given sentinel.
func requireRow(res sql.Result, err error, missing error) error {
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n == 0 {
		if err != nil {
			return err
		}
		return missing
	}
	return nil
}

func (st sessionStore) Revoke(ctx context.Context, digest []byte, reason string, at time.Time) error {
	return st.db.Tx(ctx, "session.revoke", func(tx *sqlitedb.Tx) error {
		// One conditional UPDATE: of several concurrent calls only one wins.
		res, err := tx.ExecContext(ctx, `UPDATE sessions SET revoked_us = ?, revoke_reason = ?
			WHERE digest = ? AND revoked_us = 0`, micros(at), reason, digest)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			return nil
		}
		var one int
		err = tx.QueryRowContext(ctx, `SELECT 1 FROM sessions WHERE digest = ?`, digest).Scan(&one)
		if errors.Is(err, sql.ErrNoRows) {
			return session.ErrNotFound
		}
		if err != nil {
			return err
		}
		return session.ErrRevoked
	})
}

func (st sessionStore) RevokeID(ctx context.Context, userID, id, reason string, at time.Time) error {
	return st.db.Tx(ctx, "session.revoke_id", func(tx *sqlitedb.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE sessions SET revoked_us = ?, revoke_reason = ?
			WHERE id = ? AND user_id = ? AND revoked_us = 0`, micros(at), reason, id, userID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			return nil
		}
		var one int
		err = tx.QueryRowContext(ctx, `SELECT 1 FROM sessions WHERE id = ? AND user_id = ?`, id, userID).Scan(&one)
		if errors.Is(err, sql.ErrNoRows) {
			return session.ErrNotFound
		}
		return err // nil: already revoked keeps its first revocation
	})
}

func (st sessionStore) RevokeUser(ctx context.Context, userID, exceptID, reason string, at time.Time) (int64, error) {
	var n int64
	err := st.db.Tx(ctx, "session.revoke_user", func(tx *sqlitedb.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE sessions SET revoked_us = ?, revoke_reason = ?
			WHERE user_id = ? AND id <> ? AND revoked_us = 0`, micros(at), reason, userID, exceptID)
		if err != nil {
			return err
		}
		n, err = res.RowsAffected()
		return err
	})
	return n, err
}

func (st sessionStore) RevokeScope(ctx context.Context, scope, reason string, at time.Time) (int64, error) {
	if scope == "" {
		return 0, fmt.Errorf("%w: empty scope", session.ErrInvalidInput)
	}
	var n int64
	err := st.db.Tx(ctx, "session.revoke_scope", func(tx *sqlitedb.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE sessions SET revoked_us = ?, revoke_reason = ?
			WHERE scope = ? AND revoked_us = 0`, micros(at), reason, scope)
		if err != nil {
			return err
		}
		n, err = res.RowsAffected()
		return err
	})
	return n, err
}

func (st sessionStore) List(ctx context.Context, userID string) ([]session.Session, error) {
	var out []session.Session
	err := st.db.ReadTx(ctx, "session.list", func(tx *sqlitedb.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT `+sessionColumns+` FROM sessions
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

func (st sessionStore) Purge(ctx context.Context, expiredBefore, idleBefore time.Time) (int64, error) {
	var n int64
	err := st.db.Tx(ctx, "session.purge", func(tx *sqlitedb.Tx) error {
		res, err := tx.ExecContext(ctx, `DELETE FROM sessions
			WHERE revoked_us <> 0 OR expires_us <= ? OR last_seen_us <= ?`, micros(expiredBefore), micros(idleBefore))
		if err != nil {
			return err
		}
		n, err = res.RowsAffected()
		return err
	})
	return n, err
}
