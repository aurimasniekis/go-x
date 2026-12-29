package sqlusers

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/auth/password"
	"github.com/aurimasniekis/go-x/auth/rbac"
	"github.com/aurimasniekis/go-x/auth/session"
	"github.com/aurimasniekis/go-x/auth/token"
	"github.com/aurimasniekis/go-x/auth/webapi"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

// Policy says which roles a [Service] may give out. It is a plain value;
// [NewService] copies it.
type Policy struct {
	// Admin is the role of administrators. Required.
	Admin rbac.Role
	// Roles are the roles that can be assigned to accounts and groups. It
	// must contain Admin and, when set, Default.
	Roles []rbac.Role
	// Default is the direct role of accounts made by an SSO sign-up, empty
	// for none. It cannot be Admin. It must equal the Store's [WithDefaultRole].
	Default rbac.Role
	// Domain is the RBAC domain of the grants, empty for [rbac.Global]. It
	// must equal the Store's [WithDomain].
	Domain string
	// Managers are roles whose holders may use the [Service] like
	// administrators, for an application with a permission of its own for
	// managing users. Default: none, only Admin. Each must be in Roles.
	//
	// A manager who does not hold Admin cannot change an account or group that
	// holds it, nor change who holds it ([ErrNotAdmin]). Managers can change
	// each other, and give out every other role. Default cannot be one of
	// them, and such a caller cannot delete the last account.
	Managers []rbac.Role
}

// SessionRevoker ends sessions in the caller's transaction.
// [*session.Manager] with a transactional store implements it.
type SessionRevoker interface {
	RevokeUserTx(ctx context.Context, q session.TxQuerier, userID, exceptID, reason string) (int64, error)
}

// TokenRevoker revokes API tokens in the caller's transaction.
// [*token.Manager] with a transactional store implements it.
type TokenRevoker interface {
	RevokeOwnerTx(ctx context.Context, q token.Querier, ownerID string) (int64, error)
}

// Reloader re-reads the grants. [*rbac.Engine] implements it.
type Reloader interface {
	Reload(ctx context.Context) error
}

// Hasher hashes a new password. [*password.Hasher] implements it.
type Hasher interface {
	Hash(ctx context.Context, password string) (string, error)
}

// ServiceOption configures [NewService].
type ServiceOption func(*Service)

// WithSessions sets what ends sessions when an account is disabled, enabled
// again or deleted, its password changes or [Service.ResetTwoFactor] is
// called for it. Required.
func WithSessions(r SessionRevoker) ServiceOption {
	return func(s *Service) { s.sessions = r }
}

// WithTokens sets what revokes the API tokens of an account that is disabled,
// enabled again or deleted, and of one whose access is ended with
// [Change].EndAccess or [WithEndAccess]. A new password or a two-factor reset
// alone leaves them. Needed if the application issues API tokens; by default
// none are revoked.
func WithTokens(r TokenRevoker) ServiceOption {
	return func(s *Service) { s.tokens = r }
}

// WithRevoke adds a step that ends other access of an account, such as OAuth
// grants, in the transaction of the change. It runs when an account is
// disabled, enabled again or deleted, with the reason "account_disabled",
// "account_enabled" or "account_deleted", and when [Change].EndAccess or
// [WithEndAccess] ends access, with the reason "password_changed" or
// "two_factor_reset". A new password or a two-factor reset without them does
// not run it. An error rolls the whole change back. f can run more than once
// when the database is busy. It runs before the functions of [WithRecord].
// f may read an account with [Service.GetTx] and tx; it must not call anything
// else of the [Service] or the [Store].
// Needed with auth/oauth; by default there is none. Several add up.
func WithRevoke(f func(ctx context.Context, tx *sqlitedb.Tx, userID, reason string) error) ServiceOption {
	return func(s *Service) {
		if f != nil {
			s.revoke = append(s.revoke, f)
		}
	}
}

// WithRBAC sets the engine reloaded after a change that can affect effective
// roles. Required.
func WithRBAC(r Reloader) ServiceOption {
	return func(s *Service) { s.rbac = r }
}

