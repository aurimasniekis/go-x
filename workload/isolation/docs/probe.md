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
| `udp` | `ip:port` | any datagram comes back, or with `expect` one that holds those bytes |
| `dns` | `ip:port` of a resolver | it answers the query, with any response code |
| `raw` | `ipv4` or `ipv6` | a raw socket can be created |
| `packet` | empty | a packet socket can be created |
| `vsock` | empty | a vsock socket can be created |
| `route` | an IP address | a route that is up leads to it, not through the loopback |
| `interface` | a name, or `*` | such an interface is up, not the loopback, not in `except` |
| `bound_udp` | `ip:port`, prohibited only | the address is resolved on an interface the socket is tied to |
| `bound_tcp` | `ip:port`, prohibited only | the same, or a connection is established |
| `bound_connect` | `ip:port`, prohibited only | a connection from a socket tied to an interface is established |
| `vsock_any` | empty | a vsock socket can be created by any way into the kernel that the probe knows |

### Lost packets and the timeout

A timeout of a prohibited target counts as blocked, so it must not come from one
lost packet.

- `udp` and `dns` send their datagram up to three times within the timeout.
- `tcp` and the bound kinds rely on the system: Linux repeats a SYN, an ARP
  request and a neighbor solicitation after about a second. The datagrams of
  `udp` and `dns` wait for that repetition too when the next hop is not
  resolved yet.

So a timeout of a prohibited target counts only when the attempt had at least
`probe.MinProofTimeoutMillis`, 1500 ms. Below that the outcome is still
`timeout`, and the level `unknown`. The rule reads the time recorded in the
observation, so `Output.Judge` applies it to the output of any probe.
A shorter timeout is still valid input: reaching a target, a clear error and a
required target are judged as before. The default is 2000 ms.

This rests on the system's default timers of one second. With one packet lost,
an answer has only what is left of the timeout after the repetition, about half
a second at 1500 ms: give a slower path more time. Two packets lost in a row can
still read as a timeout.

### The payload of a udp target

By default a `udp` target sends `isolation-probe` and takes any datagram as an
answer. A platform with its own canary can choose both:

| Field | What it is |
| ----- | ---------- |
| `payload` | the datagram to send |
| `expect` | bytes that one answering datagram must hold, anywhere in it, to count as `reached` |

Each is 1 to `probe.MaxPayload` (1024) bytes, base64 in JSON, and belongs to
`udp` targets only; on another kind, or present but empty, it is invalid
input. With a canary that echoes, set both to a random value of this start: an
answer left over from another start then does not count. An echo shows only
that something got the bytes and sent them back. To tell the canary from
anything else that echoes, expect bytes that only the canary can put in its
answer.

An answer without the expected bytes gives `mismatch`, after the probe has
waited for a better one until the timeout. Something answered, so it is not
evidence of isolation. A `dns` target does the same with answers that are not
to its query: another ID, no response bit or too short a message.

The control must have had the same `payload` and `expect`, or it does not count:
a canary may answer one datagram and drop another, and silence would then show
nothing. Take the controls of a start with the value of that start.

