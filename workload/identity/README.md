# workload/identity

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/workload/identity.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/workload/identity)

Identity for jobs, containers and devices: a single-use enrollment token is
exchanged for a renewable, revocable lease that carries trusted claims. Built
on [auth/token](https://pkg.go.dev/github.com/aurimasniekis/go-x/auth/token);
it adds no tables of its own.

## Install

```sh
go get github.com/aurimasniekis/go-x/workload/identity@latest
```

## Usage

```go
store := token.NewMemoryStore[identity.Claims]() // a database in production
workloads, err := identity.New(store, store)

// Orchestrator: decide what is true about the workload.
enrollment, _, err := workloads.CreateEnrollment(ctx, identity.EnrollmentInput{
    Claims: identity.Claims{WorkloadID: "build-42", Tenant: "acme"},
})

// Workload, once: exchange it for a lease token.
leaseToken, lease, err := workloads.Enroll(ctx, enrollment, peerAddr)

// Server, on every connection.
lease, err = workloads.Authenticate(ctx, leaseToken, peerAddr)

// Workload, before lease.ExpiresAt.
lease, err = workloads.Renew(ctx, leaseToken, peerAddr)

// Administrator.
_, err = workloads.Revoke(ctx, "acme", "build-42")
```

## One string form

`lease.Name().String()` gives `tenant/workload@lease`, and without the lease ID
`tenant/workload`, escaped so that different workloads never share a string.
`ParseName` reads it back. Which form to use for a policy and which for an audit
log is in [the guide](docs/enrollment.md), under "One string for a workload or
a lease".

## Defaults

| What | Default | Option |
| ---- | ------- | ------ |
| Enrollment token lifetime | 10 minutes | `WithEnrollmentTTL` |
| Lease lifetime | 15 minutes | `WithLeaseTTL` |
| Renewal ends | 30 days after enrollment | `WithMaxLifetime` |
| Audit | off | `WithAudit`; then required for enrollments and renewals |
| Size of the claims as JSON | at most 4 KiB | none (`MaxClaimsSize`) |
| Source address ranges | at most 64 | none (`MaxCIDRs`) |

## Limits

- Tokens are bearer secrets. A stolen lease token works until the lease is
  revoked or expires, and its holder can renew it until the maximum lifetime,
  unless the enrollment restricted it to source addresses.
- No proof of possession, mutual TLS or SPIFFE.
- A lease has no audience. Give each trust domain its own store or table: two
  services on one store with the same token prefix accept each other's tokens,
  and with different prefixes `Validate`, `List` and revocations still act on
  each other's records. If services must share a store, put an audience in
  `Claims.Attributes` and check it in the service.
- Expiry trusts the clock of the server that checks it. A clock that steps back
  makes expired, unrevoked tokens work again until it passes their expiry. A
  record created more than a minute in the server's future is refused until the
  clock reaches that time. A clock that ran ahead during a renewal can leave a
  lease longer than its lifetime, up to the maximum lifetime; revoke it. A call
  fails when the clock returns a time at or before the Unix epoch, revocations
  included, also if only one of its readings does.
- A revocation gives each write 2 seconds of the 10 it has for the leases.
  Five or more records whose writes hang use up the 10, and those after them
  stay unrevoked however often you call `Revoke`: the error says how many. A
  write that is healthy but takes longer than 2 seconds fails too.
- `Renew` is not rate limited, and each call writes to the store and to any
  audit log: limit it, as you limit `Enroll`.
- `List` is not paginated, and with no workload ID it reads the lease records
  of every tenant, expired ones included until you purge them.
- The module does not protect its own administrative methods
  (`CreateEnrollment`, `Revoke`, `RevokeLease`, `List`, `ListEnrollments`):
  decide who may call them.

## Guides

- [Enrolling and running workloads](docs/enrollment.md): storage, delivering
  the token, authenticating, renewing, revoking and auditing.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
