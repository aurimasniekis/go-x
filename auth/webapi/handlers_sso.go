package webapi

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/auth/oidc"
	"github.com/aurimasniekis/go-x/auth/session"
)

// bindingCookie ties an SSO flow to the browser that started it, so a
// callback URL pasted into another browser is refused. One per provider, with
// the callback path as its Path.
const bindingCookie = "webapi_sso_binding"

// linkMarkerCookie marks the browser of a link or reauth flow (its value is
// the flow kind), so a refused callback, whose flow state is gone, is audited
// as identity.link and sent to that flow's failure path. It carries no
// authority: it only picks the audit action and the failure path.
const linkMarkerCookie = "webapi_sso_link"

// SSO flow kinds: the values of the sso_flow redirect parameter (see
// [WithSSOFlowParam]).
const (
	flowLogin  = "login"
	flowLink   = "link"
	flowReauth = "reauth"
)

// ssoPaths returns the SPA paths of one flow: its own when set, the general
// ones of [WithSSOPaths] otherwise.
func (a *API) ssoPaths(flow string) (success, failure string) {
	success, failure = a.set.ssoSuccess, a.set.ssoFailure
	var s, f string
	switch flow {
	case flowLink:
		s, f = a.set.linkSuccess, a.set.linkFailure
	case flowReauth:
		s, f = a.set.reauthSuccess, a.set.reauthFailure
	}
	if s != "" {
		success = s
	}
	if f != "" {
		failure = f
	}
	return success, failure
}

func (a *API) findProvider(id string) (*provider, bool) {
	for i := range a.set.providers {
		if a.set.providers[i].ID == id {
			return &a.set.providers[i], true
		}
	}
	return nil, false
}

func (a *API) callbackPath(id string) string { return a.set.prefix + "/sso/" + id + "/callback" }

// redirectURI is the absolute callback URL of one provider: what a flow sends
// as redirect_uri and what the identity provider must have registered. It
// is built from [Config.PublicURL]; with [WithLoopbackAlias] a request on
// another loopback host (localhost vs 127.0.0.1) keeps that host, because the
// binding cookie is scoped to the host the flow started on.
func (a *API) redirectURI(r *http.Request, id string) string {
	pub, err := url.Parse(a.cfg.PublicURL)
	if err != nil {
		return ""
	}
	host := pub.Host
	if rh, err := url.Parse("//" + r.Host); a.set.loopback && err == nil && isLoopbackHost(pub.Hostname()) && isLoopbackHost(rh.Hostname()) {
		host = rh.Host
	}
	return pub.Scheme + "://" + host + a.callbackPath(id)
}

func isLoopbackHost(h string) bool {
	if h == "localhost" {
		return true
	}
	ip, err := netip.ParseAddr(h)
	return err == nil && ip.IsLoopback()
}

// safeNext returns the SPA path to go to: next when it is a safe local path
// that is not under the API prefix, def otherwise.
func (a *API) safeNext(next, def string) string {
	if next == "" || next == "/" {
		return def
	}
	if to, ok := session.SafeRedirect(next, a.set.prefix); ok {
		return to
	}
	return def
}

// ssoFailed sends the browser back to the SPA with an error flag.
func (a *API) ssoFailed(w http.ResponseWriter, r *http.Request, flow, flag string) {
	_, failure := a.ssoPaths(flow)
	// The configured path may carry a query of its own (SafeRedirect allows
	// one): add the flag to it rather than escape the '?'.
	u, err := url.Parse(failure)
	if err != nil {
		u = &url.URL{Path: "/"}
	}
	q := u.Query()
	q.Set("sso_error", flag)
	if a.set.ssoFlowParam {
		q.Set("sso_flow", flow)
	}
	u.RawQuery = q.Encode()
	http.Redirect(w, r, u.String(), http.StatusSeeOther)
}

