package sqlusers

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/auth/rbac"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

// Account is an account as an administrator sees it.
type Account struct {
	ID          string `json:"id"`
	Username    string `json:"username"`
	DisplayName string `json:"display_name"`
	// Email is empty when there is none. It is not unique. Whether it is
	// verified is in EmailVerifiedAt.
	Email string `json:"email"`
	// EmailVerifiedAt is when the address was verified, the zero time when it
	// is not. Every change of the address resets it. See
	// [Store.MarkEmailVerified]. JSON leaves it out while the address is not
	// verified.
	EmailVerifiedAt time.Time `json:"email_verified_at,omitzero"`
	// Roles are the direct roles, sorted.
	Roles []rbac.Role `json:"roles"`
	// Groups are the groups the account is in, sorted by name.
	Groups []GroupRef `json:"groups"`
	// EffectiveRoles are the direct roles and the roles of the groups, sorted
	// and without repeats. It is read only. Version does not cover the roles
	// that come from groups: do not use it as an HTTP cache validator for
	// this field.
	EffectiveRoles []rbac.Role `json:"effective_roles"`
	Disabled       bool        `json:"disabled"`
	HasPassword    bool        `json:"has_password"`
	TwoFactor      bool        `json:"two_factor"`
	// Version rises when an administrator's change alters the account or its
	// memberships. Sign-ins and the user's own changes through [Store] leave
	// it.
	Version   int64     `json:"version"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// GroupRef names a group an account is in and shows which roles it gives.
type GroupRef struct {
	ID    string      `json:"id"`
	Name  string      `json:"name"`
	Roles []rbac.Role `json:"roles"`
}

// NewAccount describes the account [Service.Create] and [Service.CreateFirst]
// make.
type NewAccount struct {
	Username string
	// DisplayName is at most 200 characters, trimmed.
	DisplayName string
	// Email is empty for none. A new address starts unverified.
	Email string
	// Password is empty for an account that signs in through SSO only.
	Password string
	// Roles are the direct roles.
	Roles []rbac.Role
	// Groups are group IDs.
	Groups []string
	// Disabled stores the account disabled from the start, so there is no
	// moment in which it can sign in. Enable it later with [Service.Update].
	// Creating it this way ends no access: it is recorded as
	// [ActionAccountCreated] only. [Service.CreateFirst] refuses it.
	Disabled bool
}

// Change is what [Service.Update] changes. A nil field keeps the value.
type Change struct {
	Username    *string
	DisplayName *string
	// Email "" removes the address. A change resets
	// [Account.EmailVerifiedAt].
	Email *string
	// Password cannot be empty: a password is never removed.
	Password *string
	// EndAccess, with Password, also revokes the API tokens (see
	// [WithTokens]) and runs the [WithRevoke] functions, in the same
	// transaction. Without it a new password ends the sessions only. Use it
	// when the account may be in someone else's hands. It is refused with
	// [ErrPasswordRequired] when Password is nil; [Service.ResetTwoFactor]
	// takes [WithEndAccess] instead.
	EndAccess bool
	// Roles replaces the direct roles.
	Roles *[]rbac.Role
	// Groups replaces the memberships. Only the account's version is checked.
	Groups   *[]string
	Disabled *bool
}

// guarded reports whether c changes the profile fields only.
func (c Change) guarded() bool {
	return (c.DisplayName != nil || c.Email != nil) && c.Username == nil && c.Password == nil &&
		c.Roles == nil && c.Groups == nil && c.Disabled == nil && !c.EndAccess
}

// Filter selects a page of [Service.List].
type Filter struct {
	// After is the last username of the previous page.
	After string
	// Limit is the page size: 100 when zero or less, at most 1000.
	Limit int
	// GroupID, when set, lists the members of the group.
	GroupID string
}

const (
	defaultLimit = 100
	maxLimit     = 1000
)

// userRow is the stored account.
type userRow struct {
	id, username, display, email, hash string
	verifiedAt, disabledAt, version    int64
	totp                               bool
	created, updated                   int64
}

const accountColumns = `id, username, display_name, email, email_verified_at, password_hash, disabled_at, version, totp_enabled, created_at, updated_at`

func (u *userRow) scan(row interface{ Scan(...any) error }) error {
	return row.Scan(&u.id, &u.username, &u.display, &u.email, &u.verifiedAt, &u.hash,
		&u.disabledAt, &u.version, &u.totp, &u.created, &u.updated)
}

func userByID(ctx context.Context, q renamed, id string) (userRow, error) {
	var u userRow
	err := u.scan(q.row(ctx, "SELECT "+accountColumns+" FROM auth_users WHERE id = ?", id))
	if errors.Is(err, sql.ErrNoRows) {
		return u, errNoAccount()
	}
	return u, err
}

// accounts adds roles and groups to the rows with two queries, however many
// rows there are.
func accounts(ctx context.Context, q renamed, rows []userRow) ([]Account, error) {
	out := make([]Account, len(rows))
	index := make(map[string]*Account, len(rows))
	ids := make([]any, len(rows))
	for i := range rows {
		u := &rows[i]
		out[i] = Account{
			ID: u.id, Username: u.username, DisplayName: u.display, Email: u.email,
			Roles: []rbac.Role{}, Groups: []GroupRef{}, EffectiveRoles: []rbac.Role{},
			Disabled: u.disabledAt != 0, HasPassword: u.hash != "", TwoFactor: u.totp,
			Version: u.version, CreatedAt: sqlitedb.FromMillis(u.created), UpdatedAt: sqlitedb.FromMillis(u.updated),
		}
		if u.verifiedAt != 0 {
			out[i].EmailVerifiedAt = sqlitedb.FromMillis(u.verifiedAt)
		}
		index[u.id] = &out[i]
		ids[i] = u.id
	}
	if len(rows) == 0 {
		return out, nil
	}
	in := "(?" + strings.Repeat(", ?", len(rows)-1) + ")"
	err := q.scan(ctx, func(r *sql.Rows) error {
		var id string
		var role rbac.Role
		if err := r.Scan(&id, &role); err != nil {
			return err //nolint:wrapcheck // wrapped by the caller
		}
		a := index[id]
		a.Roles = append(a.Roles, role)
		a.EffectiveRoles = append(a.EffectiveRoles, role)
		return nil
	}, "SELECT user_id, role FROM auth_user_roles WHERE user_id IN "+in+" ORDER BY user_id, role", ids...)
	if err != nil {
		return nil, err
	}
	err = q.scan(ctx, func(r *sql.Rows) error {
		var id string
		var g GroupRef
		var role sql.NullString
		if err := r.Scan(&id, &g.ID, &g.Name, &role); err != nil {
			return err //nolint:wrapcheck // wrapped by the caller
		}
		a := index[id]
		if n := len(a.Groups); n == 0 || a.Groups[n-1].ID != g.ID {
			g.Roles = []rbac.Role{}
			a.Groups = append(a.Groups, g)
		}
		if role.Valid {
			last := &a.Groups[len(a.Groups)-1]
			last.Roles = append(last.Roles, rbac.Role(role.String))
			a.EffectiveRoles = append(a.EffectiveRoles, rbac.Role(role.String))
		}
		return nil
	}, `SELECT m.user_id, g.id, g.name, r.role FROM auth_group_members m
		JOIN auth_groups g ON g.id = m.group_id
		LEFT JOIN auth_group_roles r ON r.group_id = g.id
		WHERE m.user_id IN `+in+` ORDER BY m.user_id, g.name, g.id, r.role`, ids...)
	if err != nil {
		return nil, err
	}
	for i := range out {
		slices.Sort(out[i].EffectiveRoles)
		out[i].EffectiveRoles = slices.Compact(out[i].EffectiveRoles)
	}
	return out, nil
}

func account(ctx context.Context, q renamed, id string) (Account, error) {
	u, err := userByID(ctx, q, id)
	if err != nil {
		return Account{}, err
	}
	list, err := accounts(ctx, q, []userRow{u})
	if err != nil {
		return Account{}, err
	}
	return list[0], nil
}

func (c *change) usernameFree(username, exceptID string) error {
	taken, err := c.q.has(c.ctx, "SELECT 1 FROM auth_users WHERE username = ? AND id <> ?", username, exceptID)
	if err == nil && taken {
		return fail(apperr.CodeAlreadyExists, ErrUsernameTaken, "that username is taken")
	}
	return err
}

// groupIDs returns in sorted without repeats, after checking that each group
// exists.
func (c *change) groupIDs(in []string) ([]string, error) {
	out := append([]string{}, in...)
	slices.Sort(out)
	out = slices.Compact(out)
	for _, id := range out {
		ok, err := c.q.has(c.ctx, "SELECT 1 FROM auth_groups WHERE id = ?", id)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, errNoGroup()
		}
	}
	return out, nil
}

func (c *change) setUserRoles(userID string, roles []string) error {
	if _, err := c.q.exec(c.ctx, "DELETE FROM auth_user_roles WHERE user_id = ?", userID); err != nil {
		return err
	}
	for _, r := range roles {
		if _, err := c.q.exec(c.ctx, "INSERT INTO auth_user_roles (user_id, role) VALUES (?, ?)", userID, r); err != nil {
			return err
		}
	}
	return nil
}

func (c *change) addMember(groupID, userID string) (bool, error) {
	n, err := c.q.exec(c.ctx, "INSERT OR IGNORE INTO auth_group_members (group_id, user_id, created_at) VALUES (?, ?, ?)",
		groupID, userID, c.now)
	return n == 1, err
}

func (c *change) removeMember(groupID, userID string) (bool, error) {
	n, err := c.q.exec(c.ctx, "DELETE FROM auth_group_members WHERE group_id = ? AND user_id = ?", groupID, userID)
	return n == 1, err
}

// insert stores a new account and returns its ID.
func (c *change) insert(in NewAccount, hash string) (string, error) {
	username, err := normalizeUsername(in.Username)
	if err != nil {
		return "", err
	}
	email, err := normalizeEmail(in.Email)
	if err != nil {
		return "", err
	}
	display, err := normalizeDisplayName(in.DisplayName)
	if err != nil {
		return "", err
	}
	roles, err := c.s.roles(in.Roles, nil)
	if err != nil {
		return "", err
	}
	groups, err := c.groupIDs(in.Groups)
	if err != nil {
		return "", err
	}
	if err := c.usernameFree(username, ""); err != nil {
		return "", err
	}
	id, err := newID("usr")
	if err != nil {
		return "", err
	}
	var disabledAt int64
	if in.Disabled {
		disabledAt = c.now
	}
	if _, err := c.q.exec(c.ctx, `INSERT INTO auth_users (id, username, display_name, email, password_hash, disabled_at, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, id, username, display, email, hash, disabledAt, c.now, c.now); err != nil {
		return "", err
	}
	if err := c.setUserRoles(id, roles); err != nil {
		return "", err
	}
	for _, g := range groups {
		if _, err := c.addMember(g, id); err != nil {
			return "", err
		}
		c.groups[g] = true
	}
	return id, nil
}

