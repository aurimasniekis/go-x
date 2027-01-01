---
title: What is checked on a Docker Engine
weight: 20
summary: "The order of a start, the evidence for each guarantee, what is refused, how changes are found, and the limits."
---

## The order of a start

1. The preflight, cached for ten minutes per engine
   ([`WithPreflightTTL`](../options.go)): the platform creates a network, relay,
   holder and probe as for a workload, and listeners outside, on the host side
   of a network and on a neighbouring network. An ordinary container has to
   reach each listener, and the probe in the holder's namespace must not.
   `Validate` runs it afresh and returns the report.
2. `Prepare` creates the network, volumes, relay, holder and the workload's
   container, which is not started.
3. A probe in the holder's namespace has to reach the relay and get an answer
   from the gateway through it.
4. The platform starts watching the engine's events and reads every object
   back.
5. `Start` reads back and probes again, starts the workload and looks at its
   networks once more.

## Guarantees and evidence

A version is never evidence. Each guarantee needs configuration that was read
back, a probe, or both; `Instance.Report` lists them. A refused connection by
itself proves nothing: it counts when an ordinary container reached the same
target. There is no such control for vsock, which rests on the engine's seccomp
profile alone.

A waiver in `isolation.Profile` changes what the report accepts. It never
changes what is created, and it does not make the platform accept an object
that differs from what it asked for.

## What is refused

- An engine older than 28.0.0, or one in a virtual machine older than 29.8.0
  ([`WithMinimumVersion`](../options.go), `WithMinimumVMVersion`). The second
  can be waived as the guarantee `host.no_vsock`.
- A network that is not internal and in isolated gateway mode, has IPv6, has an
  address of the host or another container.
- Host networking or another namespace; a privileged container or an added
  capability; a security option other than `no-new-privileges`, such as
  unconfined seccomp or AppArmor; the host's process, IPC, UTS, user or cgroup
  namespace; devices.
- Mounts of the host, such as the engine's socket; published ports; extra hosts
  or links; a restart policy.
- A second network on the holder; an uplink that is not a bridge network.
- A relay that forwards packets, or is on other networks than its two.
- A gateway that cannot be reached or does not accept the token.

## After the start

The platform watches the engine's events and reads the objects back every ten
seconds ([`WithCheckInterval`](../options.go)). It closes `Broken` and kills
the workload when a network is attached, the holder or relay ends or is
changed, or the engine stops answering. A change that the engine reports no
event for is found at the next read-back, so it can be in effect that long.

A relay that ends because its interface was replaced is started again.

## What the tests show

The integration suite runs the conformance suite of `workload/isolation` on an
engine, and has a workload try: TCP and UDP to a server on another network
(IPv4, and IPv6 where the engine has it), to it as a resolver, to every address
of the host, to a metadata address and to another workload; raw and packet sockets, vsock,
`io_uring`, a new network namespace and a new interface. A process with the
engine's default capabilities in the workload's namespace sends hand-made
frames, which arrive neither outside nor at the host. Two hundred workloads
connect out as their first instruction, and nothing arrives outside. `curl` and `git`, with no proxy settings, reach an
allowed upstream and not a forbidden one.

## Limits

- Before Engine 29.8.0 the default seccomp profile does not cover the 32-bit
  system call, so a 32-bit program can open a vsock socket. Where the machine
  has a vsock peer, such as the host of a virtual machine, that is a way out.
  The platform refuses this for engines it recognises as running in a virtual
  machine; an engine in a virtual machine that looks like any other Linux (a
  cloud instance, for example) is not recognised. Use
  `WithMinimumVersion("29.8.0")` where this matters.
- The kernel is shared with the host. A kernel or runtime vulnerability is
  outside what this checks.
- A restart of the engine while a workload runs has not been tested.
- The gateway decides what is reachable. The relay vouches for the address of a
  connection, which the workload chooses.
- The relay's token file is replaced in place. A stream that opens during the
  replacement can be refused.
- No resources are limited.
