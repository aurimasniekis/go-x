// Package oauthtest checks implementations of [oauth.Store] against the
// contract the authorization server relies on. Applications that keep OAuth
// records in their own database run [Run] from a test to verify that store:
//
//	func TestStore(t *testing.T) {
//		oauthtest.Run(t, func(t *testing.T) oauth.Store[Scope] {
//			return newTestStore(t) // an empty store, e.g. on a fresh schema
//		}, func(i int) Scope { return Scope{Project: fmt.Sprint("p", i)} })
//	}
//
// Run covers every Store method: round trips of all fields (including zero
// times), ErrNotFound, the atomic take of pending requests and codes, replay
// detection on codes, single use of refresh tokens, idempotent revocation,
// grant listing and the eviction and purge rules. For a store that implements
// [oauth.GrantStore] it also checks the fields that interface promises to
// keep, finding and paging grants, revocation by selector, last use, and that
// grants without an end date survive a purge. For a store that implements
// [oauth.ClientSecretStore] it also checks confidential clients: hashed
// secrets, atomic rotation with and without a grace period, and a whole flow
// on a [oauth.Server]. Atomicity is
// checked deterministically only for a store that also implements
// [ClientUpdateHooker]; without it two rotations are raced, which may miss a
// store that is not atomic. For a store that implements
// [oauth.ManagedClientStore] it also checks managed clients: no replacing on
// insert, updates of the editable fields only (never restoring a rotated
// secret), deletion, listing and that they are never evicted. For a store that
// implements [oauth.RefreshRepeatStore] it also checks the fields that
// interface promises to keep, each condition of its updates, the purge rule
// and a few repeats on a [oauth.Server]. Parallel calls are raced, which may
// miss a store that is not atomic. It uses whole-second times in UTC, so stores may
// truncate finer precision.
//
// [RunTx] checks the transactional path of a store that implements
// [oauth.TxStore]; call it next to Run.
//
// The package has no state; Run may be called from parallel tests whose
// stores are independent.
package oauthtest
