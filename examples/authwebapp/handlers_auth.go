package main

import (
	"errors"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/auth/otp"
	"github.com/aurimasniekis/go-x/auth/password"
	"github.com/aurimasniekis/go-x/auth/session"
	"github.com/aurimasniekis/go-x/ratelimit"
)

// csrfField is the hidden form field that carries the CSRF token.
const csrfField = "csrf_token"

func (a *App) routes(m *http.ServeMux) {
	m.HandleFunc("GET /{$}", a.home)

	m.HandleFunc("GET /signup", a.signupForm)
	m.HandleFunc("POST /signup", a.signup)
	m.HandleFunc("GET /login", a.loginForm)
	m.HandleFunc("POST /login", a.login)
	m.HandleFunc("GET /login/2fa", a.challengeForm)
	m.HandleFunc("POST /login/2fa", a.challenge)
	m.HandleFunc("POST /logout", a.logout)

	m.HandleFunc("GET /auth/sso/start", a.ssoStart)
	m.HandleFunc("GET /auth/sso/callback", a.ssoCallback)

	m.HandleFunc("GET /account", a.authed(a.account))
	m.HandleFunc("POST /account/sessions/revoke-others", a.authed(a.revokeOtherSessions))
	m.HandleFunc("GET /account/2fa", a.authed(a.setupForm))
	m.HandleFunc("POST /account/2fa/enable", a.authed(a.enableTOTP))
	m.HandleFunc("POST /account/2fa/disable", a.authed(a.disableTOTP))
	m.HandleFunc("POST /account/tokens", a.authed(a.createToken))
	m.HandleFunc("POST /account/tokens/{id}/revoke", a.authed(a.revokeToken))

	m.HandleFunc("GET /admin/users", a.authed(a.adminUsers))
	m.HandleFunc("POST /admin/users/{id}/role", a.authed(a.adminSetRole))
}

// authedHandler is a handler that needs a fully signed-in user.
type authedHandler func(w http.ResponseWriter, r *http.Request, u User, s session.Session)

// currentUser returns the user of the request's session, if any.
func (a *App) currentUser(r *http.Request) (User, session.Session, bool) {
	s, ok := session.FromContext(r.Context())
	if !ok {
		return User{}, session.Session{}, false
	}
	u, err := a.users.byID(r.Context(), s.UserID)
	if err != nil {
		return User{}, session.Session{}, false
	}
	return u, s, true
}

// authed lets only fully signed-in users through. A "limited" session (the
// password was right but the second factor is still missing) may reach the
// second-factor page and nothing else.
func (a *App) authed(h authedHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		u, s, ok := a.currentUser(r)
		switch {
		case !ok:
			target := "/login"
			if r.Method == http.MethodGet {
				target += "?next=" + url.QueryEscape(r.URL.RequestURI())
			}
			http.Redirect(w, r, target, http.StatusSeeOther)
		case s.Limited:
			http.Redirect(w, r, "/login/2fa", http.StatusSeeOther)
		default:
			h(w, r, u, s)
		}
	}
}

func (a *App) home(w http.ResponseWriter, r *http.Request) {
	u, s, ok := a.currentUser(r)
	if ok && !s.Limited {
		http.Redirect(w, r, "/account", http.StatusSeeOther)
		return
	}
	var user *User
	if ok {
		user = &u
	}
	a.render(w, r, http.StatusOK, "home", page{Title: "Home", User: user})
}

// startSession signs the user in: a new session, a new cookie. Any session
// the browser still presents is revoked, so a planted cookie cannot survive
// the sign-in.
func (a *App) startSession(w http.ResponseWriter, r *http.Request, u User, method, provider string, limited bool) error {
	if old, ok := a.cookie.Value(r); ok {
		_ = a.sessions.Revoke(r.Context(), old, session.ReasonRotated)
	}
	tok, _, err := a.sessions.Create(r.Context(), session.CreateInput{
		UserID: u.ID, Method: method, Provider: provider, Limited: limited,
		IP: clientIP(r).String(), UserAgent: r.UserAgent(),
	})
	if err != nil {
		return err
	}
	http.SetCookie(w, a.cookie.New(tok))
	return nil
}

// redirectNext sends the user to the page they asked for, if it is a safe
// local path, and to the account page otherwise.
func redirectNext(w http.ResponseWriter, r *http.Request, next string) {
	if to, ok := session.SafeRedirect(next, "/login", "/logout", "/signup"); ok {
		http.Redirect(w, r, to, http.StatusSeeOther) //nolint:gosec // to is a local path checked by session.SafeRedirect
		return
	}
	http.Redirect(w, r, "/account", http.StatusSeeOther)
}

// ---- sign-up -------------------------------------------------------------

func (a *App) signupForm(w http.ResponseWriter, r *http.Request) {
	a.render(w, r, http.StatusOK, "signup", page{Title: "Sign up"})
}

