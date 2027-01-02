---
title: Clients and redirect URIs
weight: 30
summary: "How clients are identified (registration, metadata documents, static and managed clients), what a redirect URI may be and how it is matched."
---

## Four kinds of client

**Dynamic clients** (RFC 7591) register themselves at `/oauth/register` when
you enable `WithDCR`. They are public (no secret) unless you also allow
[confidential ones](#confidential-dynamic-clients): the authorization code is
protected by PKCE. The registered `client_id` has the form `oauth_cl_...`.
Registrations that no user ever approved are capped (500 by default): when
the cap is reached the oldest unused ones are evicted, so a flood of
registrations cannot grow the table without bound or push out clients that
people actually use.

**Metadata document clients** use an https URL as `client_id`. The server
fetches the document at that URL during the authorization request, through a
`netpolicy.Policy`: https only, no private, loopback or link-local
destinations (checked at dial time, so DNS rebinding does not help), no
proxy, no redirects, 32 KiB at most, a JSON content type when the response names one (a missing
`Content-Type` is accepted, any other type is refused). The document must
repeat its own URL as `client_id`, list `redirect_uris`, be usable as a public
client (see [below](#what-a-metadata-document-may-say)) and carry no
`client_secret` or inline `jwks`. Nothing
is stored in the database, but the outcome is cached in memory: a valid
document for its `Cache-Control: max-age` (default 1 minute, at most 5; none
for `no-store`, `no-cache` or `max-age=0`) and a refusal or fetch failure for
30 seconds, with at most 256 entries. At most 8 documents are fetched at the
same time; the next authorization request gets `temporarily_unavailable`
(429) with `Retry-After`. The authorization endpoint's rate limit applies on
top. A changed document is therefore picked up within five minutes. In tests use
`WithMetadataDocuments(netpolicy.Policy{AllowPrivate: true, ExtraRoots: ...})`;
`WithoutMetadataDocuments` turns the feature off.

The requests carry Go's default `User-Agent`. Some hosts refuse it;
`WithMetadataUserAgent("example-auth/1.0 (+https://auth.example.com)")` sends
your own, 1 to 256 bytes of printable ASCII. It goes to whatever server a
client ID names, so put no secret or internal name in it.

**Static clients** are configured by the operator with `WithStaticClients`
and are off unless used. With a `Secret` they are confidential: they must
authenticate with `client_secret_basic` or `client_secret_post`, failed
attempts back off exponentially per client and per address, and only a SHA-256
digest of the secret is kept in memory. Load secrets from your secret store,
not from source code. A secret must be at least 32 bytes
(`MinStaticSecretLen`) or `New` fails: generate it from a CSPRNG.

**Managed clients** are created, changed and deleted by your application at
run time, see [below](#managed-clients). They are off unless you use
`WithManagedClients`.

## What a metadata document may say

A document is written for every authorization server, so this one takes what
applies to it:

- The client is public. `token_endpoint_auth_method` must be `none` or
  absent, or `private_key_jwt` with `none` also listed in
  `token_endpoint_auth_methods_supported`. A document that supports only
  `private_key_jwt`, or names a shared secret method, is refused.
- `grant_types` other than `authorization_code` and `refresh_token` (such as
  `urn:ietf:params:oauth:grant-type:jwt-bearer`) are ignored;
  `authorization_code` must be listed when the field is given.
- `jwks_uri` is ignored and never fetched.

## Your own client ID format

By default only IDs in the server's formats are looked up in the store.
An application that moves clients over from another server admits theirs with
`WithClientIDs`, and can have new managed clients follow the same scheme:

```go
srv, err := oauth.New(store, oauth.WithIssuer(issuer), oauth.WithManagedClients(),
    oauth.WithClientIDs(
        func(id string) bool { return strings.HasPrefix(id, "app_") },
        func() (string, error) { return "app_" + ulid.Make().String(), nil },
    ))
```

- The first function says which IDs are looked up with `Store.Client`. It gets
  untrusted input of 1 to 1024 bytes. The server's own formats are reserved and
  do not depend on it.
- Keep accepting an ID as long as its client has grants: an ID that is not
  looked up is a public client at the token endpoint. An accepted ID without a
  record gets no tokens.
- The second function, which may be nil, names the clients `CreateClient`
  makes. Self-registered clients keep the server's format.
- Whether a client is confidential comes from its record: an `AuthMethod`
  other than `""` or `"none"`, a `SecretDigest` or an `OldSecretDigest`. A
  confidential record must authenticate; a public one must send no secret. A
  record that lost both its method and its digests is a public client, so
  restore it or delete it; only the server's `_cc_` IDs still ask for a secret
  then.
- `FindClient`, `FindClients` and `UpdateClient` strip the digests; a record
  that has one is returned with an `AuthMethod`, `client_secret_basic` if it
  had none.
- An imported secret may have any form. Its stored digest must be what the
  server's hasher makes of it: pass a `token.Hasher` with `WithHasher` if the
  old server digested differently. Imported secrets may be weak, see
  [the threat model](threat-model.md).
- A stored client is known to the authorization endpoint only while its kind
  is on: `WithManagedClients` for a record with `Managed`, else `WithDCR`.
- Static clients take precedence over stored ones.
- Do not accept URL IDs that are meant to be metadata document clients, unless
  you use `WithoutMetadataDocuments`. Document clients have no record, so the
  token endpoint would refuse them, and a confidential record under such an ID
  is asked for its secret although authorization uses the document.

## Managed clients

Use them for clients an operator sets up in your administration pages. Unlike
static clients they live in the store and change without a restart.

```go
srv, err := oauth.New(store, oauth.WithIssuer(issuer), oauth.WithManagedClients())

client, secret, err := srv.CreateClient(ctx, oauth.ManagedClient{
    Name:         "Reports",
    RedirectURIs: []string{"https://reports.example.com/callback"},
    Scopes:       []string{"read"},
}, true) // true: confidential
```

`WithManagedClients` needs a store that implements
[`ManagedClientStore`](storage.md#managed-clients) and `GrantStore`
(`MemoryStore` does), and `ClientSecretStore` for confidential ones. It does
not need `WithDCR`: without it `/oauth/register` answers 404 and clients that
registered earlier stay unknown to the authorization endpoint. The metadata
then advertises `client_secret_basic` and `client_secret_post`.

- The server has no endpoint for management: call the methods from your own
  pages, after checking that the caller may do it.
- The consent page sees `SourceManaged`: the operator vetted the client.
- A client is public or confidential for good. The secret is returned only by
  `CreateClient`; replace it with [`RotateClientSecret`](#rotating-a-secret).
  By default `client_id` has the same form as for registered clients
  (`oauth_cl_...`, `oauth_cc_...`), so a confidential client fails closed if its
  record is damaged; see [your own format](#your-own-client-id-format).
- Redirect URIs follow [the same rules](#redirect-uris) as for every other
  client, `WithRedirectHosts` and `WithLocalhostRedirects` included.
- They are never evicted and do not count towards the cap on unused clients.
- `UpdateClient` replaces name, URI, redirect URIs, scopes and `NoRefresh`
  (all of them: pass the current value to keep one) and never touches secrets.
  Narrowing scopes does not end grants; to apply it to them, also call
  `RevokeGrants(ctx, oauth.GrantSelector{ClientID: id}, reason)`. A consent
  already waiting gets `ErrUnknownRequest` if its redirect URI or one of its
  scopes was removed, and its grant takes the client's `NoRefresh` as it is
  when the user decides.
- `DeleteClient` revokes the client's grants (reason `client_deleted`), so
  its codes and tokens stop working, and a consent waiting at that moment gets
  `ErrUnknownRequest`, from `Request` as well as `Decide`. With `WithTransactor` it is one transaction.
- `UpdateClient` and `DeleteClient` return `ErrNotFound` for self-registered
  clients. `FindClient` and `FindClients` return both kinds, without secret
  digests.
- `CreateClientTx`, `UpdateClientTx` and `DeleteClientTx` run in your
  [transaction](transactions.md). The events are `client_created`,
  `client_updated` and `client_deleted`.
- Turning the option off makes managed clients unknown to the authorization
  endpoint. Tokens they already have keep working: delete the clients first to
  end them.

## Confidential dynamic clients

`WithConfidentialClients` lets a client register with
`token_endpoint_auth_method` `client_secret_basic` or `client_secret_post`.
It is off by default. Registration is open to anyone, so a secret says nothing
about *who* the client is (show these clients as unvetted, like any dynamic
client). What it adds is that a stolen code or refresh token is useless
without the secret too. PKCE stays required.

It needs `WithDCR` and a store that implements
[`ClientSecretStore`](storage.md#confidential-clients); `MemoryStore` does.

- The response carries `client_secret` (`oauth_cs_...`, 256 random bits) and
  `client_secret_expires_at: 0`. The secret is shown once; the store gets
  only its digest, from the same hasher as tokens (`WithHasher`).
- The `client_id` has the form `oauth_cc_...`. A stored client with such an ID
  must authenticate at the token and revocation endpoints, even if its record
  has lost the secret. Either method is accepted, whichever was registered.
- An `oauth_cc_...` ID, or one [`WithClientIDs`](#your-own-client-id-format)
  accepts, that has no record is an unknown client: it gets no tokens, also not
  for codes and refresh tokens issued before the record was deleted. Public
  `oauth_cl_...` clients are not looked up at the token endpoint.
- A secret for an unknown or a public client (static ones included) is checked
  against a dummy, under the same number of throttle steps as a wrong secret.
  Its failures count under two keys of the address only, never one made from
  the ID, which confidential clients do not check: made-up IDs do not lock a
  real client out.
- A request that names no method registers a public client, although RFC 7591
  would default to `client_secret_basic`.
- Failed secrets back off exponentially per client and per address
  (`Limits.ClientAuth`). Anyone who knows a `client_id` can trigger that
  client's backoff and so lock the real client out;
  [count per client and address](#lockout-by-client-id) to prevent it. The default store is per process: with several processes
  pass a `ratelimit.Backoff` over a shared one.
- Metadata document clients stay public. Never used confidential clients are
  evicted under the same cap as public ones.
- Turning the option off stops new registrations; existing clients keep
  authenticating.

### Rotating a secret

```go
// Both secrets work for a day.
secret, err := srv.RotateClientSecret(ctx, clientID, 24*time.Hour)
// After a leak: the old secret stops working at once.
secret, err = srv.RotateClientSecret(ctx, clientID, 0)
```

The server has no endpoint for this: call it from your own administration or
client management page, after checking that the caller may do it. At most two
secrets are valid, so rotating again during a grace period drops the oldest.
Rotation does not revoke grants; after a leak also revoke the ones you doubt
with `RevokeGrant`.

### Lockout by client ID

By default failures count under two keys, the client and the address, and
either one blocks. With `WithClientAuthPerAddress` the first key is the client
*and* address together: someone guessing from one address blocks only that
address, and the real client gets in from its own. The price is that guesses at
one client spread over many addresses are no longer slowed down as a whole.
That is safe for the server's 256-bit secrets, not for guessable static or
imported ones.

## Grant types

A client's `grant_types` in a registration may list
only `authorization_code` and `refresh_token`, and must include
`authorization_code` when it is given. Anything else, such as `implicit`,
`password` or `client_credentials`, is refused with
`invalid_client_metadata`. Leaving `grant_types` out gives both grants.

A metadata document may list other grant types too, which are
[ignored](#what-a-metadata-document-may-say).

A client that lists `authorization_code` without `refresh_token` gets access
tokens only: the server issues no refresh token for it, and its grants refuse
the `refresh_token` grant. The stored `NoRefresh` flag carries that choice
(see [Implementing a store](storage.md)).

## Redirect URIs

A redirect URI is accepted at registration (and in a metadata document, and
for static clients) if it:

- is at most 2048 bytes of printable ASCII, absolute, with no fragment, no
  user information and no backslash;
- does not use a denied scheme: `javascript`, `data`, `vbscript`, `file`,
  `about`, `blob`, `filesystem`, `ftp`, `mailto`, `tel`, `sms`,
  `view-source`, `chrome`, `chrome-extension`, `ws`, `wss`, or a
  single-letter scheme;
- is https, http to the loopback IP literals `127.0.0.1` or `[::1]` (not
  `localhost` [unless allowed](#localhost-redirects), other `127.x` addresses
  or `[::ffff:127.0.0.1]`: RFC 8252 section 8.3 recommends against names that
  may resolve elsewhere), or a
  private-use scheme named by a reverse domain name, so it must contain a dot,
  such as `com.example.app:/callback` (RFC 8252 section 7.1; `myapp://x`,
  `ms-msdt:` or `search-ms:` are refused);
- passes `WithRedirectHosts`, if set, for https hosts (`example.com` or
  `*.example.com`; the wildcard does not match the apex).

A client may register up to ten.

At the authorization endpoint the requested URI must **equal** a registered
one, byte for byte. The one exception is RFC 8252 section 7.3: a registered
loopback http URI (`http://127.0.0.1/cb`, with or without a port) matches any
port on the same host literal, path and query. `127.0.0.1` and `[::1]` are
different literals.

### Localhost redirects

Some clients can only register `http://localhost/...`.
`WithLocalhostRedirects` accepts exactly the host `localhost` (lower case) for
dynamic, metadata document and static clients. A registered localhost URI
matches a requested one with **any port**, also when it was registered with a
port, and the same path and query. It does not match `127.0.0.1` or `[::1]`,
nor do they match it.

It is off by default for a reason. The name is resolved on the user's machine:
a hosts file or DNS setup can point it elsewhere, and it may resolve to both
`127.0.0.1` and `::1`, so that another local program listening on the address
the client does not use receives the authorization code. PKCE keeps that code
from being exchanged without the verifier, but it does not stop the request
from being intercepted or the sign-in from failing. Prefer the IP literals.

The authorization request must not repeat `response_type`, `client_id`,
`redirect_uri`, `scope`, `state`, `code_challenge` or
`code_challenge_method` (RFC 6749 section 3.1). `AuthorizeParamsFromQuery`
lists repeated ones in `AuthorizeParams.Repeated` and `Authorize` refuses
the request with a direct `invalid_request`, never a redirect, because the
repeated `redirect_uri` could be the attacker's. `resource` may repeat if
all values name the server. At the token endpoint the redirect URI must be
the exact string used in the authorization request.

A client or redirect URI that does not check out is never redirected to: the
error is shown to the user. Other errors go to the redirect URI with `state`
and `iss`.

## Scopes and resources

Only scopes from `WithScopes` exist. Clients may omit `scope`; the grant
then has none and the application decides what that means. A `resource`
parameter (RFC 8707) must name the server's resource, compared with the
scheme and host lowercased and default ports dropped; absent means the
server's resource. A refresh may name a subset
of the grant's scopes (with a `GrantStore`), never more.

## Scopes a client may request

A client can be limited to some of the server's scopes: `StaticClient.Scopes`
for configured clients, `Client.Scopes` for stored ones (`ManagedClient.Scopes` sets it for managed
ones). A dynamic client that
registers with a `scope` is limited to it when the store implements
[`GrantStore`](storage.md#grant-administration); metadata documents are not
limited. Empty means every scope.

A limited client that asks for another scope gets `invalid_scope`. One that
names no scope asks for its whole list, never for a grant without scopes, which
an application might read as full access.

Some clients send scopes a server does not have (`offline_access`, another
server's names). `WithIgnoreUnknownScopes` drops them, and those outside the
client's list, instead of refusing the request. If nothing is left, a limited
client asks for its list and any other request is as if it sent no `scope`. A
refresh drops the unknown ones too.

Changing a client's limit does not affect grants it already has: they keep
their scopes, also across refreshes. To end them, revoke them with
`RevokeGrants(ctx, oauth.GrantSelector{ClientID: id}, reason)` (needs a
`GrantStore`); the client then has to be authorized again.
