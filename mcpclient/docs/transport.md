---
title: Reaching servers safely
weight: 20
summary: HTTPTransport with a netpolicy egress policy, injected headers, body caps, and how errors stay free of addresses and credentials.
---

`HTTPTransport(url, headers, policy)` is what a `Dial` function normally
returns. It speaks MCP streamable HTTP through
`netpolicy.Policy.StreamingClient`:

- every address is checked after DNS resolution (rebinding cannot get around
  it), no proxy is used, redirects are refused and TLS is 1.2 or newer;
- `headers` are set on every request, replacing same-named headers;
- each response body is limited (`WithMaxBody`, default 2 MiB), also when the
  response is a server-sent event stream; keep it above the pool's result
  limit;
- no standalone server stream and no SDK retries: only answers to the pool's
  own requests are read, and the client declares no capabilities.

## Choosing the policy

| Destination | Policy |
| ----------- | ------ |
| Public https servers | `nil` (the zero policy) |
| One operator-configured local or private endpoint | `netpolicy.TrustedEndpoint(url)` |
| Servers whose URL a user can enter | the zero policy, never a trusted one |

The URL is checked when the transport is built (`ErrDenied`, wrapping the
netpolicy error), the address again when connecting.

## Errors

Every failure is an `*Error`: `Server` (the slug), `Kind` (an `Err` sentinel)
and a short `Detail`. Details never include addresses, URLs, headers or the
SDK's error text; only an upstream's own JSON-RPC message is passed on, cut to
500 bytes (`ErrRejected`).

`WithLogger` receives the underlying error text, which does not include the
`Server.Headers` values. Every address (`scheme://...`) in it keeps only
scheme, host and port; user information, path, query and fragment are cut, as
in `https://example.com/…`. After `failed to parse Location header` (a
broken redirect) the rest of the text is dropped. Everything else is logged as
it is, so a path written without scheme and host, for example in a message of
the upstream server or of a custom `Dial` function, stays. Put credentials
only in `Server.Headers`, never in URLs, and configure logging as you would
for any upstream failure.

| Sentinel | Meaning |
| -------- | ------- |
| `ErrDenied` | Egress policy refused the destination |
| `ErrTooLarge` | Response body or result over its limit |
| `ErrTimeout` | Connect, call or deadline exceeded |
| `ErrUnavailable` | Unreachable or broken connection |
| `ErrRejected` | The upstream answered with an error |
| `ErrBusy`, `ErrTooManySessions` | Local limits |
| `ErrUnknownTool`, `ErrInvalidArguments`, `ErrInvalidServer`, `ErrClosed` | Bad request or closed pool |

A cancelled caller context returns `context.Canceled` itself.
