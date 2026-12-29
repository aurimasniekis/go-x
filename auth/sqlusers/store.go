package sqlusers

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/auth/oidc"
	"github.com/aurimasniekis/go-x/auth/rbac"
	"github.com/aurimasniekis/go-x/auth/webapi"
	"github.com/aurimasniekis/go-x/sqlitedb"
	"github.com/aurimasniekis/go-x/ulid"
)

var (
	_ webapi.UserStore      = (*Store)(nil)
	_ webapi.IdentityLinker = (*Store)(nil)
	_ rbac.GrantLoader      = (*Store)(nil)
)

// Option configures [New], [Install], [Verify] and [SchemaFor].
type Option func(*config)

type config struct {
	tables Tables
	domain string
	role   rbac.Role
	// records is a pointer to keep Store comparable.
	records *[]recordFunc
}

func applyOptions(opts []Option) config {
	c := config{tables: defaultTables(), domain: rbac.Global}
	for _, o := range opts {
		if o != nil {
			o(&c)
		}
	}
	return c
}

// WithTables sets the table names; empty fields keep the defaults. [New],
// [Install] and [Verify] must be given the same names. Several WithTables
// options are merged, a later non-empty field winning.
func WithTables(t Tables) Option {
	set := func(dst *string, v string) {
		if v != "" {
			*dst = v
		}
	}
	return func(c *config) {
		set(&c.tables.Users, t.Users)
		set(&c.tables.UserRoles, t.UserRoles)
		set(&c.tables.Groups, t.Groups)
		set(&c.tables.GroupRoles, t.GroupRoles)
		set(&c.tables.GroupMembers, t.GroupMembers)
		set(&c.tables.Identities, t.Identities)
		set(&c.tables.RecoveryCodes, t.RecoveryCodes)
	}
}

// WithDomain sets the RBAC domain of the grants [Store.LoadGrants] returns.
// The default, also for an empty domain, is [rbac.Global], whose grants apply
// in every domain, including the one auth/webapi is configured with.
// [Policy].Domain must match.
func WithDomain(domain string) Option {
	return func(c *config) {
		if domain != "" {
			c.domain = domain
		}
	}
}

// WithDefaultRole sets the role [Store.CreateFederated] gives the account of a
// first SSO sign-in. The default is none: such an account can sign in but has
// no permissions. [Policy].Default must match.
//
// Never pass the administrator role: every SSO visitor who may sign up would
// become an administrator. [NewService] refuses that, but a Store used without
// a Service cannot check it.
func WithDefaultRole(role rbac.Role) Option {
	return func(c *config) { c.role = role }
}

// Store is the accounts of a service in SQLite. It implements
// [webapi.UserStore], [webapi.IdentityLinker] and [rbac.GrantLoader].
//
// A disabled account does not exist for the user lookups, so its sessions and
// tokens fail on the next request. Its password and two-factor settings cannot
// be written either. The methods change nothing when their
// context is done. Store is safe for concurrent use. Make one with [New].
//
// The writes a signed-in user asks auth/webapi for call the
// [webapi.ChangeCheck] of their context first, in their own transaction, and
// store nothing when it fails. The sessions must therefore be in the same
// database, in a store that implements session.TxStore.
//
// The methods of [webapi.UserStore] and [webapi.IdentityLinker] that
// [webapi.ChangeRecord] names call the one in their context last in their
// transaction, after the functions of [WithRecord] and only when they change
// something. When it fails, nothing is stored. With [webapi.WithStrictAudit] the
// audit log must therefore be in the same database, with a sink that implements
// audit.TxSink.
type Store struct {
	db     *sqlitedb.DB
	cfg    config
	repl   *strings.Replacer
	optErr error
}

// New returns a Store on db, whose tables [Install] creates. It does not touch
// the database: a nil db or a bad table name makes every call return an error
// wrapping [ErrInvalidOption].
func New(db *sqlitedb.DB, opts ...Option) *Store {
	s := &Store{db: db, cfg: applyOptions(opts)}
	s.repl, s.optErr = renamer(s.cfg.tables)
	if db == nil {
		s.optErr = fmt.Errorf("sqlusers: nil database: %w", ErrInvalidOption)
	}
	return s
}

