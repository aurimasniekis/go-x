//nolint:wrapcheck // driver errors pass through unchanged, so sqlitedb classifiers and errors.Is keep working
package main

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

// tokenStore implements token.Store on SQLite for any JSON-encodable scope.
// tokentest checks it against the store contract.
type tokenStore[S any] struct{ db *sqlitedb.DB }

const recordColumns = `id, name, owner_id, parent_id, purpose, hint, scope, cidrs, created_us, expires_us,
	last_used_us, last_used_ip, revoked_us`

func (st tokenStore[S]) Insert(ctx context.Context, r token.Record[S], digest []byte) error {
	scope, err := json.Marshal(r.Scope)
	if err != nil {
		return err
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
	err = st.db.Tx(ctx, "token.insert", func(tx *sqlitedb.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO api_tokens (digest, `+recordColumns+`)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			dig, r.ID, r.Name, r.OwnerID, r.ParentID, r.Purpose, r.Hint, string(scope), strings.Join(cidrs, ","),
			micros(r.CreatedAt), micros(r.ExpiresAt), micros(r.LastUsedAt), ip, micros(r.RevokedAt))
		return err
	})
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
		return r, err
	}
	for _, c := range strings.FieldsFunc(cidrs, func(r rune) bool { return r == ',' }) {
		p, err := netip.ParsePrefix(c)
		if err != nil {
			return r, err
		}
		r.CIDRs = append(r.CIDRs, p)
	}
	if ip != "" {
		if r.LastUsedIP, err = netip.ParseAddr(ip); err != nil {
			return r, err
		}
	}
	r.CreatedAt, r.ExpiresAt, r.LastUsedAt, r.RevokedAt = fromMicros(created), fromMicros(expires), fromMicros(lastUsed), fromMicros(revoked)
	return r, nil
}

func (st tokenStore[S]) one(ctx context.Context, name, where string, arg any) (token.Record[S], error) {
	var r token.Record[S]
	err := st.db.ReadTx(ctx, name, func(tx *sqlitedb.Tx) error {
		var err error
		r, err = scanToken[S](tx.QueryRowContext(ctx, `SELECT `+recordColumns+` FROM api_tokens WHERE `+where, arg))
		return err
	})
	if errors.Is(err, sql.ErrNoRows) {
		return r, token.ErrNotFound
	}
	return r, err
}

func (st tokenStore[S]) Get(ctx context.Context, id string) (token.Record[S], error) {
	return st.one(ctx, "token.get", "id = ?", id)
}

func (st tokenStore[S]) ByDigest(ctx context.Context, digest []byte) (token.Record[S], error) {
	return st.one(ctx, "token.by_digest", "digest = ?", digest)
}

func (st tokenStore[S]) Touch(ctx context.Context, id string, at time.Time, ip netip.Addr, ifBefore time.Time) error {
	ipText := ""
	if ip.IsValid() {
		ipText = ip.String()
	}
	return st.db.Tx(ctx, "token.touch", func(tx *sqlitedb.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE api_tokens SET last_used_us = ?, last_used_ip = ?
			WHERE id = ? AND (last_used_us = 0 OR last_used_us < ?)`, micros(at), ipText, id, micros(ifBefore))
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n > 0 {
			return nil
		}
		var one int // nothing changed: either too recent (fine) or unknown
		err = tx.QueryRowContext(ctx, `SELECT 1 FROM api_tokens WHERE id = ?`, id).Scan(&one)
		if errors.Is(err, sql.ErrNoRows) {
			return token.ErrNotFound
		}
		return err
	})
}

// Revoke revokes the token and all of its descendants.
func (st tokenStore[S]) Revoke(ctx context.Context, id string, at time.Time) error {
	return st.db.Tx(ctx, "token.revoke", func(tx *sqlitedb.Tx) error {
		var one int
		err := tx.QueryRowContext(ctx, `SELECT 1 FROM api_tokens WHERE id = ?`, id).Scan(&one)
		if errors.Is(err, sql.ErrNoRows) {
			return token.ErrNotFound
		}
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `WITH RECURSIVE tree(id) AS (
				SELECT id FROM api_tokens WHERE id = ?
				UNION
				SELECT t.id FROM api_tokens t JOIN tree ON t.parent_id = tree.id
			)
			UPDATE api_tokens SET revoked_us = ? WHERE revoked_us = 0 AND id IN (SELECT id FROM tree)`, id, micros(at))
		return err
	})
}

func (st tokenStore[S]) List(ctx context.Context, f token.Filter) ([]token.Record[S], error) {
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
	query := `SELECT ` + recordColumns + ` FROM api_tokens WHERE ` + strings.Join(conds, " AND ") + ` ORDER BY created_us, id`
	var out []token.Record[S]
	err := st.db.ReadTx(ctx, "token.list", func(tx *sqlitedb.Tx) error {
		rows, err := tx.QueryContext(ctx, query, args...)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			r, err := scanToken[S](rows)
			if err != nil {
				return err
			}
			out = append(out, r)
		}
		return rows.Err()
	})
	return out, err
}
