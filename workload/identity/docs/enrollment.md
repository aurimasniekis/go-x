---
title: Enrolling and running workloads
weight: 10
summary: "Choose storage, hand a workload its enrollment token, authenticate and renew leases, cut off revoked workloads and audit it all."
---

There are two secrets. The **enrollment token** is created for one workload,
lives for minutes and works once. The **lease token** is what the workload gets
in exchange and presents from then on.

## Storage

[`New`](../manager.go) takes two [token stores](../../../auth/token/docs/storage.md)
with the scope type `identity.Claims`: one for enrollments, one for leases.
They may be the same store. The enrollment store must report revocations
(`token.RevokeReporter`) and the lease store must update records
(`token.Updater`).

With SQLite, the token store of `auth/sqlstore` does both and keeps the claims
as JSON:

```go
store := sqlstore.Tokens[identity.Claims](db)
workloads, err := identity.New(store, store, identity.WithTokenPrefix("acme"))
```

The store holds digests, never the tokens. `WithHasher` takes a keyed hasher.
Expired and revoked records stay until you purge them. Purge them regularly:
`List` and `Revoke` read them, and `List` with no workload ID reads those of
every tenant.

A lease has no audience. Give each trust domain its own store or table.
Services that share one must put an audience in `Claims.Attributes` and check
it after `Authenticate` and `Validate`.

## Enrolling

Only something you trust may call `CreateEnrollment`, because it decides the
claims. Give the token to the workload over a channel that only it can read,
such as a file in its private filesystem. Anyone who reads it first can enroll
in its place; the workload then sees `ErrInvalid`, which is worth an alert.

`Enroll` succeeds at most once per enrollment token. If the response is lost,
or `Enroll` fails with anything but `ErrInvalid`, create a new enrollment.
A failed or concurrent call can leave a revoked lease record behind. A process
that stops in the middle of `Enroll` can leave a lease that `List` shows until
it expires, although nobody holds its token.

Enrolling a workload ID again does not end its earlier leases. Call `Revoke`
first if only the new one may work.

Refused attempts are not audited by this module. Count or log `ErrInvalid`
where you call it, and rate-limit the endpoint as you would any other. Rate
limit `Renew` too: a workload may call it as often as it likes, and each call
writes to the store and the audit log.

The claims are limited to 4 KiB as JSON, and the CIDRs to 64.

## Authenticating and renewing

`Authenticate` returns `ErrInvalid` for a token to refuse, and another error
when the store failed. Do not answer the second like the first.

The address you pass is what `EnrollmentInput.CIDRs` is checked against. Use
the peer address of the connection, and a forwarded header only if your own
proxy sets it.

The workload should call `Renew` well before `ExpiresAt`, for example at half
the lease lifetime. The token stays the same. After the maximum lifetime the
workload needs a new enrollment.

Expiry is judged by the server's clock, so keep it synchronized. If it steps
back, expired tokens that were not revoked work again until it passes their
expiry. A record created more than a minute in the future is refused.

## Revoking and closing connections

`Revoke` ends every lease and unused enrollment of one workload of one tenant;
`RevokeLease` ends one lease. After they succeed, the next `Authenticate` and
`Renew` fail. After an error some tokens may still work: call it again.
Each write of `Revoke` gets 2 seconds, so a record that hangs does not keep the
others alive. Five or more that hang use up the 10 seconds of their step, and
calling again meets them again: fix the store.

Connections that are already open need two things:

- `WithOnRevoke` reports revocations made through this `Manager`. The hook
  runs after all the store writes: `Revoke` gives enrollments and leases 10
  seconds each, so with a slow store it can be 20 seconds late. It is also
  called when revoking failed, with `Revocation.Err` set and lists that may be
  empty or incomplete; then close **everything** of that tenant and workload.
  It is not called when `RevokeLease` cannot find or look up the lease.
- `Validate`, called on an interval, also finds expiry and revocations made by
  other processes.

A connection authenticated just before a revocation can be registered just
after the hook ran, so call `Validate` once after registering it. Key open
connections by `Lease.ID`: workload IDs are unique only within a tenant.

An enrollment created while `Revoke` runs may survive it. A `Revoke` does not
follow `Claims.Parent`, and does not stop a later enrollment.

These orderings hold for a store whose writes are visible to every later read.
Do not point the manager at a read replica that lags.

## Auditing

`WithAudit` takes an [audit](../../../audit) recorder. The record of a new
enrollment holds what was granted: the parent, the CIDRs, the attribute keys and
a SHA-256 digest of the claims. Attribute values are left out. The digest lets
you check claims you already have against the record; it does not hide values
that are easy to guess. Creating an enrollment,
enrolling and renewing then **require** the record: if it cannot be written,
the call returns `ErrAudit`, no token is handed out and no lease is extended.
An enrollment token used in such a call stays used.

`WithBestEffortAudit` lets chosen actions go on without it. Revocations always
go on. Every record lost that way counts in `AuditLosses` and is logged to the
`WithLogger` logger.

A record can say success for something that then did not stay: a required
renewal is recorded before the expiry moves.

The recorder is called synchronously without a time limit, so give its sink
one.