// Querier is the caller's transaction, as [Service.GetTx] takes it.
// [*sqlitedb.Tx], [*sql.Tx], [*sql.Conn] and [*sql.DB] implement it; only a
// transaction gives a consistent view.
type Querier interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// renamed runs queries written with the default table names against the
// configured ones.
type renamed struct {
	q    Querier
	repl *strings.Replacer
}

func (r renamed) exec(ctx context.Context, query string, args ...any) (int64, error) {
	res, err := r.q.ExecContext(ctx, r.repl.Replace(query), args...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected() //nolint:wrapcheck // wrapped by the caller
}

func (r renamed) query(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	return r.q.QueryContext(ctx, r.repl.Replace(query), args...)
}

func (r renamed) row(ctx context.Context, query string, args ...any) *sql.Row {
	return r.q.QueryRowContext(ctx, r.repl.Replace(query), args...)
}

// scan calls fn for every row of the query.
func (r renamed) scan(ctx context.Context, fn func(*sql.Rows) error, query string, args ...any) error {
	rows, err := r.query(ctx, query, args...)
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		if err := fn(rows); err != nil {
			return err
		}
	}
	return rows.Err() //nolint:wrapcheck // wrapped by the caller
}

// strings returns the first column of the query, never nil.
func (r renamed) strings(ctx context.Context, query string, args ...any) ([]string, error) {
	out := []string{}
	err := r.scan(ctx, func(rows *sql.Rows) error {
		var s string
		err := rows.Scan(&s)
		out = append(out, s)
		return err //nolint:wrapcheck // wrapped by the caller
	}, query, args...)
	return out, err
}

// has reports whether the query returns a row.
func (r renamed) has(ctx context.Context, query string, args ...any) (bool, error) {
	var one int
	err := r.row(ctx, query, args...).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return err == nil, err //nolint:wrapcheck // wrapped by the caller
}

// writeFunc makes one write and reports what it did.
type writeFunc = func(tx *sqlitedb.Tx, q renamed) (entry, error)

// write runs fn in a write transaction named name. What fn reports it did is
// recorded (see [WithRecord]) in the same transaction.
func (s *Store) write(ctx context.Context, name string, fn writeFunc) error {
	return s.transact(ctx, name, nil, fn)
}

// apiWrite is [Store.write] for a write that auth/webapi asks for. The
// [webapi.ChangeRecord] of ctx, if any, is called last in the transaction, when
// fn reports that it did something.
func (s *Store) apiWrite(ctx context.Context, name string, fn writeFunc) error {
	record, _ := webapi.ChangeRecordFrom(ctx)
	return s.transact(ctx, name, record, fn)
}

// transact is the one place this package writes accounts and groups. record is
// nil for a write that has no audit event of auth/webapi.
func (s *Store) transact(ctx context.Context, name string, record webapi.ChangeRecord, fn writeFunc) error {
	if s.optErr != nil {
		return s.optErr
	}
	err := s.db.Tx(ctx, "sqlusers."+name, func(tx *sqlitedb.Tx) error {
		q := renamed{tx, s.repl}
		e, err := fn(tx, q)
		if err != nil {
			return err
		}
		if err := s.record(ctx, tx, q, e); err != nil {
			return err
		}
		if record == nil || e.action == "" {
			return nil
		}
		return record(ctx, tx, e.stored)
	})
	if err != nil {
		return fmt.Errorf("sqlusers: %s: %w", name, err)
	}
	return nil
}

// change is [Store.apiWrite] for a change of userID that a signed-in user can
// ask auth/webapi for. The [webapi.ChangeCheck] of ctx, if any, runs first in
// the transaction, on the account as read there; its error rolls everything
// back.
func (s *Store) change(ctx context.Context, name, userID string, fn writeFunc) error {
	check, ok := webapi.ChangeCheckFrom(ctx)
	if !ok {
		return s.apiWrite(ctx, name, fn)
	}
	return s.apiWrite(ctx, name, func(tx *sqlitedb.Tx, q renamed) (entry, error) {
		now, err := scanUser(q.row(ctx, "SELECT "+userColumns+" FROM auth_users WHERE disabled_at = 0 AND id = ?", userID))
		if err != nil && !errors.Is(err, webapi.ErrNotFound) { // a missing account is the zero User
			return entry{}, fmt.Errorf("read: %w", err)
		}
		if err := check(ctx, tx, now); err != nil {
			return entry{}, err
		}
		return fn(tx, q)
	})
}

