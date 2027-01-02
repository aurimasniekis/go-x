# workload/isolation

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/workload/isolation.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/workload/isolation)

Names the guarantees an isolated workload needs, reports how well each one
holds, and refuses without them. It also has a probe that tries them, the
contract of the platforms that start workloads, and a suite that tests a
platform against that contract. Standard library only.

It isolates nothing by itself, and this module ships no platform that does.

## Install

```sh
go get github.com/aurimasniekis/go-x/workload/isolation@latest
```

## Usage

A report has one finding per guarantee. The zero `Profile` demands all of them:

```go
report, err := platform.Validate(ctx, isolation.Profile{})
if refused, ok := errors.AsType[*isolation.RefusedError](err); ok {
    for _, p := range refused.Problems {
        log.Println(p.Guarantee, p.Reason, p.Remedy)
    }
}
```

A guarantee counts only when it is `enforced` and was read back from the
platform's configuration or tried by a probe with a positive control taken before and
after. A version
number alone never counts, and neither does silence. To do without one, say
why; the reason shows in every report:

```go
profile := isolation.Profile{Waive: map[isolation.Guarantee]string{
    isolation.NoVsock: "bare metal without a hypervisor",
}}
```

A workload that needs no network runs on a platform that is also an
`isolation.NoNetworkPlatform`. Its report has `NoNetwork` true, and `Check`
then demands no `gateway.*` guarantee and refuses a finding for one:

```go
offline, ok := platform.(isolation.NoNetworkPlatform)
if !ok {
    return errors.New("this platform cannot run a workload without a network")
}
instance, err := offline.PrepareNoNetwork(ctx, launch) // no Ports, DNS, Subnet or GatewayToken
```

An instance that is an `isolation.LogFollower` streams its output with
`FollowLogs`. A wrapper that embeds the `Platform` or `Instance` interface
hides these; one that embeds a concrete platform brings the new methods along,
past what the wrapper adds.

A platform closes `Broken` when the isolation of a running workload is lost or
cannot be confirmed. `Wait` then matches `isolation.ErrBroken`, and also
`isolation.ErrStopUnconfirmed` when the workload may still run.

## Packages

| Package | What it is |
| ------- | ---------- |
| `isolation` | Guarantees, reports, refusals, `Platform` and `Instance` |
| `isolation/probe` | Tries TCP, UDP, DNS, raw, packet and vsock sockets, sockets tied to an interface, routes and interfaces |
| `isolation/isolationtest` | Conformance suite for platforms, and an in-memory fake |

## Guides

- [Guarantees and refusals](docs/guarantees.md): what each name promises, and
  how a report is judged.
- [Probing](docs/probe.md): targets, controls, verdicts and their limits.
- [Writing a platform](docs/platforms.md): the contract and the conformance
  suite, including what "not verified" means in a build.

## Limits

- A report is only as true as the platform that fills it in. `Report.Check`
  judges what it is told.
- A probe shows what it tried: those addresses, ports and socket calls, at that
  moment.
- A UDP target that gets no answer does not show that no datagram left.
- A timeout counts as blocked only with at least 1500 ms for the attempt, so
  that one lost packet does not explain it.
- Ordinary connections miss a socket tied to an interface, and the `vsock`
  kind misses the 32-bit entry and `io_uring`: use `bound_udp` and `vsock_any`
  for the host, or `bound_connect` and `udp` where the host routes back to the
  workload.
- A bound probe judges the network as it is while it runs: start it when the
  workload's and the host's addresses are ready.
- The bound kinds do not try broadcast or multicast; see the host's settings in
  the probing guide.
- A refused connection shows nothing, so a platform whose filter rejects
  instead of dropping needs other evidence than the probe.
- The raw, packet, vsock, route and bound checks need Linux; elsewhere they are
  unknown, which refuses.
- The conformance suite tests how a platform behaves, not that its isolation
  holds.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md). The guarantee names do not change:
callers store them.
