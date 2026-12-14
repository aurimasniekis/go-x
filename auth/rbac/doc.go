// Package rbac is role-based access control with domains, built on Casbin.
//
// Roles and their permissions are defined in code as a [Policy]; who holds which role in which domain
// comes from a [GrantLoader] (usually a database). [New] builds an [Engine]; [Engine.Allowed] answers
// "may this subject perform this permission in this domain". Callers never write Casbin model text and no
// Casbin type is part of the API.
//
// A [Permission] is an object and an action, either of which may be [Wildcard]. A [Grant] gives a subject a
// role in a domain, a role narrowed to some of its permissions, or permissions directly. Grants in the
// [Global] domain "*" apply in every domain.
//
// [Covers] and [Cap] are pure helpers for narrowing a token's scope to its owner's permissions.
//
// Zero values: a zero [Policy] has no roles, and a nil [GrantLoader] means no grants. An [Engine] is safe for
// concurrent use; [Engine.Reload] swaps grants atomically. Every evaluation error is a denial.
package rbac
