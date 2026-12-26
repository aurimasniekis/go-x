---
title: Roles and groups
weight: 20
summary: Direct and effective roles, the rules every change follows, versions and sign-in methods.
---

## Terms

- **Direct roles** are given to the account itself.
- **Effective roles** are the direct roles plus the roles of every group the
  account is in, each once.
- A **usable administrator** is an enabled account whose effective roles
  include `Policy.Admin` and that has a password or a linked SSO identity.

`Create` and `CreateGroup` give exactly the listed roles. No roles is valid:
the user can sign in but may do nothing. `CreateFirst` adds `Policy.Admin`.
Role lists are sorted, without repeats. A role that is not in `Policy.Roles`
is refused, unless the account or group already has it directly, so a form can
still be saved after a role left the code.

Groups contain accounts, not groups. Names are trimmed, 1 to 64 characters
without control or format characters (zero-width and direction overrides, which
also rules out joined emoji), and unique ignoring ASCII case. Group
descriptions are at most 1000 characters and display names at most 200. Adding a member
twice or removing a non-member changes nothing. Deleting a group keeps its
accounts.

## The rules of a change

Every write except `CreateFirst` runs in one transaction. An error rolls back
everything, revocations included.

1. **Caller.** A caller must be an enabled administrator (`ErrNotAdmin`).
2. **Target and version.** `ErrNotFound`, then `ErrVersion`.
3. **Own roles.** A caller's effective roles cannot change (`ErrOwnRole`).
   This compares results: you may remove your own direct role while a group
   still gives it, and may not add a role to your own group unless you hold it
   already. Disabling or deleting yourself is not a role change.
4. **Last administrator.** A change that leaves no usable administrator, where
   there was one, is refused (`ErrLastAdmin`).

A system call (no caller) skips rules 1 and 3, never rule 4.

Rule 4 refuses only the loss. If no usable administrator exists, for example
after `Policy.Admin` was renamed in code, other changes still work and a
system call can appoint one. Editing the tables by hand is outside the
module's control.

The sign-in methods keep an administrator usable: the last identity of an
account without a password cannot be unlinked, and a password can be replaced
but not removed.

## Versions

`Update`, `Delete` and the group writes take the version of the object the ID
names. A call that changes nothing checks it and keeps it.

| Change | Account version | Group version |
| ------ | --------------- | ------------- |
| Account fields, direct roles, disabled, password, two-factor reset | rises | same |
| Membership, from either side | rises for each account added or removed | rises for each group affected |
| Group name, description or roles | same | rises |
| Group deleted | rises for each member | gone |
| Account deleted | gone | rises for each of its groups |
| Sign-in: rehash, TOTP step, recovery code | same | same |

The user's own changes through auth/webapi (password, two-factor, linked
identities) do not raise the version either, and neither does
`MarkEmailVerified`.

An account's version does not cover the roles its groups give: do not use it
as an HTTP cache validator for `EffectiveRoles`.

## Reload

After a change that can affect effective roles the RBAC engine is reloaded. If
that fails the change stays saved and the call returns `ErrReload`: the engine
of this process keeps the old grants until a reload succeeds, so a demoted user
keeps rights in memory. Log it and call `Engine.Reload` again.
