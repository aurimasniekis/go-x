// Package keyringtest checks a [keyring.KeyStore] implementation against
// the store contract, so that an application can test its SQL store with
// the same checks as [keyring.MemoryStore]:
//
//	func TestKeyStore(t *testing.T) {
//		keyringtest.Run(t, func(t *testing.T) keyring.KeyStore {
//			return newTestStore(t) // a new, empty store
//		})
//	}
//
// The checks use fixed timestamps with whole seconds, so stores may
// truncate times to microseconds. They need no network and no real key
// material.
package keyringtest
