package webapi

import (
	"errors"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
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

// linkMarkerCookie marks the browser of a link flow, so a refused callback
// (whose flow state is gone) is audited as identity.link. It carries no
// authority: it only picks the audit action.
const linkMarkerCookie = "webapi_sso_link"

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
	if a.set.loopback && isLoopbackHost(pub.Hostname()) {
		if h, _, err := net.SplitHostPort(r.Host); err == nil && isLoopbackHost(h) && r.Host != "" {
			host = r.Host
		} else if isLoopbackHost(r.Host) {
			host = r.Host
		}
	}
	return pub.Scheme + "://" + host + a.callbackPath(id)
}

func isLoopbackHost(h string) bool {
	h = strings.Trim(h, "[]")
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
func (a *API) ssoFailed(w http.ResponseWriter, r *http.Request, flag string) {
	// The configured path may carry a query of its own (SafeRedirect allows
	// one): add the flag to it rather than escape the '?'.
	u, err := url.Parse(a.set.ssoFailure)
	if err != nil {
		u = &url.URL{Path: "/"}
	}
	q := u.Query()
	q.Set("sso_error", flag)
	u.RawQuery = q.Encode()
	http.Redirect(w, r, u.String(), http.StatusSeeOther)
}

// ssoStart sends the browser to the provider. With reauth=1 and a signed-in
// session it asks the provider to authenticate the user again, which
// satisfies a reauth_required problem for accounts without a password.
func (a *API) ssoStart(w http.ResponseWriter, r *http.Request) error {
	return a.ssoBegin(w, r, false)
}

// ssoBegin starts a flow: login (or reauth) normally, link for the signed-in
// user when link is set. A link start answers with JSON instead of a redirect.
func (a *API) ssoBegin(w http.ResponseWriter, r *http.Request, link bool) error {
	p, ok := a.findProvider(r.PathValue("provider"))
	if !ok || a.set.oidc == nil {
		return apperr.New(apperr.CodeNotFound, "no such provider")
	}
	// Every start stores a flow record, and nobody has to be signed in to
	// ask: bound what one network can add (and so what it can crowd out).
	if !a.ip(r).IsValid() {
		a.set.log.ErrorContext(r.Context(), "webapi: no valid client address; refusing an SSO start (see WithClientIP)")
		a.ssoFailed(w, r, "unavailable")
		return nil
	}
	if ok, wait := a.start.Allow(a.ipKey(r)); !ok {
		w.Header().Set("Retry-After", strconv.Itoa(int(max(wait, time.Second).Round(time.Second)/time.Second)))
		a.ssoFailed(w, r, "rate_limited")
		return nil
	}
	in := oidc.StartInput{Purpose: "login", RedirectURI: a.redirectURI(r, p.ID), ReturnTo: a.safeNext(r.URL.Query().Get("next"), "")}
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
	case r.URL.Query().Get("reauth") == "1":
		id, err := fullIdentity(r)
		if err != nil {
			return err
		}
		in.Purpose, in.Reauth, in.UserID, in.SessionID = "reauth", true, id.user.ID, id.sess.ID
	}
	start, err := a.set.oidc.Start(r.Context(), p.Provider, in)
	if err != nil {
		a.set.log.WarnContext(r.Context(), "webapi: oidc start", "provider", p.ID, "err", err)
		a.ssoFailed(w, r, "unavailable")
		return nil
	}
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // Secure follows the public URL scheme: plain HTTP is for local development only
		Name: bindingCookie, Value: start.Binding, Path: a.callbackPath(p.ID), Expires: start.ExpiresAt,
		HttpOnly: true, Secure: a.secure, SameSite: http.SameSiteLaxMode,
	})
	if link {
		http.SetCookie(w, &http.Cookie{ //nolint:gosec // as above: Secure follows the public URL scheme
			Name: linkMarkerCookie, Value: "1", Path: a.callbackPath(p.ID), Expires: start.ExpiresAt,
			HttpOnly: true, Secure: a.secure, SameSite: http.SameSiteLaxMode,
		})
		// The SPA navigates to the URL itself: a link start is a POST with
		// the CSRF token, so another site cannot start one for the user.
		writeJSON(w, http.StatusOK, linkStartDoc{URL: start.RedirectURL})
		return nil
	}
	http.Redirect(w, r, start.RedirectURL, http.StatusSeeOther)
	return nil
}

// linkStartDoc is the response of POST /sso/{provider}/link.
type linkStartDoc struct {
	// URL is the provider's authorization URL; the browser navigates to it.
	URL string `json:"url"`
}