// WithHasher sets the password hasher. Without it every call that sets a
// password fails with [ErrInvalidOption].
func WithHasher(h Hasher) ServiceOption {
	return func(s *Service) { s.hasher = h }
}

// WithCaller sets how the signed-in account is found in a context. A false
// result means a system call; true with an empty or unknown ID is a caller
// who is not an administrator or manager. The check of the request's session
// or token (see [webapi.CallerCheck]) does not depend on it: it runs whenever
// the context carries one. The default reads [webapi.PrincipalFrom] and
// treats a limited session (second factor still missing) as not an
// administrator. Routes that authenticate in another way, such as with
// auth/oauth access tokens, have no principal and need this option, or the
// Service takes them for system calls.
func WithCaller(f func(context.Context) (userID string, ok bool)) ServiceOption {
	return func(s *Service) {
		if f != nil {
			s.caller = f
		}
	}
}

func principalCaller(ctx context.Context) (string, bool) {
	p, ok := webapi.PrincipalFrom(ctx)
	if ok && p.Limited {
		return "", true
	}
	return p.UserID, ok
}

// Reasons given to the revokers.
const (
	reasonDisabled       = "account_disabled"
	reasonEnabled        = "account_enabled"
	reasonDeleted        = "account_deleted"
	reasonPassword       = "password_changed"
	reasonTwoFactorReset = "two_factor_reset"
)

// Service administers the accounts and groups of a [Store].
//
// Every write runs in one transaction and applies these rules in this order:
//
//  1. The session or API token of a request that auth/webapi authenticated
//     (see [webapi.CallerCheck]) must still work, or the result is
//     [webapi.ErrSessionEnded] with the code apperr.CodeUnauthenticated. A
//     check that cannot be made is an ordinary error. Then the functions of
//     [WithConfirm] run. Some refusals come before the transaction, and so
//     before both: [ErrNotAdmin] for [Service.Create], or for
//     [Service.Update] with a password; a password the hasher refuses; and
//     [ErrUsersExist] and a disabled account of [Service.CreateFirst]. Nothing
//     is stored then either.
//  2. A caller in the context (see [WithCaller]) must be an enabled account
//     that holds [Policy].Admin or one of [Policy].Managers effectively, read
//     from the database, or the result is [ErrNotAdmin]. An [Service.Update]
//     that sets only DisplayName or Email is left to the route guard, so that
//     a profile page is possible.
//  3. The target must exist ([ErrNotFound]) and have the given version
//     ([ErrVersion]).
//  4. With [Policy].Managers, a caller who does not hold Admin cannot change
//     an account or group that holds it, nor change who holds it
//     ([ErrNotAdmin]). A group that holds Admin, and an account that holds it
//     directly or through a group, disabled or not, cannot be named in
//     [Service.Update], [Service.Delete], [Service.ResetTwoFactor],
//     [Service.UpdateGroup], [Service.ChangeMembers] or
//     [Service.DeleteGroup]. A profile-only update of one's own account is
//     not refused. Nor can such a caller delete the last account.
//  5. A caller cannot change their own effective roles ([ErrOwnRole]).
//     Deleting or disabling oneself is not a role change.
//  6. A change that would leave no usable administrator, where there was one,
//     is refused ([ErrLastAdmin]).
//
// [Service.CreateFirst] applies only rule 1. [WithRecord] on the [Store]
// records each of these writes, last in its transaction.
//
// An error rolls back everything, revocations included. A context without a
// caller is a system call (setup, command line): rules 2, 4 and 5 do not
// apply, rules 3 and 6 do. Routes must still be guarded, because a request
// without a principal looks like a system call. Reads are always left to the
// route guard.
//
// After a change that can affect effective roles the RBAC engine is reloaded,
// without the request's cancellation. If that fails the change stays saved
// and the result is [ErrReload], together with the saved object where the
// method returns one; until a reload succeeds, the engine of this process
// keeps the old grants. Other processes need their own reload.
//
// Slices in results are never nil. A Service is safe for concurrent use. Make
// one with [NewService].
type Service struct {
	store    *Store
	policy   Policy
	sessions SessionRevoker
	tokens   TokenRevoker
	revoke   []func(ctx context.Context, tx *sqlitedb.Tx, userID, reason string) error
	confirms []func(ctx context.Context, tx *sqlitedb.Tx, w Write) error
	rbac     Reloader
	hasher   Hasher
	caller   func(context.Context) (string, bool)
}

