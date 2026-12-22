package sqlstore

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/auth/token"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

// TokenStore keeps [token.Record] values in the auth_api_tokens table (or the table set with [WithTables]). It
// implements [token.Store], [token.TxStore], [token.TxUpdater],
// [token.PublicIDStore] and [token.TxRevokeReporter] (and so
// [token.RevokeReporter]) for any scope type S that encoding/json can
// round-trip; the scope is stored as JSON. Create it with [Tokens].
//
// Only the lookup digest of a token is stored, NULL for a secretless record
// (the UNIQUE index allows any number of those), and Record.PublicID is stored
// with its own unique index, NULL when empty. Every plain method is one
// transaction on the database's single writer (reads use the read pool),
// except [TokenStore.Touch], a single statement that is not retried; the Tx
// methods run in the caller's transaction. A TokenStore is safe for
// concurrent use.
type TokenStore[S any] struct {
	db *sqlitedb.DB
	t  Tables
}

var (
	_ token.TxStore[struct{}]          = TokenStore[struct{}]{}
	_ token.TxUpdater[struct{}]        = TokenStore[struct{}]{}
	_ token.PublicIDStore[struct{}]    = TokenStore[struct{}]{}
	_ token.TxRevokeReporter[struct{}] = TokenStore[struct{}]{}
)

// Tokens returns the token store over db for scope type S, whose tables must exist (see [Install] and [Schema]). Pass the
// same [WithTables] option to every call that touches the tables; an invalid
// table name panics, as does a nil db.
func Tokens[S any](db *sqlitedb.DB, opts ...Option) TokenStore[S] {
	if db == nil {
		panic("sqlstore: Tokens: nil database")
	}
	return TokenStore[S]{db: db, t: mustTables("Tokens", opts)}
}

const recordColumns = `id, name, owner_id, parent_id, purpose, hint, scope, cidrs, created_at, expires_at,
	last_used_at, last_used_ip, revoked_at, public_id`

// Insert implements [token.Store]. A duplicate ID, digest or non-empty public
// identifier returns an error wrapping [token.ErrDuplicate].
func (st TokenStore[S]) Insert(ctx context.Context, r token.Record[S], digest []byte) error {
	return write(ctx, st.db, "token.insert", func(q querier) error { return insertToken(ctx, q, st.t.APITokens, r, digest) })
}

// InsertTx implements [token.TxStore] in the transaction q.
func (st TokenStore[S]) InsertTx(ctx context.Context, q token.Querier, r token.Record[S], digest []byte) error {
	return wrap("token.insert", insertToken(ctx, q, st.t.APITokens, r, digest))
}

func insertToken[S any](ctx context.Context, q querier, tbl string, r token.Record[S], digest []byte) error {
	scope, err := json.Marshal(r.Scope)
	if err != nil {
		return fmt.Errorf("encode scope: %w", err)
	}
	cidrs := make([]string, len(r.CIDRs))
	for i, p := range r.CIDRs {
		cidrs[i] = p.String()
	}
	var dig any // NULL for secretless records
	if len(digest) > 0 {
		dig = digest
	}
	ip := ""
	if r.LastUsedIP.IsValid() {
		ip = r.LastUsedIP.String()
	}
	_, err = q.ExecContext(ctx, `INSERT INTO `+tbl+` (digest, `+recordColumns+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		dig, r.ID, r.Name, r.OwnerID, r.ParentID, r.Purpose, r.Hint, string(scope), strings.Join(cidrs, ","),
		millis(r.CreatedAt), millis(r.ExpiresAt), millis(r.LastUsedAt), ip, millis(r.RevokedAt),
		sql.NullString{String: r.PublicID, Valid: r.PublicID != ""}) // NULLs do not collide
	if isDuplicate(err) {
		return fmt.Errorf("%w: %w", token.ErrDuplicate, err)
	}
	return err
}

func scanToken[S any](row rowScanner) (token.Record[S], error) {
	var (
		r                                   token.Record[S]
		scope, cidrs, ip                    string
		created, expires, lastUsed, revoked int64
		publicID                            sql.NullString
	)
	err := row.Scan(&r.ID, &r.Name, &r.OwnerID, &r.ParentID, &r.Purpose, &r.Hint, &scope, &cidrs, &created,
		&expires, &lastUsed, &ip, &revoked, &publicID)
	if err != nil {
		return r, err
	}
	if err := json.Unmarshal([]byte(scope), &r.Scope); err != nil {
		return r, fmt.Errorf("decode scope: %w", err)
	}
	for _, c := range strings.FieldsFunc(cidrs, func(r rune) bool { return r == ',' }) {
		p, err := netip.ParsePrefix(c)
		if err != nil {
			return r, fmt.Errorf("decode cidrs: %w", err)
		}
		r.CIDRs = append(r.CIDRs, p)
	}
	if ip != "" {
		if r.LastUsedIP, err = netip.ParseAddr(ip); err != nil {
			return r, fmt.Errorf("decode last used ip: %w", err)
		}
	}
	r.PublicID = publicID.String
	r.CreatedAt, r.ExpiresAt, r.LastUsedAt, r.RevokedAt = fromMillis(created), fromMillis(expires), fromMillis(lastUsed), fromMillis(revoked)
	return r, nil
}