// ssoCallback finishes the flow and redirects back into the SPA. Errors are
// a query flag on the failure path, never a body: the reason stays in the log
// and the audit trail.
func (a *API) ssoCallback(w http.ResponseWriter, r *http.Request) error {
	p, ok := a.findProvider(r.PathValue("provider"))
	if !ok || a.set.oidc == nil {
		return apperr.New(apperr.CodeNotFound, "no such provider")
	}
	var binding string
	if c, err := r.Cookie(bindingCookie); err == nil {
		binding = c.Value
	}
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // as above: Secure follows the public URL scheme
		Name: bindingCookie, Path: a.callbackPath(p.ID), Expires: time.Unix(0, 0), MaxAge: -1,
		HttpOnly: true, Secure: a.secure, SameSite: http.SameSiteLaxMode,
	})
	_, markerErr := r.Cookie(linkMarkerCookie)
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
		action := "login"
		if markerErr == nil {
			action = "identity.link"
		}
		a.audit(r, nil, action, audit.OutcomeFailure, "sso_refused", audit.Target{}, map[string]any{"method": "oidc", "provider": p.ID})
		flag := "failed"
		switch {
		case errors.Is(err, oidc.ErrAuthorizationFailed):
			flag = "denied"
		case errors.Is(err, oidc.ErrProviderUnavailable), errors.Is(err, oidc.ErrExchangeFailed):
			flag = "unavailable"
		}
		a.ssoFailed(w, r, flag)
		return nil
	}
	dest := a.safeNext(res.ReturnTo, a.set.ssoSuccess)
	switch res.Purpose {
	case "reauth":
		return a.ssoReauth(w, r, res, dest)
	case "link":
		return a.ssoLinked(w, r, res, dest)
	}
	u, err := a.cfg.Users.UserByIdentity(r.Context(), res.Claims.Issuer, res.Claims.Subject)
	if errors.Is(err, ErrNotFound) {
		// (issuer, subject) is the identity. An e-mail address never finds
		// an account: providers differ on whether they verify it.
		if a.set.jit == nil {
			a.audit(r, nil, "login", audit.OutcomeDenied, "sso_unknown_identity", audit.Target{}, map[string]any{"method": "oidc", "issuer": res.Claims.Issuer})
			a.ssoFailed(w, r, "not_allowed")
			return nil
		}
		if allowed, reason := a.set.jit.Allow(res.Claims); !allowed {
			a.audit(r, nil, "login", audit.OutcomeDenied, "sso_jit_"+reason, audit.Target{}, map[string]any{"method": "oidc", "issuer": res.Claims.Issuer})
			a.ssoFailed(w, r, "not_allowed")
			return nil
		}
		u, err = a.cfg.Users.CreateFederated(r.Context(), res.Claims)
		if err == nil {
			err = a.cfg.RBAC.Reload(r.Context())
			a.audit(r, &u, "user.signup", audit.OutcomeSuccess, "", audit.Target{Kind: "user", ID: u.ID}, map[string]any{"method": "oidc"})
		}
	}
	if err != nil {
		return a.internal("sso sign-in", err)
	}
	// The provider vouched for the user, including any second factor it
	// asks for: the local TOTP applies to password sign-ins only, unless
	// WithSSOSecondFactor asks for it here too.
	limited := a.set.ssoMFA && u.TOTPEnabled
	if _, err := a.startSession(w, r, u, "oidc", res.Claims.Issuer, limited); err != nil {
		return err
	}
	a.audit(r, &u, "login", audit.OutcomeSuccess, "", audit.Target{}, map[string]any{"method": "oidc", "issuer": res.Claims.Issuer, "second_factor_pending": limited})
	http.Redirect(w, r, dest, http.StatusSeeOther)
	return nil
}

// ssoReauth completes a reauthentication flow: the identity must belong to
// the signed-in user and the flow to this very session.
func (a *API) ssoReauth(w http.ResponseWriter, r *http.Request, res *oidc.Result, dest string) error {
	id := identityFrom(r.Context())
	if id == nil || id.p.Limited || res.SessionID != id.sess.ID || res.UserID != id.user.ID || !res.Reauth {
		a.audit(r, nil, "session.reauth", audit.OutcomeFailure, "sso_session_mismatch", audit.Target{}, nil)
		a.ssoFailed(w, r, "failed")
		return nil
	}
	u, err := a.cfg.Users.UserByIdentity(r.Context(), res.Claims.Issuer, res.Claims.Subject)
	if err != nil || u.ID != id.user.ID {
		a.audit(r, &id.user, "session.reauth", audit.OutcomeFailure, "sso_identity_mismatch", audit.Target{}, nil)
		a.ssoFailed(w, r, "failed")
		return nil //nolint:nilerr // a store error and a mismatch both end in the same flag; the audit event records it
	}
	if _, err := a.rotate(w, r, id, session.RotateInput{Reauthenticated: true}); err != nil {
		return err
	}
	a.audit(r, &id.user, "session.reauth", audit.OutcomeSuccess, "", audit.Target{}, map[string]any{"method": "oidc"})
	http.Redirect(w, r, dest, http.StatusSeeOther)
	return nil
}