// Audit reasons of a callback that did not get as far as a refusal of its own.
const (
	// reasonInternalError marks a callback that failed on an error of this
	// server, such as a store that could not be reached.
	reasonInternalError = "internal_error"
	// reasonUnknownProvider marks a callback for a provider that is not
	// configured.
	reasonUnknownProvider = "sso_unknown_provider"
	// reasonStartUnavailable marks a start that could not send the browser to
	// the provider.
	reasonStartUnavailable = "sso_unavailable"
)

// ssoAction is the audit action of a flow.
func ssoAction(flow string) string {
	switch flow {
	case flowLink:
		return "identity.link"
	case flowReauth:
		return "session.reauth"
	}
	return "login"
}

// ssoBroken ends a callback that failed on err, an error of [API.internal]:
// it logs err, audits one failure of the flow without any of the error's
// text, and sends the browser to the flow's failure path. The log record goes
// where the problem writer logs, at its levels: a canceled request is not an
// error of this server.
func (a *API) ssoBroken(w http.ResponseWriter, r *http.Request, flow string, u *User, target audit.Target, details map[string]any, err error) {
	log := a.pw.Logger
	if log == nil {
		log = a.set.log
	}
	level := slog.LevelError
	if code := apperr.CodeOf(err); code == apperr.CodeCanceled {
		level = slog.LevelDebug
	} else if code == apperr.CodeDeadlineExceeded {
		level = slog.LevelWarn
	}
	log.LogAttrs(r.Context(), level, "webapi: sso callback failed", slog.String("flow", flow), slog.String("error", err.Error()))
	a.audit(r, u, ssoAction(flow), audit.OutcomeFailure, reasonInternalError, target, details)
	a.ssoFailed(w, r, flow, "failed")
}

// signInDetail is the audit detail of a sign-in that was refused or failed
// after the provider's claims were verified. The subject lets an
// administrator find the account of somebody who was refused.
func signInDetail(c oidc.Claims) map[string]any {
	return map[string]any{"method": "oidc", "issuer": c.Issuer, "subject": c.Subject}
}

// ssoStart sends the browser to the provider. With reauth=1 and a signed-in
// session it asks the provider to authenticate the user again, which
// satisfies a reauth_required problem for accounts without a password.
func (a *API) ssoStart(w http.ResponseWriter, r *http.Request) error {
	return a.ssoBegin(w, r, false)
}

// linkNext reads next for a link start: the query parameter when present,
// else the JSON body's next. A request without a Content-Type has no body to
// read.
func linkNext(w http.ResponseWriter, r *http.Request) (string, error) {
	if next := r.URL.Query().Get("next"); next != "" {
		return next, nil
	}
	if r.Header.Get("Content-Type") == "" {
		return "", nil
	}
	var b LinkRequest
	if err := decode(w, r, &b); err != nil {
		return "", err
	}
	return b.Next, nil
}

