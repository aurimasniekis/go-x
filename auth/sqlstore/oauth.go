package sqlstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/aurimasniekis/go-x/auth/oauth"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

// DefaultMaxRequests is how many pending authorization requests an
// [OAuthStore] holds when [OAuthStore.MaxRequests] is zero, the same bound as
// oauth.MemoryStore.
const DefaultMaxRequests = 10000

// OAuthStore keeps the records of an authorization server in the
// auth_oauth_* tables (or the tables set with [WithTables]). It implements
// [oauth.Store], [oauth.ClientSecretStore] (so confidential clients work) and
// [oauth.RequestPurger], for any grant payload S that encoding/json can
// round-trip; the payload is stored as JSON. Create it with [OAuth].
//
// Only digests of handles, codes, tokens and client secrets reach the store.
// The IDs of clients, grants and tokens are made by the server and stored as
// given.
//
// The atomic operations of the contract are atomic across processes sharing
// the database: each is a single statement or one write transaction on the
// single writer. Times are stored in milliseconds, so finer precision is
// dropped. [oauth.Server.Purge] removes old records. An OAuthStore is safe
// for concurrent use.
type OAuthStore[S any] struct {
	// MaxRequests caps the pending authorization requests, which anyone can
	// create: PutRequest returns [oauth.ErrStoreFull] beyond it, after
	// dropping expired ones. Zero or less means [DefaultMaxRequests]. Set it
	// before first use.
	MaxRequests int

	db *sqlitedb.DB
	t  Tables
}

var (
	_ oauth.Store[struct{}]   = (*OAuthStore[struct{}])(nil)
	_ oauth.ClientSecretStore = (*OAuthStore[struct{}])(nil)
	_ oauth.RequestPurger     = (*OAuthStore[struct{}])(nil)
)

// OAuth returns the authorization server store over db for grant payload type
// S, whose tables must exist (see [InstallOAuth] and [OAuthSchema]). Pass the
// same [WithTables] option to every call that touches the tables; an invalid
// table name panics, as does a nil db.
func OAuth[S any](db *sqlitedb.DB, opts ...Option) *OAuthStore[S] {
	if db == nil {
		panic("sqlstore: OAuth: nil database")
	}
	return &OAuthStore[S]{db: db, t: mustTables("OAuth", opts)}
}

// encodeJSON is json.Marshal as a string, the form a STRICT TEXT column takes.
func encodeJSON(v any) (string, error) {
	b, err := json.Marshal(v)
	return string(b), err
}

// nullBytes stores a nil slice as NULL.
func nullBytes(b []byte) any {
	if b == nil {
		return nil
	}
	return b
}

// notFound turns "no row" into [oauth.ErrNotFound].
func notFound(err error) error {
	if errors.Is(err, sql.ErrNoRows) {
		return oauth.ErrNotFound
	}
	return err
}

const clientColumns = `id, name, uri, redirect_uris, no_refresh, auth_method, secret_digest, old_secret_digest,
	old_secret_expires_at, created_at, last_used_at`