// Create makes an account with exactly the listed roles and groups. An
// account without roles can sign in but has no permissions. With
// [NewAccount].Disabled it cannot sign in and its roles grant nothing until it
// is enabled.
//
// It returns [ErrNotAdmin], [ErrInvalidUsername], [ErrInvalidDisplayName],
// [ErrInvalidEmail], [ErrUnknownRole], [ErrNotFound] for an unknown group, [ErrUsernameTaken],
// the password errors of the [Hasher], or [ErrReload] with the saved account.
func (s *Service) Create(ctx context.Context, in NewAccount) (Account, error) {
	var hash string
	if in.Password != "" {
		// Spare the hash for a caller who will be refused.
		if err := s.checkCaller(ctx); err != nil {
			return Account{}, err
		}
		var err error
		if hash, err = s.hash(ctx, in.Password); err != nil {
			return Account{}, err
		}
	}
	var id string
	var out Account
	err := s.write(ctx, writeOp{
		op: OpCreate,
		apply: func(c *change) (err error) {
			if id, err = c.insert(in, hash); err != nil {
				return err
			}
			c.done = entry{action: ActionAccountCreated, userID: id, password: hash != ""}
			return nil
		},
		result: func(c *change) (err error) {
			out, err = account(c.ctx, c.q, id)
			return err
		},
	})
	if err != nil {
		return Account{}, err
	}
	return out, s.reload(ctx)
}

