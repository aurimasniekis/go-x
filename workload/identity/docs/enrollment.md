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

## One string for a workload or a lease

Policies, gateways and audit logs often take one string. Do not join the parts
yourself: tenant `a/b` with workload `c` and tenant `a` with workload `b/c`
must not look the same. Use [`Name`](../name.go):

```go
name := lease.Name()
audited := name.String() // acme/build-42@tok_01j9...
name.LeaseID = ""
ruled := name.String()   // acme/build-42
```

The form is `tenant/workload` or `tenant/workload@lease`, with `%`, `/` and `@`
inside a part written `%25`, `%2F` and `%40`. `ParseName` reads it back and
refuses every other spelling.

Which one to use:

| Where | Form | Why |
| ----- | ---- | --- |
| A policy rule or list that names a workload | without the lease | It stays the same across enrollments. |
| An audit record, a log line | with the lease | It says which enrollment of the workload acted. |
| `gateway.Identity.ID` of `gateway/core` | see below | It is one string for both. |

A gateway keys an open connection by `Identity.ID`, and `Disconnect` cuts only
that exact string. Rules and approval requests see the same string.

- **Without the lease**, a rule can compare the ID as it is, and `Disconnect`
  cuts every lease of the workload at once. Log `Lease.ID` beside it.
- **With the lease**, `Disconnect` can cut one lease and leave a newer one of
  the same workload alone. A rule then cannot compare the whole ID: match the
  tenant and attributes instead. An approval requested by this ID belongs to
  this lease, not to the next one.

Whichever you choose, build it the same way everywhere, also in the
`WithOnRevoke` hook:

```go
func(_ context.Context, r identity.Revocation) {
  for _, id := range r.LeaseIDs { // IDs with the lease
    gw.Disconnect(identity.Name{Tenant: r.Tenant, WorkloadID: r.WorkloadID, LeaseID: id}.String())
  }
}
```

As the next section says, when `r.Err` is set the list may be incomplete. A
string with a lease cannot then cut what is missing from it: recheck the open
connections with `Validate`.

Limits:

- `String` returns `""` for a name with an empty workload ID or a part the
  module would not accept. A gateway refuses an empty ID.
- A string is at most `MaxNameLen` bytes. `audit` cuts a field at 1 KiB by
  default, which would make different names look the same, and `approval/core`
  refuses a requester over 1 KiB. With a lease ID of this module, a string fits
  while tenant and workload ID together hold at most 240 of `%`, `/` and `@`.
  If your IDs can hold more, limit them where you create the enrollment.
- The parts are not normalized, and spaces and invisible characters that are
  not control characters stay as they are. Quote the string in logs, and refuse
  look-alike IDs where you create the enrollment if that matters.
- `*` and other pattern characters are not escaped. If you match the string
  with patterns, refuse them in IDs.
- A parsed name is only text. Only `Authenticate` and `Validate` say that a
  lease works.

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
