---
title: Service endpoints
weight: 6
summary: A path on the gateway for one upstream, for clients that cannot use a proxy or a private CA; what is rewritten and what is not.
---

A service endpoint is a path on the gateway that stands for one upstream. A
client is given a base URL and, if needed, a token:

```text
http://gateway/<name>/v1/x  ->  https://api.example.com/v1/x
```

Use it for a program that takes a base URL but honours no proxy variable, or
cannot be made to trust the gateway's certificate authority. Where a proxy or
[transparent access](transparent.md) works, prefer them: they need no
rewriting.

## Serve endpoints

[NewEndpointHandler](https://pkg.go.dev/github.com/aurimasniekis/go-x/gateway/core#Gateway.NewEndpointHandler)
returns an `http.Handler` of its own. The proxy handler never serves
endpoints, so nothing changes until you serve this one. Give it its own
`http.Server` with the limits of [running the gateway](running.md), call
`Gateway.Serving` for its listener, and do not put a router in front that
changes paths. The endpoint name is the first path segment, so it cannot be
mounted below a prefix.

```go
endpoints, err := g.NewEndpointHandler(gateway.EndpointConfig{
    Endpoints: []gateway.Endpoint{
        {Name: "models", Upstream: "https://api.example.com/v1"},
    },
    Authenticator:   leases,                  // sees only the headers below
    IdentityHeaders: []string{"Authorization"}, // removed before upstream
})
```

A request for `/models/list?x=1` becomes
`https://api.example.com/v1/list?x=1`. The client never chooses the upstream.
What follows the name is normalized and refused exactly as in a proxied
request, so a dot segment or an encoded slash cannot leave the base path. One
exception is the upstream's doing: a doubly encoded segment such as
`%252e%252e` goes upstream as it is, as through the proxy, and a server that
decodes twice reads it as `..`. The
base path itself must be written in normal form, and a user, a query or a
fragment in `Upstream` is an error.

An `http` upstream is allowed, as for a proxied request: the Decider sees the
scheme and decides. The address is checked by the same dial rules
(`WithNetPolicy`, the gateway's own addresses), so an endpoint is no way
around them.

## The same decisions

A request to an endpoint has the identity, decision, approval, credential,
audit, limits and [revocation](revocation.md) of a proxied one. The Decider
sees the real scheme, host, port and path, so one rule set judges every way in.
`Operation.Entry` is `"endpoint"` and `Operation.Endpoint` has the name. A
Decider that refuses entries it does not know refuses every endpoint until it
is taught this one.

There is no `CONNECT` to decide, and `TLSMode` has no part: the gateway is
the server the client talks to.

## Identity

The Authenticator gets a copy of the request with the connection (TLS state,
addresses, context), the method, the host, the path and the headers named in
`IdentityHeaders`. It sees no other header and no query. The named headers are
removed before the request goes upstream, whatever the Verdict says. Without
`IdentityHeaders`, identity comes from the connection alone, for example one
listener per client.

An Authenticator that takes a header and otherwise falls back to the
connection must be given `Hosts` too: requests without the header get the
checks of [Browsers](#browsers), and the host name is one of them.

Without an Authenticator every request is refused with status 401.

## Host names

`Hosts` lists the names under which clients reach the gateway, without ports:

```go
Hosts: []string{"gateway", "gateway.internal.example.com"},
```

Set it always. A request whose `Host`, normalized, is none of them is refused
with `unknown_host`, and a redirect that names one of them is dropped (see
below). It is **required** for a `Plaintext` endpoint without
`IdentityHeaders`: a web page could otherwise reach the gateway through a name
of its own that resolves to the gateway's address (DNS rebinding), and the
browser would see a request of the page's own origin.

## Without TLS

An endpoint refuses a request that arrives without TLS (`tls_required`) unless
it has `Plaintext: true`. Set it only where the network between client and
gateway is the client's own, or where something in front of the gateway ends
TLS and that hop is protected.

On a plaintext endpoint, **anyone who can read that network gets the identity
header and can reuse it**, and reads every request and response, cookies
included. The credential the gateway attaches is not on that network: it is
added after the client's side ends.

## Browsers

Endpoints are for programs that call an API, not for browsers. A browser on a
client uses the client's connection for any page it shows, so a request that
**carries none of the `IdentityHeaders`**, which is every request when none are
set, is refused with `cross_origin`, whatever its method, when it has

- a `Sec-Fetch-Site` other than `same-origin` or `none`, or
- an `Origin` that is not the scheme and `Host` it was sent to. Without TLS at
  the gateway both `http` and `https` pass, since something in front may end it.

A request with neither header, as `curl` and SDKs send, is served. There is no
option to turn this off. A request that carries one of the `IdentityHeaders`
has no origin check: a page cannot add such a header without a preflight, which
carries none and so is refused. A
header a browser adds by itself, such as `Cookie`, is no such proof.

**What a browser without `Sec-Fetch-Site` can still do.** Browsers send
`Sec-Fetch-Site` only to HTTPS and loopback addresses, so not to a plaintext
endpoint, and old ones not at all. A page then can still send a `GET` or
`HEAD` that carries no `Origin`, through an image, a script, a stylesheet or a
navigation. It runs upstream with the credential, although the page cannot read
the answer as data. A page shown as a script or a style is still run as one.
Where a `GET` has an effect, use an identity header.

- All endpoints share the gateway's origin. A page served through one endpoint
  can call the others with whatever the browser adds by itself, and shares
  their storage.
- CORS headers of an upstream are passed on, and then apply to the gateway's
  origin.

## What is rewritten

| In the response | Effect |
| --------------- | ------ |
| `Location`, `Content-Location` on the same upstream, below the base path | `/<name>/...`, so the client stays on the endpoint |
| The same, relative, pointing outside the base path | made absolute against the upstream |
| Another host, port or scheme | unchanged, or absolute if it was relative |
| A value that names the gateway, or a host the gateway cannot normalize | removed |
| A value that is not a URL, or an `http` URL without a host | removed |
| `Set-Cookie` | removed; with `Cookies`, scoped to `/<name>` |
| `Refresh`, `Strict-Transport-Security`, `Clear-Site-Data`, `Service-Worker-Allowed`, `Set-Cookie2` | removed |

A reference that names the gateway would keep a client on the gateway's origin,
where it sends its identity header and, after a 307 or 308, its body to another
endpoint. So an upstream's `Location` that names the request's own `Host` (with
the default port of either scheme when the `Host` has none) or any of `Hosts`
is removed. **What remains:** a name or address of the gateway that it does not
know, which is a reason to list them all in `Hosts`, and the same host name on
another port when it is only the request's own. Each endpoint's own rules still
apply to such a request.

A reference that is not rewritten is absolute: a client that follows it to a
host that is not the gateway leaves the gateway openly, without the credential,
and on a network with no other route it fails.

**Not rewritten:** `Link` (pagination often uses it) and every other header,
and links in bodies. An absolute URL of the upstream there takes the client
past the gateway, and a path such as `/v1/next` resolves on the gateway outside
the endpoint, where it is refused, or, if its first segment is the name of an
endpoint, judged as a request to that one. Choose names that the upstreams'
paths do not start with.

The request's `Host` is the upstream's. `Origin` and `Referer` are passed on as
the client sent them, and name the gateway.

### Cookies

With `Cookies`, a cookie's `Domain` is dropped and its `Path` is moved below
`/<name>`. A cookie for another domain or for a path beside the base path is
removed, and clients reject `__Host-` cookies once their path changes. The
client's `Cookie` header goes upstream only with `Cookies` and a Verdict with
`KeepClientCredentials`.

A cookie's path separates nothing on a shared origin. The `Cookie` header that
goes upstream has every cookie of the gateway's host that matches, those with
`Path=/` too, whoever set them, and a page served through one endpoint can set
cookies for another's path. Give upstreams that must not share cookies gateways
of their own, under separate host names.

## Change the table

`SetEndpoints` replaces the whole table, or nothing when one entry is invalid.
Each request uses one table. Open requests of an endpoint that was removed or
changed in any field are cut.

## Redirects

The gateway follows no redirect, and there is no option to. The client gets the
response and asks again; on an endpoint, a redirect within the upstream has been
rewritten so that the new request comes back through the gateway, is decided
again and gets the credential of that decision. A redirect to another host
leaves with no credential of the gateway's. Whether the client resends its own
identity header there is the client's doing: many drop `Authorization` on a
change of host and keep headers of other names.
