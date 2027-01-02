package sqlstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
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
// [oauth.Store], [oauth.ClientSecretStore] (so confidential clients work),
// [oauth.TxStore] (so oauth.WithTransactor and the server's Tx methods work),
// [oauth.GrantStore] (grant administration, grants without an end date,
// narrowed refreshes and per-client scopes), [oauth.ManagedClientStore] (so
// oauth.WithManagedClients works), [oauth.RefreshRepeatStore] (so
// oauth.WithRefreshRepeat works) and [oauth.RequestPurger], for any grant
// payload S that encoding/json can round-trip; the payload is stored as JSON. Create it with [OAuth].
//
// Only digests of handles, codes, tokens and client secrets reach the store.
// The IDs of clients, grants and tokens are made by the server and stored as
// given.
//
// The atomic operations of the contract are atomic across processes sharing
// the database: each is a single statement or one write transaction on the
// single writer. [OAuthStore.TouchGrant] and [OAuthStore.MarkClientUsed] are
// best effort and not retried. The Tx methods run in the caller's
// transaction, such as a [sqlitedb.Tx], which they never begin, commit or roll
// back: a change commits or rolls back with the rest of it. Pass a write
// transaction. Times are stored in milliseconds, so finer precision is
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
	_ oauth.Store[struct{}]      = (*OAuthStore[struct{}])(nil)
	_ oauth.ClientSecretStore    = (*OAuthStore[struct{}])(nil)
	_ oauth.TxStore[struct{}]    = (*OAuthStore[struct{}])(nil)
	_ oauth.GrantStore[struct{}] = (*OAuthStore[struct{}])(nil)
	_ oauth.ManagedClientStore   = (*OAuthStore[struct{}])(nil)
	_ oauth.RequestPurger        = (*OAuthStore[struct{}])(nil)
	_ oauth.RefreshRepeatStore   = (*OAuthStore[struct{}])(nil)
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
	old_secret_expires_at, created_at, last_used_at, managed, scopes`

// PutClient implements [oauth.Store]: it inserts or replaces the client.
func (st *OAuthStore[S]) PutClient(ctx context.Context, c oauth.Client) error {
	return write(ctx, st.db, "oauth.put_client", func(q querier) error { return st.putClient(ctx, q, c) })
}

// PutClientTx implements [oauth.TxStore]: it is [OAuthStore.PutClient] in the
// transaction q.
func (st *OAuthStore[S]) PutClientTx(ctx context.Context, q oauth.Querier, c oauth.Client) error {
	return wrap("oauth.put_client", st.putClient(ctx, q, c))
}

func (st *OAuthStore[S]) putClient(ctx context.Context, q querier, c oauth.Client) error {
	return st.writeClient(ctx, q, "INSERT OR REPLACE", c)
}

// encodeScopes stores no scopes as "[]", the default of the column.
func encodeScopes(scopes []string) (string, error) {
	if len(scopes) == 0 {
		return "[]", nil
	}
	return encodeJSON(scopes)
}

// writeClient writes every column of c with the given INSERT verb.
func (st *OAuthStore[S]) writeClient(ctx context.Context, q querier, verb string, c oauth.Client) error {
	uris, err := encodeJSON(c.RedirectURIs)
	if err != nil {
		return fmt.Errorf("encode redirect URIs: %w", err)
	}
	scopes, err := encodeScopes(c.Scopes)
	if err != nil {
		return fmt.Errorf("encode scopes: %w", err)
	}
	_, err = q.ExecContext(ctx, verb+` INTO `+st.t.OAuthClients+` (`+clientColumns+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		c.ID, c.Name, c.URI, uris, c.NoRefresh, c.AuthMethod, nullBytes(c.SecretDigest),
		nullBytes(c.OldSecretDigest), millis(c.OldSecretExpiresAt), millis(c.CreatedAt), millis(c.LastUsedAt),
		c.Managed, scopes)
	return err
}

// Client implements [oauth.Store]; an unknown ID returns an error wrapping
// [oauth.ErrNotFound].
func (st *OAuthStore[S]) Client(ctx context.Context, id string) (oauth.Client, error) {
	var c oauth.Client
	err := read(ctx, st.db, "oauth.client", func(q querier) error {
		var err error
		c, err = st.client(ctx, q, id)
		return err
	})
	if err != nil {
		return oauth.Client{}, err
	}
	return c, nil
}

// ClientTx implements [oauth.TxStore]: it is [OAuthStore.Client] in the
// transaction q.
func (st *OAuthStore[S]) ClientTx(ctx context.Context, q oauth.Querier, id string) (oauth.Client, error) {
	c, err := st.client(ctx, q, id)
	return c, wrap("oauth.client", err)
}

func (st *OAuthStore[S]) client(ctx context.Context, q querier, id string) (oauth.Client, error) {
	return scanClient(q.QueryRowContext(ctx, `SELECT `+clientColumns+` FROM `+st.t.OAuthClients+` WHERE id = ?`, id))
}

func scanClient(row rowScanner) (oauth.Client, error) {
	var (
		c                             oauth.Client
		uris, scopes                  string
		oldExpires, created, lastUsed int64
	)
	err := row.Scan(&c.ID, &c.Name, &c.URI, &uris, &c.NoRefresh, &c.AuthMethod, &c.SecretDigest, &c.OldSecretDigest,
		&oldExpires, &created, &lastUsed, &c.Managed, &scopes)
	if err != nil {
		return oauth.Client{}, notFound(err)
	}
	if err := json.Unmarshal([]byte(uris), &c.RedirectURIs); err != nil {
		return oauth.Client{}, fmt.Errorf("decode redirect URIs: %w", err)
	}
	if err := json.Unmarshal([]byte(scopes), &c.Scopes); err != nil {
		return oauth.Client{}, fmt.Errorf("decode scopes: %w", err)
	}
	if len(c.Scopes) == 0 {
		c.Scopes = nil
	}
	c.OldSecretExpiresAt, c.CreatedAt, c.LastUsedAt = fromMillis(oldExpires), fromMillis(created), fromMillis(lastUsed)
	return c, nil
}

// CountUnusedClients implements [oauth.Store].
func (st *OAuthStore[S]) CountUnusedClients(ctx context.Context) (int, error) {
	var n int
	err := read(ctx, st.db, "oauth.count_unused_clients", func(q querier) error {
		var err error
		n, err = st.countUnusedClients(ctx, q)
		return err
	})
	if err != nil {
		return 0, err
	}
	return n, nil
}

// CountUnusedClientsTx implements [oauth.TxStore]: it is [OAuthStore.CountUnusedClients] in the
// transaction q.
func (st *OAuthStore[S]) CountUnusedClientsTx(ctx context.Context, q oauth.Querier) (int, error) {
	n, err := st.countUnusedClients(ctx, q)
	return n, wrap("oauth.count_unused_clients", err)
}

func (st *OAuthStore[S]) countUnusedClients(ctx context.Context, q querier) (int, error) {
	var n int
	err := q.QueryRowContext(ctx, `SELECT count(*) FROM `+st.t.OAuthClients+` WHERE last_used_at = 0 AND managed = 0`).Scan(&n)
	return n, err //nolint:wrapcheck // wrapped by the caller
}

// EvictOldestUnused implements [oauth.Store].
func (st *OAuthStore[S]) EvictOldestUnused(ctx context.Context, n int) error {
	return write(ctx, st.db, "oauth.evict_unused_clients", func(q querier) error { return st.evictOldestUnused(ctx, q, n) })
}

// EvictOldestUnusedTx implements [oauth.TxStore]: it is [OAuthStore.EvictOldestUnused] in the
// transaction q.
func (st *OAuthStore[S]) EvictOldestUnusedTx(ctx context.Context, q oauth.Querier, n int) error {
	return wrap("oauth.evict_unused_clients", st.evictOldestUnused(ctx, q, n))
}

func (st *OAuthStore[S]) evictOldestUnused(ctx context.Context, q querier, n int) error {
	_, err := q.ExecContext(ctx, `DELETE FROM `+st.t.OAuthClients+` WHERE id IN (SELECT id FROM `+st.t.OAuthClients+
		` WHERE last_used_at = 0 AND managed = 0 ORDER BY created_at, id LIMIT ?)`, max(n, 0)) // a negative LIMIT means all
	return err
}

// RotateClientSecret implements [oauth.ClientSecretStore] as one UPDATE, so
// no other write can fall between reading the current digest and replacing
// it. An unknown ID returns an error wrapping [oauth.ErrNotFound].
func (st *OAuthStore[S]) RotateClientSecret(ctx context.Context, id string, digest []byte, oldExpiresAt time.Time) error {
	return write(ctx, st.db, "oauth.rotate_client_secret", func(q querier) error { return st.rotateClientSecret(ctx, q, id, digest, oldExpiresAt) })
}

// RotateClientSecretTx implements [oauth.TxStore]: it is [OAuthStore.RotateClientSecret] in the
// transaction q.
func (st *OAuthStore[S]) RotateClientSecretTx(ctx context.Context, q oauth.Querier, id string, digest []byte, oldExpiresAt time.Time) error {
	return wrap("oauth.rotate_client_secret", st.rotateClientSecret(ctx, q, id, digest, oldExpiresAt))
}

func (st *OAuthStore[S]) rotateClientSecret(ctx context.Context, q querier, id string, digest []byte, oldExpiresAt time.Time) error {
	until := millis(oldExpiresAt)
	// The right-hand sides read the row as it was before the update.
	res, err := q.ExecContext(ctx, `UPDATE `+st.t.OAuthClients+` SET
		old_secret_digest = CASE WHEN ? = 0 THEN NULL ELSE secret_digest END,
		old_secret_expires_at = ?, secret_digest = ? WHERE id = ?`, until, until, nullBytes(digest), id)
	return requireRow(res, err, oauth.ErrNotFound)
}

// MarkClientUsed implements [oauth.ClientSecretStore]: it changes only
// LastUsedAt. An unknown ID returns an error wrapping [oauth.ErrNotFound].
//
// The write is best effort and is tried once, unlike the store's other
// writes: while another process holds SQLite's write lock it waits at most
// one busy timeout and then returns an error for which [sqlitedb.IsBusy] is
// true. It is not a [sqlitedb.DB.Tx], so sqlitedb.WithObserver does not see
// it. Waiting for this process's writer connection, which other writes may
// hold, comes on top and ends with ctx.
func (st *OAuthStore[S]) MarkClientUsed(ctx context.Context, id string, at time.Time) error {
	n, err := touchExec(ctx, st.db, st.markClientUsedQuery(), millis(at), id)
	if err == nil && n == 0 {
		err = oauth.ErrNotFound
	}
	return wrap("oauth.mark_client_used", err)
}

// MarkClientUsedTx implements [oauth.TxStore]: it is [OAuthStore.MarkClientUsed] in the
// transaction q.
func (st *OAuthStore[S]) MarkClientUsedTx(ctx context.Context, q oauth.Querier, id string, at time.Time) error {
	return wrap("oauth.mark_client_used", st.markClientUsed(ctx, q, id, at))
}

func (st *OAuthStore[S]) markClientUsed(ctx context.Context, q querier, id string, at time.Time) error {
	res, err := q.ExecContext(ctx, st.markClientUsedQuery(), millis(at), id)
	return requireRow(res, err, oauth.ErrNotFound)
}

func (st *OAuthStore[S]) markClientUsedQuery() string {
	return `UPDATE ` + st.t.OAuthClients + ` SET last_used_at = ? WHERE id = ?`
}

// InsertClient implements [oauth.ManagedClientStore]: it never replaces a
// client. A taken ID returns an error wrapping [oauth.ErrClientExists].
func (st *OAuthStore[S]) InsertClient(ctx context.Context, c oauth.Client) error {
	return write(ctx, st.db, "oauth.insert_client", func(q querier) error { return st.insertClient(ctx, q, c) })
}

// InsertClientTx implements [oauth.ManagedClientStore]: it is
// [OAuthStore.InsertClient] in the transaction q.
func (st *OAuthStore[S]) InsertClientTx(ctx context.Context, q oauth.Querier, c oauth.Client) error {
	return wrap("oauth.insert_client", st.insertClient(ctx, q, c))
}

func (st *OAuthStore[S]) insertClient(ctx context.Context, q querier, c oauth.Client) error {
	err := st.writeClient(ctx, q, "INSERT", c)
	if isDuplicate(err) {
		return fmt.Errorf("%w: %w", oauth.ErrClientExists, err)
	}
	return err
}

// UpdateClient implements [oauth.ManagedClientStore]: one UPDATE of Name,
// URI, RedirectURIs, Scopes and NoRefresh only. An unknown ID returns an
// error wrapping [oauth.ErrNotFound].
func (st *OAuthStore[S]) UpdateClient(ctx context.Context, c oauth.Client) error {
	return write(ctx, st.db, "oauth.update_client", func(q querier) error { return st.updateClient(ctx, q, c) })
}

// UpdateClientTx implements [oauth.ManagedClientStore]: it is
// [OAuthStore.UpdateClient] in the transaction q.
func (st *OAuthStore[S]) UpdateClientTx(ctx context.Context, q oauth.Querier, c oauth.Client) error {
	return wrap("oauth.update_client", st.updateClient(ctx, q, c))
}

func (st *OAuthStore[S]) updateClient(ctx context.Context, q querier, c oauth.Client) error {
	uris, err := encodeJSON(c.RedirectURIs)
	if err != nil {
		return fmt.Errorf("encode redirect URIs: %w", err)
	}
	scopes, err := encodeScopes(c.Scopes)
	if err != nil {
		return fmt.Errorf("encode scopes: %w", err)
	}
	res, err := q.ExecContext(ctx, `UPDATE `+st.t.OAuthClients+
		` SET name = ?, uri = ?, redirect_uris = ?, scopes = ?, no_refresh = ? WHERE id = ?`,
		c.Name, c.URI, uris, scopes, c.NoRefresh, c.ID)
	return requireRow(res, err, oauth.ErrNotFound)
}

// DeleteClient implements [oauth.ManagedClientStore]. It leaves the client's
// grants alone. An unknown ID returns an error wrapping [oauth.ErrNotFound].
func (st *OAuthStore[S]) DeleteClient(ctx context.Context, id string) error {
	return write(ctx, st.db, "oauth.delete_client", func(q querier) error { return st.deleteClient(ctx, q, id) })
}

// DeleteClientTx implements [oauth.ManagedClientStore]: it is
// [OAuthStore.DeleteClient] in the transaction q.
func (st *OAuthStore[S]) DeleteClientTx(ctx context.Context, q oauth.Querier, id string) error {
	return wrap("oauth.delete_client", st.deleteClient(ctx, q, id))
}

func (st *OAuthStore[S]) deleteClient(ctx context.Context, q querier, id string) error {
	res, err := q.ExecContext(ctx, `DELETE FROM `+st.t.OAuthClients+` WHERE id = ?`, id)
	return requireRow(res, err, oauth.ErrNotFound)
}

// FindClients implements [oauth.ManagedClientStore]: newest first, at most
// f.Limit clients (100 when zero or negative, at most 1000).
func (st *OAuthStore[S]) FindClients(ctx context.Context, f oauth.ClientFilter) ([]oauth.Client, error) {
	var w conditions
	if f.Managed != nil {
		w.add(`managed = ?`, *f.Managed)
	}
	if !f.Before.IsZero() {
		w.add(`(created_at, id) < (?, ?)`, millis(f.Before.At), f.Before.ID)
	}
	var out []oauth.Client
	err := read(ctx, st.db, "oauth.find_clients", func(q querier) error {
		var err error
		out, err = queryAll(ctx, q, scanClient, `SELECT `+clientColumns+` FROM `+st.t.OAuthClients+w.where()+
			` ORDER BY created_at DESC, id DESC LIMIT ?`, append(w.args, listLimit(f.Limit))...)
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// listLimit applies the default and the maximum of the limit of a filter.
func listLimit(n int) int {
	if n <= 0 {
		return 100
	}
	return min(n, 1000)
}

// conditions collects the ANDed conditions of a WHERE clause and their
// arguments.
type conditions struct {
	list []string
	args []any
}

func (c *conditions) add(condition string, args ...any) {
	c.list = append(c.list, condition)
	c.args = append(c.args, args...)
}

// where is the WHERE clause, or "" without conditions.
func (c *conditions) where() string {
	if len(c.list) == 0 {
		return ""
	}
	return " WHERE " + strings.Join(c.list, " AND ")
}

// queryAll returns the rows of the query, each read with scan.
func queryAll[T any](ctx context.Context, q querier, scan func(rowScanner) (T, error), query string, args ...any) ([]T, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []T
	for rows.Next() {
		v, err := scan(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read rows: %w", err)
	}
	return out, nil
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
		r, err = st.request(ctx, q, digest)
		return err
	})
	if err != nil {
		return oauth.PendingRequest{}, err
	}
	return r, nil
}

// RequestTx implements [oauth.TxStore]: it is [OAuthStore.Request] in the
// transaction q.
func (st *OAuthStore[S]) RequestTx(ctx context.Context, q oauth.Querier, digest []byte) (oauth.PendingRequest, error) {
	r, err := st.request(ctx, q, digest)
	return r, wrap("oauth.request", err)
}

func (st *OAuthStore[S]) request(ctx context.Context, q querier, digest []byte) (oauth.PendingRequest, error) {
	return scanRequest(q.QueryRowContext(ctx,
		`SELECT `+requestColumns+` FROM `+st.t.OAuthRequests+` WHERE digest = ?`, orEmpty(digest)))
}

// TakeRequest implements [oauth.Store]: one DELETE ... RETURNING, so of
// concurrent calls exactly one gets the request and the others get an error
// wrapping [oauth.ErrNotFound].
func (st *OAuthStore[S]) TakeRequest(ctx context.Context, digest []byte) (oauth.PendingRequest, error) {
	var r oauth.PendingRequest
	err := write(ctx, st.db, "oauth.take_request", func(q querier) error {
		var err error
		r, err = st.takeRequest(ctx, q, digest)
		return err
	})
	if err != nil {
		return oauth.PendingRequest{}, err
	}
	return r, nil
}

// TakeRequestTx implements [oauth.TxStore]: it is [OAuthStore.TakeRequest] in the
// transaction q.
func (st *OAuthStore[S]) TakeRequestTx(ctx context.Context, q oauth.Querier, digest []byte) (oauth.PendingRequest, error) {
	r, err := st.takeRequest(ctx, q, digest)
	return r, wrap("oauth.take_request", err)
}

func (st *OAuthStore[S]) takeRequest(ctx context.Context, q querier, digest []byte) (oauth.PendingRequest, error) {
	return scanRequest(q.QueryRowContext(ctx,
		`DELETE FROM `+st.t.OAuthRequests+` WHERE digest = ? RETURNING `+requestColumns, orEmpty(digest)))
}

// PurgeRequests implements [oauth.RequestPurger].
func (st *OAuthStore[S]) PurgeRequests(ctx context.Context, before time.Time) error {
	_, err := deleteBatched(ctx, st.db, "oauth.purge_requests", st.t.OAuthRequests, `expires_at < ?`, millis(before))
	return err
}

const codeColumns = `grant_id, client_id, redirect_uri, code_challenge, created_at, expires_at, used_at`

// PutCode implements [oauth.Store].
func (st *OAuthStore[S]) PutCode(ctx context.Context, digest []byte, c oauth.CodeRecord) error {
	return write(ctx, st.db, "oauth.put_code", func(q querier) error { return st.putCode(ctx, q, digest, c) })
}

// PutCodeTx implements [oauth.TxStore]: it is [OAuthStore.PutCode] in the
// transaction q.
func (st *OAuthStore[S]) PutCodeTx(ctx context.Context, q oauth.Querier, digest []byte, c oauth.CodeRecord) error {
	return wrap("oauth.put_code", st.putCode(ctx, q, digest, c))
}

func (st *OAuthStore[S]) putCode(ctx context.Context, q querier, digest []byte, c oauth.CodeRecord) error {
	_, err := q.ExecContext(ctx, `INSERT OR REPLACE INTO `+st.t.OAuthCodes+` (digest, `+codeColumns+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		orEmpty(digest), c.GrantID, c.ClientID, c.RedirectURI, c.CodeChallenge,
		millis(c.CreatedAt), millis(c.ExpiresAt), millis(c.UsedAt))
	return err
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
	if err != nil {
		return oauth.CodeRecord{}, err
	}
	return c, nil
}

// CodeTx implements [oauth.TxStore]: it is [OAuthStore.Code] in the
// transaction q.
func (st *OAuthStore[S]) CodeTx(ctx context.Context, q oauth.Querier, digest []byte) (oauth.CodeRecord, error) {
	c, err := st.code(ctx, q, digest)
	return c, wrap("oauth.code", err)
}

// TakeCode implements [oauth.Store]: in one write transaction it marks an
// unused code used and returns the record as it was before, so that exactly
// one caller sees a zero UsedAt. An unknown digest returns an error wrapping
// [oauth.ErrNotFound].
func (st *OAuthStore[S]) TakeCode(ctx context.Context, digest []byte, at time.Time) (oauth.CodeRecord, error) {
	var c oauth.CodeRecord
	err := write(ctx, st.db, "oauth.take_code", func(q querier) error {
		var err error
		c, err = st.takeCode(ctx, q, digest, at)
		return err
	})
	if err != nil {
		return oauth.CodeRecord{}, err
	}
	return c, nil
}

// TakeCodeTx implements [oauth.TxStore]: it is [OAuthStore.TakeCode] in the
// transaction q.
func (st *OAuthStore[S]) TakeCodeTx(ctx context.Context, q oauth.Querier, digest []byte, at time.Time) (oauth.CodeRecord, error) {
	c, err := st.takeCode(ctx, q, digest, at)
	return c, wrap("oauth.take_code", err)
}

func (st *OAuthStore[S]) takeCode(ctx context.Context, q querier, digest []byte, at time.Time) (oauth.CodeRecord, error) {
	first, err := execCount(ctx, q, `UPDATE `+st.t.OAuthCodes+` SET used_at = ? WHERE digest = ? AND used_at = 0`,
		millis(at), orEmpty(digest))
	if err != nil {
		return oauth.CodeRecord{}, err
	}
	c, err := st.code(ctx, q, digest)
	if first > 0 {
		c.UsedAt = time.Time{}
	}
	return c, err
}

const grantColumns = `id, client_id, client_name, user_id, resource, scopes, no_refresh, payload, created_at,
	expires_at, revoked_at, last_used_at, revoke_reason`

// PutGrant implements [oauth.Store]: it inserts or replaces the grant. It
// returns an error when the payload cannot be encoded as JSON.
func (st *OAuthStore[S]) PutGrant(ctx context.Context, g oauth.Grant[S]) error {
	return write(ctx, st.db, "oauth.put_grant", func(q querier) error { return st.putGrant(ctx, q, g) })
}

// PutGrantTx implements [oauth.TxStore]: it is [OAuthStore.PutGrant] in the
// transaction q.
func (st *OAuthStore[S]) PutGrantTx(ctx context.Context, q oauth.Querier, g oauth.Grant[S]) error {
	return wrap("oauth.put_grant", st.putGrant(ctx, q, g))
}

func (st *OAuthStore[S]) putGrant(ctx context.Context, q querier, g oauth.Grant[S]) error {
	scopes, err := encodeJSON(g.Scopes)
	if err != nil {
		return fmt.Errorf("encode scopes: %w", err)
	}
	payload, err := encodeJSON(g.Scope)
	if err != nil {
		return fmt.Errorf("encode grant payload: %w", err)
	}
	_, err = q.ExecContext(ctx, `INSERT OR REPLACE INTO `+st.t.OAuthGrants+` (`+grantColumns+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		g.ID, g.ClientID, g.ClientName, g.UserID, g.Resource, scopes, g.NoRefresh, payload,
		millis(g.CreatedAt), millis(g.ExpiresAt), millis(g.RevokedAt), millis(g.LastUsedAt), g.RevokeReason)
	return err
}

func scanGrant[S any](row rowScanner) (oauth.Grant[S], error) {
	var (
		g                                   oauth.Grant[S]
		scopes, payload                     string
		created, expires, revoked, lastUsed int64
	)
	err := row.Scan(&g.ID, &g.ClientID, &g.ClientName, &g.UserID, &g.Resource, &scopes, &g.NoRefresh, &payload,
		&created, &expires, &revoked, &lastUsed, &g.RevokeReason)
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
	g.LastUsedAt = fromMillis(lastUsed)
	return g, nil
}

// Grant implements [oauth.Store]; an unknown ID returns an error wrapping
// [oauth.ErrNotFound].
func (st *OAuthStore[S]) Grant(ctx context.Context, id string) (oauth.Grant[S], error) {
	var g oauth.Grant[S]
	err := read(ctx, st.db, "oauth.grant", func(q querier) error {
		var err error
		g, err = st.grant(ctx, q, id)
		return err
	})
	if err != nil {
		return oauth.Grant[S]{}, err
	}
	return g, nil
}

// GrantTx implements [oauth.TxStore]: it is [OAuthStore.Grant] in the
// transaction q.
func (st *OAuthStore[S]) GrantTx(ctx context.Context, q oauth.Querier, id string) (oauth.Grant[S], error) {
	g, err := st.grant(ctx, q, id)
	return g, wrap("oauth.grant", err)
}

func (st *OAuthStore[S]) grant(ctx context.Context, q querier, id string) (oauth.Grant[S], error) {
	return scanGrant[S](q.QueryRowContext(ctx, `SELECT `+grantColumns+` FROM `+st.t.OAuthGrants+` WHERE id = ?`, id))
}

// RevokeGrant implements [oauth.Store]: the first revocation time is kept. An
// unknown ID returns an error wrapping [oauth.ErrNotFound].
func (st *OAuthStore[S]) RevokeGrant(ctx context.Context, id string, at time.Time) error {
	return write(ctx, st.db, "oauth.revoke_grant", func(q querier) error { return st.revokeGrant(ctx, q, id, at) })
}

// RevokeGrantTx implements [oauth.TxStore]: it is [OAuthStore.RevokeGrant] in the
// transaction q.
func (st *OAuthStore[S]) RevokeGrantTx(ctx context.Context, q oauth.Querier, id string, at time.Time) error {
	return wrap("oauth.revoke_grant", st.revokeGrant(ctx, q, id, at))
}

func (st *OAuthStore[S]) revokeGrant(ctx context.Context, q querier, id string, at time.Time) error {
	res, err := q.ExecContext(ctx, `UPDATE `+st.t.OAuthGrants+`
		SET revoked_at = CASE WHEN revoked_at = 0 THEN ? ELSE revoked_at END WHERE id = ?`, millis(at), id)
	return requireRow(res, err, oauth.ErrNotFound)
}

// ListGrants implements [oauth.Store]: the user's grants that are not
// revoked, newest first.
func (st *OAuthStore[S]) ListGrants(ctx context.Context, userID string) ([]oauth.Grant[S], error) {
	var out []oauth.Grant[S]
	err := read(ctx, st.db, "oauth.list_grants", func(q querier) error {
		var err error
		out, err = queryAll(ctx, q, scanGrant[S], `SELECT `+grantColumns+` FROM `+st.t.OAuthGrants+
			` WHERE user_id = ? AND revoked_at = 0 ORDER BY created_at DESC, id DESC`, userID)
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// FindGrants implements [oauth.GrantStore]: newest first, at most f.Limit
// grants (100 when zero or negative, at most 1000).
func (st *OAuthStore[S]) FindGrants(ctx context.Context, f oauth.GrantFilter) ([]oauth.Grant[S], error) {
	var w conditions
	if f.UserID != "" {
		w.add(`user_id = ?`, f.UserID)
	}
	if f.ClientID != "" {
		w.add(`client_id = ?`, f.ClientID)
	}
	if !f.ActiveAt.IsZero() {
		w.add(`revoked_at = 0 AND (expires_at = 0 OR expires_at > ?)`, millis(f.ActiveAt))
	}
	if !f.Before.IsZero() {
		w.add(`(created_at, id) < (?, ?)`, millis(f.Before.At), f.Before.ID)
	}
	var out []oauth.Grant[S]
	err := read(ctx, st.db, "oauth.find_grants", func(q querier) error {
		var err error
		out, err = queryAll(ctx, q, scanGrant[S], `SELECT `+grantColumns+` FROM `+st.t.OAuthGrants+w.where()+
			` ORDER BY created_at DESC, id DESC LIMIT ?`, append(w.args, listLimit(f.Limit))...)
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// RevokeGrants implements [oauth.GrantStore] as one UPDATE ... RETURNING, so
// of concurrent calls exactly one is told it revoked a grant. An empty
// selector returns an error wrapping [oauth.ErrInvalidOption].
func (st *OAuthStore[S]) RevokeGrants(ctx context.Context, sel oauth.GrantSelector, reason string, at time.Time) ([]oauth.GrantRef, error) {
	var refs []oauth.GrantRef
	err := write(ctx, st.db, "oauth.revoke_grants", func(q querier) error {
		var err error
		refs, err = st.revokeGrants(ctx, q, sel, reason, at)
		return err
	})
	if err != nil {
		return nil, err
	}
	return refs, nil
}

// RevokeGrantsTx implements [oauth.GrantStore]: it is
// [OAuthStore.RevokeGrants] in the transaction q.
func (st *OAuthStore[S]) RevokeGrantsTx(ctx context.Context, q oauth.Querier, sel oauth.GrantSelector, reason string, at time.Time) ([]oauth.GrantRef, error) {
	refs, err := st.revokeGrants(ctx, q, sel, reason, at)
	return refs, wrap("oauth.revoke_grants", err)
}

func (st *OAuthStore[S]) revokeGrants(ctx context.Context, q querier, sel oauth.GrantSelector, reason string, at time.Time) ([]oauth.GrantRef, error) {
	// Checked before anything is added: an empty selector must never mean
	// every grant.
	if sel == (oauth.GrantSelector{}) {
		return nil, fmt.Errorf("%w: empty grant selector", oauth.ErrInvalidOption)
	}
	var w conditions
	if sel.GrantID != "" {
		w.add(`id = ?`, sel.GrantID)
	}
	if sel.UserID != "" {
		w.add(`user_id = ?`, sel.UserID)
	}
	if sel.ClientID != "" {
		w.add(`client_id = ?`, sel.ClientID)
	}
	w.add(`revoked_at = 0`)
	scan := func(row rowScanner) (r oauth.GrantRef, err error) {
		err = row.Scan(&r.ID, &r.UserID, &r.ClientID)
		return r, err
	}
	return queryAll(ctx, q, scan, `UPDATE `+st.t.OAuthGrants+` SET revoked_at = ?, revoke_reason = ?`+w.where()+
		` RETURNING id, user_id, client_id`, append([]any{millis(at), reason}, w.args...)...)
}

// TouchGrant implements [oauth.GrantStore]: it changes only LastUsedAt. An
// unknown ID returns an error wrapping [oauth.ErrNotFound].
//
// Like [OAuthStore.MarkClientUsed], the write is best effort and is tried
// once: it waits for SQLite's write lock for at most one busy timeout (then
// [sqlitedb.IsBusy] is true of the error), and it is not a [sqlitedb.DB.Tx].
// Waiting for this process's writer connection comes on top and ends with
// ctx.
func (st *OAuthStore[S]) TouchGrant(ctx context.Context, id string, at time.Time) error {
	n, err := touchExec(ctx, st.db, st.touchGrantQuery(), millis(at), id)
	if err == nil && n == 0 {
		err = oauth.ErrNotFound
	}
	return wrap("oauth.touch_grant", err)
}

// TouchGrantTx implements [oauth.GrantStore]: it is [OAuthStore.TouchGrant]
// in the transaction q.
func (st *OAuthStore[S]) TouchGrantTx(ctx context.Context, q oauth.Querier, id string, at time.Time) error {
	return wrap("oauth.touch_grant", st.touchGrant(ctx, q, id, at))
}

func (st *OAuthStore[S]) touchGrant(ctx context.Context, q querier, id string, at time.Time) error {
	res, err := q.ExecContext(ctx, st.touchGrantQuery(), millis(at), id)
	return requireRow(res, err, oauth.ErrNotFound)
}

func (st *OAuthStore[S]) touchGrantQuery() string {
	return `UPDATE ` + st.t.OAuthGrants + ` SET last_used_at = ? WHERE id = ?`
}

// PutToken implements [oauth.Store].
func (st *OAuthStore[S]) PutToken(ctx context.Context, digest []byte, t oauth.TokenRecord) error {
	return write(ctx, st.db, "oauth.put_token", func(q querier) error { return st.putToken(ctx, q, digest, t) })
}

// PutTokenTx implements [oauth.TxStore]: it is [OAuthStore.PutToken] in the
// transaction q.
func (st *OAuthStore[S]) PutTokenTx(ctx context.Context, q oauth.Querier, digest []byte, t oauth.TokenRecord) error {
	return wrap("oauth.put_token", st.putToken(ctx, q, digest, t))
}

//nolint:gosec // column names, not credentials
const tokenColumns = `id, kind, grant_id, created_at, expires_at, used_at, scope, parent_id, repeat_until, repeats,
	replacement_used_at, replacement_id`

func (st *OAuthStore[S]) putToken(ctx context.Context, q querier, digest []byte, t oauth.TokenRecord) error {
	_, err := q.ExecContext(ctx, `INSERT OR REPLACE INTO `+st.t.OAuthTokens+` (digest, `+tokenColumns+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		orEmpty(digest), t.ID, string(t.Kind), t.GrantID, millis(t.CreatedAt), millis(t.ExpiresAt), millis(t.UsedAt),
		t.Scope, t.ParentID, millis(t.RepeatUntil), t.Repeats, millis(t.ReplacementUsedAt), t.ReplacementID)
	return err
}

// TokenByDigest implements [oauth.Store]; an unknown digest returns an error
// wrapping [oauth.ErrNotFound].
func (st *OAuthStore[S]) TokenByDigest(ctx context.Context, digest []byte) (oauth.TokenRecord, error) {
	var t oauth.TokenRecord
	err := read(ctx, st.db, "oauth.token_by_digest", func(q querier) error {
		var err error
		t, err = st.tokenByDigest(ctx, q, digest)
		return err
	})
	if err != nil {
		return oauth.TokenRecord{}, err
	}
	return t, nil
}

// TokenByDigestTx implements [oauth.TxStore]: it is [OAuthStore.TokenByDigest] in the
// transaction q.
func (st *OAuthStore[S]) TokenByDigestTx(ctx context.Context, q oauth.Querier, digest []byte) (oauth.TokenRecord, error) {
	t, err := st.tokenByDigest(ctx, q, digest)
	return t, wrap("oauth.token_by_digest", err)
}

func (st *OAuthStore[S]) tokenByDigest(ctx context.Context, q querier, digest []byte) (oauth.TokenRecord, error) {
	var (
		t                                               oauth.TokenRecord
		kind                                            string
		created, expires, used, repeatUntil, replacedAt int64
	)
	err := q.QueryRowContext(ctx, `SELECT `+tokenColumns+` FROM `+st.t.OAuthTokens+` WHERE digest = ?`,
		orEmpty(digest)).
		Scan(&t.ID, &kind, &t.GrantID, &created, &expires, &used, &t.Scope, &t.ParentID, &repeatUntil, &t.Repeats,
			&replacedAt, &t.ReplacementID)
	if err != nil {
		return oauth.TokenRecord{}, notFound(err)
	}
	t.Kind = oauth.TokenKind(kind)
	t.CreatedAt, t.ExpiresAt, t.UsedAt = fromMillis(created), fromMillis(expires), fromMillis(used)
	t.RepeatUntil, t.ReplacementUsedAt = fromMillis(repeatUntil), fromMillis(replacedAt)
	return t, nil
}

// MarkRefreshUsed implements [oauth.Store] as one conditional UPDATE, so
// exactly one caller is told it used the token first. An unknown ID returns an
// error wrapping [oauth.ErrNotFound].
func (st *OAuthStore[S]) MarkRefreshUsed(ctx context.Context, id string, at time.Time) (bool, error) {
	var first bool
	err := write(ctx, st.db, "oauth.mark_refresh_used", func(q querier) error {
		var err error
		first, err = st.markRefreshUsed(ctx, q, id, at)
		return err
	})
	if err != nil {
		return false, err
	}
	return first, nil
}

// MarkRefreshUsedTx implements [oauth.TxStore]: it is [OAuthStore.MarkRefreshUsed] in the
// transaction q.
func (st *OAuthStore[S]) MarkRefreshUsedTx(ctx context.Context, q oauth.Querier, id string, at time.Time) (bool, error) {
	first, err := st.markRefreshUsed(ctx, q, id, at)
	return first, wrap("oauth.mark_refresh_used", err)
}

func (st *OAuthStore[S]) markRefreshUsed(ctx context.Context, q querier, id string, at time.Time) (bool, error) {
	n, err := execCount(ctx, q, `UPDATE `+st.t.OAuthTokens+` SET used_at = ? WHERE id = ? AND used_at = 0`, millis(at), id)
	if err != nil || n > 0 {
		return n > 0, err
	}
	found, err := exists(ctx, q, `SELECT 1 FROM `+st.t.OAuthTokens+` WHERE id = ?`, id)
	if err == nil && !found {
		return false, oauth.ErrNotFound
	}
	return false, err
}

// changeToken runs a conditional UPDATE of the token id and reports whether it
// changed the row. No change is [oauth.ErrNotFound] when there is no such
// token.
func (st *OAuthStore[S]) changeToken(ctx context.Context, q querier, id, query string, args ...any) (bool, error) {
	n, err := execCount(ctx, q, query, args...)
	if err != nil || n > 0 {
		return n > 0, err
	}
	found, err := exists(ctx, q, `SELECT 1 FROM `+st.t.OAuthTokens+` WHERE id = ?`, id)
	if err == nil && !found {
		return false, oauth.ErrNotFound
	}
	return false, err
}

// writeChange runs a token change in a write transaction named name and
// reports false when the transaction fails.
func (st *OAuthStore[S]) writeChange(ctx context.Context, name string, fn func(q querier) (bool, error)) (bool, error) {
	var changed bool
	err := write(ctx, st.db, name, func(q querier) error {
		var err error
		changed, err = fn(q)
		return err
	})
	if err != nil {
		return false, err
	}
	return changed, nil
}

// RotateRefresh implements [oauth.RefreshRepeatStore]: it is
// [OAuthStore.MarkRefreshUsed] that also sets RepeatUntil, in one conditional
// UPDATE, so exactly one caller is told it used the token first. An unknown ID
// returns an error wrapping [oauth.ErrNotFound].
func (st *OAuthStore[S]) RotateRefresh(ctx context.Context, id string, at, repeatUntil time.Time) (bool, error) {
	return st.writeChange(ctx, "oauth.rotate_refresh", func(q querier) (bool, error) {
		return st.rotateRefresh(ctx, q, id, at, repeatUntil)
	})
}

// RotateRefreshTx implements [oauth.RefreshRepeatStore]: it is
// [OAuthStore.RotateRefresh] in the transaction q.
func (st *OAuthStore[S]) RotateRefreshTx(ctx context.Context, q oauth.Querier, id string, at, repeatUntil time.Time) (bool, error) {
	first, err := st.rotateRefresh(ctx, q, id, at, repeatUntil)
	return first, wrap("oauth.rotate_refresh", err)
}

func (st *OAuthStore[S]) rotateRefresh(ctx context.Context, q querier, id string, at, repeatUntil time.Time) (bool, error) {
	return st.changeToken(ctx, q, id,
		`UPDATE `+st.t.OAuthTokens+` SET used_at = ?, repeat_until = ? WHERE id = ? AND used_at = 0`,
		millis(at), millis(repeatUntil), id)
}

// ClaimRepeat implements [oauth.RefreshRepeatStore] as one conditional UPDATE:
// it adds one to Repeats and reports true when at is before RepeatUntil,
// Repeats is below limit, ReplacementID is empty, and either ReplacementUsedAt
// is unset or UsedAt is after overlapFrom. Otherwise it changes nothing and
// reports false. Times are compared in milliseconds. An unknown ID returns an
// error wrapping [oauth.ErrNotFound].
func (st *OAuthStore[S]) ClaimRepeat(ctx context.Context, id string, at, overlapFrom time.Time, limit int) (bool, error) {
	return st.writeChange(ctx, "oauth.claim_repeat", func(q querier) (bool, error) {
		return st.claimRepeat(ctx, q, id, at, overlapFrom, limit)
	})
}

// ClaimRepeatTx implements [oauth.RefreshRepeatStore]: it is
// [OAuthStore.ClaimRepeat] in the transaction q.
func (st *OAuthStore[S]) ClaimRepeatTx(ctx context.Context, q oauth.Querier, id string, at, overlapFrom time.Time, limit int) (bool, error) {
	ok, err := st.claimRepeat(ctx, q, id, at, overlapFrom, limit)
	return ok, wrap("oauth.claim_repeat", err)
}

func (st *OAuthStore[S]) claimRepeat(ctx context.Context, q querier, id string, at, overlapFrom time.Time, limit int) (bool, error) {
	return st.changeToken(ctx, q, id,
		`UPDATE `+st.t.OAuthTokens+` SET repeats = repeats + 1
		WHERE id = ? AND repeat_until > ? AND repeats < ? AND replacement_id = ''
			AND (replacement_used_at = 0 OR used_at > ?)`,
		id, millis(at), limit, millis(overlapFrom))
}

// AdoptReplacement implements [oauth.RefreshRepeatStore] as one conditional
// UPDATE, so of concurrent calls with different IDs exactly one is told true.
// An unknown parent returns an error wrapping [oauth.ErrNotFound].
func (st *OAuthStore[S]) AdoptReplacement(ctx context.Context, parentID, id string, at time.Time) (bool, error) {
	return st.writeChange(ctx, "oauth.adopt_replacement", func(q querier) (bool, error) {
		return st.adoptReplacement(ctx, q, parentID, id, at)
	})
}

// AdoptReplacementTx implements [oauth.RefreshRepeatStore]: it is
// [OAuthStore.AdoptReplacement] in the transaction q.
func (st *OAuthStore[S]) AdoptReplacementTx(ctx context.Context, q oauth.Querier, parentID, id string, at time.Time) (bool, error) {
	ok, err := st.adoptReplacement(ctx, q, parentID, id, at)
	return ok, wrap("oauth.adopt_replacement", err)
}

func (st *OAuthStore[S]) adoptReplacement(ctx context.Context, q querier, parentID, id string, at time.Time) (bool, error) {
	return st.changeToken(ctx, q, parentID,
		`UPDATE `+st.t.OAuthTokens+` SET replacement_id = ?,
			replacement_used_at = CASE WHEN replacement_used_at = 0 THEN ? ELSE replacement_used_at END
		WHERE id = ? AND (replacement_id = '' OR replacement_id = ?)`,
		id, millis(at), parentID, id)
}

// MarkReplacementUsed implements [oauth.RefreshRepeatStore]: in one write
// transaction it sets ReplacementUsedAt of the token parentID and UsedAt of
// the token id, each to at and only if unset. Missing tokens are not an error.
func (st *OAuthStore[S]) MarkReplacementUsed(ctx context.Context, parentID, id string, at time.Time) error {
	return write(ctx, st.db, "oauth.mark_replacement_used", func(q querier) error {
		_, err := q.ExecContext(ctx, `UPDATE `+st.t.OAuthTokens+
			` SET replacement_used_at = ? WHERE id = ? AND replacement_used_at = 0`, millis(at), parentID)
		if err != nil {
			return err
		}
		_, err = q.ExecContext(ctx, `UPDATE `+st.t.OAuthTokens+` SET used_at = ? WHERE id = ? AND used_at = 0`,
			millis(at), id)
		return err
	})
}

// Purge implements [oauth.Store]: it deletes pending requests, codes and
// tokens that expired before the given time, and grants that expired or were
// revoked before it; a grant with a zero ExpiresAt has no end and is kept
// until it is revoked. As [oauth.RefreshRepeatStore] asks, an expired refresh
// token with Repeats above zero is kept while an unused refresh token that
// expires at or after that time has it as ParentID. Clients are kept. Like [Purge] it deletes in
// batches, each in its own write transaction. Call [oauth.Server.Purge],
// which chooses the times, from a periodic job.
func (st *OAuthStore[S]) Purge(ctx context.Context, before time.Time) error {
	ms := millis(before)
	tokens := st.t.OAuthTokens
	for _, p := range []struct {
		table, where string
		args         []any
	}{
		{st.t.OAuthRequests, `expires_at < ?`, []any{ms}},
		{st.t.OAuthCodes, `expires_at < ?`, []any{ms}},
		{tokens, `expires_at < ? AND NOT (repeats > 0 AND EXISTS (SELECT 1 FROM ` + tokens + ` AS c
			WHERE c.parent_id = ` + tokens + `.id AND c.kind = 'refresh' AND c.used_at = 0 AND c.expires_at >= ?))`, []any{ms, ms}},
		{st.t.OAuthGrants, `(expires_at <> 0 AND expires_at < ?) OR (revoked_at <> 0 AND revoked_at < ?)`, []any{ms, ms}},
	} {
		if _, err := deleteBatched(ctx, st.db, "oauth.purge", p.table, p.where, p.args...); err != nil {
			return err
		}
	}
	return nil
}