// PutClient implements [oauth.Store]: it inserts or replaces the client.
func (st *OAuthStore[S]) PutClient(ctx context.Context, c oauth.Client) error {
	return write(ctx, st.db, "oauth.put_client", func(q querier) error {
		uris, err := encodeJSON(c.RedirectURIs)
		if err != nil {
			return fmt.Errorf("encode redirect URIs: %w", err)
		}
		_, err = q.ExecContext(ctx, `INSERT OR REPLACE INTO `+st.t.OAuthClients+` (`+clientColumns+`)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			c.ID, c.Name, c.URI, uris, c.NoRefresh, c.AuthMethod, nullBytes(c.SecretDigest),
			nullBytes(c.OldSecretDigest), millis(c.OldSecretExpiresAt), millis(c.CreatedAt), millis(c.LastUsedAt))
		return err
	})
}

// Client implements [oauth.Store]; an unknown ID returns an error wrapping
// [oauth.ErrNotFound].
func (st *OAuthStore[S]) Client(ctx context.Context, id string) (oauth.Client, error) {
	var c oauth.Client
	err := read(ctx, st.db, "oauth.client", func(q querier) error {
		var (
			uris                          string
			oldExpires, created, lastUsed int64
		)
		c = oauth.Client{}
		err := q.QueryRowContext(ctx, `SELECT `+clientColumns+` FROM `+st.t.OAuthClients+` WHERE id = ?`, id).
			Scan(&c.ID, &c.Name, &c.URI, &uris, &c.NoRefresh, &c.AuthMethod, &c.SecretDigest, &c.OldSecretDigest,
				&oldExpires, &created, &lastUsed)
		if err != nil {
			return notFound(err)
		}
		if err := json.Unmarshal([]byte(uris), &c.RedirectURIs); err != nil {
			return fmt.Errorf("decode redirect URIs: %w", err)
		}
		c.OldSecretExpiresAt, c.CreatedAt, c.LastUsedAt = fromMillis(oldExpires), fromMillis(created), fromMillis(lastUsed)
		return nil
	})
	if err != nil {
		return oauth.Client{}, err
	}
	return c, nil
}

// CountUnusedClients implements [oauth.Store].
func (st *OAuthStore[S]) CountUnusedClients(ctx context.Context) (int, error) {
	var n int
	err := read(ctx, st.db, "oauth.count_unused_clients", func(q querier) error {
		return q.QueryRowContext(ctx, `SELECT count(*) FROM `+st.t.OAuthClients+` WHERE last_used_at = 0`).Scan(&n)
	})
	return n, err
}

// EvictOldestUnused implements [oauth.Store].
func (st *OAuthStore[S]) EvictOldestUnused(ctx context.Context, n int) error {
	return write(ctx, st.db, "oauth.evict_unused_clients", func(q querier) error {
		_, err := q.ExecContext(ctx, `DELETE FROM `+st.t.OAuthClients+` WHERE id IN (SELECT id FROM `+st.t.OAuthClients+
			` WHERE last_used_at = 0 ORDER BY created_at, id LIMIT ?)`, max(n, 0)) // a negative LIMIT means all
		return err
	})
}

// RotateClientSecret implements [oauth.ClientSecretStore] as one UPDATE, so
// no other write can fall between reading the current digest and replacing
// it. An unknown ID returns an error wrapping [oauth.ErrNotFound].
func (st *OAuthStore[S]) RotateClientSecret(ctx context.Context, id string, digest []byte, oldExpiresAt time.Time) error {
	return write(ctx, st.db, "oauth.rotate_client_secret", func(q querier) error {
		until := millis(oldExpiresAt)
		// The right-hand sides read the row as it was before the update.
		res, err := q.ExecContext(ctx, `UPDATE `+st.t.OAuthClients+` SET
			old_secret_digest = CASE WHEN ? = 0 THEN NULL ELSE secret_digest END,
			old_secret_expires_at = ?, secret_digest = ? WHERE id = ?`, until, until, nullBytes(digest), id)
		return requireRow(res, err, oauth.ErrNotFound)
	})
}

// MarkClientUsed implements [oauth.ClientSecretStore]: it changes only
// LastUsedAt. An unknown ID returns an error wrapping [oauth.ErrNotFound].
func (st *OAuthStore[S]) MarkClientUsed(ctx context.Context, id string, at time.Time) error {
	return write(ctx, st.db, "oauth.mark_client_used", func(q querier) error {
		res, err := q.ExecContext(ctx, `UPDATE `+st.t.OAuthClients+` SET last_used_at = ? WHERE id = ?`, millis(at), id)
		return requireRow(res, err, oauth.ErrNotFound)
	})
}

const requestColumns = `client_id, client_name, client_uri, client_source, no_refresh, redirect_uri, state,
	code_challenge, scopes, resource, created_at, expires_at`

// PutRequest implements [oauth.Store]. A new request beyond
// [OAuthStore.MaxRequests] pending ones returns an error wrapping
// [oauth.ErrStoreFull], after the requests that expired before r.CreatedAt
// have been deleted to make room.
func (st *OAuthStore[S]) PutRequest(ctx context.Context, digest []byte, r oauth.PendingRequest) error {
	return write(ctx, st.db, "oauth.put_request", func(q querier) error {
		if err := st.makeRoom(ctx, q, digest, r.CreatedAt); err != nil {
			return err
		}
		scopes, err := encodeJSON(r.Scopes)
		if err != nil {
			return fmt.Errorf("encode scopes: %w", err)
		}
		_, err = q.ExecContext(ctx, `INSERT OR REPLACE INTO `+st.t.OAuthRequests+` (digest, `+requestColumns+`)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			orEmpty(digest), r.ClientID, r.ClientName, r.ClientURI, string(r.ClientSource), r.NoRefresh, r.RedirectURI,
			r.State, r.CodeChallenge, scopes, r.Resource, millis(r.CreatedAt), millis(r.ExpiresAt))
		return err
	})
}

