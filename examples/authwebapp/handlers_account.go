package main

import (
	"net/http"
	"slices"
	"strings"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/auth/otp"
	"github.com/aurimasniekis/go-x/auth/rbac"
	"github.com/aurimasniekis/go-x/auth/session"
	"github.com/aurimasniekis/go-x/auth/token"
)

// accountData is what the account page shows.
type accountData struct {
	Roles      []rbac.Role
	Perms      []string
	Sessions   []session.Session
	CurrentID  string
	Tokens     []token.Record[tokenScope]
	NewToken   string // shown once, right after it was made
	TokenPerms []rbac.Permission
	HasPW      bool
	CanAdmin   bool
}

func (a *App) account(w http.ResponseWriter, r *http.Request, u User, s session.Session) {
	a.renderAccount(w, r, http.StatusOK, u, s, "", page{Title: "Account"})
}

func (a *App) renderAccount(w http.ResponseWriter, r *http.Request, status int, u User, s session.Session, newToken string, p page) {
	sessions, err := a.sessions.List(r.Context(), u.ID)
	if err != nil {
		a.log.ErrorContext(r.Context(), "list sessions", "err", err)
	}
	tokens, err := a.tokens.List(r.Context(), token.Filter{OwnerID: u.ID})
	if err != nil {
		a.log.ErrorContext(r.Context(), "list tokens", "err", err)
	}
	var perms []string
	for _, perm := range a.rbac.Permissions(u.ID, domain) {
		perms = append(perms, perm.String())
	}
	// Offer only scopes the user holds: an API token can narrow its owner's
	// access, never widen it.
	var offer []rbac.Permission
	for _, perm := range []rbac.Permission{permAccountRead, permUsersRead} {
		if a.can(u.ID, perm) {
			offer = append(offer, perm)
		}
	}
	p.User = &u
	p.Data = accountData{
		Roles: a.rbac.RolesIn(u.ID, domain), Perms: perms, Sessions: sessions, CurrentID: s.ID, Tokens: tokens,
		NewToken: newToken, TokenPerms: offer, HasPW: u.PasswordHash != "", CanAdmin: a.can(u.ID, permUsersManage),
	}
	a.render(w, r, status, "account", p)
}

func (a *App) revokeOtherSessions(w http.ResponseWriter, r *http.Request, u User, s session.Session) {
	n, err := a.sessions.RevokeUser(r.Context(), u.ID, s.ID, "revoked_by_user")
	if err != nil {
		a.log.ErrorContext(r.Context(), "revoke sessions", "err", err)
		a.fail(w, r, http.StatusInternalServerError, "Something went wrong.")
		return
	}
	a.record(r, &u, audit.Event{Action: "session.revoke_others", Details: map[string]any{"count": n}})
	http.Redirect(w, r, "/account", http.StatusSeeOther)
}

// ---- TOTP enrolment ------------------------------------------------------

// setupData is what the two-factor page shows.
type setupData struct {
	Enabled       bool
	Secret        string // base32, for manual entry
	URI           string // otpauth:// URI, for authenticator apps
	RecoveryCodes []string
}

func (a *App) setupForm(w http.ResponseWriter, r *http.Request, u User, _ session.Session) {
	data := setupData{Enabled: u.TOTPEnabled}
	if !u.TOTPEnabled {
		// Reuse a secret that is still waiting for its first code, so
		// reloading the page does not invalidate the one in the user's app.
		if len(u.TOTPSecret) == 0 {
			secret, err := a.totp.NewSecret(nil) // 20 random bytes
			if err == nil {
				err = a.users.beginTOTP(r.Context(), u.ID, secret)
			}
			if err != nil {
				a.log.ErrorContext(r.Context(), "begin totp", "err", err)
				a.fail(w, r, http.StatusInternalServerError, "Something went wrong.")
				return
			}
			u.TOTPSecret = secret
		}
		uri, err := a.totp.URI(u.TOTPSecret, "Auth Webapp", u.Username)
		if err != nil {
			a.fail(w, r, http.StatusInternalServerError, "Something went wrong.")
			return
		}
		data.Secret, data.URI = otp.EncodeSecret(u.TOTPSecret), uri
	}
	a.render(w, r, http.StatusOK, "setup2fa", page{Title: "Two-factor authentication", User: &u, Data: data})
}

