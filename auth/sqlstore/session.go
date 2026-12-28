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

// SessionStore keeps [session.Session] values in the auth_sessions table (or the table set with [WithTables]). It
// implements [session.Store], [session.ScopeStore], [session.TxStore],
// [session.ReauthTxStore] (and so [session.ReauthStore]), [session.IDStore],
// [session.RetentionStore] and [session.ReportTxStore] (and so
// [session.ReportStore]), so [session.NewManager] accepts it, with
// session.WithRetention too, and the manager's transactional methods,
// Reauthenticate, ValidateID and RevokeIDReport work. Create it with
// [Sessions].
//
// Only the digest of the session token and the CSRF secret are stored.
// Every plain method is one transaction on the database's single writer
// (reads use the read pool), except [SessionStore.Touch], a single statement
// that is not retried; the Tx methods run in the caller's transaction. A
// SessionStore is safe for concurrent use.
type SessionStore struct {
	db *sqlitedb.DB
	t  Tables
}

var (
	_ session.Store          = SessionStore{}
	_ session.ScopeStore     = SessionStore{}
	_ session.TxStore        = SessionStore{}
	_ session.ReauthTxStore  = SessionStore{}
	_ session.IDStore        = SessionStore{}
	_ session.RetentionStore = SessionStore{}
	_ session.ReportTxStore  = SessionStore{}
)

// Sessions returns the session store over db, whose tables must exist (see [Install] and [Schema]). Pass the
// same [WithTables] option to every call that touches the tables; an invalid
// table name panics, as does a nil db.
func Sessions(db *sqlitedb.DB, opts ...Option) SessionStore {
	if db == nil {
		panic("sqlstore: Sessions: nil database")
	}
	return SessionStore{db: db, t: mustTables("Sessions", opts)}
}

const sessionColumns = `id, user_id, method, provider, scope, auth_at, mfa_at, limited, created_at,
	last_seen_at, expires_at, ip, user_agent, data, revoked_at, revoke_reason`

// Create implements [session.Store]. A duplicate digest or ID returns an
// error wrapping [session.ErrDuplicate].
func (st SessionStore) Create(ctx context.Context, s session.Session, digest, csrfSecret []byte) error {
	return write(ctx, st.db, "session.create", func(q querier) error { return createSession(ctx, q, st.t.Sessions, s, digest, csrfSecret) })
}

// CreateTx implements [session.TxStore] in the transaction q.
func (st SessionStore) CreateTx(ctx context.Context, q session.Querier, s session.Session, digest, csrfSecret []byte) error {
	return wrap("session.create", createSession(ctx, q, st.t.Sessions, s, digest, csrfSecret))
}

func createSession(ctx context.Context, q querier, tbl string, s session.Session, digest, csrfSecret []byte) error {
	data, err := json.Marshal(s.Data)
	if err != nil {
		return fmt.Errorf("encode data: %w", err)
	}
	_, err = q.ExecContext(ctx, `INSERT INTO `+tbl+` (digest, csrf_secret, `+sessionColumns+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		digest, csrfSecret, s.ID, s.UserID, s.Method, s.Provider, s.Scope, millis(s.AuthAt), millis(s.MFAAt),
		s.Limited, millis(s.CreatedAt), millis(s.LastSeenAt), millis(s.ExpiresAt), s.IP, s.UserAgent,
		string(data), millis(s.RevokedAt), s.RevokeReason)
	if isDuplicate(err) {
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
	s.AuthAt, s.MFAAt, s.CreatedAt = fromMillis(auth), fromMillis(mfa), fromMillis(created)
	s.LastSeenAt, s.ExpiresAt, s.RevokedAt = fromMillis(seen), fromMillis(expires), fromMillis(revoked)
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
		s, csrf, err = sessionByDigest(ctx, q, st.t.Sessions, digest)
		return err
	})
	return s, csrf, err
}

// ByDigestTx implements [session.TxStore] in the transaction q, so it sees
// the transaction's own uncommitted writes.
func (st SessionStore) ByDigestTx(ctx context.Context, q session.Querier, digest []byte) (session.Session, []byte, error) {
	s, csrf, err := sessionByDigest(ctx, q, st.t.Sessions, digest)
	return s, csrf, wrap("session.by_digest", err)
}

func sessionByDigest(ctx context.Context, q querier, tbl string, digest []byte) (session.Session, []byte, error) {
	var csrf []byte
	s, err := scanSession(q.QueryRowContext(ctx, `SELECT `+sessionColumns+`, csrf_secret FROM `+tbl+`
		WHERE digest = ?`, digest), &csrf)
	if errors.Is(err, sql.ErrNoRows) {
		return session.Session{}, nil, fmt.Errorf("%w: digest", session.ErrNotFound)
	}
	return s, csrf, err
}