// read runs fn in a read transaction named name.
func (s *Store) read(ctx context.Context, name string, fn func(q renamed) error) error {
	if s.optErr != nil {
		return s.optErr
	}
	err := s.db.ReadTx(ctx, "sqlusers."+name, func(tx *sqlitedb.Tx) error { return fn(renamed{tx, s.repl}) })
	if err != nil {
		return fmt.Errorf("sqlusers: %s: %w", name, err)
	}
	return nil
}

// newID returns prefix + "_" + a lowercase ULID.
func newID(prefix string) (string, error) {
	id, err := ids.NewPrefixed(prefix)
	if err != nil {
		return "", fmt.Errorf("sqlusers: new id: %w", err)
	}
	return id, nil
}

// ids is the one monotonic generator, so that IDs made in one process sort by
// creation time.
//
//nolint:gochecknoglobals // one shared monotonic generator is the point
var ids = ulid.NewGenerator()

func errUnknownUser() error { return fmt.Errorf("user: %w", webapi.ErrNotFound) }

const userColumns = `id, username, display_name, password_hash, totp_secret, totp_enabled, totp_last_step`

func scanUser(row *sql.Row) (webapi.User, error) {
	var u webapi.User
	err := row.Scan(&u.ID, &u.Username, &u.DisplayName, &u.PasswordHash, &u.TOTPSecret, &u.TOTPEnabled, &u.TOTPLastStep)
	if errors.Is(err, sql.ErrNoRows) {
		return webapi.User{}, errUnknownUser()
	}
	return u, err //nolint:wrapcheck // wrapped by the caller
}

// user returns the enabled account matching where.
func (s *Store) user(ctx context.Context, name, where string, args ...any) (webapi.User, error) {
	var u webapi.User
	err := s.read(ctx, name, func(q renamed) error {
		var err error
		u, err = scanUser(q.row(ctx, "SELECT "+userColumns+" FROM auth_users WHERE disabled_at = 0 AND "+where, args...))
		return err
	})
	if err != nil {
		return webapi.User{}, err
	}
	return u, nil
}

// UserByUsername implements [webapi.UserStore]. Usernames compare ignoring
// ASCII case. An e-mail address never matches.
func (s *Store) UserByUsername(ctx context.Context, username string) (webapi.User, error) {
	return s.user(ctx, "user_by_username", "username = ?", username)
}

// UserByID implements [webapi.UserStore].
func (s *Store) UserByID(ctx context.Context, id string) (webapi.User, error) {
	return s.user(ctx, "user_by_id", "id = ?", id)
}

// UserByIdentity implements [webapi.UserStore].
func (s *Store) UserByIdentity(ctx context.Context, issuer, subject string) (webapi.User, error) {
	return s.user(ctx, "user_by_identity",
		"id = (SELECT user_id FROM auth_user_identities WHERE issuer = ? AND subject = ?)", issuer, subject)
}

