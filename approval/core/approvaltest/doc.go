// Package approvaltest checks that an [approval.Store] behaves as the
// approval package requires.
//
// Call [Run] from a test with a function that returns a new, empty store. The
// suite drives the store through an [approval.Manager] with a fake clock and
// directly: state changes, binding to the operation, single use under
// concurrency, joining of repeated requests, copies and rollback by a hook.
// It does not check durability or the transactional methods of
// [approval.TxStore], which need a real database.
//
// Run is safe for use from parallel tests.
package approvaltest
