# workload/docker

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/workload/docker.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/workload/docker)

Isolated workloads on a Docker Engine: an `isolation.Platform` of
[workload/isolation](../isolation/README.md) over the Engine's HTTP API. A
workload reaches one gateway and nothing else, or, without a network, nothing
at all; the platform checks that before the workload has a process, refuses
when it cannot be shown, and stops the workload when it can no longer be
confirmed.

Programs need no proxy settings. Their names resolve, through DNS served by the
gateway, to a relay beside them, which carries each connection to the gateway
together with the address it was opened to.

## Install

```sh
go get github.com/aurimasniekis/go-x/workload/docker@latest
```

## Usage

```go
p, err := docker.New(
  docker.Engine{URL: "http://engine.example.com:2376", Client: mtlsClient},
  docker.Gateway{Address: gatewayAddress, ServerName: "gateway.example.com", RootsPEM: roots},
  binaries, // bootstrap.BinaryProvider
)
if err != nil {
  return err
}
in, err := p.Prepare(ctx, isolation.Launch{
  ID: "build-42", Generation: 1, Image: "alpine:3", Command: []string{"wget", "-qO-", "http://example.com"},
  DNS: true, GatewayToken: tokenForThisWorkload,
  // network.no_host cannot be shown, so it has to be waived.
  Profile: isolation.Profile{Waive: map[isolation.Guarantee]string{
    isolation.NoHost: "the hosts of our engines set rp_filter",
  }},
})
if err != nil {
  return err // *isolation.RefusedError when the isolation cannot be shown
}
defer in.Close(ctx)
if err := in.Start(ctx); err != nil {
  return err
}
code, err := in.Wait(ctx)
```

**With a gateway, `network.no_host` is never reported enforced, so a profile
has to waive it.**
The workload has no route to the engine's host, but a socket bound to its
interface needs none. The preflight tries that: where the host answers
(`rp_filter` 0), the guarantee is **missing**. Where it does not, it is
**partial**, because broadcast and multicast datagrams may still arrive, which
no probe tries, and this module does not read the setting that decides it.
Before you waive it, set `net.ipv4.conf.all.rp_filter` to 1 or 2 on the
engine's host, or make sure that nothing there that a workload may reach listens
on UDP on all addresses.

A waiver covers only what could not be shown. **What an attempt reached refuses
the workload also with its guarantee waived.** `WithAcceptReached` accepts it,
together with the waiver, and logs a warning; it takes `network.no_host`,
`network.no_metadata` and `host.no_vsock`:

```go
docker.WithAcceptReached(isolation.NoHost) // a workload can send datagrams to the host's services
```

The gateway is the application's: a `relay.Listener` of
[network/relay](../../network/relay/README.md) that checks the token of every
stream, decides by the name what may be reached, and answers DNS.

## A gateway without a network interface

`WithSocketRelay` gives a workload with a gateway no network interface besides
the loopback:

```go
p, err := docker.New(engine, gateway, binaries, docker.WithSocketRelay())
```

The relay listens on `127.0.0.1` in the workload's namespace and reaches the
gateway through a Unix socket that a second helper, the pipe, serves from a
volume. The pipe is an ordinary container on the uplink, without the token and
without the workload's files. `Prepare` and `Validate` are called as before.
The binaries have to be `workload/bootstrap` 0.4.0 or newer.

What is gained:

- `network.no_host` is enforced, so a profile needs no waiver and the engine's
  host needs no `rp_filter` setting: without an interface there is no link for
  a datagram of any kind.
- No network is made for a workload, and no subnet of the pool is taken.
- `curl`, `git` and other programs still need no proxy settings.

What changes, and what can break:

- The relay's ports, 80 and 443 unless `Launch.Ports` says otherwise, and port
  53 with DNS, are taken on the workload's loopback.
- The names that the workload resolves through the gateway point to
  `127.0.0.1`. A program that refuses a loopback address for a remote name, or
  binds all addresses on one of those ports, does not work.
- `Launch.Subnet` is refused.
- One more container runs for each workload, limited to 512 MiB of memory where
  the engine can limit memory.
- A workload has at most 512 connections to the gateway at once, DNS lookups
  included; further ones are closed.
- One connection has a TCP window of about 128 KiB to the gateway: calculated,
  about 1 Gbit/s at 1 ms round trip and 50 Mbit/s at 20 ms.
- The limit on connections and 256 KiB for each TCP buffer of the pipe keep
  unread downloads within its memory: measured on Docker Engine 28.0.4, 511
  stalled downloads held 260 MiB of the 512 MiB, about 521 KiB each. Both
  directions stalled at once is calculated only. What is not covered is in
  [isolation](docs/isolation.md).
