// Package webapitest helps test code that uses the webapi package. It has
// an in-memory store and conformance suites.
//
// MemoryStore is an in-memory [webapi.UserStore] for tests and small tools:
// it keeps users, OIDC identities and recovery codes under one mutex, so
// every compare-and-swap method is atomic. Seed it with MemoryStore.Add.
//
// Run checks any [webapi.UserStore] implementation against the contract,
// including the single-use and replay guarantees of its compare-and-swap
// methods under concurrency. RunIdentities does the same for a
// [webapi.IdentityLinker], and RunChangeCheck for a store that calls the
// [webapi.ChangeCheck] in the context of its writes, which is optional.
//
// A MemoryStore is safe for concurrent use; its zero value is ready to use.
// Nothing here is for production.
package webapitest
