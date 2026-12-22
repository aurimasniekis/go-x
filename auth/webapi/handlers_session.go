package webapi

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/auth/otp"
	"github.com/aurimasniekis/go-x/auth/rbac"
	"github.com/aurimasniekis/go-x/auth/session"
)

type handler func(w http.ResponseWriter, r *http.Request) error

// identHandler is a handler that runs with the request's identity.
type identHandler func(w http.ResponseWriter, r *http.Request, id *identity) error

// plain wraps h so that its error becomes a problem response.
func (a *API) plain(h handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := h(w, r); err != nil {
			a.fail(w, r, err)
		}
	}
}

// full runs h for a fully signed-in session principal.
func (a *API) full(h identHandler) http.HandlerFunc {
	return a.plain(func(w http.ResponseWriter, r *http.Request) error {
		id, err := fullIdentity(r)
		if err != nil {
			return err
		}
		return h(w, r, id)
	})
}

// anySession runs h for a session principal, limited or not.
func (a *API) anySession(h identHandler) http.HandlerFunc {
	return a.plain(func(w http.ResponseWriter, r *http.Request) error {
		id := identityFrom(r.Context())
		if id == nil {
			return apperr.New(apperr.CodeUnauthenticated, "sign in required")
		}
		return h(w, r, id)
	})
}

func (a *API) buildHandler() http.Handler {
	m := http.NewServeMux()
	p := a.set.prefix
	m.HandleFunc("GET "+p+"/me", a.plain(a.me))
	m.HandleFunc("POST "+p+"/login", a.plain(a.login))
	m.HandleFunc("POST "+p+"/login/2fa", a.anySession(a.login2FA))
	m.HandleFunc("POST "+p+"/logout", a.plain(a.logout))
	m.HandleFunc("POST "+p+"/logout/others", a.full(a.logoutOthers))
	m.HandleFunc("POST "+p+"/reauth", a.anySession(a.reauth))
	m.HandleFunc("POST "+p+"/password", a.full(a.changePassword))
	m.HandleFunc("POST "+p+"/2fa/enroll", a.full(a.enrollTOTP))
	m.HandleFunc("POST "+p+"/2fa/confirm", a.full(a.confirmTOTP))
	m.HandleFunc("POST "+p+"/2fa/disable", a.full(a.disableTOTP))
	m.HandleFunc("POST "+p+"/2fa/recovery-codes", a.full(a.regenRecovery))
	m.HandleFunc("GET "+p+"/sessions", a.full(a.listSessions))
	m.HandleFunc("DELETE "+p+"/sessions/{id}", a.full(a.revokeSession))
	if a.cfg.Tokens != nil {
		m.HandleFunc("POST "+p+"/tokens", a.full(a.issueToken))
		m.HandleFunc("GET "+p+"/tokens", a.full(a.listTokens))
		m.HandleFunc("DELETE "+p+"/tokens/{id}", a.full(a.revokeToken))
	}
	m.HandleFunc("GET "+p+"/sso/{provider}/start", a.plain(a.ssoStart))
	m.HandleFunc("GET "+p+"/sso/{provider}/callback", a.plain(a.ssoCallback))
	if _, ok := a.linker(); ok {
		m.HandleFunc("POST "+p+"/sso/{provider}/link", a.plain(func(w http.ResponseWriter, r *http.Request) error { return a.ssoBegin(w, r, true) }))
		m.HandleFunc("GET "+p+"/identities", a.full(a.listIdentities))
		m.HandleFunc("DELETE "+p+"/identities/{id}", a.full(a.unlinkIdentity))
	}
	m.HandleFunc(p+"/", a.plain(func(http.ResponseWriter, *http.Request) error {
		return apperr.New(apperr.CodeNotFound, "no such endpoint")
	}))
	return a.Browser()(m)
}

// ---- documents ----------------------------------------------------------------

// UserInfo is the signed-in user in API responses.
type UserInfo struct {
	ID       string `json:"id"`
	Username string `json:"username"`
	Name     string `json:"name"`
}

// ProviderInfo is a configured SSO provider on the sign-in page.
type ProviderInfo struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

