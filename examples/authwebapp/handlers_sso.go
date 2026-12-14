package main

import (
	"errors"
	"net/http"
	"time"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/auth/oidc"
)

// bindingCookie ties a sign-in flow to the browser that started it, so a
// callback URL pasted into another browser is refused.
const bindingCookie = "authapp_oidc_binding"

// ssoStart sends the browser to the provider. Start makes the state, nonce and
// PKCE challenge, stores their digests, and returns the authorization URL.
func (a *App) ssoStart(w http.ResponseWriter, r *http.Request) {
	if a.oidc == nil {
		a.fail(w, r, http.StatusNotFound, "Single sign-on is not configured.")
		return
	}
	start, err := a.oidc.Start(r.Context(), a.provider, oidc.StartInput{Purpose: "login", ReturnTo: r.URL.Query().Get("next")})
	if err != nil {
		a.log.ErrorContext(r.Context(), "oidc start", "err", err)
		a.fail(w, r, http.StatusBadGateway, "The single sign-on provider is not reachable.")
		return
	}
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // Secure follows the public URL scheme: plain HTTP is for local development only
		Name: bindingCookie, Value: start.Binding, Path: "/auth/sso/callback", Expires: start.ExpiresAt,
		HttpOnly: true, Secure: a.secure, SameSite: http.SameSiteLaxMode,
	})
	http.Redirect(w, r, start.RedirectURL, http.StatusSeeOther)
}

// ssoCallback finishes the flow: Callback checks state, binding, the code
// exchange and every ID token claim, and only then returns the claims.
func (a *App) ssoCallback(w http.ResponseWriter, r *http.Request) {
	if a.oidc == nil {
		a.fail(w, r, http.StatusNotFound, "Single sign-on is not configured.")
		return
	}
	var binding string
	if c, err := r.Cookie(bindingCookie); err == nil {
		binding = c.Value
	}
	http.SetCookie(w, &http.Cookie{ //nolint:gosec // as above: Secure follows the public URL scheme
		Name: bindingCookie, Path: "/auth/sso/callback", Expires: time.Unix(0, 0), MaxAge: -1,
		HttpOnly: true, Secure: a.secure, SameSite: http.SameSiteLaxMode,
	})
	q := r.URL.Query()
	res, err := a.oidc.Callback(r.Context(), a.provider, oidc.CallbackInput{
		State: q.Get("state"), Code: q.Get("code"), Binding: binding, Issuer: q.Get("iss"),
		Error: q.Get("error"), ErrorDescription: q.Get("error_description"),
	})
	if err != nil {
		// The reason stays in the log and the audit trail, not on the page.
		a.log.WarnContext(r.Context(), "oidc callback refused", "err", err)
		a.record(r, nil, audit.Event{
			Action: "login", Outcome: audit.OutcomeFailure, Reason: "sso_refused",
			Details: map[string]any{"method": "oidc"},
		})
		a.fail(w, r, http.StatusUnauthorized, "Single sign-on failed. Try again or sign in with a password.")
		return
	}
	claims := res.Claims

	// (issuer, subject) is the identity. An e-mail address is never used to
	// find an account: providers differ on whether they verify it, and a
	// match would let an attacker take over a local account.
	u, err := a.users.byIdentity(r.Context(), claims.Issuer, claims.Subject)
	if errors.Is(err, errNotFound) {
		hint := claims.PreferredUsername
		if hint == "" {
			hint = claims.Email
		}
		u, err = a.users.createFederated(r.Context(), claims.Issuer, claims.Subject, hint)
		if err == nil {
			err = a.rbac.Reload(r.Context())
			a.record(r, &u, audit.Event{Action: "user.signup", Details: map[string]any{"method": "oidc"}})
		}
	}
	if err == nil {
		// The provider vouched for the user, including any second factor it
		// asks for; the local TOTP applies to password sign-ins only.
		err = a.startSession(w, r, u, "oidc", claims.Issuer, false)
	}
	if err != nil {
		a.log.ErrorContext(r.Context(), "oidc sign in", "err", err)
		a.fail(w, r, http.StatusInternalServerError, "Something went wrong.")
		return
	}
	a.record(r, &u, audit.Event{Action: "login", Details: map[string]any{"method": "oidc", "issuer": claims.Issuer}})
	next := res.ReturnTo
	if next == "/" { // no return path was given
		next = ""
	}
	redirectNext(w, r, next)
}
