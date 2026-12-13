---
title: Clients and redirect URIs
weight: 30
summary: "How clients are identified (registration, metadata documents, static clients), what a redirect URI may be and how it is matched."
---

## Three kinds of client

**Dynamic clients** (RFC 7591) register themselves at `/oauth/register` when
you enable `WithDCR`. They are public (no secret): the authorization code is
protected by PKCE. The registered `client_id` has the form `oauth_cl_...`.
Registrations that no user ever approved are capped (500 by default): when
the cap is reached the oldest unused ones are evicted, so a flood of
registrations cannot grow the table without bound or push out clients that
people actually use.

**Metadata document clients** use an https URL as `client_id`. The server
fetches the document at that URL during the authorization request, through a
`netpolicy.Policy`: https only, no private, loopback or link-local
destinations (checked at dial time, so DNS rebinding does not help), no
proxy, no redirects, 32 KiB at most, JSON content type. The document must
repeat its own URL as `client_id`, list `redirect_uris`, use no
authentication method but `none` and carry no `client_secret` or keys. Nothing
is stored: the document is fetched again for each request, so the
authorization endpoint's rate limit also limits fetching. In tests use
`WithMetadataDocuments(netpolicy.Policy{AllowPrivate: true, ExtraRoots: ...})`;
`WithoutMetadataDocuments` turns the feature off.

**Static clients** are configured by the operator with `WithStaticClients`
and are off unless used. With a `Secret` they are confidential: they must
authenticate with `client_secret_basic` or `client_secret_post`, failed
attempts back off exponentially per client and per address, and only a SHA-256
digest of the secret is kept in memory. Load secrets from your secret store,
not from source code.

## Redirect URIs

A redirect URI is accepted at registration (and in a metadata document, and
for static clients) if it:

- is at most 2048 bytes of printable ASCII, absolute, with no fragment, no
  user information and no backslash;
- does not use a denied scheme: `javascript`, `data`, `vbscript`, `file`,
  `about`, `blob`, `filesystem`, `ftp`, `mailto`, `tel`, `sms`,
  `view-source`, `chrome`, `chrome-extension`, `ws`, `wss`, or a
  single-letter scheme;
- is https, http to a loopback host (`localhost`, `127.0.0.0/8`, `::1`), or
  a private-use scheme such as `myapp://callback` (RFC 8252);
- passes `WithRedirectHosts`, if set, for https hosts (`example.com` or
  `*.example.com`; the wildcard does not match the apex).

A client may register up to ten.

At the authorization endpoint the requested URI must **equal** a registered
one, byte for byte. The one exception is RFC 8252 section 7.3: a registered
loopback http URI *without* a port (`http://127.0.0.1/cb`) matches any port
on the same host literal, path and query. `localhost`, `127.0.0.1` and
`[::1]` are different literals. At the token endpoint the redirect URI must be
the exact string used in the authorization request.

A client or redirect URI that does not check out is never redirected to: the
error is shown to the user. Other errors go to the redirect URI with `state`
and `iss`.

## Scopes and resources

Only scopes from `WithScopes` exist. Clients may omit `scope`; the grant
then has none and the application decides what that means. A `resource`
parameter (RFC 8707) must name the server's resource, compared with the
scheme and host lowercased and default ports dropped; absent means the
server's resource. Refresh requests may repeat the grant's scope but cannot
widen or narrow it.
