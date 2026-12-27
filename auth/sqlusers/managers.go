package sqlusers

import (
	"slices"

	"github.com/aurimasniekis/go-x/apperr"
)

// holds reports whether id is an enabled account with one of the roles among
// its effective roles.
func (c *change) holds(id string, wanted ...string) (bool, error) {
	enabled, err := c.q.has(c.ctx, "SELECT 1 FROM auth_users WHERE id = ? AND disabled_at = 0", id)
	if err != nil || !enabled {
		return false, err
	}
	roles, err := c.effectiveRoles(id)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(roles, func(r string) bool { return slices.Contains(wanted, r) }), nil
}

// requireManager checks in the database that id is an enabled administrator
// or manager.
func (c *change) requireManager(id string) error {
	may := []string{string(c.s.policy.Admin)}
	for _, r := range c.s.policy.Managers {
		may = append(may, string(r))
	}
	ok, err := c.holds(id, may...)
	if err != nil {
		return err
	}
	if !ok {
		return fail(apperr.CodeForbidden, ErrNotAdmin, "only an administrator can do this")
	}
	return nil
}

// Keys of adminHolders.
const (
	accountKey = "u:"
	groupKey   = "g:"
)

// adminHolders returns the sorted keys of the accounts and groups that hold
// [Policy].Admin: accounts directly or through a group, disabled ones
// included.
func (c *change) adminHolders() ([]string, error) {
	return c.q.strings(c.ctx, `SELECT 'u:' || user_id FROM auth_user_roles WHERE role = ?1
		UNION
		SELECT 'u:' || m.user_id FROM auth_group_roles g JOIN auth_group_members m ON m.group_id = g.group_id WHERE g.role = ?1
		UNION
		SELECT 'g:' || group_id FROM auth_group_roles WHERE role = ?1
		ORDER BY 1`, string(c.s.policy.Admin))
}

// named returns the keys of the accounts and groups the write names.
func (op writeOp) named() []string {
	var keys []string
	switch op.op {
	case OpUpdate, OpDelete, OpResetTwoFactor:
		keys = []string{accountKey + op.id}
	case OpUpdateGroup, OpChangeMembers, OpDeleteGroup:
		keys = []string{groupKey + op.id}
	case OpCreate, OpCreateFirst, OpCreateGroup:
	}
	for _, id := range op.accounts {
		keys = append(keys, accountKey+id)
	}
	return keys
}

// protection keeps a caller who is no administrator away from
// administrators. The zero protection is for a write that needs none.
type protection struct {
	// holders is what adminHolders returned before the write.
	holders []string
}

// protect returns the protection of the write, or ErrNotAdmin when it names an
// account or group that holds [Policy].Admin. It applies only with
// [Policy].Managers, and not to the profile of the caller's own account.
func (c *change) protect(op writeOp, callerID string, called bool) (protection, error) {
	if !called || len(c.s.policy.Managers) == 0 || (op.guarded && op.id == callerID) {
		return protection{}, nil
	}
	admin, err := c.holds(callerID, string(c.s.policy.Admin))
	if err != nil || admin {
		return protection{}, err
	}
	holders, err := c.adminHolders()
	if err != nil {
		return protection{}, err
	}
	for _, key := range op.named() {
		if slices.Contains(holders, key) {
			return protection{}, errProtected()
		}
	}
	return protection{holders}, nil
}

// unchanged returns ErrNotAdmin when the write changed which accounts and
// groups hold [Policy].Admin, or deleted the last account.
func (p protection) unchanged(c *change) error {
	// The list of a protected write is never nil.
	if p.holders == nil {
		return nil
	}
	// With no account left, CreateFirst makes an administrator.
	if c.deleted != "" {
		left, err := c.q.has(c.ctx, "SELECT 1 FROM auth_users LIMIT 1")
		if err != nil {
			return err
		}
		if !left {
			return fail(apperr.CodeForbidden, ErrNotAdmin, "only an administrator can delete the last account")
		}
	}
	holders, err := c.adminHolders()
	if err != nil {
		return err
	}
	if !slices.Equal(holders, p.holders) {
		return errProtected()
	}
	return nil
}

func errProtected() error {
	return fail(apperr.CodeForbidden, ErrNotAdmin, "only an administrator can change who is an administrator")
}
