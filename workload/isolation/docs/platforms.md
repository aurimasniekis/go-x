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

- Every method that fails leaves nothing behind.
- `Prepare` creates everything but the workload's process, reads back what it
  created and probes it, and refuses when the report does not pass
  `Launch.Profile`.
- `Start` repeats the checks that can have changed. When one fails it returns a
  `*RefusedError`, runs nothing and removes the instance.
- When a guarantee stops holding, stop the workload first, then close
  `Broken`.
- Put the workload ID and the generation into the names and labels of every
  object. Two generations share none, and preparing a generation that exists
  fails.
- `Sweep` asks `keep` about every workload generation it finds, removes the
  others and returns how many those were.
- Open injections with the platform of the **image**, not of your process, and
  move the content with `Blob.Transfer`, which checks size and checksum.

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
