package oidc

import "errors"

// Errors returned by this package. Callers branch on them with
// [errors.Is]; they arrive wrapped with details that never include tokens,
// codes, secrets or state values.
var (
	// ErrInvalidProvider reports a [Provider] that fails [Provider.Validate]
	// or whose endpoints are refused by the network policy. [Client.Start],
	// [Client.Callback] and [Client.LogoutURL] return it.
	ErrInvalidProvider = errors.New("oidc: invalid provider")

	// ErrInvalidState reports a callback that does not belong to a pending
	// login: unknown, reused or expired state, a wrong or missing browser
	// binding, a state started for another provider, a mismatching issuer
	// parameter, or missing inputs. [Client.Callback] returns it. Treat it as
	// a possible forgery or a stale page, and ask the user to start over.
	ErrInvalidState = errors.New("oidc: invalid or expired state")

	// ErrProviderUnavailable reports a provider that could not be used:
	// discovery or the key set could not be fetched or is unacceptable
	// (wrong issuer, endpoints off the issuer's site, no usable algorithm,
	// no PKCE support), or the network policy refused a request.
	// [Client.Start], [Client.Callback] and [Client.LogoutURL] return it.
	ErrProviderUnavailable = errors.New("oidc: provider unavailable")

	// ErrAuthorizationFailed reports that the provider answered the
	// authorization request with an error (for example access_denied). The
	// wrapped message names the provider's error code only.
	// [Client.Callback] returns it, after consuming the state.
	ErrAuthorizationFailed = errors.New("oidc: authorization failed")

	// ErrExchangeFailed reports that the provider's token endpoint refused
	// the authorization code or answered without an ID token.
	// [Client.Callback] returns it.
	ErrExchangeFailed = errors.New("oidc: code exchange failed")

	// ErrTokenValidation reports an ID token that failed verification:
	// malformed, signed with an unlisted algorithm or unknown key, or with a
	// wrong issuer, audience, authorized party, expiry, issue time, not-before
	// time or nonce. [Client.Callback] returns it.
	ErrTokenValidation = errors.New("oidc: id token validation failed")

	// ErrStepUpFailed reports a re-authentication that the provider did not
	// perform: the ID token has no auth_time, an auth_time older than the
	// start of the flow, or an acr value outside [Provider.ACRValues].
	// [Client.Callback] returns it for flows started with
	// [StartInput.Reauth].
	ErrStepUpFailed = errors.New("oidc: step-up authentication failed")

	// ErrLogoutUnsupported reports a provider that advertises no
	// end_session_endpoint. [Client.LogoutURL] returns it.
	ErrLogoutUnsupported = errors.New("oidc: provider has no end session endpoint")

	// ErrStateNotFound is what a [StateStore] returns from Take for an
	// unknown, consumed or purged state. [Client.Callback] reports it as
	// [ErrInvalidState].
	ErrStateNotFound = errors.New("oidc: state not found")
)

// Internal causes, wrapped by the exported errors above.
var (
	errSeal          = errors.New("oidc: sealing the verifier failed")
	errRedirectURI   = errors.New("oidc: redirect uri must be an absolute https url without fragment, or http on a loopback host")
	errDocument      = errors.New("unacceptable discovery document")
	errEmptyDigest   = errors.New("oidc: memory store: empty state digest")
	errDuplicateFlow = errors.New("oidc: memory store: duplicate state")
)