// CreateFirst makes the first account, an administrator: [Policy].Admin is
// added to in.Roles and a password is required. It works only while no
// account exists ([ErrUsersExist]) and asks no role of the caller, so
// guard the route that leads here, for example with auth/webapi's setup. A
// session or token check in ctx and [WithConfirm] apply to it as to every
// write.
//
// [NewAccount].Disabled is refused with [ErrInvalidOption] and the code
// apperr.CodeInvalid: a disabled first administrator would lock everybody
// out.
func (s *Service) CreateFirst(ctx context.Context, in NewAccount) (Account, error) {
	if in.Password == "" {
		return Account{}, fail(apperr.CodeInvalid, ErrPasswordRequired, "a password is required")
	}
	if in.Disabled {
		return Account{}, fail(apperr.CodeInvalid, ErrInvalidOption, "the first account cannot be disabled")
	}
	// Spare the hash once setup is done. The check in the transaction decides.
	if has, err := s.HasUsers(ctx); err != nil {
		return Account{}, err
	} else if has {
		return Account{}, errUsersExist()
	}
	hash, err := s.hash(ctx, in.Password)
	if err != nil {
		return Account{}, err
	}
	in.Roles = append(slices.Clone(in.Roles), s.policy.Admin)
	var out Account
	err = s.store.write(ctx, string(OpCreateFirst), func(tx *sqlitedb.Tx, q renamed) (entry, error) {
		c := s.begin(ctx, tx, q)
		w := Write{Op: OpCreateFirst}
		if callerID, called := s.caller(ctx); called {
			w.HasCaller, w.CallerID = true, callerID
		}
		if err := c.confirm(w); err != nil {
			return entry{}, err
		}
		exists, err := q.has(ctx, "SELECT 1 FROM auth_users LIMIT 1")
		if err != nil {
			return entry{}, err
		}
		if exists {
			return entry{}, errUsersExist()
		}
		id, err := c.insert(in, hash)
		if err != nil {
			return entry{}, err
		}
		if err := c.raiseVersions(); err != nil {
			return entry{}, err
		}
		out, err = account(ctx, q, id)
		return entry{action: ActionAccountCreated, userID: id, password: true}, err
	})
	if err != nil {
		return Account{}, err
	}
	return out, s.reload(ctx)
}

