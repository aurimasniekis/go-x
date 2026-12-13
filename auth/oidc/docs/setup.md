---
title: Setting up sign-in
weight: 10
summary: "Configure providers, start a login, handle the callback, step-up re-authentication, logout and just-in-time provisioning."
---

This guide wires the module into a web application. The module does the
protocol; you own providers, users and sessions.

## The client

```go
client := oidc.NewClient(store,
    oidc.WithRedirectURI("https://app.example/auth/callback"),
    oidc.WithSealer(sealer),
    oidc.WithNamespace("acme"),
    oidc.WithDigestKey(digestKey), // optional: keyed digests in the store
    oidc.WithLogger(logger),       // optional: discovery and key refreshes
)
```

Defaults: state lives 5 minutes (at most 10), clock skew 30 s (at most 60),
a provider's key set is fetched again for an unknown key at most every 10 s,
discovery is cached for an hour, and only RS256, ES256 and EdDSA are
accepted. The redirect URI must be https (http only on a loopback host) and
registered at every provider; pass `StartInput.RedirectURI` to use another
one per flow.

## Providers

A `Provider` holds the issuer, client ID and secret, scopes (`openid` is
always added; default `email profile`), optional `ACRValues` (requested on every flow and enforced on every flow:
the ID token's `acr` must be one of them, or `Callback` returns
`ErrStepUpFailed`), the
`GroupsClaim` (a name, a dotted path such as `realm_access.roles`, or a URL
name) and two relaxations:

- `AllowPrivateNetwork`: the provider lives on a private address.
- `AllowCrossSiteEndpoints`: discovered endpoints may leave the issuer's
  registrable domain (eTLD+1; IPs and single-label hosts compare as is). It
  relaxes only that site check: https, the network policy and the issuer
  match still apply. It is the same rule as an "allow cross-origin
  endpoints" switch in other OIDC clients that skip the registrable-domain
  comparison and nothing else. Pass a public suffix list with
  `WithPublicSuffixList(publicsuffix.List)` so "same site" is exact; without
  one a stricter built-in rule applies.

`CABundlePEM` adds certificate authorities for one provider. Bump `Version`
whenever you change a provider, or call `client.Forget(id)` when you delete
one.

## Sign-in

Call `Start` and redirect to `RedirectURL`. Set `Binding` as an HttpOnly,
Secure, SameSite=Lax cookie that expires at `ExpiresAt` and is scoped to the
callback path: it ties the callback to the browser that started the flow, so
an attacker cannot make a victim finish the attacker's login.

In the callback handler pass the `state`, `code`, `iss`, `error` and
`error_description` parameters and the cookie to `Callback`, then delete the
cookie. The state is consumed even when the callback fails, so a failed
attempt can never be retried: start again.

Errors to branch on:

| Error | Meaning | Suggested response |
| ----- | ------- | ------------------ |
| `ErrInvalidState` | forged, reused, expired or foreign callback | restart sign-in |
| `ErrAuthorizationFailed` | the user or provider declined | show "sign-in cancelled" |
| `ErrProviderUnavailable` | discovery, keys or token endpoint | retry later, alert |
| `ErrExchangeFailed` | the provider refused the code | restart sign-in |
| `ErrTokenValidation` | the ID token is not acceptable | restart, log, alert |
| `ErrStepUpFailed` | re-authentication did not happen | deny the action |

Log the error and the provider ID; never show details to the user.

## Identities and JIT provisioning

Identify a user by `Claims.Issuer` and `Claims.Subject`; never by e-mail.
For a first sign-in use `JITRules` to decide whether an account may be
created (verified e-mail, allowed domains, required groups), then create it
yourself. `EmailDomains` implies a verified e-mail, and compares domains with
ASCII-only case folding (write IDN domains in punycode): a Unicode look-alike
such as U+212A KELVIN SIGN never matches. Map `Claims.Groups` to roles in your own code.

### Tenants and hosted domains

A multi-tenant Microsoft Entra issuer (`common`, `organizations`) or Google
accepts accounts from many organizations, so the issuer alone does not pin
yours. `Claims.Tenant` is the `tid` claim and `Claims.HostedDomain` the `hd`
claim. Set `JITRules.Tenants` or `JITRules.HostedDomains` to allow only your
tenant IDs or Workspace domains; a token without the claim is refused with
reason `tenant` or `hosted_domain`. Reasons are checked in the order
`email_unverified`, `email_missing`, `email_domain`, `tenant`,
`hosted_domain`, `group`.

### Other claims

`Claims.Raw` holds all claims of the verified ID token as JSON, and
`Claims.Extra(name, &v)` decodes one top-level claim into `v`
(`ErrClaimNotFound` when it is absent). Raw claims are provider-supplied but
signature-verified; validate their shape before trusting them.

## Link, step-up and logout

- Link an identity to a signed-in user with `Purpose: "link"` and
  `UserID`/`SessionID`; in the callback check that they equal the current
  user and session before linking.
- For a sensitive action start a flow with `Reauth: true`. The request carries
  `prompt=login` and `max_age=0`, and `Callback` returns `ErrStepUpFailed`
  unless the token has an `auth_time` no earlier than the flow's start minus the
  clock skew (60 seconds by default), and, like every flow, an `acr` among
  `ACRValues` when those are set. Then record the re-authentication in your
  session.
- `LogoutURL(ctx, provider, res.IDToken, postLogoutURL)` builds the
  RP-initiated logout redirect, or returns `ErrLogoutUnsupported`. Register
  the post-logout URL at the provider.
