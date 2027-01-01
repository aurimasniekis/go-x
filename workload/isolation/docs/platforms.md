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
  your own when that context has ended.
- `Prepare` creates everything but the workload's process, reads back what it
  created and probes it, and refuses when the report does not pass
  `Launch.Profile`.
- `Start` repeats the checks that can have changed. When one fails it returns a
  `*RefusedError`, runs nothing and removes the instance. A second `Start`
  returns an error and leaves the running workload alone.
- Close `Broken` when the isolation is lost **or can no longer be confirmed**,
  for example when the engine cannot be reached. Stop the workload first; what
  you cannot remove waits for `Sweep`. `Wait` then returns an error that says
  why and matches `isolation.ErrBroken`.
- Put the workload ID and the generation into the names and labels of every
  object. Two generations share none, and preparing a generation that exists
  fails.
- `Sweep` asks `keep` about every workload generation it finds, removes the
  others and returns how many those were.
- Open injections with the platform of the **image**, not of your process, and
  move the content with `Blob.Transfer`, which checks size and checksum.
- `Launch.GatewayToken` gives the token with which **your** relay authenticates
  the workload to the gateway; call it again to renew. It must never reach the
  workload (environment, files, labels, command) nor logs, errors or reports. If
  you need it, refuse a nil value in `Prepare`; if not, ignore it.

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
            Breaks:   []isolationtest.Change{{Name: "the gateway gone", Apply: engine.stopGateway}},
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
| `broken` | `Objects`, `Workload`, `Breaks` |
| `generations` | `Objects` |
| `sweep` | `Objects`, `Workload`, `Restart` |
| `target` | `Foreign` |
| `gateway-token` | `Objects`, `Visible` |

Set `NeedsToken` if the platform needs `Launch.GatewayToken`. Do not call
`t.Parallel` in the function that returns the fixture.

## What the suite cannot show

- That the isolation holds: that is what probes against a real system are for.
- That `Sweep` removes the remains of a `Validate` that crashed. There is no
  hook that crashes one, so test it against your system.
- That cleanup reports what it could not remove.
- A gateway token in a place that no hook and no method shows, such as the
  platform's own logs.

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
nothing. `Exit`, `Change`, `Break` and `Fail` let a test decide what happens.