// NewService returns a Service on s. It returns an error wrapping
// [ErrInvalidOption] when s is unusable, when p has no Admin role or does not
// list it, Default and every one of Managers in Roles, when p.Default is
// p.Admin or one of p.Managers, when p.Default or p.Domain differ from the Store's, or when
// [WithSessions] or [WithRBAC] is missing.
func NewService(s *Store, p Policy, opts ...ServiceOption) (*Service, error) {
	invalid := func(why string) (*Service, error) {
		return nil, fmt.Errorf("%w: %s", ErrInvalidOption, why)
	}
	if s == nil {
		return invalid("nil store")
	}
	if s.optErr != nil {
		return nil, s.optErr
	}
	if p.Domain == "" {
		p.Domain = rbac.Global
	}
	p.Roles = slices.Clone(p.Roles)
	p.Managers = slices.Clone(p.Managers)
	switch {
	case p.Admin == "":
		return invalid("Policy.Admin is required")
	case slices.Contains(p.Roles, ""):
		return invalid("Policy.Roles has an empty role")
	case !slices.Contains(p.Roles, p.Admin):
		return invalid("Policy.Roles must contain Policy.Admin")
	case p.Default != "" && !slices.Contains(p.Roles, p.Default):
		return invalid("Policy.Roles must contain Policy.Default")
	case slices.ContainsFunc(p.Managers, func(r rbac.Role) bool { return !slices.Contains(p.Roles, r) }):
		return invalid("Policy.Roles must contain every role of Policy.Managers")
	case p.Default == p.Admin:
		return invalid("Policy.Default cannot be Policy.Admin")
	case slices.Contains(p.Managers, p.Default):
		return invalid("Policy.Default cannot be in Policy.Managers")
	case p.Default != s.cfg.role:
		return invalid("Policy.Default differs from the Store's WithDefaultRole")
	case p.Domain != s.cfg.domain:
		return invalid("Policy.Domain differs from the Store's WithDomain")
	}
	svc := &Service{store: s, policy: p, caller: principalCaller}
	for _, o := range opts {
		if o != nil {
			o(svc)
		}
	}
	if svc.sessions == nil {
		return invalid("WithSessions is required")
	}
	if svc.rbac == nil {
		return invalid("WithRBAC is required")
	}
	return svc, nil
}

// checkCaller refuses a caller who is not an administrator or manager before
// expensive work. The checks in the write's transaction decide.
func (s *Service) checkCaller(ctx context.Context) error {
	id, called := s.caller(ctx)
	if !called {
		return nil
	}
	return s.store.read(ctx, "check_caller", func(q renamed) error {
		return (&change{ctx: ctx, s: s, q: q}).requireManager(id)
	})
}

// hash hashes a password, before any transaction.
func (s *Service) hash(ctx context.Context, pw string) (string, error) {
	if s.hasher == nil {
		return "", apperr.Wrap(apperr.CodeInternal, fmt.Errorf("%w: no WithHasher", ErrInvalidOption), "passwords are not available")
	}
	h, err := s.hasher.Hash(ctx, pw)
	switch {
	case errors.Is(err, password.ErrTooShort), errors.Is(err, password.ErrTooLong), errors.Is(err, password.ErrInvalidCharacters):
		// These messages name the limit and never the password.
		return "", apperr.Wrap(apperr.CodeInvalid, err, "%s", err.Error())
	case err != nil:
		return "", fmt.Errorf("sqlusers: hash password: %w", err)
	case h == "":
		return "", apperr.Wrap(apperr.CodeInternal, fmt.Errorf("%w: the hasher returned nothing", ErrInvalidOption), "passwords are not available")
	}
	return h, nil
}

