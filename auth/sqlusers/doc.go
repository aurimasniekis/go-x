// Package sqlusers keeps accounts, roles and groups in SQLite, for services
// that sign users in with auth/webapi and authorize them with auth/rbac.
//
// The main entry points are:
//
//   - [Install] and [Verify] for the seven tables, or [Schema] for your own
//     migrations;
//   - [New], whose [Store] is the [webapi.UserStore], [webapi.IdentityLinker]
//     and [rbac.GrantLoader] of the service;
//   - [WithRecord], which saves an audit entry, a change feed or an event in
//     the transaction of every change;
//   - [NewService], whose [Service] administers accounts and groups: it
//     confirms in the transaction of every write that the request's session or
//     API token still works ([WithConfirm] adds checks), checks that the caller
//     is an administrator or one of [Policy].Managers, keeps at least one
//     usable administrator, ends access when an account is disabled or
//     deleted, or on request with a password reset ([Change].EndAccess) or a
//     two-factor reset ([WithEndAccess]), and reloads the RBAC engine. It can
//     create an account disabled ([NewAccount].Disabled) and reads one in your
//     transaction ([Service.GetTx]).
//
// An account's direct roles are the ones given to it. Its effective roles are
// the direct roles plus the roles of every group it is in, each once. A usable
// administrator is an enabled account whose effective roles include
// [Policy].Admin and that has a password or a linked SSO identity. No
// [Service] or [Store] method can remove the last one; editing the tables by
// hand is outside this package's control.
//
// The zero values of [Store] and [Service] are not usable: make them with
// [New] and [NewService]. Both are safe for concurrent use. Sessions, API
// tokens and OAuth grants must live in the same database file as the
// accounts, so that revoking them is part of the same transaction, and so that
// the [Store] can read the session in the transaction of an account change that
// a signed-in user asks auth/webapi for ([webapi.ChangeCheck]).
package sqlusers
