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

// ---- documents ----------------------------------------------------------------

// UserInfo is the signed-in user in API responses.
type UserInfo struct {
	ID       string `json:"id"`
	Username string `json:"username"`
	Name     string `json:"name" doc:"The display name, or the username when the account has none."`
}

// ProviderInfo is a configured SSO provider on the sign-in page.
type ProviderInfo struct {
	ID    string `json:"id" doc:"The provider ID, as used in the single sign-on URLs."`
	Label string `json:"label" doc:"The text for the sign-in button."`
}

// Me is the document of GET /me and of the responses that change the
// session (login, second factor, reauth, password change, 2FA confirm).
type Me struct {
	// Authenticated is false when there is no valid session; User is then
	// nil and the rest is what a sign-in page needs (Providers).
	Authenticated bool      `json:"authenticated" doc:"false without a valid session: user is then null, and roles, permissions and csrf_token are empty."`
	User          *UserInfo `json:"user"`
	// Roles and Permissions are empty for a limited session.
	Roles       []rbac.Role       `json:"roles" doc:"Empty while the second factor is pending."`
	Permissions []rbac.Permission `json:"permissions" doc:"Empty while the second factor is pending."`
	// TwoFactorEnabled says whether the user has TOTP on; HasPassword
	// whether a password can be used to reauthenticate.
	TwoFactorEnabled bool `json:"two_factor_enabled"`
	HasPassword      bool `json:"has_password" doc:"Whether the account has a password. Without one, leave current_password out of authChangePassword, and renew the sign-in through authSSOStart with reauth=1."`
	// Limited is true while the second factor is pending; MFARequired is the
	// same value, named for what the sign-in form should do next.
	Limited     bool `json:"limited" doc:"true while the second factor is pending. Operations that need a full sign-in answer mfa_required until then."`
	MFARequired bool `json:"mfa_required" doc:"The same value as limited: true means that the sign-in form has to ask for the second factor."`
	// CSRFToken goes in the X-CSRF-Token header of every unsafe request.
	// It changes whenever the session is rotated: take the one of the last
	// response.
	CSRFToken string         `json:"csrf_token" doc:"Send it in the X-CSRF-Token header of unsafe requests. It changes whenever the session is replaced, so use the one of the latest response. Empty without a session."`
	Providers []ProviderInfo `json:"providers" doc:"The single sign-on providers to offer on the sign-in page."`
	// Identities is how many SSO identities are linked to the user: 0 when
	// the store does not implement [IdentityLinker]. GET /identities lists
	// them.
	Identities int `json:"identities" doc:"How many single sign-on identities are linked to the user. 0 on a server without identity linking, and while the second factor is pending."`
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
// browser still presents is revoked once the sign-in stands, so a planted
// cookie cannot survive it and a refused sign-in leaves it alone. data is stored with the session. was says what the
// sign-in relied on: it is checked again once the session exists, and
// [ErrAccountChanged] then means that no session and no cookie are left.
// details are those of the login event, recorded once the sign-in stands and
// before the client is told (see [API.auditHandOut]).
func (a *API) startSession(w http.ResponseWriter, r *http.Request, was relied, method, provider string, limited bool, data map[string]string, details map[string]any) (*identity, error) {
	u := was.user
	tok, s, err := a.cfg.Sessions.Create(r.Context(), session.CreateInput{
		UserID: u.ID, Method: method, Provider: provider, Limited: limited, Data: data,
		IP: a.ip(r).String(), UserAgent: r.UserAgent(),
	})
	if err != nil {
		return nil, a.internal("create session", err)
	}
	was.newSession = true
	now, err := a.confirm(r.Context(), was)
	if err != nil {
		a.discardSession(r.Context(), tok, reasonAccountChanged)
		if errors.Is(err, ErrAccountChanged) {
			return nil, ErrAccountChanged
		}
		return nil, a.internal("confirm account", err)
	}
	// After the last check, so that a refused sign-in has no success event,
	// and before the old session ends and the cookie is set.
	if err := a.auditHandOut(r, successEvent{user: u, action: "login", details: details}); err != nil {
		a.discardSession(r.Context(), tok, reasonAuditFailed)
		return nil, err
	}
	if old, ok := a.cookie.Value(r); ok {
		_ = a.cfg.Sessions.Revoke(context.WithoutCancel(r.Context()), old, session.ReasonRotated)
	}
	http.SetCookie(w, a.cookie.New(tok))
	return a.sessionIdentity(now, s), nil
}

// rotate replaces the request's session after a privilege change and returns
// the identity of the new one. id.user is the account the change relied on:
// it is checked again once the new session exists. A refusal is audited as
// action and answers like a session that has ended. Its error is
// [session.ErrUnauthorized] when Rotate refused, because the session is no
// longer there, and [ErrAccountChanged] when the check of the account did,
// which revokes the new session. done, when given, is the event of the request
// that asked for the rotation: it is recorded once the new session stands and
// before the client gets it (see [API.auditHandOut]).
func (a *API) rotate(w http.ResponseWriter, r *http.Request, id *identity, in session.RotateInput, was relied, action string, done *successEvent) (*identity, error) {
	old, _ := a.cookie.Value(r)
	tok, s, err := a.cfg.Sessions.Rotate(r.Context(), old, in)
	if errors.Is(err, session.ErrUnauthorized) {
		a.audit(r, &id.user, action, audit.OutcomeFailure, reasonSessionEnded, audit.Target{}, nil)
		return nil, apperr.Wrap(apperr.CodeUnauthenticated, err, "sign in required")
	}
	if err != nil {
		return nil, a.internal("rotate session", err)
	}
	was.user = id.user
	now, err := a.confirm(r.Context(), was)
	if err != nil {
		a.discardSession(r.Context(), tok, reasonAccountChanged)
		if !errors.Is(err, ErrAccountChanged) {
			return nil, a.internal("confirm account", err)
		}
		a.audit(r, &id.user, action, audit.OutcomeFailure, reasonAccountChanged, audit.Target{}, nil)
		return nil, apperr.Wrap(apperr.CodeUnauthenticated, ErrAccountChanged, "sign in required")
	}
	if done != nil {
		if err := a.auditHandOut(r, *done); err != nil {
			a.discardSession(r.Context(), tok, reasonAuditFailed)
			return nil, err
		}
	}
	http.SetCookie(w, a.cookie.New(tok))
	return a.sessionIdentity(now, s), nil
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
// the stored hash when its parameters are out of date, and then puts the new
// hash in u.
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
			won, err := a.cfg.Users.ReplacePasswordHash(context.WithoutCancel(ctx), u.ID, u.PasswordHash, fresh)
			switch {
			case err != nil:
				a.set.log.WarnContext(ctx, "webapi: rehash password", "err", err)
			case won:
				u.PasswordHash = fresh
			}
		}
	}
	return true
}

