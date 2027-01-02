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
"verified". In every state `network.no_host` is at most partial with a
gateway. The states are of workloads with a gateway: workloads without a
network are implemented but unverified on every engine.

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

arm64 has not run anywhere. A report of the platform says
`implemented_unverified` for the verified engines too: the platform does not
record what ran where.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