func (a *App) signup(w http.ResponseWriter, r *http.Request) {
	again := func(status int, msg string) {
		a.render(w, r, status, "signup", page{Title: "Sign up", Error: msg})
	}
	if ok, wait := a.signupLimit.Allow(ratelimit.IPKey(clientIP(r).String())); !ok {
		w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(wait.Seconds()))))
		again(http.StatusTooManyRequests, "Too many sign-ups from your network. Try again shortly.")
		return
	}
	username := strings.ToLower(strings.TrimSpace(r.PostFormValue("username")))
	if !usernameRE.MatchString(username) {
		again(http.StatusUnprocessableEntity, "Usernames are 3 to 32 characters: letters, digits, dot, dash and underscore.")
		return
	}
	// Hash enforces the password policy: at least 12 characters, at most
	// 1024 bytes, never truncated. Its error messages never repeat the password.
	hash, err := a.hasher.Hash(r.Context(), r.PostFormValue("password"))
	if errors.Is(err, password.ErrTooShort) || errors.Is(err, password.ErrTooLong) || errors.Is(err, password.ErrInvalidCharacters) {
		again(http.StatusUnprocessableEntity, err.Error())
		return
	}
	if err != nil {
		a.log.ErrorContext(r.Context(), "hash password", "err", err)
		a.fail(w, r, http.StatusInternalServerError, "Something went wrong.")
		return
	}
	u, err := a.users.createUser(r.Context(), username, hash)
	if errors.Is(err, errUsernameTaken) {
		again(http.StatusConflict, "That username is taken.")
		return
	}
	if err == nil {
		// The grants changed: reload them so the new user's role counts at once.
		err = a.rbac.Reload(r.Context())
	}
	if err == nil {
		err = a.startSession(w, r, u, "password", "", false)
	}
	if err != nil {
		a.log.ErrorContext(r.Context(), "sign up", "err", err)
		a.fail(w, r, http.StatusInternalServerError, "Something went wrong.")
		return
	}
	a.record(r, &u, audit.Event{Action: "user.signup", Target: audit.Target{Kind: "user", ID: u.ID}})
	http.Redirect(w, r, "/account", http.StatusSeeOther)
}

// ---- login ---------------------------------------------------------------

func (a *App) loginForm(w http.ResponseWriter, r *http.Request) {
	a.render(w, r, http.StatusOK, "login", page{Title: "Sign in", Next: r.URL.Query().Get("next")})
}

func (a *App) login(w http.ResponseWriter, r *http.Request) {
	next := r.PostFormValue("next")
	again := func(status int, msg string) {
		a.render(w, r, status, "login", page{Title: "Sign in", Error: msg, Next: next})
	}
	username := strings.ToLower(strings.TrimSpace(r.PostFormValue("username")))
	pw := r.PostFormValue("password")

	// Throttle first, per account and per network. The attempt is recorded
	// before the password is checked, so parallel guesses get no extra tries.
	acct := "acct:" + username
	keys := []string{acct, "ip:" + ratelimit.IPKey(clientIP(r).String())}
	attempt, err := a.loginThrottle.Attempt(r.Context(), keys...)
	if err != nil {
		a.log.ErrorContext(r.Context(), "throttle", "err", err) // fail closed
		a.fail(w, r, http.StatusServiceUnavailable, "Try again later.")
		return
	}
	if !attempt.Allowed {
		a.record(r, nil, audit.Event{
			Action: "login", Outcome: audit.OutcomeDenied, Reason: "throttled",
			Target: audit.Target{Kind: "user", Name: username},
		})
		w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(attempt.RetryAfter.Seconds()))))
		again(http.StatusTooManyRequests, "Too many attempts. Wait a moment and try again.")
		return
	}

	u, err := a.users.byUsername(r.Context(), username)
	found := err == nil && u.PasswordHash != ""
	if err != nil && !errors.Is(err, errNotFound) {
		_ = attempt.Fail(r.Context())
		a.log.ErrorContext(r.Context(), "load user", "err", err)
		a.fail(w, r, http.StatusInternalServerError, "Something went wrong.")
		return
	}
	ok, needsRehash := false, false
	if found {
		ok, needsRehash, err = a.hasher.Verify(r.Context(), u.PasswordHash, pw)
		ok = ok && err == nil // every error is a failed login
	} else {
		a.hasher.VerifyDummy(r.Context(), pw) // unknown users cost the same time as wrong passwords
	}
	if !ok {
		_ = attempt.Fail(r.Context())
		a.record(r, nil, audit.Event{
			Action: "login", Outcome: audit.OutcomeFailure, Reason: "bad_credentials",
			Target: audit.Target{Kind: "user", Name: username},
		})
		again(http.StatusUnauthorized, "Wrong username or password.")
		return
	}
	_ = attempt.Succeed(r.Context(), acct) // forgive the account's failures; the network's stay
	if needsRehash {
		if fresh, err := a.hasher.Hash(r.Context(), pw); err == nil {
			_ = a.users.replacePasswordHash(r.Context(), u.ID, u.PasswordHash, fresh)
		}
	}

	// With TOTP on, the session starts "limited": it proves the password but
	// opens nothing except the second-factor page.
	if err := a.startSession(w, r, u, "password", "", u.TOTPEnabled); err != nil {
		a.log.ErrorContext(r.Context(), "start session", "err", err)
		a.fail(w, r, http.StatusInternalServerError, "Something went wrong.")
		return
	}
	a.record(r, &u, audit.Event{Action: "login", Details: map[string]any{"method": "password", "second_factor_pending": u.TOTPEnabled}})
	if u.TOTPEnabled {
		http.Redirect(w, r, "/login/2fa", http.StatusSeeOther)
		return
	}
	redirectNext(w, r, next)
}

