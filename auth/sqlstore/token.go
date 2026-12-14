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

// TokenStore keeps [token.Record] values in the api_tokens table. It
// implements [token.Store] and [token.TxStore] for any scope type S that
// encoding/json can round-trip; the scope is stored as JSON. Create it with
// [Tokens].
//
// Only the lookup digest of a token is stored, NULL for a secretless record
// (the UNIQUE index allows any number of those). Every plain method is one
// transaction on the database's single writer (reads use the read pool);
// the Tx methods run in the caller's transaction. A TokenStore is safe for
// concurrent use.
type TokenStore[S any] struct{ db *sqlitedb.DB }

var _ token.TxStore[struct{}] = TokenStore[struct{}]{}

// Tokens returns the token store over db for scope type S, whose tables must
// exist (see [Install] and [Schema]). It panics if db is nil.
func Tokens[S any](db *sqlitedb.DB) TokenStore[S] {
	if db == nil {
		panic("sqlstore: Tokens: nil database")
	}
	return TokenStore[S]{db: db}
}

const recordColumns = `id, name, owner_id, parent_id, purpose, hint, scope, cidrs, created_us, expires_us,
	last_used_us, last_used_ip, revoked_us`

// Insert implements [token.Store]. A duplicate ID or digest returns an error
// wrapping [token.ErrDuplicate].
func (st TokenStore[S]) Insert(ctx context.Context, r token.Record[S], digest []byte) error {
	return write(ctx, st.db, "token.insert", func(q querier) error { return insertToken(ctx, q, r, digest) })
}

// InsertTx implements [token.TxStore] in the transaction q.
func (TokenStore[S]) InsertTx(ctx context.Context, q token.Querier, r token.Record[S], digest []byte) error {
	return wrap("token.insert", insertToken(ctx, q, r, digest))
}

func insertToken[S any](ctx context.Context, q querier, r token.Record[S], digest []byte) error {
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
	_, err = q.ExecContext(ctx, `INSERT INTO api_tokens (digest, `+recordColumns+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		dig, r.ID, r.Name, r.OwnerID, r.ParentID, r.Purpose, r.Hint, string(scope), strings.Join(cidrs, ","),
		micros(r.CreatedAt), micros(r.ExpiresAt), micros(r.LastUsedAt), ip, micros(r.RevokedAt))
	if sqlitedb.IsConstraint(err) {
		return fmt.Errorf("%w: %w", token.ErrDuplicate, err)
	}
	return err
}

func scanToken[S any](row rowScanner) (token.Record[S], error) {
	var (
		r                                   token.Record[S]
		scope, cidrs, ip                    string
		created, expires, lastUsed, revoked int64
	)
	err := row.Scan(&r.ID, &r.Name, &r.OwnerID, &r.ParentID, &r.Purpose, &r.Hint, &scope, &cidrs, &created,
		&expires, &lastUsed, &ip, &revoked)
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
	r.CreatedAt, r.ExpiresAt, r.LastUsedAt, r.RevokedAt = fromMicros(created), fromMicros(expires), fromMicros(lastUsed), fromMicros(revoked)
	return r, nil
}

func oneToken[S any](ctx context.Context, q querier, where string, arg any) (token.Record[S], error) {
	r, err := scanToken[S](q.QueryRowContext(ctx, `SELECT `+recordColumns+` FROM api_tokens WHERE `+where, arg))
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
		r, err = oneToken[S](ctx, q, "id = ?", id)
		return err
	})
	return r, err
}

// GetTx implements [token.TxStore] in the transaction q.
func (TokenStore[S]) GetTx(ctx context.Context, q token.Querier, id string) (token.Record[S], error) {
	r, err := oneToken[S](ctx, q, "id = ?", id)
	return r, wrap("token.get", err)
}

// ByDigest implements [token.Store]; an unknown digest returns an error
// wrapping [token.ErrNotFound].
func (st TokenStore[S]) ByDigest(ctx context.Context, digest []byte) (token.Record[S], error) {
	var r token.Record[S]
	err := read(ctx, st.db, "token.by_digest", func(q querier) error {
		var err error
		r, err = oneToken[S](ctx, q, "digest = ?", digest)
		return err
	})
	return r, err
}

