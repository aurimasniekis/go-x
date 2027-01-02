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
reads these lines from `go test -json` and fails unless every rule of
`isolationtest.Rules` says `verified`. A test binary that never calls the suite
prints nothing: require the lines, do not just forbid the bad ones.

Use `isolationtest.Check` to get the results as values.

## Testing users of a platform

`isolationtest.NewFake` is a platform in memory. It runs nothing and isolates
nothing. `Exit`, `Change`, `Break`, `Disconnect` and `Fail` let a test decide
what happens.
