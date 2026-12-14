# auth/oidc

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/auth/oidc.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/auth/oidc)

Hardened OpenID Connect relying party: discovery and key sets through netpolicy, Authorization Code with PKCE and single-use state, ID token verification, claim extraction and an in-process test IdP.

- **One client, many providers.** A `Provider` is plain data you keep in
  your own storage; the client caches discovery per provider and version.
- **Hardened by default**: https only, no private networks, no redirects,
  endpoints on the issuer's site (all through the go-x `netpolicy` module),
  RS256, ES256 and EdDSA only, PKCE (S256) always, clock skew at most 60 s,
  state lifetime at most 10 min.
- **Single-use state** with a nonce and a browser-binding cookie; state,
  nonce and binding are stored as digests (optionally keyed), the PKCE
  verifier sealed by your `Sealer` when one is configured (stored as is
  otherwise).
- **ID token checks**: iss, aud, azp, exp, iat, nbf, nonce (constant time),
  at_hash, a single signature, a key from the provider's key set (bounded
  refetch for unknown keys).
- **Step-up**: `prompt=login max_age=0` and a verified `auth_time` for
  re-authentication flows; `acr_values` are requested and enforced on every
  flow that sets them.
- **Claims** including nested and URL-named groups claims, `JITRules` for
  first-sign-in checks (e-mail domains, Entra `tid` tenants, Google `hd`
  domains, groups), `Claims.Extra` for raw claims, RP-initiated logout URLs and `SanitizeReturnTo`.
- **`oidctest`**: an in-process provider with key rotation and malformed
  token knobs, and a conformance suite for `StateStore` implementations.

Protocol only: provider CRUD, identity linking, group-to-role mapping, user
creation and sessions stay in your application.

Dependencies: the go-x `netpolicy` module, `github.com/go-jose/go-jose/v4`
(JWS verification, Apache-2.0) and `golang.org/x/oauth2` (code exchange,
BSD-3). It does not use `go-oidc`: discovery and key handling are small and
need the policy and refetch rules above.

## Install

```sh
go get github.com/aurimasniekis/go-x/auth/oidc@latest
```

## Usage

```go
client := oidc.NewClient(store, // store: oidc.NewMemoryStore() or your own StateStore
    oidc.WithRedirectURI("https://app.example/auth/callback"),
    oidc.WithSealer(sealer),       // seals the PKCE verifier in the store
    oidc.WithNamespace("acme"),
)
provider := oidc.Provider{ID: "corp", Issuer: "https://idp.example", ClientID: "acme", ClientSecret: secret}

// Sign-in handler:
start, err := client.Start(ctx, provider, oidc.StartInput{Purpose: "login", ReturnTo: r.URL.Query().Get("next")})
if err != nil {
    return err
}
http.SetCookie(w, &http.Cookie{Name: "oidc_binding", Value: start.Binding, Path: "/auth/callback",
    Expires: start.ExpiresAt, HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode})
http.Redirect(w, r, start.RedirectURL, http.StatusFound)

// Callback handler:
b, _ := r.Cookie("oidc_binding")
q := r.URL.Query()
res, err := client.Callback(ctx, provider, oidc.CallbackInput{
    State: q.Get("state"), Code: q.Get("code"), Binding: b.Value, Issuer: q.Get("iss"),
    Error: q.Get("error"), ErrorDescription: q.Get("error_description"),
})
// res.Claims.Issuer + res.Claims.Subject identify the user; res.ReturnTo is safe to redirect to.
```

Guides: [setup](docs/setup.md), [storage and sealing](docs/storage.md),
[testing with oidctest](docs/testing.md) and the
[threat model](docs/threat-model.md). The API reference is on pkg.go.dev.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
