---
title: Testing with oidctest
weight: 30
summary: "Run a full login against the in-process provider, produce malformed tokens, rotate keys and count fetches."
---

`oidctest.New(t)` starts an in-process provider on a loopback test server
(closed with the test). It serves discovery, a key set, an authorization
endpoint that redirects at once and a token endpoint that checks the client
secret, the single-use code and PKCE.

```go
idp := oidctest.New(t)
client := oidc.NewClient(oidc.NewMemoryStore(),
    oidc.WithRedirectURI("https://app.example/callback"),
    oidc.WithNetPolicy(idp.NetPolicy())) // loopback and plain http, tests only
provider := idp.Provider("corp")

start, _ := client.Start(ctx, provider, oidc.StartInput{})
res, err := client.Callback(ctx, provider, idp.Follow(ctx, start))
```

`Follow` plays the browser: it requests the authorization URL and returns the
`CallbackInput` the callback would receive. Because the provider listens on
loopback, a test needs `NetPolicy()`; production code keeps the default
policy.

## Knobs

| Method | Effect |
| ------ | ------ |
| `ModifyClaims(fn)` | edit the ID token claims (delete `nonce`, change `aud`, add `groups`) |
| `SetSigningAlg(alg)` | `RS256`, `ES256`, `EdDSA`, or the broken `none` and `HS256` |
| `RotateKey(retireOld)`, `UnpublishKeys()` | key rotation and unknown keys |
| `OmitKeyID`, `CorruptSignature`, `TamperToken` | malformed tokens |
| `ModifyDiscovery(fn)` | wrong issuer, endpoints on another site, missing PKCE |
| `FailToken(status)` | token endpoint failure |
| `SendIssuerParam(on)` | RFC 9207 `iss` parameter on the redirect |
| `Hits()`, `LastAuthRequest()` | what the provider received |

Use `oidctest.WithClock` together with `oidc.WithClock` to move time. Tests
for your own handlers should assert that each rejection above ends in the
sign-in failing closed.

`oidctest.RunStateStore` checks your `StateStore`; see [storage](storage.md).