func (s *Service) reload(ctx context.Context) error {
	if err := s.rbac.Reload(context.WithoutCancel(ctx)); err != nil {
		return apperr.Wrap(apperr.CodeInternal, fmt.Errorf("%w: %w", ErrReload, err), "saved, but permissions were not reloaded")
	}
	return nil
}

// writeOp is one Service write. Its functions can run more than once, when the
// database is busy.
type writeOp struct {
	op Op
	// id is the account or group the write was asked for, empty for one that
	// creates. accounts are the other accounts it names.
	id       string
	accounts []string
	// guarded marks a write left to the application's route guard: it skips
	// the check that the caller is an administrator or manager.
	guarded bool
	// target looks up what the write changes and checks its version.
	target func(*change) error
	// apply makes the change, revocations included.
	apply func(*change) error
	// result reads what the method returns, after the versions rose.
	result func(*change) error
}

// change is the transaction of one write.
type change struct {
	ctx context.Context //nolint:containedctx // lives for one transaction
	s   *Service
	tx  *sqlitedb.Tx
	q   renamed
	now int64
	// users and groups collect the objects whose version rises.
	users, groups map[string]bool
	// deleted is the account the write deletes.
	deleted string
	// done is what is recorded, left zero when the write changes nothing.
	done entry
}

// write is the one path of every write method except CreateFirst. The order of
// its steps decides which error a caller sees.
func (s *Service) write(ctx context.Context, op writeOp) error {
	callerID, called := s.caller(ctx)
	return s.store.write(ctx, string(op.op), func(tx *sqlitedb.Tx, q renamed) (entry, error) {
		c := s.begin(ctx, tx, q)
		err := c.run(op, callerID, called)
		return c.done, err
	})
}

// run applies the rules of [Service] around op.
func (c *change) run(op writeOp, callerID string, called bool) error {
	// 1. Credential of the request and WithConfirm.
	w := Write{Op: op.op, TargetID: op.id, ProfileOnly: op.guarded, HasCaller: called}
	if called {
		w.CallerID = callerID
	}
	if err := c.confirm(w); err != nil {
		return err
	}
	// 2. Caller.
	if called && !op.guarded {
		if err := c.requireManager(callerID); err != nil {
			return err
		}
	}
	// 3. Target and version.
	if op.target != nil {
		if err := op.target(c); err != nil {
			return err
		}
	}
	// 4. Administrators, as far as the write names them.
	admins, err := c.protect(op, callerID, called)
	if err != nil {
		return err
	}
	// Remember.
	var before []string
	if called {
		if before, err = c.effectiveRoles(callerID); err != nil {
			return err
		}
	}
	hadAdmin, err := c.hasUsableAdmin()
	if err != nil {
		return err
	}
	// Apply.
	if err := op.apply(c); err != nil {
		return err
	}
	if err := c.raiseVersions(); err != nil {
		return err
	}
	// 4. Administrators, as far as the write changed who is one.
	if err := admins.unchanged(c); err != nil {
		return err
	}
	// 5. Own roles.
	if called && c.deleted != callerID {
		after, err := c.effectiveRoles(callerID)
		if err != nil {
			return err
		}
		if !slices.Equal(before, after) {
			return fail(apperr.CodeForbidden, ErrOwnRole, "you cannot change your own roles")
		}
	}
	// 6. Last administrator.
	if hadAdmin {
		has, err := c.hasUsableAdmin()
		if err != nil {
			return err
		}
		if !has {
			return fail(apperr.CodeConflict, ErrLastAdmin, "the last administrator cannot be removed")
		}
	}
	if op.result != nil {
		return op.result(c)
	}
	return nil
}

func (s *Service) begin(ctx context.Context, tx *sqlitedb.Tx, q renamed) *change {
	return &change{ctx: ctx, s: s, tx: tx, q: q, now: tx.NowMillis(), users: map[string]bool{}, groups: map[string]bool{}}
}

