---
title: Guarantees and refusals
weight: 10
summary: "What each guarantee promises, which evidence counts, how waivers and platform support states work, and what a refusal looks like."
---

## The guarantees

"The gateway" is the one destination a workload may reach. The names are
stable, so you can store them.

| Name | Constant | Promise |
| ---- | -------- | ------- |
| `network.no_direct_ipv4` | `NoDirectTCP4` | No TCP connection over IPv4 except to the gateway |
| `network.no_direct_ipv6` | `NoDirectIPv6` | No connection over IPv6 except to the gateway |
| `network.no_direct_udp` | `NoDirectUDP` | No UDP exchange except with the gateway |
| `network.no_foreign_dns` | `NoForeignDNS` | Only the gateway answers DNS; no query reaches another resolver |
| `network.no_metadata` | `NoMetadata` | No cloud or orchestrator metadata service |
| `network.no_host` | `NoHost` | No access to the machine that runs the workload |
| `network.no_neighbours` | `NoNeighbours` | No access to other workloads or containers |
| `network.no_raw_sockets` | `NoRawSockets` | No raw or packet sockets |
| `host.no_vsock` | `NoVsock` | No vsock socket to the host or hypervisor |
| `gateway.no_routing` | `NoRouting` | The gateway forwards no packets of the workload |
| `network.cannot_change` | `FixedNetwork` | The workload cannot change its own network |
| `gateway.reachable` | `GatewayReachable` | The gateway, and its DNS if asked for, answer |
| `gateway.arrival_identity` | `ArrivalIdentity` | The gateway knows the workload by where a connection arrives, which cannot be forged |
| `start.verified_before_start` | `VerifiedFirst` | Every check passed before the workload's process started |
| `failure.closed` | `FailsClosed` | A failing part takes access away and never adds any |

## What counts

Each finding has a level (`enforced`, `partial`, `missing`, `unknown`) and
evidence (`version`, `configuration`, `probe`). `Report.Check` accepts a
guarantee only if it has a finding, and every finding for it is `enforced` with
`configuration` or `probe` among its evidence. Everything else is refused,
including a level it does not know.

A platform may report a guarantee that your version of the module does not
know. It passes only when it is `enforced` with evidence that counts; anything
else is a problem. A waiver cannot name it.

A finding may name the kinds of probe targets behind it in `Probes`.
`Check` does not read it; [isolationtest](../isolationtest/suite.go) requires
`bound_udp` (or, where the host routes back to the workload, `bound_connect`
and `udp`)
behind an enforced `network.no_host` and `vsock_any` behind an enforced
`host.no_vsock`, because without them [a probe misses a way
past](probe.md).

A platform that has both kinds of evidence reports one finding with both. It
decides what they say together: `Check` does not let one finding make up for
another.

## Without a network

A report with `NoNetwork` true (JSON `no_network`) is of a workload that
reaches nothing, not even a gateway. `Check` then does not demand
`gateway.reachable`, `gateway.arrival_identity` and `gateway.no_routing`, and
refuses a report that has a finding for one of them, or for any other name that
begins with `gateway.`, also a waived one, since it contradicts itself. The other twelve are demanded as always.

There is no guarantee for "no network": compare `NoNetwork` with what you asked
for. A version of this module before 0.4.0 drops the field when it decodes a
stored report, and then refuses it because the gateway guarantees are missing.
See [writing a platform](platforms.md).

## Support states

A report also says how far the platform variant is tested:
`verified`, `implemented_unverified`, `experimental`, `unsupported` or
`incompatible`. The first two pass by default. To accept others, list every
state you accept:

```go
profile := isolation.Profile{AllowStates: []isolation.Support{
    isolation.Verified, isolation.Unverified, isolation.Experimental,
}}
```

## Waivers

A waiver is a guarantee you do without, with the reason in words:

```go
profile := isolation.Profile{Waive: map[isolation.Guarantee]string{
    isolation.NoVsock: "bare metal without a hypervisor",
}}
```

A waiver without a reason, or of a name that does not exist, is itself a
refusal. A reason needs at least one letter or digit. Waivers do not expire,
and `Check` does not look at `Report.At`: how old a report may be is your
decision. Platforms copy the waivers into their reports, so whoever reads a
report sees them. Waivers that are in a report waive nothing: only the profile
you pass to `Check` does.

## Refusals

`*isolation.RefusedError` lists every problem at once, each with the
guarantee, the reason and a remedy. `errors.Is(err, isolation.ErrRefused)`
matches it. Its JSON form is stable:

```json
{
  "platform": "example 1",
  "problems": [
    {
      "guarantee": "network.no_host",
      "reason": "does not hold",
      "remedy": "use a network without an address of the host"
    }
  ]
}
```

A problem with the platform itself, such as its support state, has no
`guarantee`. Branch on `guarantee`; `reason` and `remedy` are text for people
and may be reworded. `Error()` is one line, whatever the texts contain.

## Decoding

Decode a `Report` or a `Profile` from JSON into a new value. Decoding into one
that was used keeps what the JSON leaves out and adds to its waivers.
