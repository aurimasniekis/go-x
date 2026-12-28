package webapi

import (
	"net/http"
	"reflect"

	"github.com/aurimasniekis/go-x/apperr"
)

// access is who a route serves.
type access int

const (
	accessPublic   access = iota // no session needed
	accessOptional               // uses a session when there is one
	accessSession                // any session, a limited one too
	accessFull                   // a fully signed-in session
)

// route is one endpoint. The table of [API.routes] is the only source of both
// the mux of [API.Handler] and the document of [API.OpenAPI]. The description
// of a field in that document is the doc tag of the field.
type route struct {
	method, path string // path is relative to the prefix
	id, summary  string
	// description says what a caller must know beyond the summary.
	description string
	access      access
	// Exactly one of serve and serveAs is set. serveAs gets the identity
	// that access requires.
	serve   handler
	serveAs identHandler
	// body is the type of the JSON request body, nil without one.
	body         reflect.Type
	required     []string // required body fields
	optionalBody bool
	query        []queryParam
	status       int // success status
	response     reflect.Type
	// retryAfter marks a redirect that may carry Retry-After.
	retryAfter bool
	// errors are the problem codes of the route beyond those that follow
	// from its access, method and body.
	errors []apperr.Code
}

// queryParam is an optional query parameter.
type queryParam struct{ name, description string }

// Sentences that several operation descriptions share.
const (
	needsSignIn = "Needs a recent sign-in, otherwise it answers reauth_required: call authReauth and retry. "
	needsStepUp = "Needs a recent sign-in, and a recent second factor when two-factor is on, otherwise it answers reauth_required or mfa_required: call authReauth and retry. "
	needsMFA    = "Needs a recent sign-in and a recent second factor, otherwise it answers reauth_required or mfa_required: call authReauth and retry. "
	newSession  = "The session is replaced: use the csrf_token of this response. "
)

// ssoFlowNote describes the sso_flow parameter of failure redirects, which
// only [WithSSOFlowParam] adds.
func (a *API) ssoFlowNote(values string) string {
	if !a.set.ssoFlowParam {
		return ""
	}
	return " The failure redirect also carries sso_flow=" + values + "."
}

