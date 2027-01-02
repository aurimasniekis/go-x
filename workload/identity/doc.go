// Package identity gives a workload (a job, a container, a device) an
// identity it cannot forge: an administrator creates an enrollment with the
// trusted [Claims], the workload exchanges its single-use enrollment token for
// a lease, and from then on presents the lease token. A lease ends at its
// expiry unless renewed, and can be revoked at any time.
//
// The main entry points are [New] and the methods of [Manager]:
// [Manager.CreateEnrollment], [Manager.Enroll], [Manager.Authenticate],
// [Manager.Renew], [Manager.Validate], [Manager.Revoke],
// [Manager.RevokeLease], [Manager.List] and [Manager.ListEnrollments].
//
// [Name] is the one string form of a tenant, workload and lease, for policies,
// gateways and audit logs; [ParseName] reads it back.
//
// A lease has no audience: give each trust domain its own store or table.
// Expiry trusts the clock of the server that checks it.
//
// The claims of a lease are the ones of its enrollment. No method takes claims
// from the workload, and the module does not read anything about identity from
// a request.
//
// Tokens are bearer secrets of the auth/token module: whoever holds one can use
// it. The module does not prove possession of a key, and does not do mutual TLS
// or SPIFFE. Restrict a token to source addresses with [EnrollmentInput.CIDRs]
// where addresses are meaningful.
//
// A [Manager] has no useful zero value; use [New]. It is safe for concurrent
// use when its stores, recorder and hooks are. The package starts no
// goroutines.
package identity