// ssoBegin starts a flow: login (or reauth) normally, link for the signed-in
// user when link is set. A link start answers with JSON instead of a redirect.
func (a *API) ssoBegin(w http.ResponseWriter, r *http.Request, link bool) error {
	p, ok := a.findProvider(r.PathValue("provider"))
	if !ok || a.set.oidc == nil {
		return apperr.New(apperr.CodeNotFound, "no such provider")
	}
	flow := flowLogin
	switch {
	case link:
		flow = flowLink
	case r.URL.Query().Get("reauth") == "1":
		flow = flowReauth
	}
	// A link start is a JSON endpoint: its failures are problem+json (the
	// same codes the flags carry), not a redirect a fetch would follow to the
	// SPA's HTML. The browser flows keep redirecting.
	failStart := func(code apperr.Code, msg, flag string) error {
		if link {
			return apperr.New(code, "%s", msg)
		}
		a.ssoFailed(w, r, flow, flag)
		return nil
	}
	// Every start stores a flow record, and nobody has to be signed in to
	// ask: bound what one network can add (and so what it can crowd out).
	if !a.ip(r).IsValid() {
		a.set.log.ErrorContext(r.Context(), "webapi: no valid client address; refusing an SSO start (see WithClientIP)")
		return failStart(apperr.CodeUnavailable, "try again later", "unavailable")
	}
	if ok, wait := a.start.Allow(a.ipKey(r)); !ok {
		wait = max(wait, time.Second)
		if link {
			e := apperr.New(apperr.CodeRateLimited, "too many sign-in attempts, wait and try again")
			e.RetryAfter = wait
			return e
		}
		w.Header().Set("Retry-After", strconv.Itoa(int(wait.Round(time.Second)/time.Second)))
		a.ssoFailed(w, r, flow, "rate_limited")
		return nil
	}
	next := r.URL.Query().Get("next")
	if link {
		var err error
		if next, err = linkNext(w, r); err != nil {
			return err
		}
	}
	in := oidc.StartInput{Purpose: "login", RedirectURI: a.redirectURI(r, p.ID), ReturnTo: a.safeNext(next, "")}
	if in.ReturnTo == "" {
		in.ReturnTo = "/"
	}
	switch {
	case link:
		id, err := fullIdentity(r)
		if err != nil {
			return err
		}
		if err := a.stepUp(id, id.user.TOTPEnabled); err != nil {
			return err
		}
		// Reauth: the provider must ask the user to authenticate (prompt=login,
		// max_age=0) and vouch for a fresh sign-in, so a provider session the
		// user did not choose cannot silently supply the identity.
		in.Purpose, in.Reauth, in.UserID, in.SessionID = "link", true, id.user.ID, id.sess.ID
	case flow == flowReauth:
		id, err := fullIdentity(r)
		if err != nil {
			return err
		}
		in.Purpose, in.Reauth, in.UserID, in.SessionID = "reauth", true, id.user.ID, id.sess.ID
	}
	start, err := a.set.oidc.Start(r.Context(), p.Provider, in)
	if err != nil {
		a.set.log.WarnContext(r.Context(), "webapi: oidc start", "provider", p.ID, "err", err)
		// As for a callback, the redirect leaves the reason to the audit
		// trail. A refused client address is only logged: that refusal comes
		// before the rate limit, so anyone could add an entry per request.
		if !link {
			a.audit(r, nil, ssoAction(flow), audit.OutcomeFailure, reasonStartUnavailable, audit.Target{}, map[string]any{"method": "oidc", "provider": p.ID})
		}
		return failStart(apperr.CodeUnavailable, "the identity provider is unavailable, try again later", "unavailable")
	}
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // Secure follows the public URL scheme: plain HTTP is for local development only
		Name: bindingCookie, Value: start.Binding, Path: a.callbackPath(p.ID), Expires: start.ExpiresAt,
		HttpOnly: true, Secure: a.secure, SameSite: http.SameSiteLaxMode,
	})
	if flow != flowLogin {
		http.SetCookie(w, &http.Cookie{ //nolint:gosec // as above: Secure follows the public URL scheme
			Name: linkMarkerCookie, Value: flow, Path: a.callbackPath(p.ID), Expires: start.ExpiresAt,
			HttpOnly: true, Secure: a.secure, SameSite: http.SameSiteLaxMode,
		})
	}
	if link {
		// The SPA navigates to the URL itself: a link start is a POST with
		// the CSRF token, so another site cannot start one for the user.
		writeJSON(w, http.StatusOK, LinkStart{URL: start.RedirectURL})
		return nil
	}
	http.Redirect(w, r, start.RedirectURL, http.StatusSeeOther)
	return nil
}