// Me is the document of GET /me and of the responses that change the
// session (login, second factor, reauth, password change, 2FA confirm).
type Me struct {
	// Authenticated is false when there is no valid session; User is then
	// nil and the rest is what a sign-in page needs (Providers).
	Authenticated bool      `json:"authenticated"`
	User          *UserInfo `json:"user"`
	// Roles and Permissions are empty for a limited session.
	Roles       []rbac.Role       `json:"roles"`
	Permissions []rbac.Permission `json:"permissions"`
	// TwoFactorEnabled says whether the user has TOTP on; HasPassword
	// whether a password can be used to reauthenticate.
	TwoFactorEnabled bool `json:"two_factor_enabled"`
	HasPassword      bool `json:"has_password"`
	// Limited is true while the second factor is pending; MFARequired is the
	// same value, named for what the sign-in form should do next.
	Limited     bool `json:"limited"`
	MFARequired bool `json:"mfa_required"`
	// CSRFToken goes in the X-CSRF-Token header of every unsafe request.
	// It changes whenever the session is rotated: take the one of the last
	// response.
	CSRFToken string         `json:"csrf_token"`
	Providers []ProviderInfo `json:"providers"`
	// Identities is how many SSO identities are linked to the user: 0 when
	// the store does not implement [IdentityLinker]. GET /identities lists
	// them.
	Identities int `json:"identities"`
}

// providerLabel is the button text of p: its label, else its ID.
func (a *API) providerLabel(p *provider) string {
	if p.label == "" {
		return p.ID
	}
	return p.label
}

func (a *API) providerInfos() []ProviderInfo {
	out := make([]ProviderInfo, 0, len(a.set.providers))
	for i := range a.set.providers {
		p := &a.set.providers[i]
		label := p.label
		if label == "" {
			label = p.ID
		}
		out = append(out, ProviderInfo{ID: p.ID, Label: label})
	}
	return out
}

// meDoc builds the document for an identity.
func (a *API) meDoc(ctx context.Context, id *identity) Me {
	m := Me{Roles: []rbac.Role{}, Permissions: []rbac.Permission{}, Providers: a.providerInfos()}
	if id == nil {
		return m
	}
	m.Authenticated = true
	m.User = &UserInfo{ID: id.user.ID, Username: id.user.Username, Name: displayName(id.user)}
	m.Roles = append(m.Roles, id.p.Roles...)
	m.Permissions = append(m.Permissions, id.p.Permissions...)
	m.TwoFactorEnabled = id.user.TOTPEnabled
	m.HasPassword = id.user.PasswordHash != ""
	m.Limited, m.MFARequired = id.p.Limited, id.p.Limited
	m.CSRFToken = a.cfg.Sessions.CSRFToken(id.sess)
	if l, ok := a.linker(); ok && !id.p.Limited {
		if list, err := l.Identities(ctx, id.user.ID); err != nil {
			a.set.log.WarnContext(ctx, "webapi: list identities for /me", "err", err)
		} else {
			m.Identities = len(list)
		}
	}
	return m
}

func (a *API) me(w http.ResponseWriter, r *http.Request) error {
	writeJSON(w, http.StatusOK, a.meDoc(r.Context(), identityFrom(r.Context())))
	return nil
}

// ---- sessions -------------------------------------------------------------------

// startSession signs the user in with a new session and cookie. A session the
// browser still presents is revoked first, so a planted cookie cannot
// survive the sign-in. data is stored with the session.
func (a *API) startSession(w http.ResponseWriter, r *http.Request, u User, method, provider string, limited bool, data map[string]string) (*identity, error) {
	if old, ok := a.cookie.Value(r); ok {
		_ = a.cfg.Sessions.Revoke(r.Context(), old, session.ReasonRotated)
	}
	tok, s, err := a.cfg.Sessions.Create(r.Context(), session.CreateInput{
		UserID: u.ID, Method: method, Provider: provider, Limited: limited, Data: data,
		IP: a.ip(r).String(), UserAgent: r.UserAgent(),
	})
	if err != nil {
		return nil, a.internal("create session", err)
	}
	http.SetCookie(w, a.cookie.New(tok))
	return a.sessionIdentity(u, s), nil
}

// rotate replaces the request's session after a privilege change and returns
// the identity of the new one.
func (a *API) rotate(w http.ResponseWriter, r *http.Request, id *identity, in session.RotateInput) (*identity, error) {
	old, _ := a.cookie.Value(r)
	tok, s, err := a.cfg.Sessions.Rotate(r.Context(), old, in)
	if errors.Is(err, session.ErrUnauthorized) {
		return nil, apperr.New(apperr.CodeUnauthenticated, "sign in required")
	}
	if err != nil {
		return nil, a.internal("rotate session", err)
	}
	http.SetCookie(w, a.cookie.New(tok))
	return a.sessionIdentity(id.user, s), nil
}

// auditName shortens a typed username for the audit trail: people paste
// passwords into the username field.
func auditName(s string) string {
	if len(s) > 32 {
		return s[:32] + "..."
	}
	return s
}

func normUsername(s string) string { return strings.ToLower(strings.TrimSpace(s)) }