// CreateFederated implements [webapi.UserStore]. The username is derived from
// the preferred_username claim, with a suffix when taken, and the account gets
// the role of [WithDefaultRole]. The email claim is stored only when the
// provider verified it and it is a valid address, and the account's address
// then counts as verified; it never finds an existing account. A name longer
// than 200 characters is cut. It returns [webapi.ErrNotAllowed] when the identity belongs to a
// disabled account, and while no account exists, so that an SSO visitor cannot
// take the place of the first administrator.
//
// For an identity that is already linked it returns that account, writes
// nothing and calls [webapi.ReportExisting], so that racing first sign-ins
// sign up once.
func (s *Store) CreateFederated(ctx context.Context, c oidc.Claims) (webapi.User, error) {
	if c.Issuer == "" || c.Subject == "" {
		return webapi.User{}, fmt.Errorf("sqlusers: empty issuer or subject: %w", ErrInvalidOption)
	}
	var email string
	if c.EmailVerified {
		if e, err := normalizeEmail(c.Email); err == nil {
			email = e
		}
	}
	var u webapi.User
	var existed bool
	err := s.apiWrite(ctx, "create_federated", func(tx *sqlitedb.Tx, q renamed) (entry, error) {
		existed = false // the transaction can run again, and create the account then
		var id string
		err := q.row(ctx, "SELECT user_id FROM auth_user_identities WHERE issuer = ? AND subject = ?",
			c.Issuer, c.Subject).Scan(&id)
		switch {
		case err == nil:
			u, err = scanUser(q.row(ctx, "SELECT "+userColumns+" FROM auth_users WHERE disabled_at = 0 AND id = ?", id))
			if errors.Is(err, webapi.ErrNotFound) {
				return entry{}, fmt.Errorf("account is disabled: %w", webapi.ErrNotAllowed)
			}
			existed = true
			return entry{}, err // nothing was written
		case !errors.Is(err, sql.ErrNoRows):
			return entry{}, err
		}
		if found, err := q.has(ctx, "SELECT 1 FROM auth_users LIMIT 1"); err != nil {
			return entry{}, err
		} else if !found {
			return entry{}, fmt.Errorf("no account exists yet: %w", webapi.ErrNotAllowed)
		}
		username, err := freeUsername(ctx, q, c.PreferredUsername)
		if err != nil {
			return entry{}, err
		}
		if id, err = newID("usr"); err != nil {
			return entry{}, err
		}
		display := cutDisplayName(c.Name)
		if display == "" {
			display = username
		}
		now := tx.NowMillis()
		var verified int64
		if email != "" {
			verified = now
		}
		if _, err := q.exec(ctx, `INSERT INTO auth_users
			(id, username, display_name, email, email_verified_at, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?)`, id, username, display, email, verified, now, now); err != nil {
			return entry{}, err
		}
		if _, err := q.exec(ctx, "INSERT INTO auth_user_identities (issuer, subject, user_id, created_at) VALUES (?, ?, ?, ?)",
			c.Issuer, c.Subject, id, now); err != nil {
			return entry{}, err
		}
		if s.cfg.role != "" {
			if _, err := q.exec(ctx, "INSERT INTO auth_user_roles (user_id, role) VALUES (?, ?)", id, string(s.cfg.role)); err != nil {
				return entry{}, err
			}
		}
		u = webapi.User{ID: id, Username: username, DisplayName: display}
		return entry{
			action: ActionAccountCreated, userID: id, identity: &IdentityRef{Issuer: c.Issuer, Subject: c.Subject},
			stored: webapi.Stored{ID: id, Name: username},
		}, nil
	})
	if err != nil {
		return webapi.User{}, err
	}
	if existed {
		webapi.ReportExisting(ctx)
	}
	return u, nil
}

// statement returns a write of one statement. It sets *n to the number of rows
// changed and records e if that is one.
func statement(ctx context.Context, n *int64, e entry, query string, args ...any) func(*sqlitedb.Tx, renamed) (entry, error) {
	return func(_ *sqlitedb.Tx, q renamed) (entry, error) {
		var err error
		if *n, err = q.exec(ctx, query, args...); err != nil || *n != 1 {
			return entry{}, err
		}
		return e, nil
	}
}

// ReplacePasswordHash implements [webapi.UserStore]. It refuses an empty new
// hash with [ErrPasswordRequired], so an account cannot lose its password.
// Like the other sign-in writes it does not raise the account's version.
func (s *Store) ReplacePasswordHash(ctx context.Context, userID, oldHash, newHash string) (bool, error) {
	if newHash == "" {
		return false, fail(apperr.CodeInvalid, ErrPasswordRequired, "a password is required")
	}
	e := entry{action: ActionPasswordChanged, userID: userID, password: true}
	switch {
	case newHash == oldHash:
		e = entry{}
	case isRehash(oldHash, newHash):
		e = entry{action: ActionPasswordRehashed, userID: userID}
	}
	var n int64
	err := s.change(ctx, "replace_password_hash", userID, statement(ctx, &n, e,
		"UPDATE auth_users SET password_hash = ? WHERE id = ? AND password_hash = ? AND disabled_at = 0", newHash, userID, oldHash))
	return err == nil && n == 1, err
}