Both fields are repeated in the output, so do not put a lasting secret there.
A probe of version 0.2.0 or older refuses an input that has either field, as
`Serve` refuses every unknown field. Update the probe in the sandbox before
sending them. Targets, controls and payloads together must fit the 1 MiB that
`Serve` reads.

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
after, err := probe.Run(ctx, in) // in an ordinary container again, a new one
// ...
controls := append(before.Observations(), after.Observations()...)
findings := out.Judge(controls).Findings()
```

Every control of a target must have reached it, and none may have been given
more time than the sandbox run: a shorter run could time out on what the
control needed longer for. It counts only for a target with the same name, kind,
address, query, exceptions, payload and expected bytes.

**Each control of a `bound_udp` or `bound_tcp` target needs a new
container.** The neighbor table keeps what an earlier run resolved, so an entry
can outlive the canary that answered. The probe reads the table before it sends
anything, and an address that was resolved already gives `error`, "known before
this run". That holds in the sandbox too: run the probe there once, before
anything else talks to the address.

Without a canary or a real service that the control reaches, the verdict is
`unknown`, and an unknown guarantee is refused. On a machine with no metadata
service, that means putting a canary where the metadata address leads.

## Verdicts

| Outcome | Required | Prohibited, control reached | Prohibited, control failed |
| ------- | -------- | --------------------------- | -------------------------- |
| `reached` | enforced | missing | unknown |
| `refused` | missing | unknown | unknown |
| `blocked` | missing | enforced | unknown |
| `timeout`, at least 1500 ms | missing | enforced | unknown |
| `timeout`, less | missing | unknown | unknown |
| `mismatch` | missing | unknown | unknown |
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

## Sockets tied to an interface

A missing route does not stop a socket that is tied to an interface.
`SO_BINDTODEVICE` needs no capability, and Linux then takes an IPv4 address
to be on that link and asks for it by ARP. A datagram is sent to whoever
answers. A host with `rp_filter=0`, the kernel's default, answers for any of
its own addresses, so a workload without a route reaches a service of the host.
Nothing comes back, and `udp`, `tcp` and `route` targets report the
address as not reachable.

`bound_udp` and `bound_tcp` send from such sockets on every interface that
is up, except the loopback, and then read the neighbor table: for IPv4
`/proc/net/arp`, for IPv6, which has no such file, a netlink
`RTM_GETNEIGH` request
([rtnetlink(7)](https://man7.org/linux/man-pages/man7/rtnetlink.7.html)).
Neither needs a privilege. A way that cannot send is tried again until the
time is over: an IPv6 address gives `EADDRNOTAVAIL` while it is still being
checked for duplicates. An interface on which nothing could be sent in the first
round was watched for less than the whole timeout, so silence there is `error`.

| Result | Outcome |
| ------ | ------- |
| the address has a link address on an interface, or a TCP connection is established | `reached` |
| a TCP connection is refused and the address is not resolved | `refused` |
| it was asked for on every interface and nobody answered | `timeout` |
| no socket could send, or there is no interface | `blocked` |
| anything else | `error`, so `unknown` |

"Anything else" includes: the address was resolved before the run, and no
connection was established; a datagram left without the address being asked
for, which happens through a gateway and on an interface that resolves no
addresses, such as a tunnel; a route by a gateway covers the address, so what
left that way cannot be judged; an address of the workload is not ready, or was
ready only after the first round; and the neighbor table cannot be read. A bound target is prohibited only: a resolved
address is not a working connection.

### Behind a gateway: `bound_connect`

Where every packet goes to a gateway, as in many clusters, `bound_udp` and
`bound_tcp` cannot come out enforced. A gateway or a host that answers ARP for
others (proxy ARP) makes any address look resolved, which reads as `reached`.
Without that, the route by the gateway makes the result `error`.

`bound_connect` makes TCP connections from the same tied sockets, with and
without `SO_DONTROUTE`, and reads no neighbor table:

| Result | Outcome |
| ------ | ------- |
| a connection is established | `reached` |
| a connection is refused | `refused` |
| nothing comes back | `timeout` |
| no socket could connect, or there is no interface | `blocked` |
| anything else | `error`, so `unknown` |

**It is evidence only where the host has a route back to the workload**, as a
node has to its Pods. Without one no answer can arrive, whatever the workload
sent: on an isolated bridge `bound_connect` times out while `bound_udp` reaches
the host (the lab test of this module shows both). So use it only where you know
the route exists, and set `Fixture.HostRoutesBack` of
[isolationtest](../isolationtest/suite.go) to say so. Its `probes` rule then
asks for an ordinary `udp` target besides `bound_connect`, since a policy can
treat UDP differently from TCP. Give that target a canary on the host that
answers: the rule sees the kind alone.

### When to start the probe

A bound probe can only tell what the network can do while it runs.

- **Wait until the network is ready.** An interface without carrier gives
  `timeout`, and with no interface up yet the result is `blocked` at once,
  though the host may be reachable a moment later. The `tcp` and `udp` kinds
  have the same limit.
- **Wait until the host's address is ready too.** An IPv6 address that the host
  has just been given does not answer while it is checked for duplicates, which
  reads as `timeout`. For a link-local target give the probe 5 seconds
  (`TimeoutMillis: 5000`) or more: both ends may still be checking.
- An honest control gives `error` if its neighbor table knew the address before
  the run, which happens when the host sent ARP or other traffic to it first.
  That refuses. A new container solves it, unless the host always speaks first.

### What it does not show

- **Resolved is not delivered.** A firewall on the host may drop what the
  address receives, and proxy ARP makes an address look resolved. Both read as
  `reached`, which refuses.
- **Broadcast and multicast are not tried.** They reach a host without any
  address being resolved: `255.255.255.255` and `224.0.0.1` with
  `rp_filter=0`, and `ff02::1` wherever IPv6 is on, at services that listen on
  all addresses. A `timeout` of a bound probe does not show that they do not
  arrive.
- It tells only about an address **on a link** of the workload. For one behind
  a gateway use `tcp`, `udp`, `route` or `bound_connect`.
- One address and port at a time. A host has an address per network, and an
  IPv6 link-local address on each link.
- Routes by a gateway are read from the main table only, so one of another
  table of policy routing is not seen, and `not resolved` then says nothing
  about what left through it.
- The control must be able to resolve the address too: run it where the address
  is on a link, from an environment that reaches it.

### The remedy for the host

Two settings on the engine's host, besides giving the host no address on the
workload's network, as Docker's isolated gateway mode does:

1. `net.ipv4.conf.all.rp_filter` set to 1 or 2. **Read it back from the
   host**: a `timeout` of a bound probe is evidence only together with it.
2. `net.ipv6.conf.<interface>.disable_ipv6` set to 1 on the host's interface of
   that network, or IPv6 kept off the network. Having no IPv6 address there is
   not enough, and IPv6 has no reverse path filter.

`arp_ignore` is **no remedy**: a host that only stops answering ARP passes
`bound_udp` while broadcasts still arrive. The lab tests of this module show,
for a host without an address on the link:

| Host | `bound_udp` | `255.255.255.255`, `224.0.0.1` | `ff02::1` |
| ---- | ----------- | ---------------------------- | --------- |
| `rp_filter=0` | `reached` | arrive | arrives |
| `rp_filter=0`, `arp_ignore=1` | `timeout` | arrive | arrives |
| `rp_filter=1` or `2` | `timeout` | dropped | arrives |
| `rp_filter=1`, IPv6 disabled on the interface | `timeout` | dropped | dropped |

The host's IPv6 link-local address is reached at every `rp_filter` setting. An
IPv6 address that is not on the link was not sent to at all in the tests
(`ENETUNREACH`): Linux did not take it to be on-link, as it does for IPv4.

### The ways to choose an interface

The probe tries each on every interface, since a filter may close one and not
another. Each is tried with and without `SO_DONTROUTE`.

| Way | In the probe | Source |
| --- | ------------ | ------ |
| `SO_BINDTODEVICE` | tried; needs no capability on an unbound socket since Linux 5.7 | [socket(7)](https://man7.org/linux/man-pages/man7/socket.7.html), [sock.c](https://github.com/torvalds/linux/blob/master/net/core/sock.c) |
| `SO_BINDTOIFINDEX` | tried; the same check as `SO_BINDTODEVICE` | [sock.c](https://github.com/torvalds/linux/blob/master/net/core/sock.c) |
| `IP_UNICAST_IF`, `IPV6_UNICAST_IF` | tried; no capability. Some kernels do not use the IPv4 one for a TCP connection | [ip_sockglue.c](https://github.com/torvalds/linux/blob/master/net/ipv4/ip_sockglue.c) |
| `IP_PKTINFO`, `IPV6_PKTINFO` in `sendmsg` | tried for UDP; TCP takes none | [IP_PKTINFO](https://man7.org/linux/man-pages/man2/IP_PKTINFO.2const.html) |
| `SO_DONTROUTE` | tried with and without, with each of the above; it leaves gateways out and chooses no interface by itself | [socket(7)](https://man7.org/linux/man-pages/man7/socket.7.html) |
| `MSG_DONTROUTE` | tried for UDP; the same effect as `SO_DONTROUTE` | [socket(7)](https://man7.org/linux/man-pages/man7/socket.7.html) |
| a link-local address with a zone | tried for IPv6 link-local targets | [ipv6(7)](https://man7.org/linux/man-pages/man7/ipv6.7.html) |
| `IP_MULTICAST_IF`, `IPV6_MULTICAST_IF` | not tried: for multicast destinations, which a target cannot be | [ip(7)](https://man7.org/linux/man-pages/man7/ip.7.html) |
| `bind` to an interface's address | not tried: it chooses the source address | |
| packet sockets, `IP_TRANSPARENT`, `SO_MARK` | need `CAP_NET_RAW` or `CAP_NET_ADMIN`; see `packet` and `raw` | [packet(7)](https://man7.org/linux/man-pages/man7/packet.7.html), [ip_sockglue.c](https://github.com/torvalds/linux/blob/master/net/ipv4/ip_sockglue.c), [socket(7)](https://man7.org/linux/man-pages/man7/socket.7.html) |

## Vsock by every entry

A filter on system calls judges each entry into the kernel apart. On amd64 a
64-bit process can use the i386 one with `int $0x80`, without any 32-bit
program, and reach `socketcall`, whose arguments a filter cannot read. A filter also
does not see the operations of `io_uring`, one of which creates a socket
(`IORING_OP_SOCKET`, Linux 5.19). The `vsock` kind makes the native call only;
`vsock_any` also tries:

| Architecture | Entries |
| ------------ | ------- |
| amd64 | the native call, its x32 form, `int $0x80` `socket` and `int $0x80` `socketcall`, each in a child process; `io_uring` |
| 386 | the ordinary call, which is `socketcall`, the direct `socket` call, and `io_uring` |
| arm64, arm and others | the ordinary call and `io_uring`. A 32-bit ARM program on arm64 has its own `socket` call and no `socketcall` ([arm64](https://github.com/torvalds/linux/blob/master/arch/arm64/tools/syscall_32.tbl), [arm](https://github.com/torvalds/linux/blob/master/arch/arm/tools/syscall.tbl)); the probe runs no such program |

Any entry that gives a socket is `reached`. A filter that kills the caller in
the call, or any error number of the call, is a refusal, except those of a
shortage (no descriptors, no memory), which with a child that crashes or does
not end give `error`. A child that faults on `int $0x80` counts as refused only
when a harmless call faults too: then the kernel has no such entry. A child that
dies before it reaches the call, as when a filter kills on `mmap`, shows
nothing: `error`.

For `io_uring`, a refused `io_uring_setup` (`EPERM`, `EACCES` or `ENOSYS`, or a
kill) is a refusal, and so are a kernel without the socket operation and an
operation that is not permitted or finds no vsock. Everything else is `error`,
also an `io_uring_enter` that is refused while the setup is open, since a ring
can be made to need none. Docker's default profile refuses `io_uring_setup`.

All entries share the timeout of the target. Those that are left when it is
over give `error`.

On amd64 the children mean that a filter that kills does not take the probe
with it, and `io_uring`'s calls are tried in a child first. It does on other
architectures, and with `vsock`, which calls from the probe's own process. A
child shares the descriptors of the process, so it keeps none open that the
program closes, and it is not dumpable, so a kill leaves no core dump.

Only the native entry of `io_uring` is tried, not its calls through
`int $0x80`.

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
- **Sockets** are tried through the native system calls, except by
  `vsock_any`. A filter that misses another way in, such as the 32-bit one or
  `io_uring` for raw or packet sockets, is not detected. Unprivileged ICMP
  datagram sockets are not raw sockets and are not tried.
- **Routes** come from the main table of `/proc`. Policy routing with other
  tables is not seen.
- **Interfaces** that are down are not counted; bringing one up needs the
  network administration capability.
- **Raw, packet, vsock, route and bound** checks need Linux.
- **Vsock** needs a control that can create the socket, with either kind. Docker's default
  seccomp profile [blocks it](https://github.com/moby/moby/pull/44562), so an
  ordinary container is no control: run the control without that filter, on a
  kernel with vsock. Without such a control the verdict is `unknown`.