// ssoCallback finishes the flow and redirects back into the SPA. Errors are
// a query flag on the failure path, never a body: the reason stays in the log
// and the audit trail. Only without single sign-on is there no SPA path to
// speak of, and the answer is 404.
func (a *API) ssoCallback(w http.ResponseWriter, r *http.Request) error {
	if a.set.oidc == nil {
		return apperr.New(apperr.CodeNotFound, "no such provider")
	}
	// The marker names the flow of a refused callback; "1" is what earlier
	// versions set for a link.
	flow := flowLogin
	if c, err := r.Cookie(linkMarkerCookie); err == nil {
		flow = flowLink
		if c.Value == flowReauth {
			flow = flowReauth
		}
	}
	p, ok := a.findProvider(r.PathValue("provider"))
	if !ok {
		// For example one removed from the settings during a sign-in. The
		// value in the URL is anyone's to choose: it is not recorded.
		a.audit(r, nil, ssoAction(flow), audit.OutcomeFailure, reasonUnknownProvider, audit.Target{}, map[string]any{"method": "oidc"})
		a.ssoFailed(w, r, flow, "failed")
		return nil
	}
	var binding string
	if c, err := r.Cookie(bindingCookie); err == nil {
		binding = c.Value
	}
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // as above: Secure follows the public URL scheme
		Name: bindingCookie, Path: a.callbackPath(p.ID), Expires: time.Unix(0, 0), MaxAge: -1,
		HttpOnly: true, Secure: a.secure, SameSite: http.SameSiteLaxMode,
	})
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // as above: Secure follows the public URL scheme
		Name: linkMarkerCookie, Path: a.callbackPath(p.ID), Expires: time.Unix(0, 0), MaxAge: -1,
		HttpOnly: true, Secure: a.secure, SameSite: http.SameSiteLaxMode,
	})
	q := r.URL.Query()
	res, err := a.set.oidc.Callback(r.Context(), p.Provider, oidc.CallbackInput{
		State: q.Get("state"), Code: q.Get("code"), Binding: binding, Issuer: q.Get("iss"),
		Error: q.Get("error"), ErrorDescription: q.Get("error_description"),
	})
	if err != nil {
		a.set.log.WarnContext(r.Context(), "webapi: oidc callback refused", "provider", p.ID, "err", err)
		a.audit(r, nil, ssoAction(flow), audit.OutcomeFailure, "sso_refused", audit.Target{}, map[string]any{"method": "oidc", "provider": p.ID})
		flag := "failed"
		switch {
		case errors.Is(err, oidc.ErrAuthorizationFailed):
			flag = "denied"
		case errors.Is(err, oidc.ErrProviderUnavailable), errors.Is(err, oidc.ErrExchangeFailed):
			flag = "unavailable"
		}
		a.ssoFailed(w, r, flow, flag)
		return nil
	}
	flow = flowLogin
	switch res.Purpose {
	case "reauth":
		flow = flowReauth
	case "link":
		flow = flowLink
	}
	success, _ := a.ssoPaths(flow)
	dest := a.safeNext(res.ReturnTo, success)
	switch flow {
	case flowReauth:
		a.ssoReauth(w, r, res, dest)
		return nil
	case flowLink:
		a.ssoLinked(w, r, res, dest)
		return nil
	}
	u, err := a.cfg.Users.UserByIdentity(r.Context(), res.Claims.Issuer, res.Claims.Subject)
	if errors.Is(err, ErrNotFound) {
		// (issuer, subject) is the identity. An e-mail address never finds
		// an account: providers differ on whether they verify it.
		if a.set.jit == nil {
			a.audit(r, nil, "login", audit.OutcomeDenied, "sso_unknown_identity", audit.Target{}, signInDetail(res.Claims))
			a.ssoFailed(w, r, flowLogin, "not_allowed")
			return nil
		}
		if allowed, reason := a.set.jit.Allow(res.Claims); !allowed {
			a.audit(r, nil, "login", audit.OutcomeDenied, "sso_jit_"+reason, audit.Target{}, signInDetail(res.Claims))
			a.ssoFailed(w, r, flowLogin, "not_allowed")
			return nil
		}
		signup := successEvent{action: "user.signup", details: map[string]any{"method": "oidc"}, created: true}
		ctx, rec := a.recordContext(r.Context(), r, signup)
		// A first sign-in that raced another one gets that one's account.
		var existed atomic.Bool
		ctx = ContextWithExistingReport(ctx, func() { existed.Store(true) })
		u, err = a.cfg.Users.CreateFederated(ctx, res.Claims)
		if errors.Is(err, ErrNotAllowed) {
			a.audit(r, nil, "login", audit.OutcomeDenied, "sso_not_allowed", audit.Target{}, signInDetail(res.Claims))
			a.ssoFailed(w, r, flowLogin, "not_allowed")
			return nil
		}
		if err == nil {
			// The account is stored: its grants are loaded also when the client
			// has left, or it would have no permissions until another reload.
			err = a.cfg.RBAC.Reload(context.WithoutCancel(r.Context()))
			if !rec.done() && !existed.Load() {
				signup.user, signup.target = u, audit.Target{Kind: "user", ID: u.ID}
				a.auditSuccess(r, signup)
			}
		}
	}
	// userTarget names the account, once there is one.
	userTarget := func() audit.Target {
		if u.ID == "" {
			return audit.Target{}
		}
		return audit.Target{Kind: "user", ID: u.ID}
	}
	if err != nil {
		a.ssoBroken(w, r, flowLogin, nil, userTarget(), signInDetail(res.Claims), a.internal("sso sign-in", err))
		return nil
	}
	// The provider vouched for the user, including any second factor it
	// asks for: the local TOTP applies to password sign-ins only, unless
	// WithSSOSecondFactor asks for it here too.
	limited := a.set.ssoMFA && u.TOTPEnabled
	was := relied{user: u, anyPassword: true, anyTOTP: !a.set.ssoMFA, issuer: res.Claims.Issuer, subject: res.Claims.Subject}
	_, err = a.startSession(w, r, was, "oidc", p.ID, limited, map[string]string{sessionIssuerKey: res.Claims.Issuer},
		map[string]any{"method": "oidc", "issuer": res.Claims.Issuer, "second_factor_pending": limited})
	if errors.Is(err, ErrAccountChanged) {
		a.audit(r, nil, "login", audit.OutcomeFailure, reasonAccountChanged, audit.Target{Kind: "user", ID: u.ID}, signInDetail(res.Claims))
		a.ssoFailed(w, r, flowLogin, "failed")
		return nil
	}
	if err != nil {
		a.ssoBroken(w, r, flowLogin, nil, userTarget(), signInDetail(res.Claims), err)
		return nil
	}
	http.Redirect(w, r, dest, http.StatusSeeOther)
	return nil
}