- The workload's namespace allows every user to bind ports below 1024
  (`net.ipv4.ip_unprivileged_port_start=0`), which the relay needs.

**The engine does not prevent a network from being attached later**, as for a
workload without a network, below: the platform detects it and stops the
workload.

## Without a network

`PrepareNoNetwork` makes a workload that reaches nothing, not even the
gateway, which need not run. It needs no waiver:

```go
in, err := p.PrepareNoNetwork(ctx, isolation.Launch{
  ID: "build-43", Generation: 1, Image: "alpine:3", Command: []string{"make"},
  // No Ports, DNS, Subnet or GatewayToken: they are refused.
})
```

The workload is in the network namespace of a container in network mode
`none`, with only the loopback, and `127.0.0.1` as its resolver. There is no
network, relay or token. The report has `NoNetwork` set, no finding of the
gateway, and `network.no_host` enforced.

**The engine does not prevent a network from being attached later.** It refuses
to connect one to such a container, but not after `none` was disconnected from
it. The platform reads back that nothing is attached and breaks the workload on
the engine's event, but between the change and the stop the workload can use
the network. Only someone who can call the Engine API can do this.

## Following the output

The instances are an `isolation.LogFollower`:

```go
if f, ok := in.(isolation.LogFollower); ok {
  err = f.FollowLogs(ctx, os.Stdout, os.Stderr) // until the workload ends
}
```

A call writes at most `WithLogLimit` bytes (16 MiB) and then returns
`ErrTooLarge`. The engine keeps one file of `WithEngineLogSize` (16 MiB) for
the workload; what it rotated away before it was read is not seen, and nothing
says so.

## Guides

- [Running workloads](docs/running.md): the engine, the gateway, what is
  created, errors and cleanup.
- [What is checked](docs/isolation.md): the guarantees, the evidence for them,
  the refusals and the limits.

## Compatibility

The states are those of `isolation.Support`. Only what ran in CI is
"verified". Without `WithSocketRelay`, `network.no_host` is at most partial with
a gateway. The table is of workloads with a gateway and without
`WithSocketRelay`; the other kinds follow it.

| Engine | State | Basis |
| ------ | ----- | ----- |
| Rootful Engine 28.0.4 on Linux, amd64 | verified | CI, 2027-01-02: the integration suite on a hosted runner, without the tests of the row below, which start an engine of their own |
| Rootful Engine 29.10.2 on Linux, amd64, in a container | verified | CI, 2027-01-02: the tests with an engine of their own only: the ways to a vsock socket, bound sockets to its host, a metadata address, and a killed daemon with and without live-restore |
| Rootful Engine on Linux, other versions from 28.0.0 | implemented but unverified | not run in CI |
| Rootless Engine on Linux, 28.0.0 or newer | implemented but unverified | the integration suite passed by hand on 29.7.2, amd64, on 2027-01-02, without the tests that need an engine of their own |
| Engine on another machine, over TCP | implemented but unverified | the suite reaches its engine through a TCP endpoint and shares no files, but on the same machine |
| Engine in a virtual machine (Docker Desktop and others) | experimental | never run |
| Engine older than 28.0.0 | incompatible | refused: no isolated gateway mode |
| Engine without seccomp | incompatible | refused: nothing would refuse vsock sockets |
| Runtime other than `runc` | unsupported | refused |
| Windows containers, architectures other than amd64 and arm64 | unsupported | refused |
| Other APIs that resemble the Engine's | unsupported | never run |

| Kind of workload | State | Basis |
| ---------------- | ----- | ----- |
| Without a network, rootful Engine 28.0.4, amd64 | verified | CI, 2027-01-02: the integration suite on a hosted runner |
| Without a network, rootful Engine 29.10.2, amd64, in a container | verified | CI, 2027-01-02: the try of the engine's host with `rp_filter` 0 only |
| Without a network, every other engine | implemented but unverified | not run in CI |
| With `WithSocketRelay`, rootful Engine 28.0.4, amd64 | verified | CI, 2027-01-02: the integration suite on a hosted runner |
| With `WithSocketRelay`, rootful Engine 29.10.2, amd64, in a container | verified | CI, 2027-01-02: the try of the engine's host with `rp_filter` 0 and a killed daemon without live-restore only |
| With `WithSocketRelay`, every other engine, rootless ones among them | implemented but unverified | not run in CI |

The runs in CI are on rootful engines with seccomp and, on the hosted runner,
AppArmor. SELinux has not run: whether an enforcing engine lets the relay and
the pipe of `WithSocketRelay` use their socket is not known.

arm64 has not run anywhere. A report of the platform says
`implemented_unverified` for the verified engines too: the platform does not
record what ran where.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
