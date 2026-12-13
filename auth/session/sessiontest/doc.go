// Package sessiontest checks a [session.Store] implementation against
// the contract documented on the interface. Call [Run] from a test of
// your store:
//
//	func TestStore(t *testing.T) {
//		sessiontest.Run(t, func(t *testing.T) session.Store {
//			return newTestStore(t) // a new, empty store
//		})
//	}
//
// The checks use fixed times at whole seconds, so stores that round
// times to microseconds pass. They compare a nil Data map and an empty
// one as equal.
package sessiontest