// makeRoom returns [oauth.ErrStoreFull] when digest would be one pending
// request too many at time now.
func (st *OAuthStore[S]) makeRoom(ctx context.Context, q querier, digest []byte, now time.Time) error {
	limit := st.MaxRequests
	if limit <= 0 {
		limit = DefaultMaxRequests
	}
	full := func() (bool, error) {
		var n int
		err := q.QueryRowContext(ctx, `SELECT count(*) FROM `+st.t.OAuthRequests).Scan(&n)
		if err != nil {
			return false, fmt.Errorf("count requests: %w", err)
		}
		return n >= limit, nil
	}
	isFull, err := full()
	if err != nil || !isFull {
		return err
	}
	replaces, err := exists(ctx, q, `SELECT 1 FROM `+st.t.OAuthRequests+` WHERE digest = ?`, orEmpty(digest))
	if err != nil || replaces {
		return err
	}
	_, err = q.ExecContext(ctx, `DELETE FROM `+st.t.OAuthRequests+` WHERE expires_at < ?`, millis(now))
	if err != nil {
		return err
	}
	if isFull, err = full(); err == nil && isFull {
		return oauth.ErrStoreFull
	}
	return err
}

func scanRequest(row rowScanner) (oauth.PendingRequest, error) {
	var (
		r                oauth.PendingRequest
		source, scopes   string
		created, expires int64
	)
	err := row.Scan(&r.ClientID, &r.ClientName, &r.ClientURI, &source, &r.NoRefresh, &r.RedirectURI, &r.State,
		&r.CodeChallenge, &scopes, &r.Resource, &created, &expires)
	if err != nil {
		return oauth.PendingRequest{}, notFound(err)
	}
	if err := json.Unmarshal([]byte(scopes), &r.Scopes); err != nil {
		return oauth.PendingRequest{}, fmt.Errorf("decode scopes: %w", err)
	}
	r.ClientSource = oauth.ClientSource(source)
	r.CreatedAt, r.ExpiresAt = fromMillis(created), fromMillis(expires)
	return r, nil
}

// Request implements [oauth.Store]; an unknown digest returns an error
// wrapping [oauth.ErrNotFound].
func (st *OAuthStore[S]) Request(ctx context.Context, digest []byte) (oauth.PendingRequest, error) {
	var r oauth.PendingRequest
	err := read(ctx, st.db, "oauth.request", func(q querier) error {
		var err error
		r, err = scanRequest(q.QueryRowContext(ctx,
			`SELECT `+requestColumns+` FROM `+st.t.OAuthRequests+` WHERE digest = ?`, orEmpty(digest)))
		return err
	})
	return r, err
}

