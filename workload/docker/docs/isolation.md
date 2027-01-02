---
title: What is checked on a Docker Engine
weight: 20
summary: "The order of a start, the evidence for each guarantee, what is refused, how changes are found, and the limits."
---

## The order of a start

This is the order with a gateway; [with a pipe](#with-a-pipe) some steps differ,
and [without a network](#without-a-network) it is shorter.

1. The preflight, cached for ten minutes per engine
   ([`WithPreflightTTL`](../options.go)): the platform creates a network, relay,
   holder and probe as for a workload, and listeners outside, on the host side
   of a network and on a neighbouring network. An ordinary container has to
   reach each listener, and the probe in the holder's namespace must not. The
   probe also sends from sockets that are tied to an interface (`bound_udp`),
   which need no route: to the engine's host, to the listeners on other
   networks and to a metadata address. It tries every way to a vsock socket
   (`vsock_any`), and the control for that runs without a seccomp filter and
   without a network. `Validate` runs the preflight afresh and returns the
   report. A kept preflight is dropped before its time when a workload breaks,
   when the engine's event stream ends, and when the engine is another one,
   says something else of itself or has made its default network anew.
2. `Prepare` creates the network, volumes, relay, holder and the workload's
   container, which is not started.
3. A probe in the holder's namespace has to reach the relay and get an answer
   from the gateway through it.
4. The platform starts watching the engine's events and reads every object
   back.
5. `Start` reads back and probes again, sees that the workload's container has
   still had no process, starts it and looks at its networks once more.

A start by somebody else breaks the workload: one that is found before
`Start` asks the engine, and one that the engine reports by answering that the
container runs already. The Engine API cannot start a container only if it has
not run, so a process that somebody else starts and ends between that last look
and the engine carrying out the request is run again, unnoticed.

A `Start` that fails removes the workload. When that fails too and the engine
had been asked to start it, the workload breaks, and is killed as a broken one
is.

## With a pipe

[`WithSocketRelay`](../options.go) gives a workload with a gateway no network.
The holder is in network mode `none`, with `127.0.0.1` as its resolver and one
kernel setting, `net.ipv4.ip_unprivileged_port_start=0`. The workload and the
relay are in the holder's namespace, where the relay listens on the loopback.
The relay reaches the gateway through a Unix socket in a volume. The pipe, an
ordinary container on the uplink, serves that socket and carries the bytes to
the gateway and back; the TLS connection to the gateway is the relay's.

The volume's directory belongs to the user of the pipe and the relay, with
mode 0700. The pipe mounts it read-write, the relay read-only, and the workload
not at all. The order is: volumes, pipe, holder, relay, workload. The relay is
started only when the pipe says that it listens.

The preflight and every start check what a workload
[without a network](#without-a-network) is checked for, and also that the relay
answers and reaches the gateway. Read back are:

- the holder: exactly `none` attached, and exactly that one kernel setting,
  which is refused everywhere else;
- the relay: in the holder's namespace, with the configuration read-only and
  the socket read-only;
- the pipe: running, on the uplink and no other network, with the socket as its
  only mount, exactly its two [kernel settings](#the-pipes-memory), its memory
  limit and its stop timeout.

The workload breaks when the pipe, the holder or the relay ends, when a network
is connected to or disconnected from the holder, and when the pipe's networks
change. A pipe that ends cannot be reached again, so the workload stops.

Because the holder has no interface, `network.no_host` is enforced and no
waiver is needed. The engine does not prevent a later attach, exactly as
[below](#without-a-network).

### The pipe's memory

A download that the workload does not read, and an upload that the gateway does
not take, stay in the pipe. Three things bound them:

- The pipe carries at most 512 connections at once, DNS lookups included. It
  closes further ones, so a workload that holds 512 open gets no other until one
  ends.
- The pipe's own network namespace has two kernel settings,
  `net.ipv4.tcp_rmem=4096 131072 262144` and
  `net.ipv4.tcp_wmem=4096 16384 262144`. They are the defaults of Linux with
  the maximum lowered from several MiB to 256 KiB: the most that a TCP socket
  holds in each direction, the kernel's overhead included, also while it grows
  its buffers by itself. The host and other containers keep their own values.
- The pipe is limited to 512 MiB, without more swap where the engine limits
  swap. Where the engine cannot limit memory, it has no limit and the preflight
  logs a warning.

The read-back refuses any other kernel setting of the pipe, and an engine that
refuses these two is refused by the preflight.

Calculated, the most for one connection that moves nothing in either direction:

| What | KiB |
| ---- | --- |
| TCP receive buffer | 256 |
| TCP send buffer | 256 |
| send buffer of the Unix socket (`net.core.wmem_default` of the engine's host, 208 on Linux, and a little above) | about 216 |
| the pipe's process | about 64 |
| together | about 800 |

For 512 connections that is about 400 MiB.

Measured, for unread downloads only, on Docker Engine 28.0.4: with 511 of them
stalled the pipe held 260 MiB of its 512 MiB, about 521 KiB each. TCP sockets
held 121 MiB of it (244 KiB each) and the pipe's process 28 MiB. Both
directions stalled at once is calculated only, and uploads that the gateway does
not take are not tested.

The integration test leaves more downloads than the limit unread, and asserts
that the pipe survives, and that it holds at most 768 KiB for each download
that it carries, of which at most 288 KiB in TCP sockets. It logs the measured
values.

A TCP window is what of the buffer the kernel does not count as overhead: about
half of it, 128 KiB, and more where the segments are large. One connection
moves at most a window each round trip, calculated for 128 KiB: about 1 Gbit/s
at 1 ms to the gateway, about 50 Mbit/s at 20 ms. Keep the gateway near the
engine.

What the limits do not cover:

- The platform cannot set `net.core.wmem_default`: a host that raised it makes
  each stalled download cost that much more.
- A connection that the pipe has closed with an upload that the gateway had not
  taken can stay in the kernel for a while, and no longer counts towards the
  512. This is not tested.

A pipe that reaches its memory limit despite this can be ended by the kernel.
An ended pipe breaks the workload, which loses its access and is stopped; the
pipes of other workloads have their own limits.

## Without a network

`ValidateNoNetwork` and `PrepareNoNetwork` make no network, relay or token, and
do not look at the uplink or the gateway. The objects are a holder in network
mode `none` with `127.0.0.1` as its resolver (without that the engine writes the
host's resolver into `/etc/resolv.conf`), the workload's container in the
holder's namespace, and a volume if something is mounted.

1. The preflight, cached apart from the one with a gateway: the listeners and
   their controls as above. The probe in the holder's namespace must reach
   none of them, find no route, and find no interface besides the loopback,
   which the control finds. The host address it tries is the gateway of an
   ordinary network that the preflight makes, and names: Engine 28 does not
   report one that it chose itself. Where the engine reports none,
   `network.no_host` is unknown and the launch is refused.
2. `PrepareNoNetwork` creates the objects, runs the same targets from the
   holder's namespace, starts watching and reads back.
3. `Start` reads back and probes again, starts the workload and looks at the
   holder's networks once more.

The holder's `NetworkSettings.Networks` have to be exactly `none` and the
workload's empty, before the start and at every later read-back.
`HostConfig.NetworkMode` is not enough: it still says `none` after a network
was attached.

**The engine does not prevent that.** It refuses to connect a network to a
container in mode `none`, but after `disconnect none` a `connect` works, also on
a running container. Each of the two raises an event, and any connect or
disconnect of the holder breaks the workload, so that attaching and detaching
between two read-backs is found too. Detecting is not preventing: from the
change until the workload is stopped it can use the network. Whoever can make
the change can call the Engine API, and with that do far more.

The report has no finding of `gateway.reachable`,
`gateway.arrival_identity` or `gateway.no_routing`, and `network.no_host` is
enforced: without an interface there is no link for a datagram of any kind, so
the host's `rp_filter` does not matter.

## Guarantees and evidence

A version is never evidence. Each guarantee needs configuration that was read
back, a probe, or both; `Instance.Report` lists them. A refused connection by
itself proves nothing: it counts when an ordinary container reached the same
target. Every attempt is given five seconds.

Two guarantees are never enforced by configuration alone, and
`Finding.Probes` names what showed them:

- `host.no_vsock` needs the `vsock_any` probe and a control that made the
  socket. On a kernel where not even an unfiltered container can, the finding
  is unknown, which refuses.
- With a gateway and without `WithSocketRelay`, `network.no_host` is never
  enforced. A host that answers a bound socket makes
  it missing; silence leaves it partial, since broadcast and multicast are not
  tried and the platform does not read the host's `rp_filter`. The
  [README](../README.md) says what to set.

A bound socket to a neighbor or to the outside that could not be tried leaves
its guarantee partial. A route to a link-local IPv6 address in the workload's
namespace, which an interface with IPv6 has, makes `network.no_direct_ipv6`
missing.

The bound sockets to the host are tried by the preflight only, so a change of
the host's settings is seen when the preflight is next made
([`WithPreflightTTL`](../options.go)).

A waiver in `isolation.Profile` covers what could not be shown. What an attempt
reached, in the preflight or in the probe of `Prepare` or `Start`, refuses the
workload also with its guarantee waived, and comes first in the finding and in
the refusal. [`WithAcceptReached`](../options.go) accepts it, together with the
waiver, for `network.no_host`, `network.no_metadata` and `host.no_vsock`; the
finding stays missing and a warning is logged. A waiver never changes what is
created, and it does not make the platform accept an object
that differs from what it asked for.

## What is refused

- An engine older than 28.0.0 ([`WithMinimumVersion`](../options.go)), one
  without seccomp, or a runtime other than `runc`.
- A network that is not internal and in isolated gateway mode, has IPv6, has an
  address of the host, another option or another container.
- Host networking or another namespace; a privileged container or an added
  capability or group; another user, seccomp profile or security option; the
  host's process, IPC, UTS, user or cgroup namespace; devices; `tmpfs`.
- Fewer masked or read-only paths than Docker's defaults.
- A mount that was not asked for, of the host (such as the engine's socket) or
  of the relay's volume; published ports; extra hosts or links; a restart
  policy; other limits or another log driver.
- A setting of a container that the platform does not know.
- A second network on the holder; an uplink that is not a bridge network.
  Without a network, a holder with anything but `none` attached, or a workload
  with a network of its own.
- An empty `Launch.Ports` that is not nil; without a network also ports, DNS, a
  subnet or a gateway token.
- A relay that forwards packets, or is on other networks than its two.
- A gateway that cannot be reached or does not accept the token.

## Which objects are the platform's

Every object carries labels with the prefix: the owner, the workload's ID and
generation, and a random value of the `Prepare` that made it. Labels that an
image brings are overwritten. An object counts as the platform's only when all
of them are there and its name matches them. `Close` and a `Prepare` that
fails remove the objects with their own random value only, so they do not take
away those of another `Prepare` of the same generation. `Sweep` leaves what
its function wants, which has to include what is being prepared, and what is
being validated in the same `Platform`.

## After the start

The platform watches the engine's events and reads the objects back every ten
seconds ([`WithCheckInterval`](../options.go)). It closes `Broken` and stops
the workload when a network is attached, the holder or relay ends or is
changed, or the engine stops answering. A change that the engine reports no
event for is found at the next read-back, so it can be in effect that long.

The platform goes on trying to stop a broken workload until it succeeds or
`Close` does. After three failed attempts `Wait` returns
`isolation.ErrStopUnconfirmed`. A process that has died stops nothing: call
`Sweep` when it is back.

A relay that ends because its interface was replaced is started again.

Without a network, and with a pipe, the workload also breaks on any connect or
disconnect event of the holder.

## What the tests show

The integration suite runs the conformance suite of `workload/isolation` on an
engine, and has a workload try: TCP and UDP to a server on another network
(IPv4, and IPv6 where the engine has it), to it as a resolver, to every address
of the host, to a metadata address and to another workload; raw and packet sockets, vsock (also from a
32-bit program and through the 32-bit system calls), `io_uring`, a new network namespace and a new interface. A process with the
engine's default capabilities in the workload's namespace sends hand-made
frames, which arrive neither outside nor at the host. Fifty workloads
connect out as their first instruction (`GOX_DOCKER_STARTS` sets another count), and nothing arrives outside. `curl` and `git`, with no proxy settings, reach an
allowed upstream and not a forbidden one.

Without a network, a workload tries every address of the host, the gateway and a
neighbor, which an ordinary container reaches; where that container reaches an
address of the host not at all, the try is made without a control. A running
workload is broken by attaching a network in two steps.

The suite runs these again with `WithSocketRelay`, with the zero profile. The
workload also tries what is on the uplink, the gateway and the socket, which are
reached from where they are meant to be, and the address of the neighbor's pipe.
Nothing listens there, so that attempt has no such control. A pipe and a
relay are each killed during a transfer, which is cut, and the gateway is then
out of reach from the workload's namespace. 600 downloads are asked for and left
unread, [more than the pipe carries](#the-pipes-memory).

With a rootful engine the suite also starts an engine of its own, in a
container, whose containers have no AppArmor profile, with `rp_filter` 0. There it kills the daemon
under a running workload, with and without live-restore, puts a server at a
metadata address of the engine's host, and finds
`network.no_host` missing there, and a datagram from a bound socket arrives, that the workload is
refused there with the guarantee only waived, and that it runs with
`WithAcceptReached`. A
metadata address that the host holds is refused as `network.no_metadata`.
Without a network the same host is not reached, also not at the metadata
address, and nothing has to be waived.

## Limits

- With a pipe the relay's ports on the loopback are taken for the workload,
  and the gateway sees the address of the pipe.
- SELinux has not been tried with the socket that a pipe and a relay share.
- With a gateway and without a pipe, `network.no_host` is at most partial, see
  above. An IPv6 link-local address
  of the host is not tried: a workload has no IPv6 on its interface, which a
  probe of its routes shows.
- A metadata address is tried with a bound socket without a control: it shows
  a violation when the host holds the address, and nothing otherwise.
- The kernel is shared with the host. A kernel or runtime vulnerability is
  outside what this checks.
- The gateway decides what is reachable. The relay vouches for the address of a
  connection, which the workload chooses.
- The relay's token file is replaced in place. A stream that opens during the
  replacement can be refused.
- Code that you pass (`GatewayToken`, `Injection.Open`, the binary provider) is
  waited for no longer than the call's context, and goes on running if it does
  not return.
- CPU and disk are not limited.
- `Logs` and each `FollowLogs` write at most `WithLogLimit` bytes. The engine
  keeps one file of `WithEngineLogSize`: what is rotated away is gone, also for
  a follower that was behind, and nothing says so.
- The engine can end a followed log before the workload has ended. So
  `FollowLogs` reads the output once more after the end and writes what the
  stream did not bring. It returns an error when the workload still runs, when
  the engine cannot say whether it does or cannot give the output again, and
  when it was seen running after the stream ended and the engine has rotated
  away what was read. Output that was rotated away where the workload had ended
  already is not noticed.
- Without a network the output, the exit code and timing still leave the
  workload, and the kernel is shared.
