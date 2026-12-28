//nolint:wrapcheck // driver errors pass through unchanged, so sqlitedb classifiers and errors.Is keep working
package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/aurimasniekis/go-x/auth/rbac"
	"github.com/aurimasniekis/go-x/sqlitedb"
	"github.com/aurimasniekis/go-x/ulid"
)

// Domain is the single RBAC domain of this app. A multi-tenant app would use
// one domain per tenant.
const domain = "app"

// Roles of the app; see policy in rbac.go.
const (
	roleMember rbac.Role = "member"
	roleAdmin  rbac.Role = "admin"
)

// User is an account as the handlers see it.
type User struct {
	ID           string
	Username     string
	PasswordHash string // empty for SSO-only accounts
	TOTPSecret   []byte // set while enrolling and after
	TOTPEnabled  bool
	TOTPLastStep int64
	Role         rbac.Role // filled by listUsers only
}

var (
	errUsernameTaken = errors.New("username taken")
	errNotFound      = errors.New("not found")
	usernameRE       = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{2,31}$`)
)

// userStore keeps accounts, identities, recovery codes and grants.
type userStore struct{ db *sqlitedb.DB }

const userColumns = `id, username, password_hash, totp_secret, totp_enabled, totp_last_step`

type rowScanner interface{ Scan(dest ...any) error }

// requireRow turns "no row changed" into the given sentinel.
func requireRow(res sql.Result, err error, missing error) error {
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return missing
	}
	return nil
}

func scanUser(row rowScanner) (User, error) {
	var u User
	err := row.Scan(&u.ID, &u.Username, &u.PasswordHash, &u.TOTPSecret, &u.TOTPEnabled, &u.TOTPLastStep)
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, errNotFound
	}
	return u, err
}

func (st userStore) one(ctx context.Context, name, where string, args ...any) (User, error) {
	var u User
	err := st.db.ReadTx(ctx, name, func(tx *sqlitedb.Tx) error {
		var err error
		u, err = scanUser(tx.QueryRowContext(ctx, `SELECT `+userColumns+` FROM users WHERE `+where, args...))
		return err
	})
	return u, err
}

func (st userStore) byID(ctx context.Context, id string) (User, error) {
	return st.one(ctx, "user.by_id", "id = ?", id)
}

func (st userStore) byUsername(ctx context.Context, name string) (User, error) {
	return st.one(ctx, "user.by_username", "username = ?", name)
}

func (st userStore) byIdentity(ctx context.Context, issuer, subject string) (User, error) {
	return st.one(ctx, "user.by_identity", "id = (SELECT user_id FROM identities WHERE issuer = ? AND subject = ?)", issuer, subject)
}

// insert adds the user and its first grant inside tx. The first account ever
// created becomes the admin; everyone after is a member.
func insert(ctx context.Context, tx *sqlitedb.Tx, username, hash string) (User, error) {
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM users`).Scan(&n); err != nil {
		return User{}, err
	}
	role := roleMember
	if n == 0 {
		role = roleAdmin
	}
	u := User{ID: strings.ToLower(ulid.New().String()), Username: username, PasswordHash: hash, Role: role}
	if _, err := tx.ExecContext(ctx, `INSERT INTO users (id, username, password_hash, created_at) VALUES (?, ?, ?, ?)`,
		u.ID, u.Username, u.PasswordHash, tx.NowMillis()); err != nil {
		if sqlitedb.IsConstraint(err) {
			return User{}, errUsernameTaken
		}
		return User{}, err
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO grants (subject, role, domain) VALUES (?, ?, ?)`, u.ID, string(role), domain)
	return u, err
}

// createUser registers a password account.
func (st userStore) createUser(ctx context.Context, username, hash string) (User, error) {
	var u User
	err := st.db.Tx(ctx, "user.create", func(tx *sqlitedb.Tx) (err error) {
		u, err = insert(ctx, tx, username, hash)
		return err
	})
	return u, err
}

// createFederated registers an account for a first SSO sign-in and links the
// (issuer, subject) identity to it. A taken username gets a short suffix.
func (st userStore) createFederated(ctx context.Context, issuer, subject, hint string) (User, error) {
	base := sanitizeUsername(hint)
	var u User
	for i := range 5 {
		name := base
		if i > 0 {
			name = fmt.Sprintf("%s-%s", base, strings.ToLower(ulid.New().String()[20:24]))
		}
		err := st.db.Tx(ctx, "user.create_federated", func(tx *sqlitedb.Tx) (err error) {
			if u, err = insert(ctx, tx, name, ""); err != nil {
				return err
			}
			_, err = tx.ExecContext(ctx, `INSERT INTO identities (issuer, subject, user_id, created_at) VALUES (?, ?, ?, ?)`,
				issuer, subject, u.ID, tx.NowMillis())
			return err
		})
		if !errors.Is(err, errUsernameTaken) {
			return u, err
		}
	}
	return User{}, errUsernameTaken
}

// sanitizeUsername turns a provider-supplied name into a valid username.
func sanitizeUsername(s string) string {
	s = strings.ToLower(s)
	if i := strings.IndexByte(s, '@'); i > 0 {
		s = s[:i]
	}
	var b strings.Builder
	for _, r := range s {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '_' || r == '.' || r == '-' {
			b.WriteRune(r)
		}
	}
	out := b.String()
	if len(out) > 24 {
		out = out[:24]
	}
	if !usernameRE.MatchString(out) {
		return "user-" + strings.ToLower(ulid.New().String()[18:24])
	}
	return out
}

// replacePasswordHash is the compare-and-swap rehash of auth/password's guide.
func (st userStore) replacePasswordHash(ctx context.Context, id, old, fresh string) error {
	return st.db.Tx(ctx, "user.rehash", func(tx *sqlitedb.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE users SET password_hash = ? WHERE id = ? AND password_hash = ?`, fresh, id, old)
		return err
	})
}