// ByID implements [session.IDStore]: it returns the session with this ID,
// revoked or not. An unknown ID returns an error wrapping
// [session.ErrNotFound].
func (st SessionStore) ByID(ctx context.Context, id string) (session.Session, error) {
	var s session.Session
	err := read(ctx, st.db, "session.by_id", func(q querier) error {
		var err error
		s, err = scanSession(q.QueryRowContext(ctx, `SELECT `+sessionColumns+` FROM `+st.t.Sessions+` WHERE id = ?`, id))
		if errors.Is(err, sql.ErrNoRows) {
			return fmt.Errorf("%w: id", session.ErrNotFound)
		}
		return err
	})
	return s, err
}

// Reauthenticate implements [session.ReauthStore]: it moves AuthAt and MFAAt
// forward to authAt and mfaAt in one conditional UPDATE; a zero or earlier
// time leaves that field as it is. It returns an error wrapping
// [session.ErrRevoked] for a revoked session and [session.ErrNotFound] for an
// unknown digest.
func (st SessionStore) Reauthenticate(ctx context.Context, digest []byte, authAt, mfaAt time.Time) error {
	return write(ctx, st.db, "session.reauthenticate", func(q querier) error {
		return reauthenticateSession(ctx, q, st.t.Sessions, digest, authAt, mfaAt)
	})
}

// ReauthenticateTx implements [session.ReauthTxStore] in the transaction q.
func (st SessionStore) ReauthenticateTx(ctx context.Context, q session.Querier, digest []byte, authAt, mfaAt time.Time) error {
	return wrap("session.reauthenticate", reauthenticateSession(ctx, q, st.t.Sessions, digest, authAt, mfaAt))
}

func reauthenticateSession(ctx context.Context, q querier, tbl string, digest []byte, authAt, mfaAt time.Time) error {
	return updateLive(ctx, q, tbl, digest, `UPDATE `+tbl+` SET auth_at = max(auth_at, ?), mfa_at = max(mfa_at, ?)
		WHERE digest = ? AND revoked_at = 0`, millis(authAt), millis(mfaAt), digest)
}

// updateLive runs query, an UPDATE of the unrevoked session with digest. When
// it changes no row it returns [session.ErrRevoked] if the session exists and
// [session.ErrNotFound] otherwise.
func updateLive(ctx context.Context, q querier, tbl string, digest []byte, query string, args ...any) error {
	n, err := execCount(ctx, q, query, args...)
	if err != nil || n > 0 {
		return err
	}
	found, err := exists(ctx, q, `SELECT 1 FROM `+tbl+` WHERE digest = ?`, digest)
	if err != nil {
		return err
	}
	if !found {
		return session.ErrNotFound
	}
	return session.ErrRevoked
}

// Touch implements [session.Store]: it only ever moves LastSeenAt forward. An
// unknown digest returns an error wrapping [session.ErrNotFound].
//
// The write is best effort and is tried once, unlike the store's other
// writes: while another process holds SQLite's write lock it waits at most
// one busy timeout and then returns an error for which [sqlitedb.IsBusy] is
// true. It is not a [sqlitedb.DB.Tx], so sqlitedb.WithObserver does not see
// it. Waiting for this process's writer connection, which other writes may
// hold, comes on top and ends with ctx.
func (st SessionStore) Touch(ctx context.Context, digest []byte, at time.Time) error {
	n, err := touchExec(ctx, st.db, `UPDATE `+st.t.Sessions+` SET last_seen_at = max(last_seen_at, ?) WHERE digest = ?`,
		millis(at), digest)
	if err == nil && n == 0 {
		err = session.ErrNotFound
	}
	return wrap("session.touch", err)
}

// Revoke implements [session.Store]: one conditional UPDATE, so of several
// concurrent calls exactly one succeeds and the rest get
// [session.ErrRevoked].
func (st SessionStore) Revoke(ctx context.Context, digest []byte, reason string, at time.Time) error {
	return write(ctx, st.db, "session.revoke", func(q querier) error { return revokeSession(ctx, q, st.t.Sessions, digest, reason, at) })
}

// RevokeTx implements [session.TxStore] in the transaction q.
func (st SessionStore) RevokeTx(ctx context.Context, q session.Querier, digest []byte, reason string, at time.Time) error {
	return wrap("session.revoke", revokeSession(ctx, q, st.t.Sessions, digest, reason, at))
}

func revokeSession(ctx context.Context, q querier, tbl string, digest []byte, reason string, at time.Time) error {
	return updateLive(ctx, q, tbl, digest, `UPDATE `+tbl+` SET revoked_at = ?, revoke_reason = ?
		WHERE digest = ? AND revoked_at = 0`, millis(at), reason, digest)
}

// RevokeID implements [session.Store]; an already revoked session keeps its
// first revocation and is not an error.
func (st SessionStore) RevokeID(ctx context.Context, userID, id, reason string, at time.Time) error {
	_, err := st.RevokeIDReport(ctx, userID, id, reason, at)
	return err
}

// RevokeIDTx implements [session.TxStore] in the transaction q.
func (st SessionStore) RevokeIDTx(ctx context.Context, q session.Querier, userID, id, reason string, at time.Time) error {
	_, err := st.RevokeIDReportTx(ctx, q, userID, id, reason, at)
	return err
}