// BeginTOTP implements [webapi.UserStore].
func (s *Store) BeginTOTP(ctx context.Context, userID string, secret []byte) error {
	return s.change(ctx, "begin_totp", userID, func(_ *sqlitedb.Tx, q renamed) (entry, error) {
		var enabled bool
		var pending []byte
		err := q.row(ctx, "SELECT totp_enabled, totp_secret FROM auth_users WHERE id = ? AND disabled_at = 0", userID).Scan(&enabled, &pending)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return entry{}, errUnknownUser()
		case err != nil:
			return entry{}, fmt.Errorf("read: %w", err)
		case enabled:
			return entry{}, webapi.ErrTOTPEnabled
		case pending != nil && bytes.Equal(pending, secret):
			return entry{}, nil
		}
		_, err = q.exec(ctx, "UPDATE auth_users SET totp_secret = ? WHERE id = ?", secret, userID)
		return entry{action: ActionTwoFactorStarted, userID: userID}, err
	})
}

// EnableTOTP implements [webapi.UserStore].
func (s *Store) EnableTOTP(ctx context.Context, userID string, secret []byte, step int64, recovery [][]byte) (bool, error) {
	var ok bool
	err := s.change(ctx, "enable_totp", userID, func(_ *sqlitedb.Tx, q renamed) (entry, error) {
		n, err := q.exec(ctx, `UPDATE auth_users SET totp_enabled = 1, totp_last_step = ?
			WHERE id = ? AND totp_enabled = 0 AND totp_secret = ? AND disabled_at = 0`, step, userID, secret)
		ok = n == 1
		if err != nil || !ok {
			return entry{}, err
		}
		return entry{action: ActionTwoFactorEnabled, userID: userID}, replaceCodes(ctx, q, userID, recovery)
	})
	return ok && err == nil, err
}

// hasTOTP reports whether the account has anything [clearTOTP] would remove.
func hasTOTP(ctx context.Context, q renamed, userID string) (bool, error) {
	return q.has(ctx, `SELECT 1 FROM auth_users u WHERE u.id = ?1 AND (u.totp_enabled = 1 OR u.totp_secret IS NOT NULL
		OR EXISTS (SELECT 1 FROM auth_user_recovery_codes r WHERE r.user_id = ?1))`, userID)
}

// clearTOTP turns two-factor off and deletes the secret, the step and the
// recovery codes.
func clearTOTP(ctx context.Context, q renamed, userID string) error {
	if _, err := q.exec(ctx, `UPDATE auth_users SET totp_enabled = 0, totp_secret = NULL, totp_last_step = 0
		WHERE id = ?`, userID); err != nil {
		return err
	}
	_, err := q.exec(ctx, "DELETE FROM auth_user_recovery_codes WHERE user_id = ?", userID)
	return err
}

// requireUser returns [webapi.ErrNotFound] when there is no such enabled
// account.
func requireUser(ctx context.Context, q renamed, userID string) error {
	ok, err := q.has(ctx, "SELECT 1 FROM auth_users WHERE id = ? AND disabled_at = 0", userID)
	if err == nil && !ok {
		return errUnknownUser()
	}
	return err
}

// MarkEmailVerified records that the account's address is verified. Call it
// only after the person proved that the address is theirs, for example by
// following a link sent to it: it checks no administrator and trusts its
// caller. email is the address that was proved; it must be exactly the current
// one, so that a link sent to an old address cannot verify a new one. Marking
// a verified address again keeps the first time. It does not raise the
// account's version.
//
// It returns [ErrNotFound] for a missing or disabled account, [ErrInvalidEmail]
// for an empty email, and [ErrEmailChanged] when the account has another
// address or none.
func (s *Store) MarkEmailVerified(ctx context.Context, userID, email string) error {
	if email == "" {
		return fail(apperr.CodeInvalid, ErrInvalidEmail, "an e-mail address is required")
	}
	return s.write(ctx, "mark_email_verified", func(tx *sqlitedb.Tx, q renamed) (entry, error) {
		var current string
		err := q.row(ctx, "SELECT email FROM auth_users WHERE id = ? AND disabled_at = 0", userID).Scan(&current)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			return entry{}, errNoAccount()
		case err != nil:
			return entry{}, fmt.Errorf("read: %w", err)
		case current != email:
			return entry{}, fail(apperr.CodeConflict, ErrEmailChanged, "the e-mail address has changed")
		}
		n, err := q.exec(ctx, "UPDATE auth_users SET email_verified_at = ? WHERE id = ? AND email_verified_at = 0",
			tx.NowMillis(), userID)
		if err != nil || n == 0 {
			return entry{}, err
		}
		return entry{action: ActionEmailVerified, userID: userID}, nil
	})
}

