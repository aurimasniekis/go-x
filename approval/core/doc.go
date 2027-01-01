// Package approval asks people to approve one exact operation, and lets the
// approval be used once.
//
// An [Operation] says what is about to happen. Its digest binds the approval:
// change the tenant, requester, action, resource or any parameter and it is a
// different operation that needs its own approval. A [Requirement] says who
// has to agree, in ordered [Step]s, how long the decision may take, how long
// an approval stays valid, how often it may be used and in which scope.
//
// The main entry points are the methods of [Manager]:
//
//   - [Manager.Request] files a request, or returns the open one for the same
//     operation, requirement and scope.
//   - [Manager.Decide] records one approver's vote. The [Resolver] says who
//     may vote for a step.
//   - [Manager.Consume] spends one use for the operation about to run, if the
//     votes meet what is required now.
//   - [Manager.Cancel] and [Manager.Revoke] withdraw a request or an approval.
//   - [Manager.Get], [Manager.List] and [Manager.Wait] read and wait.
//
// By default the requester and the executor of an operation cannot approve it;
// the [Requirement] says who else is excluded and when a change of policy ends
// an approval ([Invalidation]).
//
// The module is approval/core; the package name is approval.
//
// A [Manager] keeps its state in a [Store]: [MemoryStore] for tests and single
// processes, [SQLiteStore] to survive restarts. The approvaltest package
// checks other stores.
//
// An approval is permission, not a lock: Consume succeeds for at most as many
// callers as the request has uses, and a crash after Consume and before the
// operation loses that use. Nothing runs an operation twice because of this
// package, and nothing promises that it runs at all.
//
// The zero Manager and the zero SQLiteStore are not usable; use [New] and
// [NewSQLiteStore]. The zero MemoryStore is ready to use. A Manager and both
// stores are safe for concurrent use.
package approval