// verifyPassword checks pw against the user's hash in constant work: an
// unknown or password-less account costs a dummy verification. It rehashes
// the stored hash when its parameters are out of date.
func (a *API) verifyPassword(r *http.Request, u *User, pw string) bool {
	ctx := r.Context()
	if u == nil || u.PasswordHash == "" {
		a.hasher.VerifyDummy(ctx, pw)
		return false
	}
	ok, rehash, err := a.hasher.Verify(ctx, u.PasswordHash, pw)
	if err != nil || !ok {
		return false
	}
	if rehash {
		if fresh, err := a.hasher.Hash(ctx, pw); err == nil {
			if _, err := a.cfg.Users.ReplacePasswordHash(context.WithoutCancel(ctx), u.ID, u.PasswordHash, fresh); err != nil {
				a.set.log.WarnContext(ctx, "webapi: rehash password", "err", err)
			}
		}
	}
	return true
}

type loginRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

func (a *API) login(w http.ResponseWriter, r *http.Request) error {
	var in loginRequest
	if err := decode(w, r, &in); err != nil {
		return err
	}
	username := normUsername(in.Username)
	if username == "" || in.Password == "" || len(username) > 256 {
		return apperr.New(apperr.CodeInvalid, "username and password are required")
	}
	// Throttle first, per account and per network, and record the attempt
	// before the password is checked so parallel guesses get no extra tries.
	acct := "acct:" + username
	at, err := a.attempt(r, acct, a.ipKey(r))
	if err != nil {
		a.audit(r, nil, "login", audit.OutcomeDenied, "throttled", audit.Target{Kind: "user", Name: auditName(username)}, nil)
		return err
	}
	u, lookupErr := a.cfg.Users.UserByUsername(r.Context(), username)
	if lookupErr != nil && !errors.Is(lookupErr, ErrNotFound) {
		_ = at.Fail(context.WithoutCancel(r.Context()))
		return a.internal("load user", lookupErr)
	}
	var up *User
	if lookupErr == nil {
		up = &u
	}
	if !a.verifyPassword(r, up, in.Password) {
		_ = at.Fail(context.WithoutCancel(r.Context()))
		a.audit(r, nil, "login", audit.OutcomeFailure, "bad_credentials", audit.Target{Kind: "user", Name: auditName(username)}, nil)
		return apperr.New(CodeInvalidCredentials, "wrong username or password")
	}
	_ = at.Succeed(context.WithoutCancel(r.Context()), acct) // forgive the account's failures; the network's stay
	// With TOTP on, the session starts limited: it proves the password and
	// opens nothing but the second-factor step.
	id, err := a.startSession(w, r, u, "password", "", u.TOTPEnabled, nil)
	if err != nil {
		return err
	}
	a.audit(r, &u, "login", audit.OutcomeSuccess, "", audit.Target{}, map[string]any{"method": "password", "second_factor_pending": u.TOTPEnabled})
	writeJSON(w, http.StatusOK, a.meDoc(r.Context(), id))
	return nil
}

// secondFactorRequest carries a TOTP code or a recovery code.
type secondFactorRequest struct {
	Code         string `json:"code"`
	RecoveryCode string `json:"recovery_code"`
}

func (a *API) login2FA(w http.ResponseWriter, r *http.Request, id *identity) error {
	if !id.p.Limited {
		return apperr.New(apperr.CodeConflict, "no second factor is pending")
	}
	var in secondFactorRequest
	if err := decode(w, r, &in); err != nil {
		return err
	}
	kind, err := a.checkSecondFactor(r, id.user, in)
	if err != nil {
		return err
	}
	fresh, err := a.rotate(w, r, id, session.RotateInput{MFA: true})
	if err != nil {
		return err
	}
	a.audit(r, &id.user, "mfa.verify", audit.OutcomeSuccess, "", audit.Target{}, map[string]any{"factor": kind})
	writeJSON(w, http.StatusOK, a.meDoc(r.Context(), fresh))
	return nil
}