func (a *API) login(w http.ResponseWriter, r *http.Request) error {
	var in LoginRequest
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
	// refuse is the one answer of a failed sign-in.
	done := context.WithoutCancel(r.Context()) // the attempt is settled even if the client leaves
	refuse := func(reason string) error {
		_ = at.Fail(done)
		a.audit(r, nil, "login", audit.OutcomeFailure, reason, audit.Target{Kind: "user", Name: auditName(username)}, nil)
		return apperr.New(CodeInvalidCredentials, "wrong username or password")
	}
	if !a.verifyPassword(r, up, in.Password) {
		return refuse("bad_credentials")
	}
	// With TOTP on, the session starts limited: it proves the password and
	// opens nothing but the second-factor step.
	id, err := a.startSession(w, r, relied{user: u, password: in.Password}, "password", "", u.TOTPEnabled, nil,
		map[string]any{"method": "password", "second_factor_pending": u.TOTPEnabled})
	if errors.Is(err, ErrAccountChanged) {
		return refuse(reasonAccountChanged)
	}
	_ = at.Succeed(done, acct) // forgive the account's failures; the network's stay
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, a.meDoc(r.Context(), id))
	return nil
}

func (a *API) login2FA(w http.ResponseWriter, r *http.Request, id *identity) error {
	if !id.p.Limited {
		return apperr.New(apperr.CodeConflict, "no second factor is pending")
	}
	var in SecondFactorRequest
	if err := decode(w, r, &in); err != nil {
		return err
	}
	kind, err := a.checkSecondFactor(r, id.user, in)
	if err != nil {
		return err
	}
	fresh, err := a.rotate(w, r, id, session.RotateInput{MFA: true}, relied{}, "mfa.verify",
		&successEvent{user: id.user, action: "mfa.verify", details: map[string]any{"factor": kind}})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, a.meDoc(r.Context(), fresh))
	return nil
}