// routes lists the endpoints this configuration mounts.
func (a *API) routes() []route {
	const (
		get, post, del = http.MethodGet, http.MethodPost, http.MethodDelete
		ok, noContent  = http.StatusOK, http.StatusNoContent
		redirect       = http.StatusSeeOther
	)
	var (
		me           = reflect.TypeFor[Me]()
		confirmation = reflect.TypeFor[Confirmation]()
		throttled    = []apperr.Code{apperr.CodeRateLimited, apperr.CodeUnavailable}
		stepUp       = []apperr.Code{apperr.CodeReauthRequired, apperr.CodeMFARequired}
	)
	next := queryParam{"next", "The path in the app to return to after the flow. A value that is not a local path of the app is ignored."}
	codes := func(base []apperr.Code, more ...apperr.Code) []apperr.Code {
		return append(append([]apperr.Code(nil), base...), more...)
	}
	rs := []route{
		{method: get, path: "/me", id: "authMe", summary: "The signed-in user, or what a sign-in page needs", description: "Answers 200 also without a session: authenticated is then false, and providers lists what a sign-in page can offer.", access: accessOptional, serve: a.me, status: ok, response: me},
		{method: post, path: "/login", id: "authLogin", summary: "Sign in with a password", description: "When the user has two-factor on, the session is limited (mfa_required is true) until authLoginSecondFactor succeeds.", access: accessPublic, serve: a.login, body: reflect.TypeFor[LoginRequest](), required: []string{"username", "password"}, status: ok, response: me, errors: codes(throttled, CodeInvalidCredentials)},
		{method: post, path: "/login/2fa", id: "authLoginSecondFactor", summary: "Complete a sign-in with a second factor", description: "Needs the limited session of a sign-in and exactly one of code and recovery_code. " + newSession + "Answers conflict when no second factor is pending.", access: accessSession, serveAs: a.login2FA, body: reflect.TypeFor[SecondFactorRequest](), status: ok, response: me, errors: codes(throttled, CodeInvalidCode, apperr.CodeConflict)},
		{method: post, path: "/logout", id: "authLogout", summary: "Sign out", description: "Ends the session and clears its cookie, also without a session. When the session cannot be ended the answer is an error and the cookie stays: the user is still signed in, and the request can be repeated.", access: accessOptional, serve: a.logout, status: noContent},
		{method: post, path: "/logout/others", id: "authLogoutOthers", summary: "End the user's other sessions", access: accessFull, serveAs: a.logoutOthers, status: ok, response: reflect.TypeFor[RevokedSessions]()},
		{method: post, path: "/reauth", id: "authReauth", summary: "Prove the password or second factor again", description: "Renews what reauth_required and mfa_required ask for: a password renews the recent sign-in, a TOTP or recovery code the second factor, and both can be sent. A code also completes a limited session. An account without a password renews its sign-in through authSSOStart with reauth=1. The session is replaced: use the csrf_token of this response.", access: accessSession, serveAs: a.reauth, body: reflect.TypeFor[ReauthRequest](), status: ok, response: me, errors: codes(throttled, CodeInvalidCredentials, CodeInvalidCode, apperr.CodeConflict)},
		{method: post, path: "/password", id: "authChangePassword", summary: "Change the password", description: needsStepUp + "A change ends the other sessions of the user. API tokens stay valid. " + newSession + "If the request fails after the new password is stored, all sessions of the user end.", access: accessFull, serveAs: a.changePassword, body: reflect.TypeFor[ChangePasswordRequest](), required: []string{"new_password"}, status: ok, response: me, errors: codes(throttled, apperr.CodeReauthRequired, CodeInvalidCredentials, apperr.CodeConflict)},
		{method: post, path: "/2fa/enroll", id: "authEnrollTOTP", summary: "Start TOTP enrollment", description: needsSignIn + "Each call makes a new secret and the earlier one stops working. Two-factor is not on until authConfirmTOTP succeeds. Answers conflict when it is already on.", access: accessFull, serveAs: a.enrollTOTP, status: ok, response: reflect.TypeFor[Enrollment](), errors: codes(nil, apperr.CodeReauthRequired, apperr.CodeConflict)},
		{method: post, path: "/2fa/confirm", id: "authConfirmTOTP", summary: "Turn TOTP on with its first code", description: needsSignIn + "The recovery codes are shown in this response only. The session is replaced: me is the new session document, so use its csrf_token. Answers conflict without a pending enrollment.", access: accessFull, serveAs: a.confirmTOTP, body: reflect.TypeFor[CodeRequest](), required: []string{"code"}, status: ok, response: confirmation, errors: codes(throttled, apperr.CodeReauthRequired, CodeInvalidCode, apperr.CodeConflict)},
		{method: post, path: "/2fa/disable", id: "authDisableTOTP", summary: "Turn TOTP off", description: needsMFA + "The recovery codes are deleted too. Answers conflict when two-factor is not on.", access: accessFull, serveAs: a.disableTOTP, status: noContent, errors: codes(stepUp, apperr.CodeConflict)},
		{method: post, path: "/2fa/recovery-codes", id: "authRegenerateRecoveryCodes", summary: "Replace the recovery codes", description: needsMFA + "The new codes are shown in this response only. The old ones, used or not, stop working. Answers conflict when two-factor is not on.", access: accessFull, serveAs: a.regenRecovery, status: ok, response: confirmation, errors: codes(stepUp, apperr.CodeConflict)},
		{method: get, path: "/sessions", id: "authListSessions", summary: "List the user's sessions", access: accessFull, serveAs: a.listSessions, status: ok, response: reflect.TypeFor[[]SessionInfo]()},
		{method: del, path: "/sessions/{id}", id: "authRevokeSession", summary: "End one of the user's sessions", description: "Ending the current session signs this browser out.", access: accessFull, serveAs: a.revokeSession, status: noContent, errors: codes(nil, apperr.CodeNotFound)},
		{method: get, path: "/sso/{provider}/start", id: "authSSOStart", summary: "Redirect to an identity provider", description: "A browser navigation, not a call for fetch: it redirects to the identity provider. With reauth=1 a signed-in user authenticates there again, which renews the recent sign-in. A start over the rate limit, or one that cannot reach the provider, redirects to the failure path of the app with sso_error=rate_limited or sso_error=unavailable." + a.ssoFlowNote("login or reauth") +
			" Some errors still answer problem JSON: not_found for an unknown provider or without single sign-on, with reauth=1 also unauthenticated without a session and mfa_required for a limited one, and server errors in reading the session or its user.", access: accessOptional, serve: a.ssoStart, query: []queryParam{next, {"reauth", "Set to 1 to have the signed-in user authenticate again."}}, status: redirect, retryAfter: true, errors: codes(stepUp[1:], apperr.CodeNotFound, apperr.CodeUnauthenticated)},
		{method: get, path: "/sso/{provider}/callback", id: "authSSOCallback", summary: "Finish an SSO flow and redirect into the app", description: "The identity provider sends the browser here, with query parameters that it sets: a navigation, not a call for fetch. It redirects into the app, on success to the next path of the start or the success path, and on an error to the failure path of the flow with sso_error: failed (also for errors of the server itself), denied (the provider reported an error), unavailable (the provider could not be reached or did not accept the sign-in code), not_allowed (there is no account that may sign in with the identity) or linked_elsewhere (the identity belongs to another user)." + a.ssoFlowNote("login, link or reauth") +
			" Problem JSON answers only on a server without single sign-on (not_found) or when the session or its user cannot be read.", access: accessOptional, serve: a.ssoCallback, query: []queryParam{{name: "state"}, {name: "code"}, {name: "iss"}, {name: "error"}, {name: "error_description"}}, status: redirect, errors: codes(nil, apperr.CodeNotFound)},
	}
	if a.cfg.Tokens != nil {
		rs = append(rs,
			route{method: post, path: "/tokens", id: "authIssueToken", summary: "Issue an API token", description: needsStepUp + "The raw token is in this response only. Answers forbidden when the caller holds none of the requested permissions, and not_found on a server without API tokens.", access: accessFull, serveAs: a.issueToken, body: reflect.TypeFor[IssueTokenRequest](), required: []string{"name"}, status: http.StatusCreated, response: reflect.TypeFor[IssuedToken](), errors: codes(stepUp, apperr.CodeForbidden, apperr.CodeNotFound)},
			route{method: get, path: "/tokens", id: "authListTokens", summary: "List the user's API tokens", description: "Raw token values are not included. Revoked tokens are left out, expired ones are not. Answers not_found on a server without API tokens.", access: accessFull, serveAs: a.listTokens, status: ok, response: reflect.TypeFor[[]TokenInfo](), errors: codes(nil, apperr.CodeNotFound)},
			route{method: del, path: "/tokens/{id}", id: "authRevokeToken", summary: "Revoke an API token", description: "Answers not_found for a token that is not the caller's, and on a server without API tokens.", access: accessFull, serveAs: a.revokeToken, status: noContent, errors: codes(nil, apperr.CodeNotFound)},
		)
	}
	if _, linking := a.linker(); linking {
		link := func(w http.ResponseWriter, r *http.Request) error { return a.ssoBegin(w, r, true) }
		rs = append(rs,
			route{method: post, path: "/sso/{provider}/link", id: "authLinkIdentity", summary: "Start linking an SSO identity", description: "A JSON call, not a navigation: it returns the authorization URL of the identity provider, and the browser then navigates there. " + needsStepUp +
				"Here rate_limited and unavailable answer problem JSON. Errors after the browser has left come from authSSOCallback, as a redirect to the failure path for linking with sso_error." + a.ssoFlowNote("link") +
				" Answers not_found for an unknown provider and on a server without identity linking.", access: accessFull, serve: link, body: reflect.TypeFor[LinkRequest](), optionalBody: true, query: []queryParam{next}, status: ok, response: reflect.TypeFor[LinkStart](), errors: codes(throttled, apperr.CodeReauthRequired, apperr.CodeNotFound)},
			route{method: get, path: "/identities", id: "authListIdentities", summary: "List the linked SSO identities", description: "Answers not_found on a server without identity linking.", access: accessFull, serveAs: a.listIdentities, status: ok, response: reflect.TypeFor[IdentityList](), errors: codes(nil, apperr.CodeNotFound)},
			route{method: del, path: "/identities/{id}", id: "authUnlinkIdentity", summary: "Unlink an SSO identity", description: needsStepUp + "Ends the other sessions of the user that signed in through the issuer of the identity. Answers conflict when it is the only way to sign in, and not_found for an identity that the user does not have or on a server without identity linking.", access: accessFull, serveAs: a.unlinkIdentity, status: noContent, errors: codes(stepUp, apperr.CodeNotFound, apperr.CodeConflict)},
		)
	}
	return rs
}

func (a *API) buildHandler() http.Handler {
	m := http.NewServeMux()
	p := a.set.prefix
	routes := a.routes()
	for i := range routes {
		rt := &routes[i]
		var h http.HandlerFunc
		switch {
		case rt.serve != nil:
			h = a.plain(rt.serve)
		case rt.access == accessFull:
			h = a.full(rt.serveAs)
		default:
			h = a.anySession(rt.serveAs)
		}
		m.HandleFunc(rt.method+" "+p+rt.path, h)
	}
	m.HandleFunc(p+"/", a.plain(func(http.ResponseWriter, *http.Request) error {
		return apperr.New(apperr.CodeNotFound, "no such endpoint")
	}))
	return a.Browser()(m)
}
