// Package ratelimittest checks implementations of
// [ratelimit.BackoffStore]. Run [TestBackoffStore] from a test in the
// package that implements the store:
//
//	func TestStore(t *testing.T) {
//		ratelimittest.TestBackoffStore(t, func(t *testing.T) ratelimit.BackoffStore {
//			return newTestStore(t) // an empty store, cleaned up by t.Cleanup
//		})
//	}
//
// A store that also implements [ratelimit.TxStore] is checked with
// [TestBackoffTxStore]; [FakeQuerier] stands in for a database handle when
// the store keeps its state in memory.
package ratelimittest