func oneToken[S any](ctx context.Context, q querier, tbl string, where string, arg any) (token.Record[S], error) {
	r, err := scanToken[S](q.QueryRowContext(ctx, `SELECT `+recordColumns+` FROM `+tbl+` WHERE `+where, arg))
	if errors.Is(err, sql.ErrNoRows) {
		return r, token.ErrNotFound
	}
	return r, err
}

// Get implements [token.Store]; an unknown ID returns an error wrapping
// [token.ErrNotFound].
func (st TokenStore[S]) Get(ctx context.Context, id string) (token.Record[S], error) {
	var r token.Record[S]
	err := read(ctx, st.db, "token.get", func(q querier) error {
		var err error
		r, err = oneToken[S](ctx, q, st.t.APITokens, "id = ?", id)
		return err
	})
	return r, err
}

// GetTx implements [token.TxStore] in the transaction q.
func (st TokenStore[S]) GetTx(ctx context.Context, q token.Querier, id string) (token.Record[S], error) {
	r, err := oneToken[S](ctx, q, st.t.APITokens, "id = ?", id)
	return r, wrap("token.get", err)
}

// ByDigest implements [token.Store]; an unknown digest returns an error
// wrapping [token.ErrNotFound].
func (st TokenStore[S]) ByDigest(ctx context.Context, digest []byte) (token.Record[S], error) {
	var r token.Record[S]
	err := read(ctx, st.db, "token.by_digest", func(q querier) error {
		var err error
		r, err = oneToken[S](ctx, q, st.t.APITokens, "digest = ?", digest)
		return err
	})
	return r, err
}

// ByPublicID implements [token.PublicIDStore]: it returns the record with
// this public identifier, revoked or not. An empty or unknown identifier
// returns an error wrapping [token.ErrNotFound].
func (st TokenStore[S]) ByPublicID(ctx context.Context, publicID string) (token.Record[S], error) {
	var r token.Record[S]
	err := read(ctx, st.db, "token.by_public_id", func(q querier) error {
		if publicID == "" {
			return token.ErrNotFound
		}
		var err error
		r, err = oneToken[S](ctx, q, st.t.APITokens, "public_id = ?", publicID)
		return err
	})
	return r, err
}

// Update implements [token.Updater]: it reads the record, calls fn with a
// copy and writes back only Name and ExpiresAt, all in one write
// transaction on the database's single writer, so no other write falls
// between the read and the write. fn must not call the store.
func (st TokenStore[S]) Update(ctx context.Context, id string, fn func(*token.Record[S]) error) error {
	return write(ctx, st.db, "token.update", func(q querier) error { return updateToken(ctx, q, st.t.APITokens, id, fn) })
}

// UpdateTx implements [token.TxUpdater] in the transaction q.
func (st TokenStore[S]) UpdateTx(ctx context.Context, q token.Querier, id string, fn func(*token.Record[S]) error) error {
	return wrap("token.update", updateToken(ctx, q, st.t.APITokens, id, fn))
}

func updateToken[S any](ctx context.Context, q querier, tbl string, id string, fn func(*token.Record[S]) error) error {
	r, err := oneToken[S](ctx, q, tbl, "id = ?", id)
	if err != nil {
		return err
	}
	if err := fn(&r); err != nil {
		return err
	}
	_, err = q.ExecContext(ctx, `UPDATE `+tbl+` SET name = ?, expires_at = ? WHERE id = ?`, r.Name, millis(r.ExpiresAt), id)
	return err
}

// Touch implements [token.Store] as one conditional UPDATE, so concurrent
// requests write at most once per interval. An unknown ID returns an error
// wrapping [token.ErrNotFound].
//
// The write is best effort and is tried once, unlike the store's other
// writes: while another process holds SQLite's write lock it waits at most
// one busy timeout and then returns an error for which [sqlitedb.IsBusy] is
// true. It is not a [sqlitedb.DB.Tx], so sqlitedb.WithObserver does not see
// it. Waiting for this process's writer connection, which other writes may
// hold, comes on top and ends with ctx.
func (st TokenStore[S]) Touch(ctx context.Context, id string, at time.Time, ip netip.Addr, ifBefore time.Time) error {
	ipText := ""
	if ip.IsValid() {
		ipText = ip.String()
	}
	n, err := touchExec(ctx, st.db, `UPDATE `+st.t.APITokens+` SET last_used_at = ?, last_used_ip = ?
		WHERE id = ? AND (last_used_at = 0 OR last_used_at < ?)`, millis(at), ipText, id, millis(ifBefore))
	if err == nil && n == 0 {
		var found bool // too recent (fine) or unknown
		found, err = exists(ctx, st.db.Read(), `SELECT 1 FROM `+st.t.APITokens+` WHERE id = ?`, id)
		if err == nil && !found {
			err = token.ErrNotFound
		}
	}
	return wrap("token.touch", err)
}