// RevokeIDReport implements [session.ReportStore]: it is
// [SessionStore.RevokeID] that also reports whether this call revoked the
// session. It is one conditional UPDATE, so of several concurrent calls
// exactly one gets true. It returns false and no error when the session was
// already revoked, and false with every error, including one wrapping
// [session.ErrNotFound] when userID has no session with that ID.
func (st SessionStore) RevokeIDReport(ctx context.Context, userID, id, reason string, at time.Time) (bool, error) {
	var revoked bool
	err := write(ctx, st.db, "session.revoke_id", func(q querier) error {
		var err error
		revoked, err = revokeSessionID(ctx, q, st.t.Sessions, userID, id, reason, at)
		return err
	})
	return revoked && err == nil, err
}

// RevokeIDReportTx implements [session.ReportTxStore]: it is
// [SessionStore.RevokeIDReport] in the transaction q. A true result holds
// only once that transaction commits.
func (st SessionStore) RevokeIDReportTx(ctx context.Context, q session.Querier, userID, id, reason string, at time.Time) (bool, error) {
	revoked, err := revokeSessionID(ctx, q, st.t.Sessions, userID, id, reason, at)
	return revoked, wrap("session.revoke_id", err)
}

// revokeSessionID reports whether it revoked the session.
func revokeSessionID(ctx context.Context, q querier, tbl string, userID, id, reason string, at time.Time) (bool, error) {
	n, err := execCount(ctx, q, `UPDATE `+tbl+` SET revoked_at = ?, revoke_reason = ?
		WHERE id = ? AND user_id = ? AND revoked_at = 0`, millis(at), reason, id, userID)
	if err != nil || n > 0 {
		return n > 0, err
	}
	found, err := exists(ctx, q, `SELECT 1 FROM `+tbl+` WHERE id = ? AND user_id = ?`, id, userID)
	if err != nil {
		return false, err
	}
	if !found {
		return false, session.ErrNotFound
	}
	return false, nil
}

// RevokeUser implements [session.Store].
func (st SessionStore) RevokeUser(ctx context.Context, userID, exceptID, reason string, at time.Time) (int64, error) {
	var n int64
	err := write(ctx, st.db, "session.revoke_user", func(q querier) error {
		var err error
		n, err = revokeSessionUser(ctx, q, st.t.Sessions, userID, exceptID, reason, at)
		return err
	})
	if err != nil {
		return 0, err // n may count rows that were rolled back
	}
	return n, nil
}

// RevokeUserTx implements [session.TxStore] in the transaction q.
func (st SessionStore) RevokeUserTx(ctx context.Context, q session.Querier, userID, exceptID, reason string, at time.Time) (int64, error) {
	n, err := revokeSessionUser(ctx, q, st.t.Sessions, userID, exceptID, reason, at)
	return n, wrap("session.revoke_user", err)
}

func revokeSessionUser(ctx context.Context, q querier, tbl string, userID, exceptID, reason string, at time.Time) (int64, error) {
	return execCount(ctx, q, `UPDATE `+tbl+` SET revoked_at = ?, revoke_reason = ?
		WHERE user_id = ? AND id <> ? AND revoked_at = 0`, millis(at), reason, userID, exceptID)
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
		n, err = execCount(ctx, q, `UPDATE `+st.t.Sessions+` SET revoked_at = ?, revoke_reason = ?
			WHERE scope = ? AND scope <> '' AND revoked_at = 0`, millis(at), reason, scope)
		return err
	})
	if err != nil {
		return 0, err // n may count rows that were rolled back
	}
	return n, nil
}

// List implements [session.Store]: the user's sessions that are not revoked,
// by creation time and ID.
func (st SessionStore) List(ctx context.Context, userID string) ([]session.Session, error) {
	var out []session.Session
	err := read(ctx, st.db, "session.list", func(q querier) error {
		out = nil // a busy attempt runs this function again
		rows, err := q.QueryContext(ctx, `SELECT `+sessionColumns+` FROM `+st.t.Sessions+`
			WHERE user_id = ? AND revoked_at = 0 ORDER BY created_at, id`, userID)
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
	return deleteBatched(ctx, st.db, "session.purge", st.t.Sessions,
		`revoked_at <> 0 OR expires_at <= ? OR last_seen_at <= ?`, millis(expiredBefore), millis(idleBefore))
}

// PurgeRetained implements [session.RetentionStore]: like
// [SessionStore.Purge], but of the revoked sessions it deletes only those
// revoked at or before revokedBefore. It returns how many it deleted.
func (st SessionStore) PurgeRetained(ctx context.Context, revokedBefore, expiredBefore, idleBefore time.Time) (int64, error) {
	return deleteBatched(ctx, st.db, "session.purge_retained", st.t.Sessions,
		`(revoked_at <> 0 AND revoked_at <= ?) OR expires_at <= ? OR last_seen_at <= ?`,
		millis(revokedBefore), millis(expiredBefore), millis(idleBefore))
}