// HasUsers reports whether any account exists, disabled ones included.
func (s *Service) HasUsers(ctx context.Context) (bool, error) {
	var has bool
	err := s.store.read(ctx, "has_users", func(q renamed) (err error) {
		has, err = q.has(ctx, "SELECT 1 FROM auth_users LIMIT 1")
		return err
	})
	return has && err == nil, err
}

// Get returns the account, disabled or not, or [ErrNotFound].
func (s *Service) Get(ctx context.Context, id string) (Account, error) {
	var out Account
	err := s.store.read(ctx, "get", func(q renamed) (err error) {
		out, err = account(ctx, q, id)
		return err
	})
	if err != nil {
		return Account{}, err
	}
	return out, nil
}

// GetTx is [Service.Get] in the caller's transaction q: it sees the writes of
// that transaction that are not committed yet, and it never begins, commits
// or rolls back one. q is used for the duration of the call only, and must
// reach the database of the [Store].
//
// The roles of a disabled account are returned too, in Roles and
// EffectiveRoles, although they grant nothing: a permission check must look
// at [Account].Disabled.
//
// It may be called with tx from the functions of [WithRecord], [WithConfirm]
// and [WithRevoke]. Like Get it asks nothing of the caller. It returns
// [ErrNotFound], or a wrapped error of q.
func (s *Service) GetTx(ctx context.Context, q Querier, id string) (Account, error) {
	out, err := account(ctx, renamed{q, s.store.repl}, id)
	if err != nil {
		return Account{}, fmt.Errorf("sqlusers: get: %w", err)
	}
	return out, nil
}

