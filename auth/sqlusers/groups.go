package sqlusers

import (
	"context"
	"database/sql"
	"slices"
	"time"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/auth/rbac"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

// Group gives its roles to its members. Groups contain accounts, not groups.
type Group struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	// Roles are sorted.
	Roles []rbac.Role `json:"roles"`
	// Members counts disabled accounts too.
	Members int `json:"members"`
	// Version rises when the group or its membership changes.
	Version   int64     `json:"version"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// NewGroup describes the group [Service.CreateGroup] makes.
type NewGroup struct {
	// Name is 1 to 64 characters without control or format characters,
	// trimmed, and unique ignoring ASCII case.
	Name string
	// Description is at most 1000 characters, trimmed.
	Description string
	Roles       []rbac.Role
}

// GroupChange is what [Service.UpdateGroup] changes. A nil field keeps the
// value.
type GroupChange struct {
	Name        *string
	Description *string
	// Roles replaces the group's roles.
	Roles *[]rbac.Role
}

// MemberChange is what [Service.ChangeMembers] changes. The lists hold account
// IDs; an ID cannot be in both.
type MemberChange struct {
	Add    []string
	Remove []string
}

// loadGroups returns the group with the ID, or every group for "", ordered by
// name.
func loadGroups(ctx context.Context, q renamed, id string) ([]Group, error) {
	out := []Group{}
	err := q.scan(ctx, func(r *sql.Rows) error {
		g := Group{Roles: []rbac.Role{}}
		var created, updated int64
		err := r.Scan(&g.ID, &g.Name, &g.Description, &g.Version, &created, &updated, &g.Members)
		g.CreatedAt, g.UpdatedAt = sqlitedb.FromMillis(created), sqlitedb.FromMillis(updated)
		out = append(out, g)
		return err //nolint:wrapcheck // wrapped by the caller
	}, `SELECT g.id, g.name, g.description, g.version, g.created_at, g.updated_at,
		(SELECT COUNT(*) FROM auth_group_members m WHERE m.group_id = g.id)
		FROM auth_groups g WHERE ?1 = '' OR g.id = ?1 ORDER BY g.name, g.id`, id)
	if err != nil {
		return nil, err
	}
	index := make(map[string]*Group, len(out))
	for i := range out {
		index[out[i].ID] = &out[i]
	}
	err = q.scan(ctx, func(r *sql.Rows) error {
		var gid string
		var role rbac.Role
		if err := r.Scan(&gid, &role); err != nil {
			return err //nolint:wrapcheck // wrapped by the caller
		}
		index[gid].Roles = append(index[gid].Roles, role)
		return nil
	}, "SELECT group_id, role FROM auth_group_roles WHERE ?1 = '' OR group_id = ?1 ORDER BY group_id, role", id)
	if err != nil {
		return nil, err
	}
	return out, nil
}

func group(ctx context.Context, q renamed, id string) (Group, error) {
	if id == "" {
		return Group{}, errNoGroup()
	}
	list, err := loadGroups(ctx, q, id)
	if err != nil {
		return Group{}, err
	}
	if len(list) == 0 {
		return Group{}, errNoGroup()
	}
	return list[0], nil
}

func (c *change) groupNameFree(name, exceptID string) error {
	taken, err := c.q.has(c.ctx, "SELECT 1 FROM auth_groups WHERE name = ? AND id <> ?", name, exceptID)
	if err == nil && taken {
		return fail(apperr.CodeAlreadyExists, ErrGroupNameTaken, "that group name is taken")
	}
	return err
}

func (c *change) setGroupRoles(groupID string, roles []string) error {
	if _, err := c.q.exec(c.ctx, "DELETE FROM auth_group_roles WHERE group_id = ?", groupID); err != nil {
		return err
	}
	for _, r := range roles {
		if _, err := c.q.exec(c.ctx, "INSERT INTO auth_group_roles (group_id, role) VALUES (?, ?)", groupID, r); err != nil {
			return err
		}
	}
	return nil
}

// targetGroup checks that the group exists and has the version ifVersion.
func (c *change) targetGroup(id string, ifVersion int64) error {
	v, err := c.version("SELECT version FROM auth_groups WHERE id = ?", id, errNoGroup)
	if err != nil {
		return err
	}
	return checkVersion(v, ifVersion)
}

// CreateGroup makes a group with exactly the listed roles and no members. It
// returns [ErrNotAdmin], [ErrInvalidGroupName], [ErrInvalidDescription],
// [ErrUnknownRole] or [ErrGroupNameTaken].
func (s *Service) CreateGroup(ctx context.Context, in NewGroup) (Group, error) {
	var id string
	var out Group
	err := s.write(ctx, writeOp{
		op: OpCreateGroup,
		apply: func(c *change) error {
			name, err := normalizeGroupName(in.Name)
			if err != nil {
				return err
			}
			description, err := normalizeDescription(in.Description)
			if err != nil {
				return err
			}
			roles, err := s.roles(in.Roles, nil)
			if err != nil {
				return err
			}
			if err := c.groupNameFree(name, ""); err != nil {
				return err
			}
			if id, err = newID("grp"); err != nil {
				return err
			}
			if _, err := c.q.exec(c.ctx, "INSERT INTO auth_groups (id, name, description, created_at, updated_at) VALUES (?, ?, ?, ?, ?)",
				id, name, description, c.now, c.now); err != nil {
				return err
			}
			c.done = entry{action: ActionGroupCreated, groupID: id}
			return c.setGroupRoles(id, roles)
		},
		result: func(c *change) (err error) {
			out, err = group(c.ctx, c.q, id)
			return err
		},
	})
	if err != nil {
		return Group{}, err
	}
	return out, nil
}

// Group returns the group or [ErrNotFound].
func (s *Service) Group(ctx context.Context, id string) (Group, error) {
	var out Group
	err := s.store.read(ctx, "group", func(q renamed) (err error) {
		out, err = group(ctx, q, id)
		return err
	})
	if err != nil {
		return Group{}, err
	}
	return out, nil
}

// Groups returns every group, ordered by name.
func (s *Service) Groups(ctx context.Context) ([]Group, error) {
	var out []Group
	err := s.store.read(ctx, "groups", func(q renamed) (err error) {
		out, err = loadGroups(ctx, q, "")
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// UpdateGroup changes the group that has the version ifVersion. A call that
// changes nothing checks the version and leaves it.
//
// It returns [ErrNotAdmin], [ErrNotFound], [ErrVersion],
// [ErrInvalidGroupName], [ErrInvalidDescription], [ErrUnknownRole],
// [ErrGroupNameTaken], [ErrOwnRole],
// [ErrLastAdmin], or [ErrReload] with the saved group.
func (s *Service) UpdateGroup(ctx context.Context, id string, in GroupChange, ifVersion int64) (Group, error) {
	var out Group
	err := s.write(ctx, writeOp{
		op:     OpUpdateGroup,
		id:     id,
		target: func(c *change) error { return c.targetGroup(id, ifVersion) },
		apply:  func(c *change) error { return c.updateGroup(id, in) },
		result: func(c *change) (err error) {
			out, err = group(c.ctx, c.q, id)
			return err
		},
	})
	if err != nil {
		return Group{}, err
	}
	if in.Roles != nil {
		return out, s.reload(ctx)
	}
	return out, nil
}

func (c *change) updateGroup(id string, in GroupChange) error {
	g, err := group(c.ctx, c.q, id)
	if err != nil {
		return err
	}
	name, description, changed := g.Name, g.Description, false
	if in.Name != nil && !unchanged(*in.Name, g.Name) {
		if name, err = normalizeGroupName(*in.Name); err != nil {
			return err
		}
		if err := c.groupNameFree(name, id); err != nil {
			return err
		}
	}
	if in.Description != nil && !unchanged(*in.Description, g.Description) {
		if description, err = normalizeDescription(*in.Description); err != nil {
			return err
		}
	}
	if in.Roles != nil {
		held := make([]string, len(g.Roles))
		for i, r := range g.Roles {
			held[i] = string(r)
		}
		want, err := c.s.roles(*in.Roles, held)
		if err != nil {
			return err
		}
		if !slices.Equal(held, want) {
			changed = true
			if err := c.setGroupRoles(id, want); err != nil {
				return err
			}
		}
	}
	if !changed && name == g.Name && description == g.Description {
		return nil
	}
	c.groups[id] = true
	c.done = entry{action: ActionGroupUpdated, groupID: id}
	_, err = c.q.exec(c.ctx, "UPDATE auth_groups SET name = ?, description = ? WHERE id = ?", name, description, id)
	return err
}

// ChangeMembers adds and removes members of the group that has the version
// ifVersion. Adding a member again or removing a non-member changes nothing.
//
// It returns [ErrNotAdmin], [ErrNotFound] for the group or an account,
// [ErrVersion], [ErrOwnRole], [ErrLastAdmin], or [ErrReload] with the saved
// group. An ID in both Add and Remove is an apperr.CodeInvalid error.
func (s *Service) ChangeMembers(ctx context.Context, id string, in MemberChange, ifVersion int64) (Group, error) {
	var out Group
	err := s.write(ctx, writeOp{
		op:       OpChangeMembers,
		id:       id,
		accounts: slices.Concat(in.Add, in.Remove),
		target:   func(c *change) error { return c.targetGroup(id, ifVersion) },
		apply:    func(c *change) error { return c.changeMembers(id, in) },
		result: func(c *change) (err error) {
			out, err = group(c.ctx, c.q, id)
			return err
		},
	})
	if err != nil {
		return Group{}, err
	}
	return out, s.reload(ctx)
}

func (c *change) changeMembers(id string, in MemberChange) error {
	for _, u := range in.Add {
		if slices.Contains(in.Remove, u) {
			return apperr.New(apperr.CodeInvalid, "an account cannot be both added and removed")
		}
	}
	apply := func(ids []string, f func(groupID, userID string) (bool, error), done *[]string) error {
		for _, u := range ids {
			if _, err := c.version("SELECT version FROM auth_users WHERE id = ?", u, errNoAccount); err != nil {
				return err
			}
			changed, err := f(id, u)
			if err != nil {
				return err
			}
			if changed {
				c.users[u], c.groups[id] = true, true
				*done = append(*done, u)
			}
		}
		return nil
	}
	var added, removed []string
	if err := apply(in.Add, c.addMember, &added); err != nil {
		return err
	}
	if err := apply(in.Remove, c.removeMember, &removed); err != nil {
		return err
	}
	if len(added)+len(removed) > 0 {
		slices.Sort(added)
		slices.Sort(removed)
		c.done = entry{action: ActionGroupMembersChanged, groupID: id, added: added, removed: removed}
	}
	return nil
}

// DeleteGroup removes the group that has the version ifVersion. Its members
// stay.
//
// It returns [ErrNotAdmin], [ErrNotFound], [ErrVersion], [ErrOwnRole],
// [ErrLastAdmin] or [ErrReload]; with ErrReload the group is gone.
func (s *Service) DeleteGroup(ctx context.Context, id string, ifVersion int64) error {
	err := s.write(ctx, writeOp{
		op:     OpDeleteGroup,
		id:     id,
		target: func(c *change) error { return c.targetGroup(id, ifVersion) },
		apply: func(c *change) error {
			members, err := c.q.strings(c.ctx, "SELECT user_id FROM auth_group_members WHERE group_id = ? ORDER BY user_id", id)
			if err != nil {
				return err
			}
			for _, u := range members {
				c.users[u] = true
			}
			c.done = entry{action: ActionGroupDeleted, removed: members}
			if c.s.store.recording() {
				before, err := group(c.ctx, c.q, id)
				if err != nil {
					return err
				}
				c.done.group = &before
			}
			_, err = c.q.exec(c.ctx, "DELETE FROM auth_groups WHERE id = ?", id)
			return err
		},
	})
	if err != nil {
		return err
	}
	return s.reload(ctx)
}