// checkSecondFactor verifies a TOTP code or a recovery code, throttled per
// account and network. A TOTP step is redeemed once: the stored step moves
// forward by compare-and-swap, so a replay, even a racing one, fails. A
// recovery code is marked used the same way. It returns "totp" or
// "recovery" on success and an invalid_code, invalid, rate_limited or
// internal error otherwise.
func (a *API) checkSecondFactor(r *http.Request, u User, in SecondFactorRequest) (string, error) {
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
	kind, ok, used, err := a.redeem(r, u, code, rec)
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
	if kind == "recovery" && !used.done() {
		a.audit(r, &u, "mfa.recovery_code_used", audit.OutcomeSuccess, "", audit.Target{}, nil)
	}
	return kind, nil
}

// redeem spends a TOTP code or a recovery code. For a recovery code, used says
// whether the store wrote its event together with it.
func (a *API) redeem(r *http.Request, u User, code, rec string) (kind string, ok bool, used *recording, err error) {
	ctx := r.Context()
	if code != "" {
		secret, err := a.openSecret(u)
		if err != nil {
			return "totp", false, nil, a.internal("open totp secret", err)
		}
		step, valid := a.set.totp.Verify(secret, code, a.now(), u.TOTPLastStep)
		if !valid {
			return "totp", false, nil, nil
		}
		won, err := a.cfg.Users.AdvanceTOTPStep(ctx, u.ID, u.TOTPLastStep, step)
		if err != nil {
			return "totp", false, nil, a.internal("advance totp step", err)
		}
		return "totp", won, nil, nil
	}
	stored, err := a.cfg.Users.UnusedRecoveryCodes(ctx, u.ID)
	if err != nil {
		return "recovery", false, nil, a.internal("load recovery codes", err)
	}
	digests := make([][]byte, len(stored))
	for i, c := range stored {
		digests[i] = c.Digest
	}
	i, valid := otp.MatchRecovery(otp.RecoveryHMAC(a.cfg.RecoveryKey, u.ID), rec, digests)
	if !valid {
		return "recovery", false, nil, nil
	}
	useCtx, used := a.recordContext(ctx, r, successEvent{user: u, action: "mfa.recovery_code_used"})
	won, err := a.cfg.Users.UseRecoveryCode(useCtx, u.ID, stored[i].ID, stored[i].Digest)
	if err != nil {
		return "recovery", false, nil, a.internal("use recovery code", err)
	}
	return "recovery", won, used, nil
}

func (a *API) logout(w http.ResponseWriter, r *http.Request) error {
	id := identityFrom(r.Context())
	if tok, ok := a.cookie.Value(r); ok {
		// The session ends even if the client leaves. Revoke returns nil for
		// an unknown or ended session, so an error means it may still be live:
		// keep the cookie, so that the client can try again.
		if err := a.cfg.Sessions.Revoke(context.WithoutCancel(r.Context()), tok, session.ReasonLogout); err != nil {
			if id != nil {
				a.audit(r, &id.user, "logout", audit.OutcomeFailure, reasonInternalError, audit.Target{}, nil)
			}
			return a.internal("revoke session", err)
		}
	}
	if id != nil {
		a.audit(r, &id.user, "logout", audit.OutcomeSuccess, "", audit.Target{}, nil)
	}
	http.SetCookie(w, a.cookie.Clear())
	w.WriteHeader(http.StatusNoContent)
	return nil
}

func (a *API) logoutOthers(w http.ResponseWriter, r *http.Request, id *identity) error {
	if err := a.confirmChange(r, relied{user: id.user}, "session.revoke_others", audit.Target{}); err != nil {
		return err
	}
	n, err := a.cfg.Sessions.RevokeUser(r.Context(), id.user.ID, id.sess.ID, "revoked_by_user")
	if err != nil {
		return a.internal("revoke other sessions", err)
	}
	a.audit(r, &id.user, "session.revoke_others", audit.OutcomeSuccess, "", audit.Target{}, map[string]any{"count": n})
	writeJSON(w, http.StatusOK, RevokedSessions{Revoked: n})
	return nil
}

