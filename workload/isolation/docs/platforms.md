---
title: Writing a platform
weight: 30
summary: "The Platform and Instance contract, what Capabilities and Validate may do, and how to run the conformance suite and count what it did not verify."
---

A platform implements [`isolation.Platform`](../platform.go): it turns a
`Launch` into an isolated workload, or refuses.

## Capabilities and Validate

The two are separate on purpose:

| Method | May create objects | Leaves behind |
| ------ | ------------------ | ------------- |
| `Capabilities` | no, it changes nothing | nothing |
| `Validate` | yes, such as a network and a probe, to try the isolation | nothing: it removes them before it returns, also on failure |

`Validate` returns its report with a `*RefusedError` when the report does not
pass the profile, so checking the error is enough.

## Without a network

Some workloads need no network at all. A platform that can make one also
implements `isolation.NoNetworkPlatform`:

- `ValidateNoNetwork` and `PrepareNoNetwork` are `Validate` and `Prepare`
  for such a workload. `PrepareNoNetwork` refuses a `Launch` with `Ports`,
  `DNS`, `Subnet` or `GatewayToken`.
- Its reports have `NoNetwork` true, set from what was built and read back,
  and no finding for a `gateway.*` guarantee; `Report.Check` refuses any
  finding whose name begins with `gateway.`.
  The other twelve are demanded as always.
- `Validate` and `Prepare` never report `NoNetwork`.

The mode is an interface, not a field of `Launch` or `Profile`. An application
can be built with a newer version of this module than its platform was written
for; such a platform would drop a field it does not know and start the
workload with a gateway. A method it does not have cannot be called. The same
holds for `isolation.LogFollower` on an instance.

A type that wraps a `Platform` or an `Instance`, to add a check or logging,
hides these interfaces when it embeds the **interface**:

```go
type audited struct{ isolation.Platform } // no NoNetworkPlatform
```

A caller then sees a platform that cannot, never one that silently does
something else. Do not embed a concrete platform: in
`struct{ *docker.Platform }` Go promotes `PrepareNoNetwork`, so the wrapper
becomes a `NoNetworkPlatform` with an upgrade of the platform, and that method
goes around the check the wrapper added to `Prepare`. The same holds for an
instance and `FollowLogs`.

A platform states which interfaces it has, so that a changed signature does not
drop one unnoticed:

```go
var _ isolation.NoNetworkPlatform = (*Platform)(nil)
var _ isolation.LogFollower = (*instance)(nil)
```

A caller compares `Report.NoNetwork` with what it asked for, in both
directions: `Check` judges a report by the mode it states.

### What "none" rests on

Platforms differ in this, and their documentation should say which they are:

- With **no interface but the loopback**, as a container without a network has,
  there is nothing to send through. The read-back of that configuration, and
  probes that find no interface and no route, are the evidence.
- With an **interface whose traffic a network policy denies**, as a Pod has,
  that the workload reaches nothing rests on whatever enforces the policy. A
  host may still open connections to it.

The two are not equal, even where both reports say `enforced`.

## Following the output

An instance that implements `isolation.LogFollower` streams: `FollowLogs`
writes the output so far, then what comes, and returns nil once the workload
has ended and all is written. It returns an error when its context ends first,
when the output can no longer be read, and before `Start`. Output that was
rotated away is not seen. A platform whose logs keep both streams as one writes
all of it to stdout. A nil result says only that the output is complete: `Wait`
says how the workload ended and whether it broke. A call after `Close` may
fail.

## Launch.Ports

A nil list is ports 80 and 443. An empty list that is not nil is refused:
it does not mean "no ports". Platforms written for versions before 0.4.0 take
it for the default ports.

## The contract

- A method that fails leaves nothing behind. When you cannot remove something,
  say so in the error and let `Sweep` remove it later.
- Cleanup never depends on the caller's context: clean up with a timeout of
  your own when that context has ended. This holds for `Close` too: it may
  return an error then, but leaves nothing. `Sweep` is maintenance: with an
  ended context it may return before it has removed everything.
- `Prepare` creates everything but the workload's process, reads back what it
  created and probes it, and refuses when the report does not pass
  `Launch.Profile`.
- `Start` repeats the checks that can have changed. When one fails it returns a
  `*RefusedError`, runs nothing and removes the instance. A second `Start`
  returns an error and leaves the running workload alone.
- Close `Broken` as soon as the isolation is lost **or can no longer be
  confirmed**, for example when the engine cannot be reached. Then stop the
  workload. A closed `Broken` does not say that it has stopped: `Wait` does.
  It returns an error that matches `isolation.ErrBroken`, and also
  `isolation.ErrStopUnconfirmed` when you could not confirm the stop. Never
  leave that out for a workload you cannot reach. What you cannot stop or
  remove waits for `Sweep`.
