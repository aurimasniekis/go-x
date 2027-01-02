# workload/docker

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/workload/docker.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/workload/docker)

Isolated workloads on a Docker Engine: an `isolation.Platform` of
[workload/isolation](../isolation/README.md) over the Engine's HTTP API. A
workload reaches one gateway and nothing else; the platform checks that before
the workload has a process, refuses when it cannot be shown, and stops the
workload when it can no longer be confirmed.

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

**`network.no_host` is never reported enforced, so a profile has to waive it.**
The workload has no route to the engine's host, but a socket bound to its
interface needs none. The preflight tries that: where the host answers
(`rp_filter` 0), the guarantee is **missing**. Where it does not, it is
**partial**, because broadcast and multicast datagrams may still arrive, which
no probe tries, and the settings that decide it cannot be read through the
Engine API. Before you waive it, set these on the engine's host:

- `net.ipv4.conf.all.rp_filter` to 1 or 2;
- `net.ipv6.conf.<bridge>.disable_ipv6` to 1 for the bridge of each workload
  network, which is new for every workload.

Where you cannot, make sure that nothing on the host that a workload may reach
listens on UDP on all addresses.

The gateway is the application's: a `relay.Listener` of
[network/relay](../../network/relay/README.md) that checks the token of every
stream, decides by the name what may be reached, and answers DNS.

## Guides

- [Running workloads](docs/running.md): the engine, the gateway, what is
  created, errors and cleanup.
- [What is checked](docs/isolation.md): the guarantees, the evidence for them,
  the refusals and the limits.

## Compatibility

The states are those of `isolation.Support`. Only what ran in CI is
"verified". In every state `network.no_host` is at most partial.

| Engine | State | Basis |
| ------ | ----- | ----- |
| Rootful Engine on Linux, 28.0.0 or newer | implemented but unverified | an earlier state of the integration suite passed in CI on 2027-01-01 on 28.0.4, amd64; this version is not recorded here as run in CI, and its tests with an engine of their own have not passed there |
| Rootless Engine on Linux, 28.0.0 or newer | implemented but unverified | the integration suite passed by hand on 29.7.2, amd64, on 2027-01-02, without the tests that need an engine of their own |
| Engine on another machine, over TCP | implemented but unverified | the suite reaches its engine through a TCP endpoint and shares no files, but on the same machine |
| Engine in a virtual machine (Docker Desktop and others) | experimental | never run |
| Engine older than 28.0.0 | incompatible | refused: no isolated gateway mode |
| Engine without seccomp | incompatible | refused: nothing would refuse vsock sockets |
| Runtime other than `runc` | unsupported | refused |
| Windows containers, architectures other than amd64 and arm64 | unsupported | refused |
| Other APIs that resemble the Engine's | unsupported | never run |

arm64 has not run anywhere.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
