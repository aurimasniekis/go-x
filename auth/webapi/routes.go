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
// the mux of [API.Handler] and the document of [API.OpenAPI].
type route struct {
	method, path string // path is relative to the prefix
	id, summary  string
	access       access
	// Exactly one of serve and serveAs is set. serveAs gets the identity
	// that access requires.
	serve   handler
	serveAs identHandler
	// body is the type of the JSON request body, nil without one.
	body         reflect.Type
	required     []string // required body fields
	optionalBody bool
	query        []string // optional query parameters
	status       int      // success status
	response     reflect.Type
	// retryAfter marks a redirect that may carry Retry-After.
	retryAfter bool
	// errors are the problem codes of the route beyond those that follow
	// from its access, method and body.
	errors []apperr.Code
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
	codes := func(base []apperr.Code, more ...apperr.Code) []apperr.Code {
		return append(append([]apperr.Code(nil), base...), more...)
	}
	rs := []route{
		{method: get, path: "/me", id: "authMe", summary: "The signed-in user, or what a sign-in page needs", access: accessOptional, serve: a.me, status: ok, response: me},
		{method: post, path: "/login", id: "authLogin", summary: "Sign in with a password", access: accessPublic, serve: a.login, body: reflect.TypeFor[LoginRequest](), required: []string{"username", "password"}, status: ok, response: me, errors: codes(throttled, CodeInvalidCredentials)},
		{method: post, path: "/login/2fa", id: "authLoginSecondFactor", summary: "Complete a sign-in with a second factor", access: accessSession, serveAs: a.login2FA, body: reflect.TypeFor[SecondFactorRequest](), status: ok, response: me, errors: codes(throttled, CodeInvalidCode, apperr.CodeConflict)},
		{method: post, path: "/logout", id: "authLogout", summary: "Sign out", access: accessOptional, serve: a.logout, status: noContent},
		{method: post, path: "/logout/others", id: "authLogoutOthers", summary: "End the user's other sessions", access: accessFull, serveAs: a.logoutOthers, status: ok, response: reflect.TypeFor[RevokedSessions]()},
		{method: post, path: "/reauth", id: "authReauth", summary: "Prove the password or second factor again", access: accessSession, serveAs: a.reauth, body: reflect.TypeFor[ReauthRequest](), status: ok, response: me, errors: codes(throttled, CodeInvalidCredentials, CodeInvalidCode, apperr.CodeConflict)},
		{method: post, path: "/password", id: "authChangePassword", summary: "Change the password", access: accessFull, serveAs: a.changePassword, body: reflect.TypeFor[ChangePasswordRequest](), required: []string{"new_password"}, status: ok, response: me, errors: codes(throttled, apperr.CodeReauthRequired, CodeInvalidCredentials, apperr.CodeConflict)},
		{method: post, path: "/2fa/enroll", id: "authEnrollTOTP", summary: "Start TOTP enrollment", access: accessFull, serveAs: a.enrollTOTP, status: ok, response: reflect.TypeFor[Enrollment](), errors: codes(nil, apperr.CodeReauthRequired, apperr.CodeConflict)},
		{method: post, path: "/2fa/confirm", id: "authConfirmTOTP", summary: "Turn TOTP on with its first code", access: accessFull, serveAs: a.confirmTOTP, body: reflect.TypeFor[CodeRequest](), required: []string{"code"}, status: ok, response: confirmation, errors: codes(throttled, apperr.CodeReauthRequired, CodeInvalidCode, apperr.CodeConflict)},
		{method: post, path: "/2fa/disable", id: "authDisableTOTP", summary: "Turn TOTP off", access: accessFull, serveAs: a.disableTOTP, status: noContent, errors: codes(stepUp, apperr.CodeConflict)},
		{method: post, path: "/2fa/recovery-codes", id: "authRegenerateRecoveryCodes", summary: "Replace the recovery codes", access: accessFull, serveAs: a.regenRecovery, status: ok, response: confirmation, errors: codes(stepUp, apperr.CodeConflict)},
		{method: get, path: "/sessions", id: "authListSessions", summary: "List the user's sessions", access: accessFull, serveAs: a.listSessions, status: ok, response: reflect.TypeFor[[]SessionInfo]()},
		{method: del, path: "/sessions/{id}", id: "authRevokeSession", summary: "End one of the user's sessions", access: accessFull, serveAs: a.revokeSession, status: noContent, errors: codes(nil, apperr.CodeNotFound)},
		{method: get, path: "/sso/{provider}/start", id: "authSSOStart", summary: "Redirect to an identity provider", access: accessOptional, serve: a.ssoStart, query: []string{"next", "reauth"}, status: redirect, retryAfter: true, errors: codes(stepUp[1:], apperr.CodeNotFound, apperr.CodeUnauthenticated)},
		{method: get, path: "/sso/{provider}/callback", id: "authSSOCallback", summary: "Finish an SSO flow and redirect into the app", access: accessOptional, serve: a.ssoCallback, query: []string{"state", "code", "iss", "error", "error_description"}, status: redirect, errors: codes(nil, apperr.CodeNotFound, apperr.CodeUnauthenticated)},
	}
	if a.cfg.Tokens != nil {
		rs = append(rs,
			route{method: post, path: "/tokens", id: "authIssueToken", summary: "Issue an API token", access: accessFull, serveAs: a.issueToken, body: reflect.TypeFor[IssueTokenRequest](), required: []string{"name"}, status: http.StatusCreated, response: reflect.TypeFor[IssuedToken](), errors: codes(stepUp, apperr.CodeForbidden)},
			route{method: get, path: "/tokens", id: "authListTokens", summary: "List the user's API tokens", access: accessFull, serveAs: a.listTokens, status: ok, response: reflect.TypeFor[[]TokenInfo]()},
			route{method: del, path: "/tokens/{id}", id: "authRevokeToken", summary: "Revoke an API token", access: accessFull, serveAs: a.revokeToken, status: noContent, errors: codes(nil, apperr.CodeNotFound)},
		)
	}
	if _, linking := a.linker(); linking {
		link := func(w http.ResponseWriter, r *http.Request) error { return a.ssoBegin(w, r, true) }
		rs = append(rs,
			route{method: post, path: "/sso/{provider}/link", id: "authLinkIdentity", summary: "Start linking an SSO identity", access: accessFull, serve: link, body: reflect.TypeFor[LinkRequest](), optionalBody: true, query: []string{"next"}, status: ok, response: reflect.TypeFor[LinkStart](), errors: codes(throttled, apperr.CodeReauthRequired, apperr.CodeNotFound)},
			route{method: get, path: "/identities", id: "authListIdentities", summary: "List the linked SSO identities", access: accessFull, serveAs: a.listIdentities, status: ok, response: reflect.TypeFor[IdentityList]()},
			route{method: del, path: "/identities/{id}", id: "authUnlinkIdentity", summary: "Unlink an SSO identity", access: accessFull, serveAs: a.unlinkIdentity, status: noContent, errors: codes(stepUp, apperr.CodeNotFound, apperr.CodeConflict)},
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