// TakeRequest implements [oauth.Store]: one DELETE ... RETURNING, so of
// concurrent calls exactly one gets the request and the others get an error
// wrapping [oauth.ErrNotFound].
func (st *OAuthStore[S]) TakeRequest(ctx context.Context, digest []byte) (oauth.PendingRequest, error) {
	var r oauth.PendingRequest
	err := write(ctx, st.db, "oauth.take_request", func(q querier) error {
		var err error
		r, err = scanRequest(q.QueryRowContext(ctx,
			`DELETE FROM `+st.t.OAuthRequests+` WHERE digest = ? RETURNING `+requestColumns, orEmpty(digest)))
		return err
	})
	if err != nil {
		return oauth.PendingRequest{}, err
	}
	return r, nil
}

// PurgeRequests implements [oauth.RequestPurger].
func (st *OAuthStore[S]) PurgeRequests(ctx context.Context, before time.Time) error {
	_, err := deleteBatched(ctx, st.db, "oauth.purge_requests", st.t.OAuthRequests, `expires_at < ?`, millis(before))
	return err
}

const codeColumns = `grant_id, client_id, redirect_uri, code_challenge, created_at, expires_at, used_at`

// PutCode implements [oauth.Store].
func (st *OAuthStore[S]) PutCode(ctx context.Context, digest []byte, c oauth.CodeRecord) error {
	return write(ctx, st.db, "oauth.put_code", func(q querier) error {
		_, err := q.ExecContext(ctx, `INSERT OR REPLACE INTO `+st.t.OAuthCodes+` (digest, `+codeColumns+`)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
			orEmpty(digest), c.GrantID, c.ClientID, c.RedirectURI, c.CodeChallenge,
			millis(c.CreatedAt), millis(c.ExpiresAt), millis(c.UsedAt))
		return err
	})
}

func (st *OAuthStore[S]) code(ctx context.Context, q querier, digest []byte) (oauth.CodeRecord, error) {
	var (
		c                      oauth.CodeRecord
		created, expires, used int64
	)
	err := q.QueryRowContext(ctx, `SELECT `+codeColumns+` FROM `+st.t.OAuthCodes+` WHERE digest = ?`, orEmpty(digest)).
		Scan(&c.GrantID, &c.ClientID, &c.RedirectURI, &c.CodeChallenge, &created, &expires, &used)
	if err != nil {
		return oauth.CodeRecord{}, notFound(err)
	}
	c.CreatedAt, c.ExpiresAt, c.UsedAt = fromMillis(created), fromMillis(expires), fromMillis(used)
	return c, nil
}

// Code implements [oauth.Store]; an unknown digest returns an error wrapping
// [oauth.ErrNotFound].
func (st *OAuthStore[S]) Code(ctx context.Context, digest []byte) (oauth.CodeRecord, error) {
	var c oauth.CodeRecord
	err := read(ctx, st.db, "oauth.code", func(q querier) error {
		var err error
		c, err = st.code(ctx, q, digest)
		return err
	})
	return c, err
}

// TakeCode implements [oauth.Store]: in one write transaction it marks an
// unused code used and returns the record as it was before, so that exactly
// one caller sees a zero UsedAt. An unknown digest returns an error wrapping
// [oauth.ErrNotFound].
func (st *OAuthStore[S]) TakeCode(ctx context.Context, digest []byte, at time.Time) (oauth.CodeRecord, error) {
	var c oauth.CodeRecord
	err := write(ctx, st.db, "oauth.take_code", func(q querier) error {
		first, err := execCount(ctx, q, `UPDATE `+st.t.OAuthCodes+` SET used_at = ? WHERE digest = ? AND used_at = 0`,
			millis(at), orEmpty(digest))
		if err != nil {
			return err
		}
		c, err = st.code(ctx, q, digest)
		if first > 0 {
			c.UsedAt = time.Time{}
		}
		return err
	})
	if err != nil {
		return oauth.CodeRecord{}, err
	}
	return c, nil
}

const grantColumns = `id, client_id, client_name, user_id, resource, scopes, no_refresh, payload, created_at,
	expires_at, revoked_at`

// PutGrant implements [oauth.Store]: it inserts or replaces the grant. It
// returns an error when the payload cannot be encoded as JSON.
func (st *OAuthStore[S]) PutGrant(ctx context.Context, g oauth.Grant[S]) error {
	return write(ctx, st.db, "oauth.put_grant", func(q querier) error {
		scopes, err := encodeJSON(g.Scopes)
		if err != nil {
			return fmt.Errorf("encode scopes: %w", err)
		}
		payload, err := encodeJSON(g.Scope)
		if err != nil {
			return fmt.Errorf("encode grant payload: %w", err)
		}
		_, err = q.ExecContext(ctx, `INSERT OR REPLACE INTO `+st.t.OAuthGrants+` (`+grantColumns+`)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			g.ID, g.ClientID, g.ClientName, g.UserID, g.Resource, scopes, g.NoRefresh, payload,
			millis(g.CreatedAt), millis(g.ExpiresAt), millis(g.RevokedAt))
		return err
	})
}

