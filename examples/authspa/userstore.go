//nolint:wrapcheck // driver errors pass through unchanged, so sqlitedb classifiers and errors.Is keep working
package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/aurimasniekis/go-x/auth/oidc"
	"github.com/aurimasniekis/go-x/auth/rbac"
	"github.com/aurimasniekis/go-x/auth/webapi"
	"github.com/aurimasniekis/go-x/sqlitedb"
	"github.com/aurimasniekis/go-x/ulid"
)

// userSchema is the application's side of the database: accounts, SSO
// identities, recovery codes and role grants. The session, token and throttle tables belong to
// auth/sqlstore (sqlstore.Install), because they do not depend on the
// application.
const userSchema = `
CREATE TABLE IF NOT EXISTS users (
    id             TEXT PRIMARY KEY,
    username       TEXT NOT NULL UNIQUE COLLATE NOCASE,
    display_name   TEXT NOT NULL,
    password_hash  TEXT NOT NULL DEFAULT '',
    totp_secret    BLOB,
    totp_enabled   INTEGER NOT NULL DEFAULT 0 CHECK (totp_enabled IN (0, 1)),
    totp_last_step INTEGER NOT NULL DEFAULT 0,
    created_at     INTEGER NOT NULL
) STRICT;
CREATE TABLE IF NOT EXISTS identities (
    issuer     TEXT NOT NULL,
    subject    TEXT NOT NULL,
    user_id    TEXT NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    created_at INTEGER NOT NULL,
    PRIMARY KEY (issuer, subject)
) STRICT;
CREATE TABLE IF NOT EXISTS recovery_codes (
    id      INTEGER PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    digest  BLOB NOT NULL,
    used_at INTEGER NOT NULL DEFAULT 0
) STRICT;
CREATE INDEX IF NOT EXISTS recovery_codes_user ON recovery_codes (user_id);
CREATE TABLE IF NOT EXISTS grants (
    subject TEXT NOT NULL,
    role    TEXT NOT NULL,
    domain  TEXT NOT NULL,
    PRIMARY KEY (subject, role, domain)
) STRICT;`

// sqlUsers is a webapi.UserStore (and an rbac.GrantLoader) on SQLite.
// webapitest.Run checks it against the store contract.
type sqlUsers struct{ db *sqlitedb.DB }

const userColumns = `id, username, display_name, password_hash, totp_secret, totp_enabled, totp_last_step`

func newSQLUsers(ctx context.Context, db *sqlitedb.DB) (sqlUsers, error) {
	err := db.Tx(ctx, "users.schema", func(tx *sqlitedb.Tx) error {
		_, err := tx.ExecContext(ctx, userSchema)
		return err
	})
	return sqlUsers{db}, err
}

func (st sqlUsers) one(ctx context.Context, name, where string, args ...any) (webapi.User, error) {
	var u webapi.User
	err := st.db.ReadTx(ctx, name, func(tx *sqlitedb.Tx) error {
		return tx.QueryRowContext(ctx, `SELECT `+userColumns+` FROM users WHERE `+where, args...).
			Scan(&u.ID, &u.Username, &u.DisplayName, &u.PasswordHash, &u.TOTPSecret, &u.TOTPEnabled, &u.TOTPLastStep)
	})
	if errors.Is(err, sql.ErrNoRows) {
		return webapi.User{}, fmt.Errorf("%w: user", webapi.ErrNotFound)
	}
	return u, err
}

func (st sqlUsers) UserByUsername(ctx context.Context, username string) (webapi.User, error) {
	return st.one(ctx, "user.by_username", "username = ?", username)
}

func (st sqlUsers) UserByID(ctx context.Context, id string) (webapi.User, error) {
	return st.one(ctx, "user.by_id", "id = ?", id)
}

// UserByIdentity finds the account linked to an OIDC identity. It matches
// (issuer, subject), never the e-mail address.
func (st sqlUsers) UserByIdentity(ctx context.Context, issuer, subject string) (webapi.User, error) {
	return st.one(ctx, "user.by_identity", "id = (SELECT user_id FROM identities WHERE issuer = ? AND subject = ?)", issuer, subject)
}