// reauth answers a reauth_required or mfa_required problem: a password
// refreshes the primary authentication, a code the second factor, both may
// be sent. A limited session that passes a code becomes a full one.
func (a *API) reauth(w http.ResponseWriter, r *http.Request, id *identity) error {
	var in ReauthRequest
	if err := decode(w, r, &in); err != nil {
		return err
	}
	usePW := in.Password != ""
	useMFA := in.Code != "" || in.RecoveryCode != ""
	if !usePW && !useMFA {
		return apperr.New(apperr.CodeInvalid, "send password and/or code")
	}
	if usePW {
		if err := a.checkPassword(r, &id.user, in.Password); err != nil {
			return err
		}
	}
	if useMFA {
		if _, err := a.checkSecondFactor(r, id.user, SecondFactorRequest{Code: in.Code, RecoveryCode: in.RecoveryCode}); err != nil {
			return err
		}
	}
	fresh, err := a.rotate(w, r, id, session.RotateInput{Reauthenticated: usePW, MFA: useMFA}, relied{password: in.Password}, "session.reauth",
		&successEvent{user: id.user, action: "session.reauth", details: map[string]any{"password": usePW, "mfa": useMFA}})
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, a.meDoc(r.Context(), fresh))
	return nil
}

// checkPassword verifies the signed-in user's password, throttled with the
// same keys as login so that reauthentication is no way around them. A rehash
// updates u.PasswordHash.
func (a *API) checkPassword(r *http.Request, u *User, pw string) error {
	acct := "acct:" + u.Username
	at, err := a.attempt(r, acct, a.ipKey(r))
	if err != nil {
		a.audit(r, u, "password.verify", audit.OutcomeDenied, "throttled", audit.Target{}, nil)
		return err
	}
	if !a.verifyPassword(r, u, pw) {
		_ = at.Fail(context.WithoutCancel(r.Context()))
		a.audit(r, u, "password.verify", audit.OutcomeFailure, "bad_credentials", audit.Target{}, nil)
		return apperr.New(CodeInvalidCredentials, "wrong password")
	}
	_ = at.Succeed(context.WithoutCancel(r.Context()), acct)
	return nil
}

// SessionInfo describes one of the user's sessions.
type SessionInfo struct {
	ID      string `json:"id"`
	Current bool   `json:"current" doc:"true for the session that made this request."`
	Method  string `json:"method" doc:"How the user signed in: password, or oidc for single sign-on."`
	// Provider is the ID of the SSO provider that signed the user in, as in
	// GET /me. Sessions created before this API stored the provider ID hold
	// the issuer URL: it is mapped to the configured provider with that issuer,
	// and kept as stored when none matches.
	Provider string `json:"provider,omitempty" doc:"The ID of the single sign-on provider, left out for a password sign-in. Older sessions may hold the issuer URL of the provider."`
	// ProviderLabel is that provider's button text; empty when the provider
	// is not configured any more.
	ProviderLabel string    `json:"provider_label,omitempty" doc:"The button text of the provider, left out when the provider is not configured any more."`
	CreatedAt     time.Time `json:"created_at" doc:"When the session was started or last replaced, as a reauthentication does."`
	LastSeenAt    time.Time `json:"last_seen_at"`
	ExpiresAt     time.Time `json:"expires_at" doc:"When the session ends at the latest. It ends sooner after a long time without use."`
	IP            string    `json:"ip,omitempty" doc:"The client address recorded at sign-in."`
	UserAgent     string    `json:"user_agent,omitempty" doc:"The User-Agent header recorded at sign-in."`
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
	if err := a.confirmChange(r, relied{user: id.user}, "session.revoke", audit.Target{Kind: "session", ID: target}); err != nil {
		return err
	}
	ended, err := a.cfg.Sessions.RevokeIDReport(r.Context(), id.user.ID, target, "revoked_by_user")
	if errors.Is(err, session.ErrReportUnsupported) {
		// The store cannot tell: every success counts as an ended session.
		ended, err = true, a.cfg.Sessions.RevokeID(r.Context(), id.user.ID, target, "revoked_by_user")
	}
	switch {
	case errors.Is(err, session.ErrNotFound), errors.Is(err, session.ErrRevoked):
		return apperr.New(apperr.CodeNotFound, "no such session")
	case err != nil:
		return a.internal("revoke session", err)
	}
	if target == id.sess.ID {
		http.SetCookie(w, a.cookie.Clear())
	}
	// A session already ended has been recorded, or ended without this user.
	if ended {
		a.audit(r, &id.user, "session.revoke", audit.OutcomeSuccess, "", audit.Target{Kind: "session", ID: target}, nil)
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}
