// Package tokentest checks implementations of [token.Store] against the
// contract the token manager relies on. Applications that keep tokens in
// their own database run [Run] from a test to verify that store:
//
//	func TestStore(t *testing.T) {
//		tokentest.Run(t, func(t *testing.T) token.Store[Scope] {
//			return newTestStore(t) // an empty store, e.g. on a fresh schema
//		}, func(i int) Scope { return Scope{Role: fmt.Sprint("role", i)} })
//	}
//
// Run covers insert and duplicate detection, lookup by ID and digest,
// round-tripping of every record field (including zero times, the zero
// address and IPv4 and IPv6 CIDRs), conditional touches, cascading and
// idempotent revocation, list filters and order, and context
// cancellation. When the store implements the optional [token.Updater],
// Run also checks Update; otherwise that check is skipped. It uses whole-second times in UTC, so stores may
// truncate finer precision.
//
// The package has no state; Run may be called from parallel tests if the
// stores they create are independent.
package tokentest