// Revoke implements [token.Store]: it revokes the token and all of its
// descendants in one statement.
func (st TokenStore[S]) Revoke(ctx context.Context, id string, at time.Time) error {
	_, err := st.RevokeReport(ctx, id, at)
	return err
}

// RevokeTx implements [token.TxStore] in the transaction q.
func (st TokenStore[S]) RevokeTx(ctx context.Context, q token.Querier, id string, at time.Time) error {
	_, err := st.RevokeReportTx(ctx, q, id, at)
	return err
}

// RevokeReport implements [token.RevokeReporter]: it is
// [TokenStore.Revoke] that also reports whether this call revoked the token
// or any of its descendants. The revocation is one conditional UPDATE, so of
// several concurrent calls over the same records exactly one gets true. It
// returns false with every error, including one wrapping [token.ErrNotFound]
// for an unknown ID.
func (st TokenStore[S]) RevokeReport(ctx context.Context, id string, at time.Time) (bool, error) {
	var ended bool
	err := write(ctx, st.db, "token.revoke", func(q querier) error {
		var err error
		ended, err = revokeToken(ctx, q, st.t.APITokens, id, at)
		return err
	})
	return ended && err == nil, err
}

// RevokeReportTx implements [token.TxRevokeReporter]: it is
// [TokenStore.RevokeReport] in the transaction q. A true result holds only
// once that transaction commits.
func (st TokenStore[S]) RevokeReportTx(ctx context.Context, q token.Querier, id string, at time.Time) (bool, error) {
	ended, err := revokeToken(ctx, q, st.t.APITokens, id, at)
	return ended, wrap("token.revoke", err)
}

// revokeToken reports whether it revoked the token or a descendant.
func revokeToken(ctx context.Context, q querier, tbl string, id string, at time.Time) (bool, error) {
	found, err := exists(ctx, q, `SELECT 1 FROM `+tbl+` WHERE id = ?`, id)
	if err != nil {
		return false, err
	}
	if !found {
		return false, token.ErrNotFound
	}
	n, err := execCount(ctx, q, `WITH RECURSIVE tree(id) AS (
			SELECT id FROM `+tbl+` WHERE id = ?
			UNION
			SELECT t.id FROM `+tbl+` t JOIN tree ON t.parent_id = tree.id
		)
		UPDATE `+tbl+` SET revoked_at = ? WHERE revoked_at = 0 AND id IN (SELECT id FROM tree)`, id, millis(at))
	return n > 0, err
}

// List implements [token.Store]: the records f selects, by creation time and
// ID.
func (st TokenStore[S]) List(ctx context.Context, f token.Filter) ([]token.Record[S], error) {
	var out []token.Record[S]
	err := read(ctx, st.db, "token.list", func(q querier) error {
		var err error
		out, err = listTokens[S](ctx, q, st.t.APITokens, f)
		return err
	})
	return out, err
}

// ListTx implements [token.TxStore] in the transaction q.
func (st TokenStore[S]) ListTx(ctx context.Context, q token.Querier, f token.Filter) ([]token.Record[S], error) {
	out, err := listTokens[S](ctx, q, st.t.APITokens, f)
	return out, wrap("token.list", err)
}

func listTokens[S any](ctx context.Context, q querier, tbl string, f token.Filter) ([]token.Record[S], error) {
	conds, args := []string{"1 = 1"}, []any{}
	for _, c := range []struct{ col, val string }{{"owner_id", f.OwnerID}, {"parent_id", f.ParentID}, {"purpose", f.Purpose}} {
		if c.val != "" {
			conds = append(conds, c.col+" = ?")
			args = append(args, c.val)
		}
	}
	if !f.IncludeRevoked {
		conds = append(conds, "revoked_at = 0")
	}
	rows, err := q.QueryContext(ctx, `SELECT `+recordColumns+` FROM `+tbl+` WHERE `+strings.Join(conds, " AND ")+
		` ORDER BY created_at, id`, args...)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rows.Close() }()
	var out []token.Record[S]
	for rows.Next() {
		r, err := scanToken[S](rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err() //nolint:wrapcheck // wrapped by the caller
}

// Purge deletes the records that expired, or were revoked, at or before
// cutoff, and returns how many it deleted. Records that never expire and are
// not revoked are kept. Purging is optional: expired and revoked records
// never authenticate, and keeping them preserves the listing. A deleted
// record cannot be revoked or listed any more, so choose a cutoff well
// behind the time you still want to show them.
func (st TokenStore[S]) Purge(ctx context.Context, cutoff time.Time) (int64, error) {
	return deleteBatched(ctx, st.db, "token.purge", st.t.APITokens,
		`(revoked_at <> 0 AND revoked_at <= ?) OR (expires_at <> 0 AND expires_at <= ?)`,
		millis(cutoff), millis(cutoff))
}