func scanGrant[S any](row rowScanner) (oauth.Grant[S], error) {
	var (
		g                         oauth.Grant[S]
		scopes, payload           string
		created, expires, revoked int64
	)
	err := row.Scan(&g.ID, &g.ClientID, &g.ClientName, &g.UserID, &g.Resource, &scopes, &g.NoRefresh, &payload,
		&created, &expires, &revoked)
	if err != nil {
		return oauth.Grant[S]{}, notFound(err)
	}
	if err := json.Unmarshal([]byte(scopes), &g.Scopes); err != nil {
		return oauth.Grant[S]{}, fmt.Errorf("decode scopes: %w", err)
	}
	if err := json.Unmarshal([]byte(payload), &g.Scope); err != nil {
		return oauth.Grant[S]{}, fmt.Errorf("decode grant payload: %w", err)
	}
	g.CreatedAt, g.ExpiresAt, g.RevokedAt = fromMillis(created), fromMillis(expires), fromMillis(revoked)
	return g, nil
}

// Grant implements [oauth.Store]; an unknown ID returns an error wrapping
// [oauth.ErrNotFound].
func (st *OAuthStore[S]) Grant(ctx context.Context, id string) (oauth.Grant[S], error) {
	var g oauth.Grant[S]
	err := read(ctx, st.db, "oauth.grant", func(q querier) error {
		var err error
		g, err = scanGrant[S](q.QueryRowContext(ctx, `SELECT `+grantColumns+` FROM `+st.t.OAuthGrants+` WHERE id = ?`, id))
		return err
	})
	return g, err
}

// RevokeGrant implements [oauth.Store]: the first revocation time is kept. An
// unknown ID returns an error wrapping [oauth.ErrNotFound].
func (st *OAuthStore[S]) RevokeGrant(ctx context.Context, id string, at time.Time) error {
	return write(ctx, st.db, "oauth.revoke_grant", func(q querier) error {
		res, err := q.ExecContext(ctx, `UPDATE `+st.t.OAuthGrants+`
			SET revoked_at = CASE WHEN revoked_at = 0 THEN ? ELSE revoked_at END WHERE id = ?`, millis(at), id)
		return requireRow(res, err, oauth.ErrNotFound)
	})
}