// List returns a page of accounts ordered by username. It returns
// [ErrNotFound] for an unknown Filter.GroupID.
func (s *Service) List(ctx context.Context, f Filter) ([]Account, error) {
	limit := f.Limit
	if limit <= 0 {
		limit = defaultLimit
	}
	limit = min(limit, maxLimit)
	query := "SELECT " + accountColumns + " FROM auth_users WHERE username > ?"
	args := []any{f.After}
	if f.GroupID != "" {
		query += " AND id IN (SELECT user_id FROM auth_group_members WHERE group_id = ?)"
		args = append(args, f.GroupID)
	}
	query += " ORDER BY username LIMIT ?"
	args = append(args, limit)
	var out []Account
	err := s.store.read(ctx, "list", func(q renamed) error {
		if f.GroupID != "" {
			ok, err := q.has(ctx, "SELECT 1 FROM auth_groups WHERE id = ?", f.GroupID)
			if err != nil {
				return err
			}
			if !ok {
				return errNoGroup()
			}
		}
		var rows []userRow
		err := q.scan(ctx, func(r *sql.Rows) error {
			var u userRow
			err := u.scan(r)
			rows = append(rows, u)
			return err
		}, query, args...)
		if err != nil {
			return err
		}
		out, err = accounts(ctx, q, rows)
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// Update changes the account that has the version ifVersion. A call that
// changes nothing checks the version and leaves it.
//
// Disabling an account ends its sessions, revokes its tokens and runs
// [WithRevoke]. Enabling it does all of that again, so that nothing created by
// a request that was in flight during the disable comes back. A new password
// ends its sessions; with [Change].EndAccess it also revokes the tokens and
// runs [WithRevoke], with the reason "password_changed". In an update that
// disables or enables too, the reason is the one of that.
//
// A username, display name or address equal to the stored one is kept as it
// is, even when it would not be accepted as a new value.
//
// It returns [ErrNotAdmin], [ErrNotFound] for the account or a group in in,
// [ErrVersion], [ErrInvalidUsername], [ErrInvalidDisplayName],
// [ErrInvalidEmail], [ErrUnknownRole],
// [ErrPasswordRequired] (an empty password, or [Change].EndAccess without a
// password), [ErrUsernameTaken], [ErrOwnRole], [ErrLastAdmin], the password
// errors of the [Hasher], or [ErrReload] with the saved account.
func (s *Service) Update(ctx context.Context, id string, in Change, ifVersion int64) (Account, error) {
	var hash string
	if in.Password != nil && *in.Password != "" {
		if err := s.checkCaller(ctx); err != nil {
			return Account{}, err
		}
		var err error
		if hash, err = s.hash(ctx, *in.Password); err != nil {
			return Account{}, err
		}
	}
	var u userRow
	var out Account
	err := s.write(ctx, writeOp{
		op:      OpUpdate,
		id:      id,
		guarded: in.guarded(),
		target: func(c *change) (err error) {
			if u, err = userByID(c.ctx, c.q, id); err != nil {
				return err
			}
			return checkVersion(u.version, ifVersion)
		},
		apply: func(c *change) error { return c.update(u, in, hash) },
		result: func(c *change) (err error) {
			out, err = account(c.ctx, c.q, id)
			return err
		},
	})
	if err != nil {
		return Account{}, err
	}
	if in.Roles != nil || in.Groups != nil || in.Disabled != nil {
		return out, s.reload(ctx)
	}
	return out, nil
}

// update applies in to the account u.
func (c *change) update(u userRow, in Change, hash string) error {
	// Ignoring the flag would leave access that the caller believes is gone.
	if in.EndAccess && in.Password == nil {
		return fail(apperr.CodeInvalid, ErrPasswordRequired, "ending access needs a new password")
	}
	next := u
	if in.Username != nil && !unchanged(*in.Username, u.username) {
		name, err := normalizeUsername(*in.Username)
		if err != nil {
			return err
		}
		if name != u.username {
			if err := c.usernameFree(name, u.id); err != nil {
				return err
			}
			next.username = name
		}
	}
	if in.DisplayName != nil && !unchanged(*in.DisplayName, u.display) {
		display, err := normalizeDisplayName(*in.DisplayName)
		if err != nil {
			return err
		}
		next.display = display
	}
	if in.Email != nil && !unchanged(*in.Email, u.email) {
		email, err := normalizeEmail(*in.Email)
		if err != nil {
			return err
		}
		next.email = email
		if email != u.email {
			next.verifiedAt = 0
		}
	}
	if in.Password != nil {
		if *in.Password == "" {
			return fail(apperr.CodeInvalid, ErrPasswordRequired, "a password cannot be empty")
		}
		next.hash = hash
	}
	disabling, enabling := false, false
	if in.Disabled != nil && *in.Disabled != (u.disabledAt != 0) {
		disabling, enabling = *in.Disabled, !*in.Disabled
		next.disabledAt = 0
		if disabling {
			next.disabledAt = c.now
		}
	}
	changed := next != u
	if in.Roles != nil {
		ch, err := c.replaceRoles(u.id, *in.Roles)
		if err != nil {
			return err
		}
		changed = changed || ch
	}
	if in.Groups != nil {
		ch, err := c.replaceGroups(u.id, *in.Groups)
		if err != nil {
			return err
		}
		changed = changed || ch
	}
	// A hasher can return the stored hash again; access still has to end.
	if !changed && !in.EndAccess {
		return nil
	}
	c.users[u.id] = true
	c.done = entry{action: ActionAccountUpdated, userID: u.id, password: in.Password != nil}
	switch {
	case disabling:
		c.done.action = ActionAccountDisabled
	case enabling:
		c.done.action = ActionAccountEnabled
	}
	if _, err := c.q.exec(c.ctx, `UPDATE auth_users SET username = ?, display_name = ?, email = ?, email_verified_at = ?,
		password_hash = ?, disabled_at = ? WHERE id = ?`, next.username, next.display, next.email, next.verifiedAt, next.hash, next.disabledAt, u.id); err != nil {
		return err
	}
	switch {
	case disabling:
		return c.endAccess(u.id, reasonDisabled)
	case enabling:
		return c.endAccess(u.id, reasonEnabled)
	case in.EndAccess:
		return c.endAccess(u.id, reasonPassword)
	case in.Password != nil:
		return c.endSessions(u.id, reasonPassword)
	}
	return nil
}

// unchanged reports whether the input is the stored value, as it is or with
// spaces around it.
func unchanged(in, stored string) bool {
	return in == stored || strings.TrimSpace(in) == stored
}

func (c *change) replaceRoles(userID string, in []rbac.Role) (bool, error) {
	held, err := c.q.strings(c.ctx, "SELECT role FROM auth_user_roles WHERE user_id = ? ORDER BY role", userID)
	if err != nil {
		return false, err
	}
	want, err := c.s.roles(in, held)
	if err != nil || slices.Equal(held, want) {
		return false, err
	}
	return true, c.setUserRoles(userID, want)
}

func (c *change) replaceGroups(userID string, in []string) (bool, error) {
	held, err := c.q.strings(c.ctx, "SELECT group_id FROM auth_group_members WHERE user_id = ? ORDER BY group_id", userID)
	if err != nil {
		return false, err
	}
	want, err := c.groupIDs(in)
	if err != nil {
		return false, err
	}
	changed := false
	for _, g := range held {
		if !slices.Contains(want, g) {
			if _, err := c.removeMember(g, userID); err != nil {
				return false, err
			}
			c.groups[g], changed = true, true
		}
	}
	for _, g := range want {
		if !slices.Contains(held, g) {
			if _, err := c.addMember(g, userID); err != nil {
				return false, err
			}
			c.groups[g], changed = true, true
		}
	}
	return changed, nil
}

// Delete removes the account that has the version ifVersion, after ending its
// sessions, revoking its tokens and running [WithRevoke]. Its identities,
// recovery codes and memberships go with it.
//
// It returns [ErrNotAdmin], [ErrNotFound], [ErrVersion], [ErrOwnRole],
// [ErrLastAdmin] or [ErrReload]; with ErrReload the account is gone.
func (s *Service) Delete(ctx context.Context, id string, ifVersion int64) error {
	err := s.write(ctx, writeOp{
		op: OpDelete,
		id: id,
		target: func(c *change) error {
			v, err := c.version("SELECT version FROM auth_users WHERE id = ?", id, errNoAccount)
			if err != nil {
				return err
			}
			return checkVersion(v, ifVersion)
		},
		apply: func(c *change) error {
			groups, err := c.q.strings(c.ctx, "SELECT group_id FROM auth_group_members WHERE user_id = ?", id)
			if err != nil {
				return err
			}
			for _, g := range groups {
				c.groups[g] = true
			}
			c.done = entry{action: ActionAccountDeleted}
			if c.s.store.recording() {
				before, err := account(c.ctx, c.q, id)
				if err != nil {
					return err
				}
				c.done.account = &before
			}
			if err := c.endAccess(id, reasonDeleted); err != nil {
				return err
			}
			c.deleted = id
			_, err = c.q.exec(c.ctx, "DELETE FROM auth_users WHERE id = ?", id)
			return err
		},
	})
	if err != nil {
		return err
	}
	return s.reload(ctx)
}

// ResetOption configures one call of [Service.ResetTwoFactor].
type ResetOption func(*resetConfig)

type resetConfig struct{ endAccess bool }

// WithEndAccess makes [Service.ResetTwoFactor] end all access of the account:
// besides the sessions it revokes the API tokens (see [WithTokens]) and runs
// the [WithRevoke] functions with the reason "two_factor_reset", in the same
// transaction. It does so also when the account has no second factor to reset.
// By default only the sessions end.
func WithEndAccess() ResetOption {
	return func(c *resetConfig) { c.endAccess = true }
}

// ResetTwoFactor turns two-factor authentication off for an account that lost
// it: the secret and the recovery codes are deleted. It always ends the
// account's sessions. API tokens and OAuth grants stay, unless
// [WithEndAccess] is given.
//
// When there is nothing to reset, the account and its version stay as they
// were, and [WithRecord] records [ActionSessionsEnded], or
// [ActionAccessEnded] with [WithEndAccess].
//
// It returns [ErrNotAdmin] or [ErrNotFound].
func (s *Service) ResetTwoFactor(ctx context.Context, id string, opts ...ResetOption) (Account, error) {
	var cfg resetConfig
	for _, o := range opts {
		if o != nil {
			o(&cfg)
		}
	}
	var out Account
	err := s.write(ctx, writeOp{
		op: OpResetTwoFactor,
		id: id,
		target: func(c *change) error {
			_, err := c.version("SELECT version FROM auth_users WHERE id = ?", id, errNoAccount)
			return err
		},
		apply: func(c *change) error {
			has, err := hasTOTP(c.ctx, c.q, id)
			if err != nil {
				return err
			}
			switch {
			case has:
				if err := clearTOTP(c.ctx, c.q, id); err != nil {
					return fmt.Errorf("clear: %w", err)
				}
				c.users[id] = true
				c.done = entry{action: ActionTwoFactorReset, userID: id}
			case cfg.endAccess:
				c.done = entry{action: ActionAccessEnded, userID: id}
			default:
				c.done = entry{action: ActionSessionsEnded, userID: id}
			}
			if cfg.endAccess {
				return c.endAccess(id, reasonTwoFactorReset)
			}
			return c.endSessions(id, reasonTwoFactorReset)
		},
		result: func(c *change) (err error) {
			out, err = account(c.ctx, c.q, id)
			return err
		},
	})
	if err != nil {
		return Account{}, err
	}
	return out, nil
}
