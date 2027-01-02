---
title: Running workloads on a Docker Engine
weight: 10
summary: "What the platform needs from the engine and the gateway, what it creates, its errors and its cleanup."
---

## The engine

Pass the base URL of the Engine API and, unless plain HTTP will do, the
`*http.Client` that reaches it. Give no client timeout: the platform bounds its
own calls ([`WithCallTimeout`](../options.go)), and some of its requests stay
open as long as a workload runs. For a Unix socket the client dials the socket
and the URL is any HTTP URL, such as `http://docker`:

```go
client := &http.Client{Transport: &http.Transport{
  DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
    return (&net.Dialer{}).DialContext(ctx, "unix", "/var/run/docker.sock")
  },
}}
```

Nothing of the engine's host is mounted, and the platform shares no file with
it, so a remote engine works like a local one. Whoever can call the API
controls every workload on the engine.

The engine pulls an image it does not have, without credentials. For a private
registry, pull the image yourself before `Prepare`.

A preflight also runs a throwaway container of the helper binary without a
seccomp filter and without a network, before and after the probe: it is the
control that shows the kernel can make a vsock socket. An authorization plugin
that forbids `seccomp=unconfined` makes the preflight fail. No container of a
workload runs without the platform's profile.

It needs seccomp and the `runc` runtime. Every container of a workload runs with
the platform's copy of Docker's default seccomp profile, not with a default
profile that the engine was given; where that one is stricter, workloads can do
more than other containers of the engine. `Capabilities` has a note, and a
preflight logs a warning, when the engine says that its profile is not the built
in one. The platform limits processes, log
size and, if asked, memory; see
[what is checked](isolation.md#limits-on-what-a-workload-uses).

## The gateway

Workloads [without a network](isolation.md#without-a-network) need none: it does
not have to run, although `New` still wants its address and roots.

The containers of the engine must reach one TCP port of the gateway, over the
network that [`WithUplinkNetwork`](../options.go) names (`bridge`). With a
rootless engine the host is usually reached at one of its network addresses,
not at a bridge address. A loopback address is refused.

The gateway is a `relay.Listener` of `network/relay`. It has to

- check the token of every stream, and refuse the ones it does not know;
- serve the DNS service, also for workloads with `Launch.DNS` false:
  `Prepare` sends one query through the relay to learn that the gateway
  accepts the token (a server failure means that it does not);
- answer allowed names with the address the query arrived at
  (`Conn.LocalAddr`), so that the connection comes to the relay;
- decide what to do with a connection by what is in it, such as the TLS server
  name or the HTTP `Host`, never by an address.

## The helper binary

Build `workload/bootstrap` for the architecture of the engine and pass it as a
`bootstrap.BinaryProvider`. The platform imports it once as an image named
`<prefix>-helper:<checksum>`. It stays, also after `Close` and `Sweep`, and
each new version of the binary adds one. To remove the helper images that no
container uses, of every prefix:

```sh
docker image prune --all --filter label=com.github.aurimasniekis.go-x.docker.binary
```

The next `Prepare` imports its own again.

## What is created

For each workload generation, all named and labelled with the prefix:

| Object | Purpose |
| ------ | ------- |
| network | internal, isolated gateway mode for IPv4 and IPv6, no IPv6, its own /29 |
| relay container | on that network and the uplink; forwards no packet; holds the token |
| holder container | holds the workload's network namespace; its resolver is the relay |
| workload container | shares the holder's namespace; no process until `Start` |
| two volumes | the injected files, and the relay's configuration |

With [`WithSocketRelay`](isolation.md#with-a-pipe) there is no network, and
instead:

| Object | Purpose |
| ------ | ------- |
| pipe container | on the uplink; serves the socket and carries it to the gateway; no token |
| relay container | in the holder's namespace, listening on `127.0.0.1`; holds the token |
| holder container | network mode `none`; holds the workload's network namespace |
| workload container | shares the holder's namespace; no process until `Start` |
| three volumes | the injected files, the relay's configuration, and the socket |

The pipe has a stop timeout of ten seconds, above the five in which it ends its
connections. Each generation has its own pipe and volume.

Without a network there are only the holder, the workload's container and, if
something is mounted, one volume with the container that fills it.

No container is privileged, gets a capability, uses the host's network or has a
restart policy. The helpers run with a read-only root as an unprivileged user.
The workload runs as `Launch.User`, or the image's user, with every capability
dropped and `no-new-privileges`, so programs that need a capability fail.

`Launch.Inject` files are mounted read-only from a volume; one with `Copy` is
written into the container instead. The logs use the `json-file` driver,
whatever the engine's default is.

Subnets come from `10.213.0.0/16`; choose another pool with
[`WithSubnetPool`](../options.go) if that one is in use.

## Following the output

The instances are an `isolation.LogFollower`: `FollowLogs` writes the output so
far and what comes, to one writer for each stream, until the workload has ended.
It fails before `Start` and after `Close`; the
[limits](isolation.md#limits) of the engine's log apply.

## Errors

| Error | Meaning |
| ----- | ------- |
| `*isolation.RefusedError` | a guarantee of the profile cannot be shown, or an object is not as asked for |
| `ErrInvalidLaunch` | the launch cannot be run |
| `ErrExists` | the generation has objects already; close it or sweep |
| `ErrGatewayToken` | `Launch.GatewayToken` is missing, failed or gave no usable token |
| `ErrState` | such as a second `Start`, or `FollowLogs` before it |
| `ErrTooLarge` | more output than `WithLogLimit` |
| `*EngineError` | the engine answered with an error |
| `isolation.ErrBroken` | from `Wait`: the isolation was lost or could not be confirmed |
| `isolation.ErrStopUnconfirmed` | from `Wait`, with `ErrBroken`: the workload may still run; sweep later |

`Prepare` and `Start` that fail remove what they created. `Close` also works
with a context that has ended. It removes the objects before it waits for
anything else; one that fails can be called again.

## The token

`Launch.GatewayToken` is asked once by `Prepare` and again after two thirds
of the token's lifetime. It goes into the relay's volume, which the workload
cannot see. When the token has expired and no new one can be had, the relay
gets an empty one and opens no more streams; connections that are open stay
open, so end them at the gateway.

## After a crash

Objects stay when a process dies, and with them the token, which stays in the
relay's volume until `Sweep` removes it. Let tokens expire. At the next start, call `Sweep` with a
function that says which generations are still wanted:

```go
removed, err := p.Sweep(ctx, func(id string, generation int64) bool {
  return store.IsRunning(id, generation)
})
```

`Sweep` does not reconnect to running workloads: a process that did not prepare
a workload cannot watch it. Two programs that share an engine need different
prefixes ([`WithNamePrefix`](../options.go)), or they remove each other's
objects.