// ListGrants implements [oauth.Store]: the user's grants that are not
// revoked, newest first.
func (st *OAuthStore[S]) ListGrants(ctx context.Context, userID string) ([]oauth.Grant[S], error) {
	var out []oauth.Grant[S]
	err := read(ctx, st.db, "oauth.list_grants", func(q querier) error {
		out = nil
		rows, err := q.QueryContext(ctx, `SELECT `+grantColumns+` FROM `+st.t.OAuthGrants+
			` WHERE user_id = ? AND revoked_at = 0 ORDER BY created_at DESC, id DESC`, userID)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			g, err := scanGrant[S](rows)
			if err != nil {
				return err
			}
			out = append(out, g)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// PutToken implements [oauth.Store].
func (st *OAuthStore[S]) PutToken(ctx context.Context, digest []byte, t oauth.TokenRecord) error {
	return write(ctx, st.db, "oauth.put_token", func(q querier) error {
		_, err := q.ExecContext(ctx, `INSERT OR REPLACE INTO `+st.t.OAuthTokens+
			` (digest, id, kind, grant_id, created_at, expires_at, used_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
			orEmpty(digest), t.ID, string(t.Kind), t.GrantID, millis(t.CreatedAt), millis(t.ExpiresAt), millis(t.UsedAt))
		return err
	})
}

// TokenByDigest implements [oauth.Store]; an unknown digest returns an error
// wrapping [oauth.ErrNotFound].
func (st *OAuthStore[S]) TokenByDigest(ctx context.Context, digest []byte) (oauth.TokenRecord, error) {
	var t oauth.TokenRecord
	err := read(ctx, st.db, "oauth.token_by_digest", func(q querier) error {
		var (
			kind                   string
			created, expires, used int64
		)
		err := q.QueryRowContext(ctx, `SELECT id, kind, grant_id, created_at, expires_at, used_at FROM `+
			st.t.OAuthTokens+` WHERE digest = ?`, orEmpty(digest)).
			Scan(&t.ID, &kind, &t.GrantID, &created, &expires, &used)
		if err != nil {
			return notFound(err)
		}
		t.Kind = oauth.TokenKind(kind)
		t.CreatedAt, t.ExpiresAt, t.UsedAt = fromMillis(created), fromMillis(expires), fromMillis(used)
		return nil
	})
	if err != nil {
		return oauth.TokenRecord{}, err
	}
	return t, nil
}

// MarkRefreshUsed implements [oauth.Store] as one conditional UPDATE, so
// exactly one caller is told it used the token first. An unknown ID returns an
// error wrapping [oauth.ErrNotFound].
func (st *OAuthStore[S]) MarkRefreshUsed(ctx context.Context, id string, at time.Time) (bool, error) {
	var first bool
	err := write(ctx, st.db, "oauth.mark_refresh_used", func(q querier) error {
		n, err := execCount(ctx, q, `UPDATE `+st.t.OAuthTokens+` SET used_at = ? WHERE id = ? AND used_at = 0`, millis(at), id)
		first = n > 0
		if err != nil || first {
			return err
		}
		found, err := exists(ctx, q, `SELECT 1 FROM `+st.t.OAuthTokens+` WHERE id = ?`, id)
		if err == nil && !found {
			return oauth.ErrNotFound
		}
		return err
	})
	if err != nil {
		return false, err
	}
	return first, nil
}

// Purge implements [oauth.Store]: it deletes pending requests, codes and
// tokens that expired before the given time, and grants that expired or were
// revoked before it. Registered clients are kept. Like [Purge] it deletes in
// batches, each in its own write transaction. Call [oauth.Server.Purge],
// which chooses the times, from a periodic job.
func (st *OAuthStore[S]) Purge(ctx context.Context, before time.Time) error {
	ms := millis(before)
	for _, p := range []struct {
		table, where string
		args         []any
	}{
		{st.t.OAuthRequests, `expires_at < ?`, []any{ms}},
		{st.t.OAuthCodes, `expires_at < ?`, []any{ms}},
		{st.t.OAuthTokens, `expires_at < ?`, []any{ms}},
		{st.t.OAuthGrants, `expires_at < ? OR (revoked_at <> 0 AND revoked_at < ?)`, []any{ms, ms}},
	} {
		if _, err := deleteBatched(ctx, st.db, "oauth.purge", p.table, p.where, p.args...); err != nil {
			return err
		}
	}
	return nil
}