// CreateFederated creates the account of a first SSO sign-in, links the
// identity and grants the member role in one transaction. Looking the
// identity up inside the same transaction is what keeps two racing first
// sign-ins from making two accounts: sqlitedb has one writer.
func (st sqlUsers) CreateFederated(ctx context.Context, c oidc.Claims) (webapi.User, error) {
	var id string
	err := st.db.Tx(ctx, "user.create_federated", func(tx *sqlitedb.Tx) error {
		err := tx.QueryRowContext(ctx, `SELECT user_id FROM identities WHERE issuer = ? AND subject = ?`, c.Issuer, c.Subject).Scan(&id)
		if !errors.Is(err, sql.ErrNoRows) {
			return err // nil: already linked
		}
		name := strings.ToLower(c.PreferredUsername)
		var taken int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM users WHERE username = ?`, name).Scan(&taken); err != nil {
			return err
		}
		if name == "" || taken > 0 {
			name = "sso-" + strings.ToLower(ulid.New().String())
		}
		id = ulid.New().String()
		if _, err := tx.ExecContext(ctx, `INSERT INTO users (id, username, display_name, created_at) VALUES (?, ?, ?, ?)`,
			id, name, c.Name, tx.NowMillis()); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO identities (issuer, subject, user_id, created_at) VALUES (?, ?, ?, ?)`,
			c.Issuer, c.Subject, id, tx.NowMillis()); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO grants (subject, role, domain) VALUES (?, ?, ?)`, id, "member", domain)
		return err
	})
	if err != nil {
		return webapi.User{}, err
	}
	return st.UserByID(ctx, id)
}

// create adds an account and its role in one transaction.
func (st sqlUsers) create(ctx context.Context, username, display, hash string, role rbac.Role) (string, error) {
	id := ulid.New().String()
	err := st.db.Tx(ctx, "user.create", func(tx *sqlitedb.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO users (id, username, display_name, password_hash, created_at)
			VALUES (?, ?, ?, ?, ?)`, id, username, display, hash, tx.NowMillis()); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO grants (subject, role, domain) VALUES (?, ?, ?)`, id, string(role), domain)
		return err
	})
	return id, err
}

// exec runs one conditional UPDATE and reports whether it changed a row.
// The three compare-and-swap methods below are exactly that: a single
// statement, so two racing requests cannot both win.
func (st sqlUsers) exec(ctx context.Context, name, query string, args ...any) (bool, error) {
	var ok bool
	err := st.db.Tx(ctx, name, func(tx *sqlitedb.Tx) error {
		res, err := tx.ExecContext(ctx, query, args...)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		ok = n == 1
		return err
	})
	return ok, err
}

func (st sqlUsers) ReplacePasswordHash(ctx context.Context, userID, oldHash, newHash string) (bool, error) {
	return st.exec(ctx, "user.rehash", `UPDATE users SET password_hash = ? WHERE id = ? AND password_hash = ?`,
		newHash, userID, oldHash)
}

func (st sqlUsers) AdvanceTOTPStep(ctx context.Context, userID string, prev, next int64) (bool, error) {
	return st.exec(ctx, "totp.advance", `UPDATE users SET totp_last_step = ? WHERE id = ? AND totp_last_step = ?`,
		next, userID, prev)
}

func (st sqlUsers) UseRecoveryCode(ctx context.Context, userID, codeID string, digest []byte) (bool, error) {
	id, err := strconv.ParseInt(codeID, 10, 64)
	if err != nil {
		return false, nil //nolint:nilerr // not one of our IDs: the code is simply not usable
	}
	var ok bool
	err = st.db.Tx(ctx, "recovery.use", func(tx *sqlitedb.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE recovery_codes SET used_at = ?
			WHERE id = ? AND user_id = ? AND digest = ? AND used_at = 0`, tx.NowMillis(), id, userID, digest)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		ok = n == 1
		return err
	})
	return ok, err
}

