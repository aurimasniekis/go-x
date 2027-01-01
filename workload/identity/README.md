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

## Defaults

| What | Default | Option |
| ---- | ------- | ------ |
| Enrollment token lifetime | 10 minutes | `WithEnrollmentTTL` |
| Lease lifetime | 15 minutes | `WithLeaseTTL` |
| Renewal ends | 30 days after enrollment | `WithMaxLifetime` |
| Audit | off | `WithAudit`; then required for enrollments and renewals |

## Limits

- Tokens are bearer secrets. A stolen lease token works until the lease is
  revoked or expires, and its holder can renew it until the maximum lifetime,
  unless the enrollment restricted it to source addresses.
- No proof of possession, mutual TLS or SPIFFE.
- The module does not protect its own administrative methods
  (`CreateEnrollment`, `Revoke`, `RevokeLease`, `List`, `ListEnrollments`):
  decide who may call them.

## Guides

- [Enrolling and running workloads](docs/enrollment.md): storage, delivering
  the token, authenticating, renewing, revoking and auditing.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
