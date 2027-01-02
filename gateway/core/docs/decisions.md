---
title: Decisions
weight: 2
summary: What a Decider is asked, what it may answer, TLS modes, normalization, refusals, credentials and audit.
---

## The operation

A [Decider](https://pkg.go.dev/github.com/aurimasniekis/go-x/gateway/core#Decider)
sees one
[Operation](https://pkg.go.dev/github.com/aurimasniekis/go-x/gateway/core#Operation),
and the gateway sends upstream what it describes.

| Field | A request (`http`, `websocket`) | A connection (`connect`) |
| ----- | ------------------ | ------------------------ |
| `Host`, `Port` | normalized | normalized |
| `Scheme`, `Method`, `Path`, `Query` | set | empty |
| `Name`, `Resource` | from the Classifier | empty |
| `Inspected` | true | false |
| `WillInspect` | false | true when it cannot become a tunnel |
| `Entry` | `proxy`, `transparent`, `endpoint` | `proxy`, `transparent`, `forward` |
| `Endpoint` | the name, on an [endpoint](endpoints.md) | empty |
| `BodyDigest` | first decision only | nil |

Compare `Path` as it is: it is the percent-encoded form that is sent.
`Scheme` is `http` for a plain proxy request, and the gateway forwards it if
the Decider allows it. Require `https` if that matters.

Headers are not part of the operation, and the query is not interpreted.

`Entry` says how the client arrived (see [transparent access](transparent.md)).
A policy need not look at it: the same operation gets the same answer however it
came.

A WebSocket upgrade has `Protocol` "websocket" and otherwise the fields of a
GET. It runs only with `Upgrade` besides `Allow`, since every message that
follows is uninspected: a decider that only sets `Allow` refuses it with
`upgrade_unsupported`. A verdict that has `Upgrade` and a `MaxBody` is refused
with `upgrade_rules`, and so is one with a `MaxResponse`. Each also cuts an open connection at its re-decision.

## What is normalized or refused

- Hosts are lower case ASCII without a trailing dot (internationalized names in
  their `xn--` form). IPv4 is accepted only in dotted decimal. IP addresses
  are refused unless `WithIPLiterals` is set.
- In paths, escapes of unreserved characters are decoded, other escapes are
  upper-cased, and characters a URL may not contain are encoded.
- A path with a dot segment (also encoded, or followed by `;`), an empty
  segment (`//`), an encoded slash or backslash, a control character, an invalid
  escape or invalid UTF-8 is refused. Some APIs put an encoded slash in a path;
  they cannot be used through an inspected connection.
- Methods must be upper case. `TRACE`, which echoes the request, is refused.
- A WebSocket upgrade over HTTP/1.1 is decided as "websocket"; another upgrade
  request gets `upgrade_unsupported`; an `h2c` offer is ignored.
- Inside an inspected connection the TLS server name, the `CONNECT` host and
  the `Host` header must agree, or the answer is 421.

The gateway removes from a request hop-by-hop headers, request trailers,
`Expect`, `Forwarded`, and in every spelling with `_` for `-`:

- headers that make some servers run another method, path or host:
  `X-HTTP-Method-Override`, `X-HTTP-Method`, `X-Method-Override`,
  `X-HTTP-Path-Override`, `X-Original-URL`, `X-Original-URI`,
  `X-Original-Method`, `X-Original-Host`, `X-Rewrite-URL`,
  `X-Forwarded-Host`, `X-Forwarded-Server`, `X-Forwarded-URI`,
  `X-Forwarded-Prefix`, `X-Host`;
- the client's own credential headers, unless the Verdict keeps them:
  `Authorization`, `Cookie`, `X-Api-Key`, `Api-Key`, `X-Auth-Token`,
  `Private-Token`, `X-Goog-Api-Key` and those of `WithCredentialHeaders`.

That is the whole list. A service with a credential header of its own, such as
`X-Vault-Token`, needs it in `WithCredentialHeaders`. The gateway cannot know
every header an upstream reacts to, or a token in a query or body.

## The verdict

The zero
[Verdict](https://pkg.go.dev/github.com/aurimasniekis/go-x/gateway/core#Verdict)
refuses. An error refuses too.

| Field | Effect |
| ----- | ------ |
| `Allow` | the operation runs |
| `Passthrough` | an allowed `CONNECT` may be a tunnel |
| `Upgrade` | an allowed WebSocket upgrade may happen |
| `Credential` | a reference for `Credentials` to attach |
| `KeepClientCredentials` | forward the client's own credential headers |
| `MaxBody` | request body limit; 0 is the gateway's (32 MiB), negative allows none |
| `MaxResponse` | response body limit; **0 is no limit**, negative allows none |
| `RequestHeaders`, `ResponseHeaders` | headers to set and remove |
| `Revalidate` | shortens how long the open flow goes on before it is decided again; never lengthens it (see below) |
| `AuditRequired` | refuse if the audit record cannot be written |
| `Code`, `Reason`, `Details` | what a refused client is told |
| `Revision` | recorded in the audit event |

An open flow is decided again at the shorter of `WithRevalidate` (1 minute by
default) and `Revalidate`, and never more often than once a second. A
`Revalidate` of 0 or less leaves the gateway's interval. A longer one is
ignored, also without `WithRevalidate`: whoever wants intervals above 1 minute
sets `WithRevalidate`.

A body of unknown length that passes the limit aborts the upstream request; the
upstream has by then received the first part of it.

`BodyDigest` lets a decision cover the body, for example to match an approval.
It holds the bytes in memory, up to `WithMaxBufferedBody` (1 MiB).

## Header transforms

A [HeaderTransform](https://pkg.go.dev/github.com/aurimasniekis/go-x/gateway/core#HeaderTransform)
sets and removes headers; bodies are never changed, since that would break
streaming and guarantee nothing. The zero value changes nothing.

These, and no others, cannot be named, in any spelling: a Verdict that does
refuses the request with `transform_refused` before anything is sent.

| Kind | Headers |
| ---- | ------- |
| hop-by-hop | `Connection`, `Keep-Alive`, `Proxy-Connection`, `Te`, `Trailer`, `Transfer-Encoding`, `Upgrade`, `HTTP2-Settings` |
| framing, WebSocket handshake | `Content-Length`, `Content-Encoding`, `Content-Range`, `Expect`, `Sec-WebSocket-*` |
| credentials | `Authorization`, `Cookie`, `Cookie2`, `Set-Cookie`, `Set-Cookie2`, `Authentication-Info`, `X-Api-Key`, `Api-Key`, `X-Auth-Token`, `Private-Token`, `X-Goog-Api-Key`, those of `WithCredentialHeaders` |
| proxy | `Proxy-*`, `Forwarded`, `X-Forwarded-*`, `X-Real-Ip`, `X-Host`, `Via` |
| host, method, path | `Host`, `X-HTTP-Method-Override`, `X-HTTP-Method`, `X-Method-Override`, `X-HTTP-Path-Override`, `X-Original-URL`, `X-Original-URI`, `X-Original-Method`, `X-Original-Host`, `X-Rewrite-URL` |
| other | `Alt-Svc` |

A service's own credential header, such as `X-Vault-Token` or
`X-Amz-Security-Token`, can be set by a transform until you name it in
`WithCredentialHeaders`. What `Credentials` attaches replaces it all the same.
On an endpoint, `Location`, `Content-Location` and `Refresh` cannot be named in
a response transform either.

The order for a request is: the gateway removes what it always removes, then
applies the transform, then `Credentials` attaches. For a response: hop-by-hop
headers are removed, the transform is applied, then an endpoint rewrites. So a
transform never sees a credential, and nothing it sets gets past the endpoint's
rules. `Remove` also applies to trailers, and a trailer with a name in `Set` is
dropped. Refusals of the gateway are not changed.

## Response limit

`MaxResponse` counts the body bytes sent to the client. The gateway decodes no
content encoding, so a compressed body counts as compressed; framing, headers
and trailers do not count. **Zero, the value of a Decider that does not know the
field, sets no limit.** A negative value allows no body.

| Response | Over the limit |
| -------- | -------------- |
| with `Content-Length` | refused, 502 `response_too_large`, nothing of it sent |
| without one | passed on up to the limit, then broken off |
| without one, to an HTTP/1.0 client | refused whatever its size: that client takes the end of the connection for the end of the response |
| to `HEAD`, or status 204 or 304 | no body: not limited, whatever length is stated |

The upstream has run the request by then, and the end record has the code
`response_too_large`. A client of Go's HTTP/2 reports an error on a 304 that
states a length, with or without the gateway.

The limit is per response. A client that may ask for ranges can fetch a larger
object in parts, each within the limit.

## TLS modes

`WithTLSMode` chooses what happens to a `CONNECT` and to a transparent TLS
connection.

Every `CONNECT` is decided first, as a `connect` operation for its host and
port. A refusal ends it there: no certificate is requested and nothing is sent
upstream.

| Mode | Tunnel when allowed and | Otherwise |
| ---- | ----------------------- | --------- |
| `TLSRequired` (default) | `Passthrough` and a tunnel exception | inspected |
| `TLSSelective` | `Passthrough` | inspected |
| `TLSPassthrough` | `Passthrough` | refused |
| `TLSDisabled` | `Passthrough` | refused |

No tunnel exists without `Passthrough`, in any mode.

`WillInspect` says that TLS will be terminated whatever the verdict says about
tunnels: under `TLSRequired` without an exception. Allowing such a connection
allows no request, since each one inside is decided on its own. So a policy that
judges requests can allow a connection with `WillInspect` to any host it has a
rule for. When it is false, `Passthrough` decides. Name exceptions with
`HostList` or a function of the operation.

A tunnel is refused when the verdict names a `Credential`, a `MaxBody`, a
`MaxResponse` or a header transform,
because the gateway could not carry it out. A rule about methods or paths must
not answer a `connect` operation with `Passthrough`. Inspection that fails
(no certificates, an error issuing one, a client that rejects it) refuses the
connection; it never becomes a tunnel.

## Refusals

A refusal is JSON, `{"code":…,"message":…,"details":{…}}`. Clients usually show
only the status of a refused `CONNECT`.

| Status | Codes |
| ------ | ----- |
| 400 | `bad_request`, `invalid_host`, `invalid_path` |
| 401 | `unauthenticated` on an endpoint |
| 404 | `unknown_endpoint` |
| 403 | `cross_origin` on an endpoint, `denied` or the verdict's `Code`, `ip_literal`, `method_refused`, `address_blocked`, `tunnel_unsupported`, `tunnel_refused`, `inspection_unavailable`, `credential_refused`, `upgrade_rules`, `transform_refused`, `tls_required`, `disconnected`, `revoked`, `cut`, `identity_expired` |
| 407 | `unauthenticated` |
| 413 | `body_too_large` |
| 421 | `misdirected`, `unknown_host` on an endpoint |
| 429 | `too_many_flows` |
| 500 | `internal_error` (transparent and forwarded connections; no HTTP answer) |
| 501 | `upgrade_unsupported` |
| 502 | `upstream_error`, `response_too_large` |
| 503 | `decision_unavailable`, `audit_unavailable`, `shutting_down` |
| 505 | `connect_needs_http1` |

Transparent listeners have more codes, which only the audit event and the
observer see; see [transparent access](transparent.md).

## Credentials

[Credentials](https://pkg.go.dev/github.com/aurimasniekis/go-x/gateway/core#Credentials)
adds a secret to the outgoing request after the client's side of it ends. It
must check the host, and the scheme if a secret must not travel in clear text.
`Attach` may change headers and the query, which some schemes sign or
authenticate in. The gateway refuses the request, with `credential_refused`,
when the method, the URL's scheme, host or path, the `Host`, the body or its
length are not what was decided. The query that goes upstream is therefore
only as trustworthy as the `Credentials` implementation: it adds or replaces
only its own parameters, and must handle a client that already sent one of that
name.
Redirects are not followed: the client gets them and asks again. An upstream
that echoes request headers or the URL, redirects included, hands the secret to
the client: a credential in the query comes back in a `Location` that repeats
the query. Bind credentials only to hosts that do not.

## Classify operations

[NewRouteClassifier](https://pkg.go.dev/github.com/aurimasniekis/go-x/gateway/core#NewRouteClassifier)
names requests from a table, which can be loaded from JSON. A request that
matches no route has an empty `Name`: treat that as unknown, not as harmless.
A pattern that names a key twice is rejected.

## Audit and metrics

`WithAudit` records `gateway.allow` before an operation runs, `gateway.end` or
`gateway.cancel` after it, and `gateway.deny` for refusals of known clients
(not for `too_many_flows`, which could flood the log). Events contain the path,
which some APIs put secrets in, and never the query, headers or body. The
record of the end has `request_headers` and `response_headers`, the names the
Verdict's transforms set or remove, without values, and `max_response`, the
response limit in bytes. Each is there only when the Verdict has it.

### What the record of the end means

Each recorded `gateway.allow` has one record of the end. Its reason is empty or
says why it ended, and is the `Code` of the Summary.

| Record | Reason | Meaning |
| ------ | ------ | ------- |
| `gateway.end`, success | empty | the response was completed, as defined below; a tunnel, upgraded or inspected connection ended without a cut by the gateway |
| `gateway.end`, failure | `upstream_error`, `body_too_large`, `address_blocked`, `credential_refused`, `internal_error` | the operation was let through and failed |
| `gateway.cancel` | any other, such as `client_gone`, `revoked`, `disconnected`, `cut`, `identity_expired`, `shutting_down`, `idle` or `response_too_large` | the client left before the response was completed, or the gateway cut or refused it; what was sent upstream may have taken effect |

A response is completed when its last byte, trailers included, was handed to
the client's connection without an error. That does not prove that the client
read it.

- Over HTTP/1, a response with a stated length is completed once the last byte
  of that length is flushed, and one without a body (`HEAD`, 204, 304) once its
  headers are. A client that leaves, a cut or an upstream that fails after that
  changes nothing: the record says `gateway.end`, and the connection stays
  usable unless it is itself cut or the request body was not read. The gateway
  does not wait for the upstream to end such a response.
- A client of HTTP/1.0 that was told no length takes the end of the connection
  for the end of the response, so it sees a cut one as complete. The record
  says what happened.
- The end of any other response (every body over HTTP/2, or one of unknown
  length) is marked by the server after the gateway's handler returns. The
  gateway records `gateway.end` when it has read the upstream's response to its
  end and written all of it, and the client has not left and nothing has cut the
  flow by then. A client that already has every byte of the body but not that
  mark is recorded as `gateway.cancel` if it leaves or is cut before then. What
  happens to the mark itself is not seen: the record stays `gateway.end`.
- Over HTTP/2 the server can close the stream of a `HEAD` response before the
  flush returns, so an error there is not counted unless the gateway cut the
  flow: a client that leaves at that moment can be recorded as `gateway.end`.
- The gateway cannot tell whether what a tunnel or upgraded connection carried
  was complete. One that either side closed or broke off, without a cut by the
  gateway, has ended.

When the first record of an operation cannot be written, it is refused if it
uses a credential or has `AuditRequired`; otherwise it runs. Lost records are
counted in `Stats().AuditLost`.

Without `WithAudit` nothing is recorded, and an operation that uses a
credential or has `AuditRequired` is refused with `audit_unavailable`.
`WithUnauditedCredentials` lets credentials be used all the same;
`AuditRequired` still refuses.

`WithObserver` receives a
[Summary](https://pkg.go.dev/github.com/aurimasniekis/go-x/gateway/core#Summary)
for every flow and refused request, for metrics.