- Put the workload ID and the generation into the names and labels of every
  object. Two generations share none, and preparing a generation that exists
  fails.
- `Sweep` asks `keep` about every workload generation it finds, removes the
  others and returns how many those were.
- Open injections with the platform of the **image**, not of your process, and
  move the content with `Blob.Transfer`, which checks size and checksum.
- `Launch.GatewayToken` gives the token with which **your** relay authenticates
  the workload to the gateway, and when it expires (zero: no expiry known).
  Renew before that. You may call it from another goroutine and after
  `Prepare`'s context has ended, with a context of your own. If renewing
  fails, keep the token until it expires and try again; without a valid token
  the workload gets no access to the gateway. The token must never reach the
  workload (environment, files, labels, command) nor logs, errors, reports or
  capabilities. If you need it, refuse a nil value in `Prepare`; if not,
  ignore it.

## After a broken workload

```go
<-instance.Broken()
_, err := instance.Wait(ctx)
if errors.Is(err, isolation.ErrStopUnconfirmed) {
    // It may still run. Keep treating it as running, and let keep of a
    // later Sweep return false for it.
}
```

## Running the suite

```go
func TestConformance(t *testing.T) {
    isolationtest.Run(t, func(t *testing.T) isolationtest.Fixture {
        engine, ok := findEngine(t)
        if !ok {
            return isolationtest.Fixture{Unavailable: "no engine"}
        }
        p := newPlatform(t, engine)
        return isolationtest.Fixture{
            Platform: p,
            Launch:   isolation.Launch{ID: "conformance", Generation: 1, Image: sleeper},
            Objects:  engine.objects,
            Workload: engine.workload,
            Failures: engine.failures(),
            Changes:  []isolationtest.Change{{Name: "a second network", Apply: engine.attach}},
            Breaks: []isolationtest.Change{
                {Name: "the gateway gone", Apply: engine.stopGateway},
                {Name: "the engine gone", Unreachable: true, Apply: engine.cut, Restore: engine.mend},
            },
            Restart:  func() isolation.Platform { return newPlatform(t, engine) },
            Foreign:  &isolationtest.Foreign{Image: armImage, Target: arm64},
            NoNetworkChanges: []isolationtest.Change{{Name: "a network", Apply: engine.attach}},
            WayOut:   engine.wayOut,
            Write:    engine.write,
            Exit:     engine.exit,
            Visible:  engine.visible,
            NeedsToken: true,
        }
    })
}
```

The hooks look at the system behind the platform, not at the platform: they are
how the suite learns that something was left, or that a process ran.

## Rules

| Rule | Needs |
| ---- | ----- |
| `preflight`, `waivers` | `Objects` |
| `failed-steps` | `Objects`, `Failures` |
| `close` | `Objects`, `Workload` |
| `start-refuses` | `Objects`, `Workload`, `Changes` |
| `broken` | `Objects`, `Workload`, `Breaks` of both kinds |
| `generations` | `Objects` |
| `sweep` | `Objects`, `Workload`, `Restart` |
| `target` | `Foreign` |
| `gateway-token` | `Objects`, `Visible` |
| `probes` | `Objects` |
| `ports` | `NoNetworkPlatform`, `Objects` |
| `no-network` | `NoNetworkPlatform`, `Objects`, `Workload`, `WayOut`, `Exit`, `Restart`, `Failures` of `OpPrepare` |
| `no-network-broken` | `NoNetworkPlatform`, `Objects`, `Workload`, `NoNetworkChanges` |
| `follow-logs` | `LogFollower` instances, `Write`, `Exit` |

The last four rules are for the optional interfaces. Without the interface,
which the suite learns from the platform of the fixture and from the instances
it prepares, such a rule is not run: its line says `not_verified`, `Run` makes
no subtest for it and `Check` returns no result. So a platform that passed
before the interfaces existed still passes, and a caller that requires them
requires a result for each. A fixture with a hook of an interface
(`NoNetworkChanges` or `WayOut`; `Write` or `OneLog`, or `Exit` without
either interface) says that the platform means to have it: its rules then run
and fail, so that a method with a wrong signature shows. A `NoNetworkPlatform` without the hooks is
`not_verified` and its subtest skipped, as with any rule. `probes` reads the
reports of both modes. `ports` goes with `NoNetworkPlatform` because older
platforms take an empty list for the default ports.