func (st sqlUsers) BeginTOTP(ctx context.Context, userID string, secret []byte) error {
	ok, err := st.exec(ctx, "totp.begin", `UPDATE users SET totp_secret = ?, totp_last_step = 0
		WHERE id = ? AND totp_enabled = 0`, secret, userID)
	if err != nil || ok {
		return err
	}
	u, err := st.UserByID(ctx, userID)
	if err != nil {
		return err
	}
	if u.TOTPEnabled {
		return webapi.ErrTOTPEnabled
	}
	return nil
}

func (st sqlUsers) EnableTOTP(ctx context.Context, userID string, secret []byte, step int64, recovery [][]byte) (bool, error) {
	var enabled bool
	err := st.db.Tx(ctx, "totp.enable", func(tx *sqlitedb.Tx) error {
		// sqlitedb reruns this function when an attempt fails with SQLITE_BUSY, so
		// start from "not enabled": a flag set by a failed attempt would stay set.
		enabled = false
		res, err := tx.ExecContext(ctx, `UPDATE users SET totp_enabled = 1, totp_last_step = ?
			WHERE id = ? AND totp_enabled = 0 AND totp_secret = ?`, step, userID, secret)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return err
		}
		enabled = true
		return replaceCodes(ctx, tx, userID, recovery)
	})
	return enabled && err == nil, err
}

func (st sqlUsers) DisableTOTP(ctx context.Context, userID string) error {
	return st.db.Tx(ctx, "totp.disable", func(tx *sqlitedb.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE users SET totp_enabled = 0, totp_secret = NULL, totp_last_step = 0
			WHERE id = ?`, userID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM recovery_codes WHERE user_id = ?`, userID)
		return err
	})
}

func (st sqlUsers) UnusedRecoveryCodes(ctx context.Context, userID string) ([]webapi.RecoveryCode, error) {
	var out []webapi.RecoveryCode
	err := st.db.ReadTx(ctx, "recovery.list", func(tx *sqlitedb.Tx) error {
		// sqlitedb reruns this function when an attempt fails with SQLITE_BUSY, so
		// start from an empty result: rows from the failed attempt would stay in it.
		out = nil
		rows, err := tx.QueryContext(ctx, `SELECT id, digest FROM recovery_codes
			WHERE user_id = ? AND used_at = 0 ORDER BY id`, userID)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var id int64
			var digest []byte
			if err := rows.Scan(&id, &digest); err != nil {
				return err
			}
			out = append(out, webapi.RecoveryCode{ID: strconv.FormatInt(id, 10), Digest: digest})
		}
		return rows.Err()
	})
	return out, err
}

func (st sqlUsers) ReplaceRecoveryCodes(ctx context.Context, userID string, digests [][]byte) error {
	return st.db.Tx(ctx, "recovery.replace", func(tx *sqlitedb.Tx) error {
		return replaceCodes(ctx, tx, userID, digests)
	})
}

// replaceCodes swaps all of a user's recovery codes inside the caller's
// transaction, so the old set is never half gone.
func replaceCodes(ctx context.Context, tx *sqlitedb.Tx, userID string, digests [][]byte) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM recovery_codes WHERE user_id = ?`, userID); err != nil {
		return err
	}
	for _, d := range digests {
		if _, err := tx.ExecContext(ctx, `INSERT INTO recovery_codes (user_id, digest) VALUES (?, ?)`, userID, d); err != nil {
			return err
		}
	}
	return nil
}

// LoadGrants implements rbac.GrantLoader: the engine reads every grant at
// start and on each Reload.
func (st sqlUsers) LoadGrants(ctx context.Context) ([]rbac.Grant, error) {
	var out []rbac.Grant
	err := st.db.ReadTx(ctx, "grants.load", func(tx *sqlitedb.Tx) error {
		// sqlitedb reruns this function when an attempt fails with SQLITE_BUSY, so
		// start from an empty result: rows from the failed attempt would stay in it.
		out = nil
		rows, err := tx.QueryContext(ctx, `SELECT subject, role, domain FROM grants`)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var g rbac.Grant
			var role string
			if err := rows.Scan(&g.Subject, &role, &g.Domain); err != nil {
				return err
			}
			g.Role = rbac.Role(role)
			out = append(out, g)
		}
		return rows.Err()
	})
	return out, err
}