// checkSecondFactor verifies a TOTP code or a recovery code, throttled per
// account and network. A TOTP step is redeemed once: the stored step moves
// forward by compare-and-swap, so a replay, even a racing one, fails. A
// recovery code is marked used the same way. It returns "totp" or
// "recovery" on success and an invalid_code, invalid, rate_limited or
// internal error otherwise.
func (a *API) checkSecondFactor(r *http.Request, u User, in secondFactorRequest) (string, error) {
	ctx := r.Context()
	code, rec := strings.TrimSpace(in.Code), strings.TrimSpace(in.RecoveryCode)
	if (code == "") == (rec == "") {
		return "", apperr.New(apperr.CodeInvalid, "send either code or recovery_code")
	}
	if !u.TOTPEnabled {
		return "", apperr.New(apperr.CodeConflict, "two-factor authentication is not enabled")
	}
	mfa := "mfa:" + u.ID
	at, err := a.attempt(r, mfa, a.ipKey(r))
	if err != nil {
		a.audit(r, &u, "mfa.verify", audit.OutcomeDenied, "throttled", audit.Target{}, nil)
		return "", err
	}
	kind, ok, err := a.redeem(r, u, code, rec)
	if err != nil {
		_ = at.Fail(context.WithoutCancel(ctx))
		return "", err
	}
	if !ok {
		_ = at.Fail(context.WithoutCancel(ctx))
		a.audit(r, &u, "mfa.verify", audit.OutcomeFailure, "bad_code", audit.Target{}, map[string]any{"factor": kind})
		return "", apperr.New(CodeInvalidCode, "that code did not work")
	}
	_ = at.Succeed(context.WithoutCancel(ctx), mfa)
	if kind == "recovery" {
		a.audit(r, &u, "mfa.recovery_code_used", audit.OutcomeSuccess, "", audit.Target{}, nil)
	}
	return kind, nil
}

func (a *API) redeem(r *http.Request, u User, code, rec string) (kind string, ok bool, err error) {
	ctx := r.Context()
	if code != "" {
		secret, err := a.openSecret(u)
		if err != nil {
			return "totp", false, a.internal("open totp secret", err)
		}
		step, valid := a.set.totp.Verify(secret, code, a.now(), u.TOTPLastStep)
		if !valid {
			return "totp", false, nil
		}
		won, err := a.cfg.Users.AdvanceTOTPStep(ctx, u.ID, u.TOTPLastStep, step)
		if err != nil {
			return "totp", false, a.internal("advance totp step", err)
		}
		return "totp", won, nil
	}
	stored, err := a.cfg.Users.UnusedRecoveryCodes(ctx, u.ID)
	if err != nil {
		return "recovery", false, a.internal("load recovery codes", err)
	}
	digests := make([][]byte, len(stored))
	for i, c := range stored {
		digests[i] = c.Digest
	}
	i, valid := otp.MatchRecovery(otp.RecoveryHMAC(a.cfg.RecoveryKey, u.ID), rec, digests)
	if !valid {
		return "recovery", false, nil
	}
	won, err := a.cfg.Users.UseRecoveryCode(ctx, u.ID, stored[i].ID, stored[i].Digest)
	if err != nil {
		return "recovery", false, a.internal("use recovery code", err)
	}
	return "recovery", won, nil
}