// ssoReauth completes a reauthentication flow: the identity must belong to
// the signed-in user and the flow to this very session.
func (a *API) ssoReauth(w http.ResponseWriter, r *http.Request, res *oidc.Result, dest string) {
	id := identityFrom(r.Context())
	if id == nil || id.p.Limited || res.SessionID != id.sess.ID || res.UserID != id.user.ID || !res.Reauth {
		a.audit(r, nil, "session.reauth", audit.OutcomeFailure, "sso_session_mismatch", audit.Target{}, nil)
		a.ssoFailed(w, r, flowReauth, "failed")
		return
	}
	u, err := a.cfg.Users.UserByIdentity(r.Context(), res.Claims.Issuer, res.Claims.Subject)
	if err != nil && !errors.Is(err, ErrNotFound) {
		a.ssoBroken(w, r, flowReauth, &id.user, audit.Target{}, map[string]any{"method": "oidc"}, a.internal("load identity", err))
		return
	}
	if err != nil || u.ID != id.user.ID {
		a.audit(r, &id.user, "session.reauth", audit.OutcomeFailure, "sso_identity_mismatch", audit.Target{}, nil)
		a.ssoFailed(w, r, flowReauth, "failed")
		return
	}
	was := relied{issuer: res.Claims.Issuer, subject: res.Claims.Subject}
	_, err = a.rotate(w, r, id, session.RotateInput{Reauthenticated: true}, was, "session.reauth",
		&successEvent{user: id.user, action: "session.reauth", details: map[string]any{"method": "oidc"}})
	if errors.Is(err, ErrAccountChanged) || errors.Is(err, session.ErrUnauthorized) {
		// rotate has audited this one.
		a.ssoFailed(w, r, flowReauth, "failed")
		return
	}
	if err != nil {
		a.ssoBroken(w, r, flowReauth, &id.user, audit.Target{}, map[string]any{"method": "oidc"}, err)
		return
	}
	http.Redirect(w, r, dest, http.StatusSeeOther)
}