// beginTOTP stores a fresh, not yet enabled secret. It does nothing once TOTP is on.
func (st userStore) beginTOTP(ctx context.Context, id string, secret []byte) error {
	return st.db.Tx(ctx, "totp.begin", func(tx *sqlitedb.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE users SET totp_secret = ?, totp_last_step = 0 WHERE id = ? AND totp_enabled = 0`, secret, id)
		return err
	})
}

// enableTOTP switches the second factor on, remembering the step of the first
// code, and replaces the user's recovery codes with the given digests.
func (st userStore) enableTOTP(ctx context.Context, id string, step int64, digests [][]byte) error {
	return st.db.Tx(ctx, "totp.enable", func(tx *sqlitedb.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE users SET totp_enabled = 1, totp_last_step = ?
			WHERE id = ? AND totp_enabled = 0 AND totp_secret IS NOT NULL`, step, id)
		if err := requireRow(res, err, errNotFound); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM recovery_codes WHERE user_id = ?`, id); err != nil {
			return err
		}
		for _, d := range digests {
			if _, err := tx.ExecContext(ctx, `INSERT INTO recovery_codes (user_id, digest) VALUES (?, ?)`, id, d); err != nil {
				return err
			}
		}
		return nil
	})
}

// disableTOTP removes the second factor and its recovery codes.
func (st userStore) disableTOTP(ctx context.Context, id string) error {
	return st.db.Tx(ctx, "totp.disable", func(tx *sqlitedb.Tx) error {
		if _, err := tx.ExecContext(ctx, `UPDATE users SET totp_enabled = 0, totp_secret = NULL, totp_last_step = 0 WHERE id = ?`, id); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM recovery_codes WHERE user_id = ?`, id)
		return err
	})
}

// advanceTOTP records a redeemed step. It reports false when another request
// already moved the step to or past it, which makes a code single-use even
// when two requests race.
func (st userStore) advanceTOTP(ctx context.Context, id string, old, step int64) (bool, error) {
	ok := false
	err := st.db.Tx(ctx, "totp.advance", func(tx *sqlitedb.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE users SET totp_last_step = ? WHERE id = ? AND totp_last_step = ?`, step, id, old)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		ok = n == 1
		return err
	})
	return ok, err
}

// recoveryCode is one stored digest and whether it is still usable.
type recoveryCode struct {
	ID     int64
	Digest []byte
}

func (st userStore) unusedRecovery(ctx context.Context, id string) ([]recoveryCode, error) {
	var out []recoveryCode
	err := st.db.ReadTx(ctx, "recovery.list", func(tx *sqlitedb.Tx) error {
		// sqlitedb reruns this function when an attempt fails with SQLITE_BUSY, so
		// start from an empty result: rows from the failed attempt would stay in it.
		out = nil
		rows, err := tx.QueryContext(ctx, `SELECT id, digest FROM recovery_codes WHERE user_id = ? AND used_at = 0 ORDER BY id`, id)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var c recoveryCode
			if err := rows.Scan(&c.ID, &c.Digest); err != nil {
				return err
			}
			out = append(out, c)
		}
		return rows.Err()
	})
	return out, err
}

// useRecovery marks a code used; false means someone else used it first.
func (st userStore) useRecovery(ctx context.Context, codeID int64) (bool, error) {
	ok := false
	err := st.db.Tx(ctx, "recovery.use", func(tx *sqlitedb.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE recovery_codes SET used_at = ? WHERE id = ? AND used_at = 0`, tx.NowMillis(), codeID)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		ok = n == 1
		return err
	})
	return ok, err
}

// listUsers returns every account with its role, for the admin page.
func (st userStore) listUsers(ctx context.Context) ([]User, error) {
	var out []User
	err := st.db.ReadTx(ctx, "user.list", func(tx *sqlitedb.Tx) error {
		// sqlitedb reruns this function when an attempt fails with SQLITE_BUSY, so
		// start from an empty result: rows from the failed attempt would stay in it.
		out = nil
		rows, err := tx.QueryContext(ctx, `SELECT u.id, u.username, u.totp_enabled, coalesce(g.role, '')
			FROM users u LEFT JOIN grants g ON g.subject = u.id AND g.domain = ? ORDER BY u.created_at, u.id`, domain)
		if err != nil {
			return err
		}
		defer func() { _ = rows.Close() }()
		for rows.Next() {
			var u User
			var role string
			if err := rows.Scan(&u.ID, &u.Username, &u.TOTPEnabled, &role); err != nil {
				return err
			}
			u.Role = rbac.Role(role)
			out = append(out, u)
		}
		return rows.Err()
	})
	return out, err
}

// setRole replaces the user's role in the app domain. Callers reload the
// RBAC engine afterwards.
func (st userStore) setRole(ctx context.Context, id string, role rbac.Role) error {
	return st.db.Tx(ctx, "user.set_role", func(tx *sqlitedb.Tx) error {
		var one int
		if err := tx.QueryRowContext(ctx, `SELECT 1 FROM users WHERE id = ?`, id).Scan(&one); errors.Is(err, sql.ErrNoRows) {
			return errNotFound
		} else if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM grants WHERE subject = ? AND domain = ?`, id, domain); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO grants (subject, role, domain) VALUES (?, ?, ?)`, id, string(role), domain)
		return err
	})
}

// LoadGrants implements rbac.GrantLoader: the engine reads every grant here
// at startup and on each Reload.
func (st userStore) LoadGrants(ctx context.Context) ([]rbac.Grant, error) {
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