// DisableTOTP implements [webapi.UserStore].
func (s *Store) DisableTOTP(ctx context.Context, userID string) error {
	return s.change(ctx, "disable_totp", userID, func(_ *sqlitedb.Tx, q renamed) (entry, error) {
		if err := requireUser(ctx, q, userID); err != nil {
			return entry{}, err
		}
		has, err := hasTOTP(ctx, q, userID)
		if err != nil || !has {
			return entry{}, err
		}
		return entry{action: ActionTwoFactorDisabled, userID: userID}, clearTOTP(ctx, q, userID)
	})
}

// AdvanceTOTPStep implements [webapi.UserStore].
func (s *Store) AdvanceTOTPStep(ctx context.Context, userID string, prev, next int64) (bool, error) {
	// Not recorded: it only remembers the last code used.
	var n int64
	err := s.write(ctx, "advance_totp_step", statement(ctx, &n, entry{},
		"UPDATE auth_users SET totp_last_step = ? WHERE id = ? AND totp_last_step = ?", next, userID, prev))
	return err == nil && n == 1, err
}

// UnusedRecoveryCodes implements [webapi.UserStore].
func (s *Store) UnusedRecoveryCodes(ctx context.Context, userID string) ([]webapi.RecoveryCode, error) {
	var out []webapi.RecoveryCode
	err := s.read(ctx, "unused_recovery_codes", func(q renamed) error {
		out = []webapi.RecoveryCode{}
		return q.scan(ctx, func(rows *sql.Rows) error {
			var c webapi.RecoveryCode
			err := rows.Scan(&c.ID, &c.Digest)
			out = append(out, c)
			return err //nolint:wrapcheck // wrapped by the caller
		}, "SELECT id, digest FROM auth_user_recovery_codes WHERE user_id = ? AND used_at = 0 ORDER BY id", userID)
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// UseRecoveryCode implements [webapi.UserStore].
func (s *Store) UseRecoveryCode(ctx context.Context, userID, codeID string, digest []byte) (bool, error) {
	var n int64
	err := s.apiWrite(ctx, "use_recovery_code", func(tx *sqlitedb.Tx, q renamed) (entry, error) {
		var err error
		n, err = q.exec(ctx, `UPDATE auth_user_recovery_codes SET used_at = ?
			WHERE id = ? AND user_id = ? AND digest = ? AND used_at = 0`, tx.NowMillis(), codeID, userID, digest)
		if err != nil || n != 1 {
			return entry{}, err
		}
		return entry{action: ActionRecoveryCodeUsed, userID: userID}, nil
	})
	return err == nil && n == 1, err
}

func replaceCodes(ctx context.Context, q renamed, userID string, digests [][]byte) error {
	if _, err := q.exec(ctx, "DELETE FROM auth_user_recovery_codes WHERE user_id = ?", userID); err != nil {
		return err
	}
	for _, d := range digests {
		id, err := newID("urc")
		if err != nil {
			return err
		}
		if _, err := q.exec(ctx, "INSERT INTO auth_user_recovery_codes (id, user_id, digest) VALUES (?, ?, ?)",
			id, userID, d); err != nil {
			return err
		}
	}
	return nil
}

// ReplaceRecoveryCodes implements [webapi.UserStore].
func (s *Store) ReplaceRecoveryCodes(ctx context.Context, userID string, digests [][]byte) error {
	return s.change(ctx, "replace_recovery_codes", userID, func(_ *sqlitedb.Tx, q renamed) (entry, error) {
		if err := requireUser(ctx, q, userID); err != nil {
			return entry{}, err
		}
		if len(digests) == 0 {
			has, err := q.has(ctx, "SELECT 1 FROM auth_user_recovery_codes WHERE user_id = ?", userID)
			if err != nil || !has {
				return entry{}, err
			}
		}
		return entry{action: ActionRecoveryCodesReplaced, userID: userID}, replaceCodes(ctx, q, userID, digests)
	})
}

// identityOwner returns the account the identity is linked to, or "".
func identityOwner(ctx context.Context, q renamed, issuer, subject string) (string, error) {
	var owner string
	err := q.row(ctx, "SELECT user_id FROM auth_user_identities WHERE issuer = ? AND subject = ?", issuer, subject).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return owner, err //nolint:wrapcheck // wrapped by the caller
}

// LinkIdentity implements [webapi.IdentityLinker].
func (s *Store) LinkIdentity(ctx context.Context, userID, issuer, subject string) error {
	if issuer == "" || subject == "" {
		return fmt.Errorf("sqlusers: empty issuer or subject: %w", ErrInvalidOption)
	}
	return s.change(ctx, "link_identity", userID, func(tx *sqlitedb.Tx, q renamed) (entry, error) {
		ok, err := q.has(ctx, "SELECT 1 FROM auth_users WHERE id = ? AND disabled_at = 0", userID)
		if err != nil {
			return entry{}, err
		}
		if !ok {
			return entry{}, errUnknownUser()
		}
		owner, err := identityOwner(ctx, q, issuer, subject)
		switch {
		case err != nil:
			return entry{}, err
		case owner == userID:
			return entry{}, nil // already linked
		case owner != "":
			return entry{}, webapi.ErrIdentityLinked
		}
		_, err = q.exec(ctx, "INSERT INTO auth_user_identities (issuer, subject, user_id, created_at) VALUES (?, ?, ?, ?)",
			issuer, subject, userID, tx.NowMillis())
		return entry{action: ActionIdentityLinked, userID: userID, identity: &IdentityRef{Issuer: issuer, Subject: subject}}, err
	})
}

// UnlinkIdentity implements [webapi.IdentityLinker]. The last identity of an
// account without a password stays ([webapi.ErrLastSignInMethod]).
func (s *Store) UnlinkIdentity(ctx context.Context, userID, issuer, subject string) error {
	return s.change(ctx, "unlink_identity", userID, func(_ *sqlitedb.Tx, q renamed) (entry, error) {
		owner, err := identityOwner(ctx, q, issuer, subject)
		if err != nil || owner == "" || owner != userID {
			return entry{}, err
		}
		last, err := q.has(ctx, `SELECT 1 FROM auth_users u WHERE u.id = ?1 AND u.password_hash = ''
			AND (SELECT COUNT(*) FROM auth_user_identities i WHERE i.user_id = ?1) < 2`, userID)
		if err != nil {
			return entry{}, err
		}
		if last {
			return entry{}, webapi.ErrLastSignInMethod
		}
		_, err = q.exec(ctx, "DELETE FROM auth_user_identities WHERE issuer = ? AND subject = ?", issuer, subject)
		return entry{action: ActionIdentityUnlinked, userID: userID, identity: &IdentityRef{Issuer: issuer, Subject: subject}}, err
	})
}

// Identities implements [webapi.IdentityLinker]. The ProviderID of the
// results is empty: auth/webapi finds the provider by issuer.
func (s *Store) Identities(ctx context.Context, userID string) ([]webapi.Identity, error) {
	var out []webapi.Identity
	err := s.read(ctx, "identities", func(q renamed) error {
		out = []webapi.Identity{}
		return q.scan(ctx, func(rows *sql.Rows) error {
			var i webapi.Identity
			var at int64
			err := rows.Scan(&i.Issuer, &i.Subject, &at)
			i.LinkedAt = sqlitedb.FromMillis(at)
			out = append(out, i)
			return err //nolint:wrapcheck // wrapped by the caller
		}, "SELECT issuer, subject, created_at FROM auth_user_identities WHERE user_id = ? ORDER BY created_at, rowid", userID)
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// LoadGrants implements [rbac.GrantLoader]: each effective role of each
// enabled account once, in the Store's domain.
func (s *Store) LoadGrants(ctx context.Context) ([]rbac.Grant, error) {
	var out []rbac.Grant
	err := s.read(ctx, "load_grants", func(q renamed) error {
		out = []rbac.Grant{}
		return q.scan(ctx, func(rows *sql.Rows) error {
			g := rbac.Grant{Domain: s.cfg.domain}
			err := rows.Scan(&g.Subject, &g.Role)
			out = append(out, g)
			return err //nolint:wrapcheck // wrapped by the caller
		}, `SELECT r.user_id, r.role FROM auth_user_roles r JOIN auth_users u ON u.id = r.user_id WHERE u.disabled_at = 0
			UNION
			SELECT m.user_id, g.role FROM auth_group_members m JOIN auth_group_roles g ON g.group_id = m.group_id
			JOIN auth_users u ON u.id = m.user_id WHERE u.disabled_at = 0
			ORDER BY 1, 2`)
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}