// Touch implements [token.Store] as one conditional UPDATE, so concurrent
// requests write at most once per interval.
func (st TokenStore[S]) Touch(ctx context.Context, id string, at time.Time, ip netip.Addr, ifBefore time.Time) error {
	ipText := ""
	if ip.IsValid() {
		ipText = ip.String()
	}
	return write(ctx, st.db, "token.touch", func(q querier) error {
		n, err := execCount(ctx, q, `UPDATE api_tokens SET last_used_us = ?, last_used_ip = ?
			WHERE id = ? AND (last_used_us = 0 OR last_used_us < ?)`, micros(at), ipText, id, micros(ifBefore))
		if err != nil || n > 0 {
			return err
		}
		found, err := exists(ctx, q, `SELECT 1 FROM api_tokens WHERE id = ?`, id) // too recent (fine) or unknown
		if err != nil {
			return err
		}
		if !found {
			return token.ErrNotFound
		}
		return nil
	})
}

// Revoke implements [token.Store]: it revokes the token and all of its
// descendants in one statement.
func (st TokenStore[S]) Revoke(ctx context.Context, id string, at time.Time) error {
	return write(ctx, st.db, "token.revoke", func(q querier) error { return revokeToken(ctx, q, id, at) })
}

// RevokeTx implements [token.TxStore] in the transaction q.
func (TokenStore[S]) RevokeTx(ctx context.Context, q token.Querier, id string, at time.Time) error {
	return wrap("token.revoke", revokeToken(ctx, q, id, at))
}

func revokeToken(ctx context.Context, q querier, id string, at time.Time) error {
	found, err := exists(ctx, q, `SELECT 1 FROM api_tokens WHERE id = ?`, id)
	if err != nil {
		return err
	}
	if !found {
		return token.ErrNotFound
	}
	_, err = q.ExecContext(ctx, `WITH RECURSIVE tree(id) AS (
			SELECT id FROM api_tokens WHERE id = ?
			UNION
			SELECT t.id FROM api_tokens t JOIN tree ON t.parent_id = tree.id
		)
		UPDATE api_tokens SET revoked_us = ? WHERE revoked_us = 0 AND id IN (SELECT id FROM tree)`, id, micros(at))
	return err
}

// List implements [token.Store]: the records f selects, by creation time and
// ID.
func (st TokenStore[S]) List(ctx context.Context, f token.Filter) ([]token.Record[S], error) {
	var out []token.Record[S]
	err := read(ctx, st.db, "token.list", func(q querier) error {
		var err error
		out, err = listTokens[S](ctx, q, f)
		return err
	})
	return out, err
}

// ListTx implements [token.TxStore] in the transaction q.
func (TokenStore[S]) ListTx(ctx context.Context, q token.Querier, f token.Filter) ([]token.Record[S], error) {
	out, err := listTokens[S](ctx, q, f)
	return out, wrap("token.list", err)
}

func listTokens[S any](ctx context.Context, q querier, f token.Filter) ([]token.Record[S], error) {
	conds, args := []string{"1 = 1"}, []any{}
	for _, c := range []struct{ col, val string }{{"owner_id", f.OwnerID}, {"parent_id", f.ParentID}, {"purpose", f.Purpose}} {
		if c.val != "" {
			conds = append(conds, c.col+" = ?")
			args = append(args, c.val)
		}
	}
	if !f.IncludeRevoked {
		conds = append(conds, "revoked_us = 0")
	}
	rows, err := q.QueryContext(ctx, `SELECT `+recordColumns+` FROM api_tokens WHERE `+strings.Join(conds, " AND ")+
		` ORDER BY created_us, id`, args...)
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
	var n int64
	err := write(ctx, st.db, "token.purge", func(q querier) error {
		var err error
		n, err = execCount(ctx, q, `DELETE FROM api_tokens
			WHERE (revoked_us <> 0 AND revoked_us <= ?) OR (expires_us <> 0 AND expires_us <= ?)`,
			micros(cutoff), micros(cutoff))
		return err
	})
	return n, err
}