func (a *App) enableTOTP(w http.ResponseWriter, r *http.Request, u User, _ session.Session) {
	if u.TOTPEnabled || len(u.TOTPSecret) == 0 {
		http.Redirect(w, r, "/account/2fa", http.StatusSeeOther)
		return
	}
	// The first valid code proves the user's app holds the secret.
	step, ok := a.totp.Verify(u.TOTPSecret, r.PostFormValue("code"), a.now(), 0)
	if !ok {
		uri, _ := a.totp.URI(u.TOTPSecret, "Auth Webapp", u.Username)
		a.render(w, r, http.StatusUnauthorized, "setup2fa", page{
			Title: "Two-factor authentication", User: &u,
			Error: "That code did not match. Check the clock on your device and try again.",
			Data:  setupData{Secret: otp.EncodeSecret(u.TOTPSecret), URI: uri},
		})
		return
	}
	// Ten single-use codes, shown once. Only keyed digests are stored.
	codes, err := otp.RecoveryCodes{}.Generate(nil)
	if err != nil {
		a.fail(w, r, http.StatusInternalServerError, "Something went wrong.")
		return
	}
	digest := otp.RecoveryHMAC(a.recoveryK, u.ID)
	stored := make([][]byte, len(codes))
	for i, c := range codes {
		stored[i] = digest(otp.NormalizeRecovery(c))
	}
	if err := a.users.enableTOTP(r.Context(), u.ID, step, stored); err != nil {
		a.log.ErrorContext(r.Context(), "enable totp", "err", err)
		a.fail(w, r, http.StatusInternalServerError, "Something went wrong.")
		return
	}
	// A second factor was just proven: rotate into a session that says so.
	var csrf string
	if old, ok := a.cookie.Value(r); ok {
		if tok, fresh, err := a.sessions.Rotate(r.Context(), old, session.RotateInput{MFA: true}); err == nil {
			http.SetCookie(w, a.cookie.New(tok))
			csrf = a.sessions.CSRFToken(fresh) // the page's forms belong to the new session
		}
	}
	a.record(r, &u, audit.Event{Action: "mfa.enroll"})
	a.render(w, r, http.StatusOK, "setup2fa", page{
		Title: "Two-factor authentication", User: &u, CSRF: csrf,
		Notice: "Two-factor authentication is on. Save these recovery codes now: they are not shown again.",
		Data:   setupData{Enabled: true, RecoveryCodes: codes},
	})
}

func (a *App) disableTOTP(w http.ResponseWriter, r *http.Request, u User, _ session.Session) {
	// Turning a protection off asks for the factor itself.
	_, ok, err := a.checkSecondFactor(r, u, r.PostFormValue("code"), "")
	if err != nil || !ok {
		a.render(w, r, http.StatusUnauthorized, "setup2fa", page{
			Title: "Two-factor authentication", User: &u,
			Error: "Enter a current code to turn two-factor authentication off.", Data: setupData{Enabled: true},
		})
		return
	}
	if err := a.users.disableTOTP(r.Context(), u.ID); err != nil {
		a.fail(w, r, http.StatusInternalServerError, "Something went wrong.")
		return
	}
	a.record(r, &u, audit.Event{Action: "mfa.disable"})
	http.Redirect(w, r, "/account/2fa", http.StatusSeeOther)
}

// ---- API tokens ------------------------------------------------------------

func (a *App) createToken(w http.ResponseWriter, r *http.Request, u User, s session.Session) {
	again := func(status int, msg string) {
		a.renderAccount(w, r, status, u, s, "", page{Title: "Account", Error: msg})
	}
	// Making a long-lived credential needs a recent sign-in, and a recent
	// second factor when the user has one.
	if err := a.sessions.RequireRecent(s, u.TOTPEnabled); err != nil {
		again(http.StatusForbidden, "Sign out and sign in again before creating a token.")
		return
	}
	var want []rbac.Permission
	for _, v := range r.PostForm["scope"] {
		obj, act, ok := strings.Cut(v, ":")
		if !ok {
			again(http.StatusUnprocessableEntity, "Unknown scope.")
			return
		}
		want = append(want, rbac.Permission{Object: obj, Action: act})
	}
	if len(want) == 0 {
		again(http.StatusUnprocessableEntity, "Pick at least one scope.")
		return
	}
	// The token may carry only what its owner holds.
	if !rbac.Covers(a.rbac.Permissions(u.ID, domain), want) || !slices.ContainsFunc(want, func(p rbac.Permission) bool { return p == permAccountRead || p == permUsersRead }) {
		a.record(r, &u, audit.Event{Action: "token.issue", Outcome: audit.OutcomeDenied, Reason: "scope_not_held"})
		again(http.StatusForbidden, "You cannot create a token with that scope.")
		return
	}
	raw, rec, err := a.tokens.Issue(r.Context(), token.IssueInput[tokenScope]{
		Name: strings.TrimSpace(r.PostFormValue("name")), OwnerID: u.ID, Scope: tokenScope{Perms: want}, TTL: tokenTTL,
	})
	if err != nil {
		again(http.StatusUnprocessableEntity, "Could not create the token: give it a short name.")
		return
	}
	a.record(r, &u, audit.Event{Action: "token.issue", Target: audit.Target{Kind: "api_token", ID: rec.ID}})
	// The raw token exists only in this response; the database has a digest.
	a.renderAccount(w, r, http.StatusCreated, u, s, raw, page{Title: "Account"})
}

func (a *App) revokeToken(w http.ResponseWriter, r *http.Request, u User, _ session.Session) {
	id := r.PathValue("id")
	rec, err := a.tokens.Get(r.Context(), id)
	if err != nil || rec.OwnerID != u.ID { // someone else's token looks like a missing one
		a.fail(w, r, http.StatusNotFound, "No such token.")
		return
	}
	if err := a.tokens.Revoke(r.Context(), id); err != nil {
		a.fail(w, r, http.StatusInternalServerError, "Something went wrong.")
		return
	}
	a.record(r, &u, audit.Event{Action: "token.revoke", Target: audit.Target{Kind: "api_token", ID: id}})
	http.Redirect(w, r, "/account", http.StatusSeeOther)
}
