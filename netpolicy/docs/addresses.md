---
title: Address rules
weight: 20
summary: "Every address range the policy blocks, which ones AllowPrivate, PrivatePrefixes and AllowPrefixes allow, and how mapped, NAT64, 6to4, Teredo and zoned IPv6 addresses are judged."
---

`Policy.CheckAddr` sorts every address into one of three groups:

- **public**: always allowed;
- **non-public**: blocked unless `AllowPrivate` is set or a
  `PrivatePrefixes` entry contains the address;
- **never**: blocked even with `AllowPrivate` and `PrivatePrefixes`, because no service is
  reachable there, it would reach the local host by surprise, or it is a
  link-local or cloud metadata address. Only an `AllowPrefixes` entry
  reaches these.

An address inside one of `AllowPrefixes` is always allowed, whatever its
group. The same rules apply in `CheckURL` to IP-literal hosts and in the
client from `Policy.Client` to every address a host name resolves to.

## IPv4

| Range | Meaning | Group |
| ----- | ------- | ----- |
| `0.0.0.0/8` | unspecified, "this network" | never |
| `224.0.0.0/4` | multicast | never |
| `240.0.0.0/4` | reserved, and broadcast `255.255.255.255` | never |
| `169.254.0.0/16` | link-local, including the metadata service `169.254.169.254` | never |
| `100.100.100.200`, `168.63.129.16`, `192.0.0.192` | cloud metadata and platform services | never |
| `127.0.0.0/8` | loopback | non-public |
| `10.0.0.0/8`, `172.16.0.0/12`, `192.168.0.0/16` | private (RFC 1918) | non-public |
| `100.64.0.0/10` | shared address space (carrier-grade NAT) | non-public |
| `192.0.0.0/24` | IETF protocol assignments | non-public |
| `192.0.2.0/24`, `198.51.100.0/24`, `203.0.113.0/24` | documentation | non-public |
| `198.18.0.0/15` | benchmarking | non-public |
| `192.88.99.0/24` | 6to4 relay anycast (deprecated) | non-public |
| everything else | | public |

## IPv6

Only global unicast (`2000::/3`) can be public. Within it, the
special-purpose ranges below are blocked too.

| Range | Meaning | Group |
| ----- | ------- | ----- |
| `::` | unspecified | never |
| `ff00::/8` | multicast | never |
| `fe80::/10` | link-local | never |
| `fd00:ec2::/32` | cloud metadata (`fd00:ec2::254`) | never |
| `fd20:ce::254`, `fd00:c1::a9fe:a9fe`, `fd00:42::42` | cloud metadata inside unique local | never |
| `::1` | loopback | non-public |
| `::ffff:0:0/96` | IPv4-mapped | the IPv4 address's group |
| `64:ff9b::/96` | NAT64 well-known prefix | the embedded IPv4 address's group |
| `2002::/16` | 6to4 | the embedded IPv4 address's group |
| `64:ff9b:1::/48` | NAT64 local use (RFC 8215) | never public: non-public, and never if any candidate IPv4 address (read in the /48, /56, /64 and /96 layouts) is in the never group; `PrivatePrefixes` must contain every candidate |
| `::/96` | IPv4-compatible (deprecated) | non-public, or never when the embedded IPv4 address is |
| `fec0::/10` | site-local (deprecated) | non-public |
| `fc00::/7` | unique local | non-public |
| `100::/64` | discard-only | non-public |
| `2001::/32` | Teredo | never public: non-public, and never if the embedded client IPv4 address is |
| `2001:2::/48` | benchmarking | non-public |
| `2001:10::/28`, `2001:20::/28` | ORCHID | non-public |
| `2001:db8::/32`, `3fff::/20` | documentation | non-public |
| anything else outside `2000::/3` | not global unicast | non-public |
| everything else | | public |

## Disguised addresses

- **IPv4-mapped** `::ffff:127.0.0.1` is checked as `127.0.0.1`.
- **NAT64** `64:ff9b::a9fe:a9fe` is checked as `169.254.169.254`: on a
  network with a NAT64 gateway it reaches exactly that address.
- **NAT64 local use** `64:ff9b:1::/48` (RFC 8215) is read in every RFC 6052
  layout: see [below](#nat64-local-use).
- **6to4** `2002:0a00:0001::1` is checked as `10.0.0.1`.
- **Teredo** `2001:0:4136:e378:8000:63bf:5601:5601` carries the client
  address `169.254.169.254`, stored bit-inverted in the last 32 bits, so it
  is in the never group. Any other Teredo address is non-public, even with a
  public client address. The server address (bits 32 to 63) is not judged:
  the request is not sent to it.
- **Zones** are ignored: `fe80::1%eth0` is checked as `fe80::1`.

`AllowPrefixes` matches both the address as given and its IPv4 form, so
`10.0.5.20/32` also allows `::ffff:10.0.5.20`.

## NAT64 local use

An operator may map IPv4 into `64:ff9b:1::/48` with any RFC 6052 layout
that fits, and the address does not say which. So every layout is decoded,
skipping bits 64 to 71 (the "u" octet, RFC 6052 section 2.2):

| Layout | IPv4 address in bits |
| ------ | -------------------- |
| /48 | 48-63 and 72-87 |
| /56 | 56-63 and 72-95 |
| /64 | 72-103 |
| /96 | 96-127 |

The **candidates** are the /96 reading and each other reading whose first
octet is neither `0` nor `240` and above (those are what unused positions
usually hold). Then:

- the address is never public;
- one candidate in the never group refuses it;
- otherwise `AllowPrivate` allows it, and `PrivatePrefixes` allows it only
  when its entries contain **every** candidate, public ones included.

For example, `64:ff9b:1:a00:0:100:808:808` is `10.0.0.1` in the /48 layout
and `8.8.8.8` in the /96 layout. `PrivatePrefixes` allows it only with
entries for both, such as `10.0.0.0/8` and `8.8.8.8/32`. IPv6 entries, even
`::/0`, do not apply to local-use addresses.

A layout shorter than /96 usually ends in zeros, which the /96 reading
takes as `0.0.0.0`, in the never group. Such an address (every /48 and /56
address with a zero suffix) is reached only through `AllowPrefixes`.

## Allowing internal ranges

`PrivatePrefixes` is the scoped form of `AllowPrivate`: it allows non-public
addresses inside the listed ranges and nothing from the never group, so
`0.0.0.0/0` with `::/0` behaves like `AllowPrivate`. `AllowPrefixes` allows
whatever it lists, metadata addresses included.

A `PrivatePrefixes` entry matches the address as given (without its zone)
and the IPv4 address it is judged by, so `10.0.0.0/8` allows
`::ffff:10.0.0.1`, `64:ff9b::a00:1`, `2002:a00:1::1` and the Teredo address
`2001::f5ff:fffe`. The IPv4-compatible form
matches only as given, and [NAT64 local use](#nat64-local-use) only through
its candidates. A prefix matches its own address family only: `0.0.0.0/0` allows no `::1`, so list
`127.0.0.0/8` and `::1/128` to allow loopback for `localhost`.

## Error messages

A blocked address returns an error that wraps `ErrBlockedAddress` and
names the address and the reason:

```text
netpolicy: blocked address: 64:ff9b::a9fe:a9fe is NAT64 of 169.254.169.254, link-local
```

Log it, but return a generic message to untrusted callers: see the
[threat model](threat-model.md).