func (a *API) logout(w http.ResponseWriter, r *http.Request) error {
	if id := identityFrom(r.Context()); id != nil {
		a.audit(r, &id.user, "logout", audit.OutcomeSuccess, "", audit.Target{}, nil)
	}
	if tok, ok := a.cookie.Value(r); ok {
		if err := a.cfg.Sessions.Revoke(r.Context(), tok, session.ReasonLogout); err != nil && !errors.Is(err, session.ErrNotFound) && !errors.Is(err, session.ErrRevoked) {
			a.set.log.WarnContext(r.Context(), "webapi: revoke session", "err", err)
		}
	}
	http.SetCookie(w, a.cookie.Clear())
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (a *API) logoutOthers(w http.ResponseWriter, r *http.Request, id *identity) error {
	n, err := a.cfg.Sessions.RevokeUser(r.Context(), id.user.ID, id.sess.ID, "revoked_by_user")
	if err != nil {
		return a.internal("revoke other sessions", err)
	}
	a.audit(r, &id.user, "session.revoke_others", audit.OutcomeSuccess, "", audit.Target{}, map[string]any{"count": n})
	writeJSON(w, http.StatusOK, map[string]any{"revoked": n})
	return nil
}

type reauthRequest struct {
	Password     string `json:"password"`
	Code         string `json:"code"`
	RecoveryCode string `json:"recovery_code"`
}

// reauth answers a reauth_required or mfa_required problem: a password
// refreshes the primary authentication, a code the second factor, both may
// be sent. A limited session that passes a code becomes a full one.
func (a *API) reauth(w http.ResponseWriter, r *http.Request, id *identity) error {
	var in reauthRequest
	if err := decode(w, r, &in); err != nil {
		return err
	}
	usePW := in.Password != ""
	useMFA := in.Code != "" || in.RecoveryCode != ""
	if !usePW && !useMFA {
		return apperr.New(apperr.CodeInvalid, "send password and/or code")
	}
	if usePW {
		if err := a.checkPassword(r, id.user, in.Password); err != nil {
			return err
		}
	}
	if useMFA {
		if _, err := a.checkSecondFactor(r, id.user, secondFactorRequest{Code: in.Code, RecoveryCode: in.RecoveryCode}); err != nil {
			return err
		}
	}
	fresh, err := a.rotate(w, r, id, session.RotateInput{Reauthenticated: usePW, MFA: useMFA})
	if err != nil {
		return err
	}
	a.audit(r, &id.user, "session.reauth", audit.OutcomeSuccess, "", audit.Target{}, map[string]any{"password": usePW, "mfa": useMFA})
	writeJSON(w, http.StatusOK, a.meDoc(r.Context(), fresh))
	return nil
}

// checkPassword verifies the signed-in user's password, throttled with the
// same keys as login so that reauthentication is no way around them.
func (a *API) checkPassword(r *http.Request, u User, pw string) error {
	acct := "acct:" + u.Username
	at, err := a.attempt(r, acct, a.ipKey(r))
	if err != nil {
		a.audit(r, &u, "password.verify", audit.OutcomeDenied, "throttled", audit.Target{}, nil)
		return err
	}
	if !a.verifyPassword(r, &u, pw) {
		_ = at.Fail(context.WithoutCancel(r.Context()))
		a.audit(r, &u, "password.verify", audit.OutcomeFailure, "bad_credentials", audit.Target{}, nil)
		return apperr.New(CodeInvalidCredentials, "wrong password")
	}
	_ = at.Succeed(context.WithoutCancel(r.Context()), acct)
	return nil
}

// SessionInfo describes one of the user's sessions.
type SessionInfo struct {
	ID      string `json:"id"`
	Current bool   `json:"current"`
	Method  string `json:"method"`
	// Provider is the ID of the SSO provider that signed the user in, as in
	// GET /me. Sessions created before this API stored the provider ID hold
	// the issuer URL: it is mapped to the configured provider with that issuer,
	// and kept as stored when none matches.
	Provider string `json:"provider,omitempty"`
	// ProviderLabel is that provider's button text; empty when the provider
	// is not configured any more.
	ProviderLabel string    `json:"provider_label,omitempty"`
	CreatedAt     time.Time `json:"created_at"`
	LastSeenAt    time.Time `json:"last_seen_at"`
	ExpiresAt     time.Time `json:"expires_at"`
	IP            string    `json:"ip,omitempty"`
	UserAgent     string    `json:"user_agent,omitempty"`
}

func (a *API) listSessions(w http.ResponseWriter, r *http.Request, id *identity) error {
	list, err := a.cfg.Sessions.List(r.Context(), id.user.ID)
	if err != nil {
		return a.internal("list sessions", err)
	}
	out := make([]SessionInfo, 0, len(list))
	for i := range list {
		s := &list[i]
		info := SessionInfo{
			ID: s.ID, Current: s.ID == id.sess.ID, Method: s.Method, Provider: s.Provider,
			CreatedAt: s.CreatedAt, LastSeenAt: s.LastSeenAt, ExpiresAt: s.ExpiresAt, IP: s.IP, UserAgent: s.UserAgent,
		}
		if s.Method == "oidc" {
			if p := a.sessionProvider(s.Provider); p != nil {
				info.Provider, info.ProviderLabel = p.ID, a.providerLabel(p)
			}
		}
		out = append(out, info)
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

// sessionProvider finds the configured provider a session's Provider value
// names: its ID, or for sessions of earlier versions its issuer URL.
func (a *API) sessionProvider(v string) *provider {
	if v == "" {
		return nil
	}
	if p, ok := a.findProvider(v); ok {
		return p
	}
	for i := range a.set.providers {
		if a.set.providers[i].Issuer == v {
			return &a.set.providers[i]
		}
	}
	return nil
}

func (a *API) revokeSession(w http.ResponseWriter, r *http.Request, id *identity) error {
	target := r.PathValue("id")
	err := a.cfg.Sessions.RevokeID(r.Context(), id.user.ID, target, "revoked_by_user")
	switch {
	case errors.Is(err, session.ErrNotFound), errors.Is(err, session.ErrRevoked):
		return apperr.New(apperr.CodeNotFound, "no such session")
	case err != nil:
		return a.internal("revoke session", err)
	}
	if target == id.sess.ID {
		http.SetCookie(w, a.cookie.Clear())
	}
	a.audit(r, &id.user, "session.revoke", audit.OutcomeSuccess, "", audit.Target{Kind: "session", ID: target}, nil)
	w.WriteHeader(http.StatusNoContent)
	return nil
}
