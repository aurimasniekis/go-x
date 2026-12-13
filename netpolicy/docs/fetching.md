---
title: Fetching and errors
weight: 30
summary: "Build one client per policy, fetch with bounded bodies, hand the client to OAuth, OIDC and webhook code, and tell blocked, invalid, oversized and failed requests apart."
---

## One client per policy

`Policy.Client(timeout)` builds a new transport with its own connection
pool on every call. Build it once, next to the policy, and reuse it:

```go
type Discovery struct {
    policy netpolicy.Policy
    client *http.Client
}

func NewDiscovery(policy netpolicy.Policy) *Discovery {
    return &Discovery{policy: policy, client: policy.Client(10 * time.Second)}
}
```

The timeout covers the whole request, reading the body included. Zero
means `netpolicy.DefaultTimeout` (30 s); there is no way to get an
unbounded client.

## Fetch

Pass the client from `Policy.Client` (or nil). A client built any other way,
including `http.DefaultClient`, has no dial-time address check and may use a
proxy; `Fetch` would then only check the URL, and a host name that resolves to
an internal address gets through.

`Fetch` is the common case in one call: parse the URL, `CheckURL` it,
GET it with the client, refuse redirects and read the body up to
`maxBytes` (zero means `netpolicy.DefaultMaxBytes`, 1 MiB):

```go
f, err := d.policy.Fetch(ctx, d.client, issuer+"/.well-known/openid-configuration", 64<<10)
if err != nil {
    return err
}
var doc struct {
    Issuer  string `json:"issuer"`
    JWKSURI string `json:"jwks_uri"`
}
if err := json.Unmarshal(f.Body, &doc); err != nil {
    return err
}
```

`Fetch` sends a plain GET with no extra headers. For other methods,
headers or streaming bodies, use the client directly and call
`CheckURL` first:

```go
u, err := url.Parse(target)
if err != nil {
    return err
}
if err := policy.CheckURL(u); err != nil {
    return err
}
req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(payload))
// ...
resp, err := client.Do(req) // dial-time checks, no redirects, no proxy
```

The client returns a 3xx response as it is. Do not follow its `Location`
yourself unless you check it with `CheckURL` first.

## Handing the client to libraries

Any library that takes an `*http.Client` gets the same protection.
For example, `golang.org/x/oauth2` and `github.com/coreos/go-oidc` read
it from the context:

```go
ctx = context.WithValue(ctx, oauth2.HTTPClient, policy.Client(10*time.Second))
provider, err := oidc.NewProvider(ctx, issuer)
```

Such libraries fetch URLs from documents they download (`jwks_uri`,
token endpoints). The client blocks internal addresses for those too, but
only `CheckURL` refuses plain http and URLs with credentials, so check
the URLs in the document yourself, and use `SameSite` to keep them on the
issuer's site.

## Telling errors apart

| Error | Meaning | Typical response |
| ----- | ------- | ---------------- |
| `errors.Is(err, netpolicy.ErrInvalidURL)` | unparsable, no host, user information, bad port | reject the input |
| `errors.Is(err, netpolicy.ErrScheme)` | not https (or http not allowed for the host) | reject the input |
| `errors.Is(err, netpolicy.ErrBlockedAddress)` | the host is, or resolves to, a refused address | reject the input |
| `errors.Is(err, netpolicy.ErrTooLarge)` | the body is over `maxBytes` | treat the remote as broken |
| `errors.As(err, &se)` with `se *netpolicy.StatusError` | the status is not 2xx, including redirects | treat the remote as unavailable |
| `errors.Is(err, context.DeadlineExceeded)`, `context.Canceled` | the request ran out of time or was canceled | retry later |
| anything else | network or TLS failure | retry later |

Errors name the scheme and host (`netpolicy: fetch https://idp.example.com:
...`) but never the path, query or user information, so logging them does
not leak tokens carried in webhook URLs. They can still tell a caller
which hosts are reachable from your network, so show untrusted callers a
generic message.

## Same-site endpoints

`SameSite(a, b, psl)` reports whether two URLs share a scheme and a
registrable domain. Pass a public suffix list, such as
`golang.org/x/net/publicsuffix.List`, to compare registrable domains
exactly. With `nil`, only equal hosts and parent and subdomain pairs
match (`example.com` and `keys.example.com`, but not
`login.example.com` and `api.example.com`), which never mistakes two
sites under one public suffix for the same site, except when a host is
itself a multi-label public suffix such as `co.uk`.

Host names are compared with ASCII case folding only. A host with a
non-ASCII character never matches, not even itself, because Unicode case
folding can map it onto a different host (`mydomİn.com` to
`mydomain.com`). Write internationalized names in their ASCII form
(`xn--` punycode), which compares normally.
