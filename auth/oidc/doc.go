// Package oidc is a hardened OpenID Connect relying party: it signs users
// in through one or many external identity providers with the
// Authorization Code flow and PKCE, and hands your application verified
// identity claims. It does protocol only. Provider storage, identity
// linking, group-to-role mapping, user creation and sessions stay in your
// application (see the sibling session module for sessions).
//
// # Flow
//
// Create one [Client] with [NewClient] and a [StateStore] (use
// [NewMemoryStore] for one process, or implement the interface over your
// database and check it with oidctest.RunStateStore). For each login:
//
//  1. [Client.Start] with a [Provider] and a [StartInput]. Redirect the
//     browser to [StartResult.RedirectURL] and set [StartResult.Binding] as
//     a short-lived HttpOnly cookie.
//  2. When the browser returns to your callback endpoint, call
//     [Client.Callback] with the state, code, error and iss query
//     parameters and the cookie value. On success you get a [Result] with
//     the verified [Claims] and the purpose, return path, user and session
//     the flow was started with.
//  3. For sign-out at the provider, redirect to [Client.LogoutURL].
//
// [JITRules] decides whether an unknown user may be created on first
// sign-in, optionally pinned to an Entra tenant or Google Workspace domain
// ([Claims.Tenant], [Claims.HostedDomain]); [Claims.Extra] reads any other
// claim of the ID token. [SanitizeReturnTo] makes a return path safe to store.
//
// # What is enforced
//
// Discovery, key sets and token requests go through the netpolicy module:
// https only, no private networks, no redirects, endpoints on the issuer's
// site, the issuer in the document equal to the configured one. The state
// is random, single use and expires within ten minutes; it, the nonce and
// the browser binding are stored as digests, the PKCE verifier sealed with
// your [Sealer] when one is configured (stored as is otherwise). ID tokens must be signed with RS256, ES256 or EdDSA by a
// key from the provider's key set (fetched again for an unknown key, but
// at most every ten seconds), with matching iss, aud, azp, nonce (compared
// in constant time), exp, iat, nbf (within at most 60 seconds of skew) and
// at_hash. When [Provider.ACRValues] is set every flow requires an acceptable
// acr; re-authentication ([StartInput.Reauth]) additionally requires a fresh
// auth_time.
//
// # Zero values and concurrency
//
// A [Provider] is plain data. A [Client] is safe for concurrent use and
// caches discovery per provider; [Client.Forget] or a new
// [Provider.Version] refreshes it. [MemoryStore] and the oidctest provider
// are safe for concurrent use too. The package keeps no global state and
// logs nothing unless given a logger, and then never tokens, codes or
// secrets.
//
// The oidctest package has an in-process provider for tests, including
// knobs for malformed tokens and key rotation.
package oidc
