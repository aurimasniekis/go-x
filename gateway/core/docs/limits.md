---
title: Limits of interception
weight: 5
summary: What transparent access and TLS inspection cannot do, what a tunnel hides, and programs with fixed addresses.
---

## What cannot be made to work

In every case of this table the result is a failed connection, unless a
passthrough exception opens a tunnel, with the limits of the next section.

| Case | What happens | Way out |
| ---- | ------------ | ------- |
| Pinned certificate or key | the client refuses | a passthrough exception, without credentials |
| Roots compiled into the program (Rust with webpki-roots, programs with their own pool) | the client refuses | exception |
| Java programs with their own trust store or `SSLContext` | the client refuses | the application's own setting, or exception |
| Chromium, Firefox, Electron | they have their own stores; not checked here | check before relying on it |
| Mutual TLS to the upstream | the client certificate ends at the gateway | exception |
| A container started inside the workload | it has its own files and trust store | not supported |
| Programs started with a cleared environment | variables that point at a CA file are gone; a system trust file still works | |
| QUIC and HTTP/3 | the gateway has no UDP; clients should fall back to TCP, HTTP/3-only clients fail | |
| WebSocket over HTTP/2 | not offered | HTTP/1.1 |
| Software that finds its servers through SRV or TXT records | gets no data from network/dns | a fixed name or a forwarded port |
| Protocols other than TLS and HTTP | refused on ports 80 and 443 | a forwarded port |

## Passthrough, honestly

A tunnel authorizes a name and port that the client **claims**, at an address
the gateway chose. Inside the encryption the client can ask a shared front end,
such as a content delivery network, for another site. Only the host, the port,
the time and byte counts are recorded, no method, path or body.

A ClientHello with the encrypted ClientHello extension may name another server
than the visible one, so a transparent tunnel for it is refused. Browsers send
a dummy extension that looks the same; tunneling for them needs
`WithOpaqueHello`, which accepts that the real name can be hidden. On an
inspected connection the gateway sees only the outer name and presents a
certificate for it; a client that used a real encrypted ClientHello gives up
before sending a request.

A proxy client's `CONNECT` tunnel is not looked into at all: the bytes inside
need not be TLS, nor name the host of the `CONNECT`.

## Programs with fixed IP addresses

A program that connects to an address, not a name, gets an immediate
connection error on an isolated network: there is no route. This is intended,
and no setting of the gateway opens it for transparent access; an address is
also refused as a server name and as a `Host` header. In this order:

1. use the name;
2. give it a forwarded port (`Transparent.Forwards`) and point it there;
3. use the explicit proxy, where an address is judged as an address after
   `WithIPLiterals`.

Redirecting arbitrary addresses would need routing rules inside the workload's
network namespace, which the gateway does not set.

## Answers during an upload

An HTTP/1.1 client that is answered while it is still sending is told to close
the connection, and has at most five seconds, or the read header timeout if
that is shorter, to finish. One case is not bounded this way: when the upstream
connection fails after part of the body has been sent to it, the answer can
wait until the client sends more, ends the body or leaves, or until the flow
is cut.

## A resolver that does not return

A [Resolver](../contract.go) of your own must return when its context ends. The
gateway gives up on one that does not, and answers the client, but the
goroutines of that lookup stay until it returns. Held lookups are outside
`WithMaxFlows`, and nothing bounds their number.
