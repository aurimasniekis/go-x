---
title: Streaming and trusted endpoints
weight: 40
summary: "Use a client with no total timeout for long streams, build your own client from the guarded transport, and allow one operator-configured loopback or plain-http endpoint."
---

## Streaming responses

`Policy.Client(timeout)` bounds the whole request, body included, so it
cuts long streamable-HTTP (MCP, server-sent events) replies and large
object transfers. `Policy.StreamingClient(headerTimeout)` has no total
timeout:

```go
client := policy.StreamingClient(15 * time.Second)
resp, err := client.Do(req) // headers must arrive within 15 s
// read resp.Body for as long as the server keeps sending
```

Address checks, no proxy, no redirects and TLS 1.2 are the same as for
`Client`. The dial and TLS handshake timeouts and the idle-connection
timeout still apply. Reading the body is not bounded, so pass a request
context and cancel it to stop a stalled stream.

## Your own client or dialer

`Policy.Transport(timeout)` returns the guarded `*http.Transport` and
`Policy.DialControl()` the bare dial-time check:

```go
client := &http.Client{
    Transport: policy.Transport(10 * time.Second),
    Timeout:   2 * time.Minute,
    CheckRedirect: func(*http.Request, []*http.Request) error {
        return http.ErrUseLastResponse // keep redirects refused
    },
}

dialer := &net.Dialer{Control: policy.DialControl()}
```

A transport alone does not refuse redirects: set `CheckRedirect` as above.
`DialControl` refuses any network but TCP and any address the policy
blocks, with an error wrapping `ErrBlockedAddress`.

## One trusted endpoint

An operator-configured service (a local gateway, a development S3 server,
an MCP server on the same host) is not untrusted input, but it may be
loopback and plain http. `TrustedEndpoint` builds a policy for exactly that
base URL:

```go
policy, base, err := netpolicy.TrustedEndpoint(cfg.BaseURL) // "http://127.0.0.1:9000/api"
if err != nil {
    return err // wraps ErrInvalidURL or ErrScheme
}
client := policy.StreamingClient(15 * time.Second)
```

- Plain http is allowed for that host name only.
- An IP-literal host allows exactly that address; `localhost` allows the
  loopback addresses. Other private, link-local and metadata addresses
  stay blocked.
- Redirects are still returned, never followed.
- The base URL may not carry user information, a query or a fragment.

The address exception is by address, not by host name: another name that
resolves to the allowed loopback address passes the dial check, so run
`CheckURL` on every URL you build, and build them from the returned base.
