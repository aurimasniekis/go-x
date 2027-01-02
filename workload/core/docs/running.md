---
title: Running workloads
weight: 20
summary: "What Start does, how a workload ends, revocation, leftovers after a crash, errors and limits."
---

## What Start does

1. Checks the `Spec`: an unknown network or TLS mode, an extra gateway port
   that cannot be one, or a profile wider than the Runner's, is refused here.
2. Checks the platform with that profile (its `Validate`), unless the same
   profile passed within [`WithPreflightTTL`](../options.go).
3. Asks the `Access` for a grant.
4. Builds the trust files and the configuration of the
   [helper binary](../../bootstrap).
5. Prepares the workload (the platform's `Prepare`), which checks the real
   objects.
6. Checks the report of the instance itself: it has to pass the profile
   (`isolation.Report.Check`) and say the same about the network as the `Spec`
   asked for. A platform that gets this wrong starts nothing.
7. Starts it.

[Without a network](#without-a-network) steps 3 and 4 are left out.

A step that fails, panics or finds the context ended makes `Start` revoke the
grant and then remove what was made. A panic goes on to the caller.

The first start of a profile checks the platform twice, as a platform like
[workload/docker](../../docker) also checks in its own `Prepare` and does not
take the Runner's `Validate` for it.

## What the workload gets

| Path | Content |
| ---- | ------- |
| `/run/bootstrap/bin` | the helper binary, which sets variables and then replaces itself with the command |
| `/run/bootstrap/config.json` | the proxy variables and the trust directory |
| `/run/bootstrap/trust/full.pem` | the grant's roots, and those of [`WithPublicRoots`](../options.go) |
| `/run/bootstrap/trust/extra.pem` | the grant's roots only |
| `/run/bootstrap/trust/trust.p12` | as `full.pem`, for Java |

All are read-only mounts. The variables are those of the built-in adapters of
[pki/trust](../../../pki/trust) (`SSL_CERT_FILE`, `CURL_CA_BUNDLE` and so on),
and `HTTP_PROXY`, `HTTPS_PROXY` and `NO_PROXY` in both cases when there is a
proxy. A variable that the image or the `Spec` already sets stays as it is.

The system's CA file in the image is not replaced, because the Runner does not
read the image. A program that looks only there, and at none of the variables,
does not trust the gateway's certificates: its connections fail.

## Ways to reach the gateway

| `Spec.Gateway` | Effect |
| -------------- | ------ |
| zero | ports 80, 443 and the proxy's; DNS; proxy variables |
| `Ports` | those TCP ports as well, each confirmed by the `Access` |
| `NoTransparent` | the platform is asked to accept the proxy's port and those of `Ports`, not 80 and 443 |
| `NoProxy` | no proxy variables; ports 80 and 443 |
| `NoDNS` | no name resolves. A proxy works only with an address as its URL |
| `TLS` | handed to the `Access`; the Runner enforces nothing of it |

## Extra gateway ports

For TLS or HTTP on a port other than 443 or 80:

```go
w, err := runner.Start(ctx, workload.Spec{
  Image:   "alpine:3",
  Gateway: workload.Gateway{Ports: []uint16{8443}},
})
```

The `Access` lists the port in `Grant.Ports`, otherwise the start fails with
`ErrInvalidGrant` and nothing is prepared: an `Access` written before the field
is refused, not obeyed. A port that the `Access` lists and the `Spec` does not
is never opened. 0, 53, 80, 443 and a port named twice are `ErrInvalidSpec`.

- The ports are TCP only.
- The platform limits how many it takes; `workload/docker` takes 64 in all.
- An open port gives no access by itself. The gateway decides, by the TLS
  server name or the HTTP host, so a protocol with neither needs support there.

## Without a network

```go
w, err := runner.Start(ctx, workload.Spec{
  Image:     "alpine:3",
  Command:   []string{"sh", "-c", "ip address"},
  Isolation: workload.Isolation{Network: workload.NoNetwork},
})
```

The workload reaches nothing, not even the gateway.

- The platform has to be an `isolation.NoNetworkPlatform`, as
  [workload/docker](../../docker) is. Otherwise `Start` and `Validate` return
  `ErrInvalidSpec` with `ErrUnsupported` before anything is created. A workload
  with a gateway is never started instead.
- A type that wraps a platform hides the interface unless it has its methods.
  A wrapper that embeds a concrete platform brings them along, past what its
  `Prepare` adds.
- The `Access` is not called: no grant, token, helper binary, trust file or
  proxy variable. `New` still needs an `Access` and a `BinaryProvider`.
- The `Spec` has no `Policies`, a zero `Gateway` and no `gateway.` guarantee in
  `Require`, otherwise `ErrInvalidSpec`.
- The report has `NoNetwork` set and no `gateway.` finding. The profile is the
  same; a guarantee of the gateway is neither demanded nor reported.
- A waiver that the Runner gives for the sake of its gateway workloads applies
  here too. A Runner that waives `no_host` for them should have
  `Require: []isolation.Guarantee{isolation.NoHost}` in the `Isolation` of a
  `Spec` without a network.
- A check of the platform for one mode does not count for the other.

How far "nothing" holds is the platform's to say. What the workload writes, its
exit code and its timing still leave it, and it shares the host's kernel. On a
Docker Engine, whoever can call the Engine API can attach a network later; see
[without a network](../../docker) there.

## The isolation profile

An image alone demands every guarantee, and a real engine cannot show them all.
On Docker `network.no_host` is at most partial, so the start is refused with
an `*isolation.RefusedError` that says which guarantee, why and what to do.
The operator states what to do without, once:

```go
workload.WithProfile(isolation.Profile{Waive: map[isolation.Guarantee]string{
  isolation.NoHost: "rp_filter is set on the hosts of our engines",
}})
```

A `Spec` can only narrow it. `Isolation.Require` takes waivers back by name.
A non-nil `Isolation.Profile.Waive` is instead the whole list of what that
workload does without, also when it is empty, and
`Isolation.Profile.AllowStates` the whole list of states. A waiver or a state
that the Runner does not have is `ErrWidens`. What an attempt reached is refused
even when waived; accepting that is an option of the platform.

## Ending

| Call | What it does |
| ---- | ------------ |
| `Wait` | blocks until the container has stopped; returns the exit code |
| `Logs` | writes the output so far; works until `Close` |
| `FollowLogs` | writes the output so far and then what comes, until the workload ends |
| `Revoke` | ends the grant; the container stays |
| `Close` | ends the grant, then stops the container and removes everything |

`FollowLogs` returns nil when the workload has ended and all its output is
written; `Wait` says how it ended. It ends with its context too. Some platforms
keep both streams in one log and write all of it to stdout, and output that the
platform has rotated away is not seen. When the platform cannot follow it
returns `ErrUnsupported`; use `Logs`. Follow before `Close`: after it,
`FollowLogs` may fail, and a `Close` can cut it short.

There is no stop that keeps the container, because the platform has none. To
end a job and keep its output, `Revoke`, read the `Logs`, then `Close`.

The Runner revokes the grant by itself when the container exits, or when the
platform reports the isolation broken. When that fails it tries again, after 1
second and then twice as long each time up to 1 minute, until it succeeds or
`Close` is called. `Workload.RevokeError` says that it has not succeeded, also
without a logger. `Close` is still needed: until then the platform keeps its
objects and the Runner a goroutine.

**A running workload is told nothing** when its grant is revoked or a policy
changes. The gateway is what enforces both: it refuses new connections and cuts
open ones, and the workload sees them fail. To end the workload as well, call
`Close`.

**Renewal** is the platform's: it asks for the token again before
`Grant.Expires`, and the Runner passes that to `Grant.Renew`. When renewing
keeps failing, the workload loses access at the expiry.

**Calls that overlap share one `Grant.Revoke`**, and its failure. `Close` is
the exception: when an attempt that was under way before it fails, such as the
one after an exit, it makes one more of its own in the time left. With a store
that hangs, `Close` starts removing after one
[`WithRevokeTimeout`](../options.go), however many callers wait.

**A renewal that is under way** has its context canceled and is waited for,
and what it issued is revoked too. `Close` returns nil only after that; when the renewal does not return in
time it returns `ErrRevoke`, and revokes when it does return.

**When revoking fails**, `Close` removes the workload all the same and returns
an error matching `ErrRevoke`. Nothing tries again by itself after that: call
`Close` again. A `Start` that fails has no handle to retry with; its error and
the log name the ID and the generation.

What remains after `ErrRevoke`, or after a process that ended before it
revoked, is a token that works until it expires, although the platform's relay
that held it is removed. **With a zero `Grant.Expires` that is for ever**,
until you revoke it in your store. Give grants an expiry.

## After a crash

A process that ends without `Close` leaves containers, and grants. Call
`Sweep` when the program starts:

```go
// leftovers is the part of the application that remembers what it started.
type leftovers interface {
  Lookup(id string, generation int64) (tenant string, wanted bool)
}

func sweep(ctx context.Context, runner *workload.Runner, access *Access, store leftovers, log *slog.Logger) (int, error) {
  removed, err := runner.Sweep(ctx, func(id string, generation int64) bool {
    tenant, wanted := store.Lookup(id, generation) // what your Access was told
    if wanted {
      return true
    }
    if err := access.RevokeStart(ctx, tenant, id, generation); err != nil {
      log.Error("a leftover workload was not revoked", "workload", id, "generation", generation, "error", err)
      return true // keep it, so that the next Sweep tries again
    }
    return false
  })
  return removed, err
}
```

This needs no gateway yet: `RevokeStart` cuts connections only where there is a
gateway to cut them.

`keep` returns true for what another process still runs on the same platform.
What this Runner is starting or has not closed is kept whatever it says.

Store what your `Access` is told, `Start.Spec.ID` and `Start.Generation`, with
what it grants: `keep` is asked about exactly that pair, and revoking by the ID
alone would also end a newer start of it. `RevokeStart` is in
[Writing an Access](access.md). A workload that is kept because revoking failed
goes on running with its access until a later `Sweep`; return false instead to
remove it at once, and its grant then lasts until it expires.

A workload that is kept cannot be adopted again: nothing renews its token, so
its access ends when the token expires.

## Errors

| Error | Meaning |
| ----- | ------- |
| `*isolation.RefusedError` (`errors.As`) | the platform refused; guarantee, reason and remedy |
| `ErrInvalidSpec`, with `ErrWidens` or `ErrUnsupported` | the `Spec` cannot be used |
| `ErrUnsupported` alone | `FollowLogs`: the platform cannot follow |
| `ErrUnknownPolicy` | the `Access` does not know a name |
| `ErrInvalidGrant` | the `Access` returned something unusable, such as an expired token without `Renew` |
| `ErrRevoke` | a grant may still work |

An error that quoted a token is passed on with the token cut out. It still
answers `errors.Is`, but `errors.As` finds nothing in it.

## Limits

- The Runner trusts the `Access` and the platform. It cannot tell whether a
  grant is limited to anything, or whether a report is true.
- The token is not given to the workload by this module. An image, a `Command`
  or an `Env` that holds one from elsewhere is not checked.
- The root file system can be written unless `ReadOnly` is set.
- No limit on memory or processor time is set here; see the platform's options,
  such as `docker.WithMemoryLimit`.
- A `Revoke` that ignores its context is given up on, and its goroutine runs
  on until it returns.
- A `Revoke` that calls `Revoke` or `Close` of its own workload waits for
  itself, until the revoke timeout.
- `Sweep` after a panic in `Prepare` removes the failed start, and a platform
  may remove leftovers of another program's `Validate` with it.
