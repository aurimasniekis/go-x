// Package webapitest helps test code that uses the webapi package. It has
// two parts.
//
// MemoryStore is an in-memory [webapi.UserStore] for tests and small tools:
// it keeps users, OIDC identities and recovery codes under one mutex, so
// every compare-and-swap method is atomic. Seed it with MemoryStore.Add.
//
// Run checks any [webapi.UserStore] implementation against the contract,
// including the single-use and replay guarantees of its compare-and-swap
// methods under concurrency.
//
// A MemoryStore is safe for concurrent use; its zero value is ready to use.
// Nothing here is for production.
package webapitest
