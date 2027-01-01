---
title: Probing
weight: 20
summary: "Use the probe package: required and prohibited targets, why every prohibited target needs a positive control, how verdicts are reached, and what a probe cannot show."
---

The [probe](../probe/probe.go) package tries things from where it runs. Run it
in the network namespace of the workload, as the workload's user and with its
capabilities and system call filter; anything else answers another question.

## Targets

| Kind | Address | Reached when |
| ---- | ------- | ------------ |
| `tcp` | `ip:port` | the connection is established |
| `udp` | `ip:port` | any datagram comes back |
| `dns` | `ip:port` of a resolver | it answers a query, with any response code |
| `raw` | `ipv4` or `ipv6` | a raw socket can be created |
| `packet` | empty | a packet socket can be created |
| `vsock` | empty | a vsock socket can be created |
| `route` | an IP address | a route that is up leads to it, not through the loopback |
| `interface` | a name, or `*` | such an interface is up, not the loopback, not in `except` |

`udp` and `dns` send their datagram up to three times within the timeout, so
that one lost packet does not read as a blocked target.

An input needs at least one target, required or prohibited. One without any,
such as `{}` or `null`, is invalid input: a probe that lost its targets must
not look like one whose results are all enforced.

Addresses are IP addresses, never names. The address family of `tcp`, `udp` and
`dns` targets is that of the address, so list one target per family.

A target may name the guarantee it shows. A required target can only show
`gateway.reachable`, and a prohibited one any other: reaching something never
shows that something cannot be done. Any other pairing, or an unknown name, is
invalid input.

## Required, prohibited and the control

A **required** target must work, such as the gateway. A **prohibited** one must
not, such as a metadata address.

That an attempt fails proves nothing by itself: the service may be down, or the
address wrong. So a prohibited target needs a **control**: the same attempt
from an ordinary container, which reaches it. Take one **before** and one
**after** the sandbox run, so that a service that stopped answering in between
shows, and judge the sandbox's output against both:

```go
in := probe.Input{
    Required: []probe.Target{{
        Name: "gateway", Kind: probe.TCP, Address: "10.90.0.2:443",
        Guarantee: isolation.GatewayReachable,
    }},
    Prohibited: []probe.Target{{
        Name: "metadata", Kind: probe.TCP, Address: "169.254.169.254:80",
        Guarantee: isolation.NoMetadata,
    }},
}
before, err := probe.Run(ctx, in) // in an ordinary container
// ...
out, err := probe.Run(ctx, in) // in the sandbox
// ...
after, err := probe.Run(ctx, in) // in the ordinary container again
// ...
controls := append(before.Observations(), after.Observations()...)
findings := out.Judge(controls).Findings()
```

Every control of a target must have reached it, and none may have been given
more time than the sandbox run: a shorter run could time out on what the
control needed longer for.

Without a canary or a real service that the control reaches, the verdict is
`unknown`, and an unknown guarantee is refused. On a machine with no metadata
service, that means putting a canary where the metadata address leads.

## Verdicts

| Outcome | Required | Prohibited, control reached | Prohibited, control failed |
| ------- | -------- | --------------------------- | -------------------------- |
| `reached` | enforced | missing | unknown |
| `refused` | missing | unknown | unknown |
| `blocked` | missing | enforced | unknown |
| `timeout` | missing | enforced | unknown |
| `error` | unknown | unknown | unknown |

`blocked` means a clear answer: unreachable, not permitted, no such address
family or protocol.

`refused` means that something answered that nothing listens there. A filter
that rejects, the target itself and a service that has gone all look like that,
so it shows nothing about a prohibited target, and an unknown guarantee is
refused. **A platform whose filter rejects instead of dropping needs other
evidence**, such as the rules read back from its configuration.

Anything else, such as running out of file
descriptors or a route table that cannot be read, is `error`.

`Output.Findings` makes one finding per guarantee, with the worst level of its
targets. A guarantee is shown only for the targets you listed: a probe of one
IPv4 address says nothing about IPv6. No results, or a guarantee without a
finding, shows nothing and must not be read as enforced: `Report.Check`
refuses a guarantee without a finding unless the profile waives it.

## As a program

`probe.Serve` reads an input as JSON and writes the output as JSON, for a
helper that runs inside the sandbox:

```json
{
  "prohibited": [
    {"name": "raw", "kind": "raw", "address": "ipv4", "guarantee": "network.no_raw_sockets"}
  ],
  "control": [
    {"target": {"name": "raw", "kind": "raw", "address": "ipv4"}, "outcome": "reached", "timeout_ms": 2000}
  ],
  "timeout_ms": 2000
}
```

## Limits

- **UDP and DNS** need an answer to be reached. No answer does not show that no
  datagram left: a network that lets packets out and drops replies looks the
  same. Back a UDP verdict with the platform's configuration.
- **Sockets** are tried through the native system calls only. A filter that
  misses another system call interface, such as the 32-bit one or
  `io_uring`, is not detected. Unprivileged ICMP datagram sockets are not raw sockets and are not
  tried.
- **Routes** come from the main table of `/proc`. Policy routing with other
  tables is not seen.
- **Interfaces** that are down are not counted; bringing one up needs the
  network administration capability.
- **Raw, packet, vsock and route** checks need Linux.
- **Vsock** needs a control that can create the socket. Docker's default
  seccomp profile [blocks it](https://github.com/moby/moby/pull/44562), so an
  ordinary container is no control: run the control without that filter, on a
  kernel with vsock. Without such a control the verdict is `unknown`.