func (a *App) logout(w http.ResponseWriter, r *http.Request) {
	u, _, ok := a.currentUser(r)
	if tok, has := a.cookie.Value(r); has {
		_ = a.sessions.Revoke(r.Context(), tok, session.ReasonLogout)
	}
	http.SetCookie(w, a.cookie.Clear())
	if ok {
		a.record(r, &u, audit.Event{Action: "logout"})
	}
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// ---- second factor at sign-in --------------------------------------------

func (a *App) challengeForm(w http.ResponseWriter, r *http.Request) {
	u, s, ok := a.currentUser(r)
	if !ok || !s.Limited {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	a.render(w, r, http.StatusOK, "challenge", page{Title: "Two-factor code", User: &u})
}

func (a *App) challenge(w http.ResponseWriter, r *http.Request) {
	u, s, ok := a.currentUser(r)
	if !ok || !s.Limited {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	again := func(status int, msg string) {
		a.render(w, r, status, "challenge", page{Title: "Two-factor code", User: &u, Error: msg})
	}
	// The code has its own throttle: six digits are guessable without one.
	mfa := "mfa:" + u.ID
	attempt, err := a.loginThrottle.Attempt(r.Context(), mfa, "ip:"+ratelimit.IPKey(clientIP(r).String()))
	if err != nil {
		a.fail(w, r, http.StatusServiceUnavailable, "Try again later.")
		return
	}
	if !attempt.Allowed {
		w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(attempt.RetryAfter.Seconds()))))
		again(http.StatusTooManyRequests, "Too many attempts. Wait a moment and try again.")
		return
	}
	kind, ok, err := a.checkSecondFactor(r, u, r.PostFormValue("code"), r.PostFormValue("recovery_code"))
	if err != nil {
		_ = attempt.Fail(r.Context())
		a.log.ErrorContext(r.Context(), "second factor", "err", err)
		a.fail(w, r, http.StatusInternalServerError, "Something went wrong.")
		return
	}
	if !ok {
		_ = attempt.Fail(r.Context())
		a.record(r, &u, audit.Event{Action: "mfa.verify", Outcome: audit.OutcomeFailure, Reason: "bad_code"})
		again(http.StatusUnauthorized, "That code did not work.")
		return
	}
	_ = attempt.Succeed(r.Context(), mfa)

	// Rotate: the limited session ends and a new one, marked as having
	// passed the second factor, takes its place under a new cookie.
	old, _ := a.cookie.Value(r)
	tok, _, err := a.sessions.Rotate(r.Context(), old, session.RotateInput{MFA: true})
	if err != nil {
		a.log.ErrorContext(r.Context(), "rotate session", "err", err)
		a.fail(w, r, http.StatusInternalServerError, "Something went wrong.")
		return
	}
	http.SetCookie(w, a.cookie.New(tok))
	a.record(r, &u, audit.Event{Action: "mfa.verify", Details: map[string]any{"factor": kind}})
	if kind == "recovery" {
		a.record(r, &u, audit.Event{Action: "mfa.recovery_code_used"})
	}
	http.Redirect(w, r, "/account", http.StatusSeeOther)
}

// checkSecondFactor verifies a TOTP code or a recovery code. A TOTP step can
// be redeemed once: the stored step moves forward with a compare-and-swap, so
// a replay, even a racing one, fails. A recovery code is marked used the same way.
func (a *App) checkSecondFactor(r *http.Request, u User, code, recovery string) (kind string, ok bool, err error) {
	ctx := r.Context()
	switch {
	case strings.TrimSpace(code) != "":
		step, valid := a.totp.Verify(u.TOTPSecret, code, a.now(), u.TOTPLastStep)
		if !valid {
			return "totp", false, nil
		}
		won, err := a.users.advanceTOTP(ctx, u.ID, u.TOTPLastStep, step)
		return "totp", won, err
	case strings.TrimSpace(recovery) != "":
		stored, err := a.users.unusedRecovery(ctx, u.ID)
		if err != nil {
			return "recovery", false, err
		}
		digests := make([][]byte, len(stored))
		for i, c := range stored {
			digests[i] = c.Digest
		}
		i, valid := otp.MatchRecovery(otp.RecoveryHMAC(a.recoveryK, u.ID), recovery, digests)
		if !valid {
			return "recovery", false, nil
		}
		won, err := a.users.useRecovery(ctx, stored[i].ID)
		return "recovery", won, err
	}
	return "", false, nil // nothing typed
}