Each of `NoNetworkChanges` is applied to a prepared workload, which must then
refuse to start, and to a running one, which must break; one marked
`Unreachable` only to a running one. `Write` makes the workload write a line to
each stream, and `Exit` makes it end by itself; both return once that is done.
Set `OneLog` when the platform keeps both streams in one log: the rule then
wants every line once on stdout.

`no-network` also applies to `ValidateNoNetwork` and `PrepareNoNetwork` what
`failed-steps`, `close` and `waivers` require of refusals and cleanup, and
requires that a generation cannot be prepared twice. A step of `Failures` that
the mode does not have may succeed; one that fails must leave nothing, and at
least one of `OpPrepare` must make `PrepareNoNetwork` fail.

### Looking for a way out

`Report.NoNetwork` is what the platform says. `Fixture.WayOut` is what the
system says: whether anything built for a prepared or running workload lets it
reach over a network. The suite wants true for one of `Prepare` and false for
one of `PrepareNoNetwork`, so a platform that builds a network and sets
`NoNetwork` from the request fails.

- A **container engine** inspects the container: false when it has no interface
  but the loopback, as with network mode `none`; true otherwise.
- A **Pod** platform cannot go by the interface, which every Pod has. It reads
  the network policies that select the Pod: false when they select it for
  egress and none of them allows any; true when one allows some, or when none
  selects it. That rests on what enforces the policy, as above.

The hook reads configuration. That no traffic passes is for probes to show.

`probes` reads the reports of `Validate` and `Prepare`: an enforced
`network.no_host` must list `bound_udp` in its `Probes`, and an enforced
`host.no_vsock` `vsock_any`. A platform whose host has a route back to the
workload sets `HostRoutesBack` in its fixture, and `bound_connect` together with
`udp` then does for `network.no_host` too; see [probing](probe.md). `probe.Output.Findings` fills the field; a
platform that merges findings with its own keeps it. The rule reads what the
platform says and cannot see a probe run. A platform that passed the suite of
an earlier version fails this rule until it runs the two probes.

Set `NeedsToken` if the platform needs `Launch.GatewayToken`. Do not call
`t.Parallel` in the function that returns the fixture. `Timeout` bounds each
call on its own.

A break marked `Unreachable` cuts the platform off from the workload, for
example by stopping a proxy between the platform and the engine. The hooks
must still see the system, and `Restore` mends the connection. The suite then
requires `ErrStopUnconfirmed` from `Wait`, and that `Sweep` removes the
rest. After any other break it requires a stopped workload.

The suite searches everything the platform returns, in every rule, for the
gateway token: errors, reports, capabilities, logs, object names and what
`Visible` returns. Its messages print the token as `[gateway token]`.

## What the suite cannot show

- That the isolation holds: that is what probes against a real system are for.
- That `Sweep` removes the remains of a `Validate` that crashed. There is no
  hook that crashes one, so test it against your system.
- That cleanup reports what it could not remove.
- That a workload without a network reaches nothing: `WayOut` is only as good
  as what the hook reads, and it reads configuration, not traffic.
- That a followed output is complete once the platform has rotated it, or that
  a follower does not give up after a longer silence than the half second the
  suite waits.
- That `PrepareNoNetwork` cleans up after a step that the suite cannot make
  fail.
- A gateway token in a place that no hook and no method shows, such as the
  platform's own logs or a label that `Visible` and `Objects` leave out.
- A gateway token in another form: encoded (such as base64 in a Basic
  header), hashed or split.
- That the token is renewed before it expires.

## Not verified

A rule whose hook or prerequisite is missing is skipped, never passed. Every
rule logs one line:

```text
isolation-conformance: rule=sweep status=verified
isolation-conformance: rule=target status=not_verified reason="no Foreign image"
```

`go test` counts a skip as success, so a build that has to prove a platform
reads these lines from `go test -json` and fails unless every rule it demands
says `verified`. Demand every rule of `isolationtest.Rules`, except that
`ports`, `no-network` and `no-network-broken` apply only to a platform that
is meant to be a `NoNetworkPlatform`, and `follow-logs` only to one meant to
have `LogFollower` instances. Demand those by name where the platform has the
interface. A test binary that never calls the suite prints nothing: require the
lines, do not just forbid the bad ones.

Use `isolationtest.Check` to get the results as values.

## Testing users of a platform

`isolationtest.NewFake` is a platform in memory. It runs nothing and isolates
nothing. `Write`, `Exit`, `Change`, `Break`, `Disconnect` and `Fail` let a test
decide what happens. The fake has both optional interfaces; `Basic` returns it
without them, to test what a caller does with an older platform or a wrapper.