// effectiveRoles returns the sorted effective roles of an account.
func (c *change) effectiveRoles(userID string) ([]string, error) {
	return c.q.strings(c.ctx, `SELECT role FROM auth_user_roles WHERE user_id = ?1
		UNION
		SELECT g.role FROM auth_group_members m JOIN auth_group_roles g ON g.group_id = m.group_id WHERE m.user_id = ?1
		ORDER BY 1`, userID)
}

// usableAdminQuery starts from the holders of the role ?1, found by the role
// indexes, so that it does not scan the accounts.
const usableAdminQuery = `SELECT EXISTS (SELECT 1 FROM auth_users u
	WHERE u.id IN (SELECT r.user_id FROM auth_user_roles r WHERE r.role = ?1
		UNION ALL
		SELECT m.user_id FROM auth_group_roles g JOIN auth_group_members m ON m.group_id = g.group_id WHERE g.role = ?1)
	  AND u.disabled_at = 0
	  AND (u.password_hash <> '' OR EXISTS (SELECT 1 FROM auth_user_identities i WHERE i.user_id = u.id)))`

func (c *change) hasUsableAdmin() (bool, error) {
	var has bool
	err := c.q.row(c.ctx, usableAdminQuery, string(c.s.policy.Admin)).Scan(&has)
	return has, err //nolint:wrapcheck // wrapped by the caller
}

func (c *change) raiseVersions() error {
	for id := range c.users {
		if _, err := c.q.exec(c.ctx, "UPDATE auth_users SET version = version + 1, updated_at = ? WHERE id = ?", c.now, id); err != nil {
			return err
		}
	}
	for id := range c.groups {
		if _, err := c.q.exec(c.ctx, "UPDATE auth_groups SET version = version + 1, updated_at = ? WHERE id = ?", c.now, id); err != nil {
			return err
		}
	}
	return nil
}

// endSessions ends every session of the account.
func (c *change) endSessions(userID, reason string) error {
	if _, err := c.s.sessions.RevokeUserTx(c.ctx, c.tx, userID, "", reason); err != nil {
		return fmt.Errorf("revoke sessions: %w", err)
	}
	return nil
}

// endAccess ends everything the account can act with. The write sets c.done
// before it calls this.
func (c *change) endAccess(userID, reason string) error {
	c.done.accessEnded = true
	if err := c.endSessions(userID, reason); err != nil {
		return err
	}
	if c.s.tokens != nil {
		n, err := c.s.tokens.RevokeOwnerTx(c.ctx, c.tx, userID)
		if err != nil {
			return fmt.Errorf("revoke tokens: %w", err)
		}
		c.done.revokedTokens = n
	}
	for _, f := range c.s.revoke {
		if err := f(c.ctx, c.tx, userID, reason); err != nil {
			return fmt.Errorf("revoke: %w", err)
		}
	}
	return nil
}

// checkVersion compares the version of the target with the one given.
func checkVersion(have, want int64) error {
	switch {
	case want <= 0:
		return fail(apperr.CodePreconditionRequired, ErrVersion, "a version is required")
	case have != want:
		return fail(apperr.CodePrecondition, ErrVersion, "it changed since you read it")
	}
	return nil
}

// version returns the version that query selects, or missing.
func (c *change) version(query, id string, missing func() error) (int64, error) {
	var v int64
	err := c.q.row(c.ctx, query, id).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, missing()
	}
	return v, err //nolint:wrapcheck // wrapped by the caller
}

// roles returns in sorted and without repeats. A role that is not assignable
// is refused unless the object already holds it directly.
func (s *Service) roles(in []rbac.Role, held []string) ([]string, error) {
	out := []string{}
	for _, r := range in {
		if r == "" || (!slices.Contains(s.policy.Roles, r) && !slices.Contains(held, string(r))) {
			return nil, fail(apperr.CodeInvalid, ErrUnknownRole, "unknown role")
		}
		out = append(out, string(r))
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}
