package webapi

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/auth/otp"
	"github.com/aurimasniekis/go-x/auth/password"
	"github.com/aurimasniekis/go-x/auth/rbac"
	"github.com/aurimasniekis/go-x/auth/session"
	"github.com/aurimasniekis/go-x/auth/token"
)

// reasonPasswordChanged is the revoke reason of the sessions a password change
// ends.
const reasonPasswordChanged = "password_changed"

// detachedTimeout bounds what runs without the request's cancellation: without
// it a store that waits on its context would hold the request for good.
const detachedTimeout = 10 * time.Second

// detached returns a context for what must run also when the client has left:
// ctx without its cancellation and deadline, with [detachedTimeout] instead.
func detached(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), detachedTimeout)
}

// totpAAD binds a sealed secret to its user.
func totpAAD(userID string) []byte { return []byte("webapi/totp/" + userID) }

func (a *API) sealSecret(userID string, secret []byte) ([]byte, error) {
	if a.set.sealer == nil {
		return secret, nil
	}
	sealed, err := a.set.sealer.Seal(totpAAD(userID), secret)
	if err != nil {
		return nil, fmt.Errorf("seal: %w", err)
	}
	return sealed, nil
}

func (a *API) openSecret(u User) ([]byte, error) {
	if a.set.sealer == nil {
		return u.TOTPSecret, nil
	}
	secret, err := a.set.sealer.Open(totpAAD(u.ID), u.TOTPSecret)
	if err != nil {
		return nil, fmt.Errorf("open: %w", err)
	}
	return secret, nil
}

// newRecoveryCodes makes a fresh set: the codes to show once and the keyed
// digests to store.
func (a *API) newRecoveryCodes(userID string) (codes []string, digests [][]byte, err error) {
	codes, err = otp.RecoveryCodes{}.Generate(nil)
	if err != nil {
		return nil, nil, fmt.Errorf("generate recovery codes: %w", err)
	}
	digest := otp.RecoveryHMAC(a.cfg.RecoveryKey, userID)
	digests = make([][]byte, len(codes))
	for i, c := range codes {
		digests[i] = digest(otp.NormalizeRecovery(c))
	}
	return codes, digests, nil
}

// changePassword needs a recent sign-in (and second factor, when on) and,
// when the account has a password, the current one. It ends every other
// session and rotates this one. Once the new password is stored, a failure to
// do either ends all the user's sessions.
func (a *API) changePassword(w http.ResponseWriter, r *http.Request, id *identity) error {
	var in ChangePasswordRequest
	if err := decode(w, r, &in); err != nil {
		return err
	}
	u := id.user
	if err := a.stepUp(id, u.TOTPEnabled); err != nil {
		return err
	}
	if u.PasswordHash != "" {
		if err := a.checkPassword(r, &u, in.CurrentPassword); err != nil {
			return err
		}
	}
	hash, err := a.hasher.Hash(r.Context(), in.NewPassword)
	var tooShort *password.TooShortError
	var tooLong *password.TooLongError
	switch {
	case errors.As(err, &tooShort), errors.As(err, &tooLong), errors.Is(err, password.ErrInvalidCharacters):
		v := apperr.Validation{}
		v.Add("new_password", "%s", err.Error())
		return v.Err()
	case err != nil:
		return a.internal("hash password", err)
	}
	// The hash is left to the compare-and-swap below, which checks it
	// atomically and answers a change of it with a conflict.
	if err := a.confirmChange(r, relied{user: u, anyPassword: true}, "password.change", audit.Target{}); err != nil {
		return err
	}
	ctx, changed := a.recordContext(a.changeContext(r.Context(), r, relied{user: u, anyPassword: true}), r,
		successEvent{user: u, action: "password.change"})
	won, err := a.cfg.Users.ReplacePasswordHash(ctx, u.ID, u.PasswordHash, hash)
	if errors.Is(err, ErrAccountChanged) {
		return a.refuseChange(r, &u, "password.change", audit.Target{})
	}
	if err != nil {
		if err := a.settlePassword(r, id, u, hash, changed, err); err != nil {
			return err
		}
		// The client leaving is one way to lose the reply: go on without its
		// cancellation, so that the change is finished and recorded.
		ctx, cancel := detached(r.Context())
		defer cancel()
		r, won = r.WithContext(ctx), true
	}
	if !won {
		return apperr.New(apperr.CodeConflict, "the password changed meanwhile, try again")
	}
	// When the store wrote the event with the hash, what follows has events
	// of its own.
	action := "password.change"
	if changed.done() {
		action = "password.change_sessions"
	}
	// sessionsFailed reports a failure that nothing else audits.
	sessionsFailed := func() {
		if changed.done() {
			a.audit(r, &u, action, audit.OutcomeFailure, reasonInternalError, audit.Target{}, nil)
		}
	}
	// The new password is stored: what follows runs, or ends every session,
	// also when the client has left.
	n, err := a.revokeOthers(r.Context(), u.ID, id.sess.ID)
	if err != nil {
		a.endSessions(r.Context(), u.ID)
		sessionsFailed()
		return a.internal("revoke other sessions", err)
	}
	u.PasswordHash = hash
	id.user = u
	fresh, err := a.rotate(w, r, id, session.RotateInput{Reauthenticated: true}, relied{}, action, nil)
	if err != nil {
		// The old token, or what someone else who holds it rotated it into,
		// must not stay signed in across the password change.
		a.endSessions(r.Context(), u.ID)
		// rotate has audited a refusal.
		if !errors.Is(err, session.ErrUnauthorized) && !errors.Is(err, ErrAccountChanged) {
			sessionsFailed()
		}
		return err
	}
	a.audit(r, &u, action, audit.OutcomeSuccess, "", audit.Target{}, map[string]any{"sessions_revoked": n})
	writeJSON(w, http.StatusOK, a.meDoc(r.Context(), fresh))
	return nil
}

// settlePassword handles a failed ReplacePasswordHash that was no refusal: the
// store may have committed and only its reply been lost. It reads the account
// again and returns nil when hash is stored, so that the change goes on as
// done. Otherwise it returns the error to answer: with the old hash still
// there nothing changed, and when the outcome cannot be told the user's other
// sessions are ended, or all of them when that fails. The read and the ending
// of sessions have a timeout each, so a read that times out leaves time to end
// them.
func (a *API) settlePassword(r *http.Request, id *identity, u User, hash string, changed *recording, cause error) error {
	failed := a.internal("replace password hash", cause)
	// The client leaving is one way to lose the reply.
	ctx := context.WithoutCancel(r.Context())
	readCtx, cancel := detached(ctx)
	now, err := a.cfg.Users.UserByID(readCtx, u.ID)
	cancel()
	switch {
	case err == nil && now.PasswordHash == hash:
		a.set.log.WarnContext(ctx, "webapi: the new password is stored despite an error", "err", cause)
		changed.committed()
		return nil
	case err == nil && now.PasswordHash == u.PasswordHash:
		return failed
	case err != nil:
		a.set.log.ErrorContext(ctx, "webapi: cannot tell whether the password changed", "err", err)
	}
	n, err := a.revokeOthers(ctx, u.ID, id.sess.ID)
	if err != nil {
		a.set.log.ErrorContext(ctx, "webapi: revoke other sessions", "err", err)
		a.endSessions(ctx, u.ID)
	}
	action := "password.change"
	if changed.done() {
		action = "password.change_sessions"
	}
	a.audit(r, &u, action, audit.OutcomeFailure, reasonInternalError, audit.Target{}, map[string]any{"sessions_revoked": n})
	return failed
}

// revokeOthers ends the sessions of a user whose password changed, except the
// one that asked. It runs also when the request is canceled.
func (a *API) revokeOthers(ctx context.Context, userID, exceptID string) (int64, error) {
	ctx, cancel := detached(ctx)
	defer cancel()
	return a.cfg.Sessions.RevokeUser(ctx, userID, exceptID, reasonPasswordChanged)
}

// endSessions ends every session of a user whose password was replaced by a
// request that then failed. It runs even when the request is canceled. A
// failure is only logged: the request fails already.
func (a *API) endSessions(ctx context.Context, userID string) {
	ctx, cancel := detached(ctx)
	defer cancel()
	if _, err := a.cfg.Sessions.RevokeUser(ctx, userID, "", reasonPasswordChanged); err != nil {
		a.set.log.ErrorContext(ctx, "webapi: end sessions after a password change", "err", err)
	}
}

// Enrollment is the response of POST /2fa/enroll. The secret exists in this
// response only.
type Enrollment struct {
	// Secret is the base32 secret for manual entry.
	Secret string `json:"secret" doc:"The base32 secret to type into an authenticator app. It is in this response only."`
	// OTPAuthURI is the otpauth:// URI to show as a QR code.
	OTPAuthURI string `json:"otpauth_uri" doc:"The otpauth URI to show as a QR code. It holds the secret."`
}

// enrollTOTP starts enrollment with a new pending secret each time it is
// called; the previous pending secret stops working.
func (a *API) enrollTOTP(w http.ResponseWriter, r *http.Request, id *identity) error {
	u := id.user
	if u.TOTPEnabled {
		return apperr.New(apperr.CodeConflict, "two-factor authentication is already enabled")
	}
	if err := a.stepUp(id, false); err != nil {
		return err
	}
	secret, err := a.set.totp.NewSecret(nil)
	if err != nil {
		return a.internal("new totp secret", err)
	}
	sealed, err := a.sealSecret(u.ID, secret)
	if err != nil {
		return a.internal("seal totp secret", err)
	}
	was := relied{user: u, allowTOTPOn: true}
	if err := a.confirmChange(r, was, "mfa.enroll_begin", audit.Target{}); err != nil {
		return err
	}
	begun := successEvent{user: u, action: "mfa.enroll_begin"}
	ctx, rec := a.recordContext(a.changeContext(r.Context(), r, was), r, begun)
	if err := a.cfg.Users.BeginTOTP(ctx, u.ID, sealed); err != nil {
		if errors.Is(err, ErrAccountChanged) {
			return a.refuseChange(r, &u, "mfa.enroll_begin", audit.Target{})
		}
		if errors.Is(err, ErrTOTPEnabled) {
			return apperr.New(apperr.CodeConflict, "two-factor authentication is already enabled")
		}
		return a.internal("begin totp", err)
	}
	uri, err := a.set.totp.URI(secret, a.set.issuer, u.Username)
	if err != nil {
		return a.internal("totp uri", err)
	}
	if !rec.done() {
		a.auditSuccess(r, begun)
	}
	writeJSON(w, http.StatusOK, Enrollment{Secret: otp.EncodeSecret(secret), OTPAuthURI: uri})
	return nil
}

// Confirmation is the response of the calls that mint recovery codes. The
// codes exist in this response only.
type Confirmation struct {
	RecoveryCodes []string `json:"recovery_codes" doc:"Codes that each work once in place of a TOTP code. They are shown in this response only."`
	// Me is the session document (the session is rotated by a confirm).
	Me *Me `json:"me,omitempty"`
}

// confirmTOTP turns two-factor on after the first valid code and shows the
// recovery codes once.
func (a *API) confirmTOTP(w http.ResponseWriter, r *http.Request, id *identity) error {
	var in CodeRequest
	if err := decode(w, r, &in); err != nil {
		return err
	}
	u := id.user
	if u.TOTPEnabled || len(u.TOTPSecret) == 0 {
		return apperr.New(apperr.CodeConflict, "start enrollment first")
	}
	if err := a.stepUp(id, false); err != nil {
		return err
	}
	if in.Code == "" {
		return apperr.New(apperr.CodeInvalid, "code is required")
	}
	mfa := "mfa:" + u.ID
	at, err := a.attempt(r, mfa, a.ipKey(r))
	if err != nil {
		return err
	}
	secret, err := a.openSecret(u)
	if err != nil {
		_ = at.Fail(context.WithoutCancel(r.Context()))
		return a.internal("open totp secret", err)
	}
	step, ok := a.set.totp.Verify(secret, in.Code, a.now(), 0)
	if !ok {
		_ = at.Fail(context.WithoutCancel(r.Context()))
		a.audit(r, &u, "mfa.enroll_confirm", audit.OutcomeFailure, "bad_code", audit.Target{}, nil)
		return apperr.New(CodeInvalidCode, "that code did not match: check the clock of your device")
	}
	_ = at.Succeed(context.WithoutCancel(r.Context()), mfa)
	codes, digests, err := a.newRecoveryCodes(u.ID)
	if err != nil {
		return a.internal("recovery codes", err)
	}
	was := relied{user: u, allowTOTPOn: true}
	if err := a.confirmChange(r, was, "mfa.enroll_confirm", audit.Target{}); err != nil {
		return err
	}
	enabled := successEvent{user: u, action: "mfa.enable"}
	ctx, rec := a.recordContext(a.changeContext(r.Context(), r, was), r, enabled)
	won, err := a.cfg.Users.EnableTOTP(ctx, u.ID, u.TOTPSecret, step, digests)
	if errors.Is(err, ErrAccountChanged) {
		return a.refuseChange(r, &u, "mfa.enroll_confirm", audit.Target{})
	}
	if err != nil {
		return a.internal("enable totp", err)
	}
	if !won {
		return apperr.New(apperr.CodeConflict, "enrollment changed meanwhile, start again")
	}
	u.TOTPEnabled, u.TOTPLastStep = true, step
	id.user = u
	// Audited here: two-factor is on even when the session below is refused.
	if !rec.done() {
		a.auditSuccess(r, enabled)
	}
	// A second factor was just proven: rotate into a session that says so.
	fresh, err := a.rotate(w, r, id, session.RotateInput{MFA: true}, relied{}, "mfa.enable_session", nil)
	if err != nil {
		return err
	}
	me := a.meDoc(r.Context(), fresh)
	writeJSON(w, http.StatusOK, Confirmation{RecoveryCodes: codes, Me: &me})
	return nil
}

// disableTOTP turns two-factor off; it needs a recent second factor.
func (a *API) disableTOTP(w http.ResponseWriter, r *http.Request, id *identity) error {
	u := id.user
	if !u.TOTPEnabled {
		return apperr.New(apperr.CodeConflict, "two-factor authentication is not enabled")
	}
	if err := a.stepUp(id, true); err != nil {
		return err
	}
	if err := a.confirmChange(r, relied{user: u}, "mfa.disable", audit.Target{}); err != nil {
		return err
	}
	disabled := successEvent{user: u, action: "mfa.disable"}
	ctx, rec := a.recordContext(a.changeContext(r.Context(), r, relied{user: u}), r, disabled)
	if err := a.cfg.Users.DisableTOTP(ctx, u.ID); err != nil {
		if errors.Is(err, ErrAccountChanged) {
			return a.refuseChange(r, &u, "mfa.disable", audit.Target{})
		}
		return a.internal("disable totp", err)
	}
	if !rec.done() {
		a.auditSuccess(r, disabled)
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// regenRecovery replaces every recovery code with a new set shown once; it
// needs a recent second factor.
func (a *API) regenRecovery(w http.ResponseWriter, r *http.Request, id *identity) error {
	u := id.user
	if !u.TOTPEnabled {
		return apperr.New(apperr.CodeConflict, "two-factor authentication is not enabled")
	}
	if err := a.stepUp(id, true); err != nil {
		return err
	}
	codes, digests, err := a.newRecoveryCodes(u.ID)
	if err != nil {
		return a.internal("recovery codes", err)
	}
	if err := a.confirmChange(r, relied{user: u}, "mfa.recovery_codes_regenerate", audit.Target{}); err != nil {
		return err
	}
	replaced := successEvent{user: u, action: "mfa.recovery_codes_regenerate"}
	ctx, rec := a.recordContext(a.changeContext(r.Context(), r, relied{user: u}), r, replaced)
	if err := a.cfg.Users.ReplaceRecoveryCodes(ctx, u.ID, digests); err != nil {
		if errors.Is(err, ErrAccountChanged) {
			return a.refuseChange(r, &u, "mfa.recovery_codes_regenerate", audit.Target{})
		}
		return a.internal("replace recovery codes", err)
	}
	if !rec.done() {
		a.auditSuccess(r, replaced)
	}
	writeJSON(w, http.StatusOK, Confirmation{RecoveryCodes: codes})
	return nil
}

// ---- API tokens ---------------------------------------------------------------

// TokenInfo describes an API token. It never holds the raw value.
type TokenInfo struct {
	ID          string            `json:"id"`
	Name        string            `json:"name"`
	Hint        string            `json:"hint" doc:"The last characters of the raw token, to tell tokens apart."`
	Permissions []rbac.Permission `json:"permissions" doc:"The permissions granted at issue. The token never does more than its owner can at the time it is used."`
	CreatedAt   time.Time         `json:"created_at"`
	ExpiresAt   *time.Time        `json:"expires_at" doc:"null for a token that never expires."`
	LastUsedAt  *time.Time        `json:"last_used_at" doc:"null for a token not used yet. It is not written on every use, so it can lag behind."`
}

// IssuedToken is the response of POST /tokens: the raw value is shown once.
type IssuedToken struct {
	// Token is the raw API token. It is not stored and cannot be shown again.
	Token string `json:"token" doc:"The raw token, to send as a Bearer token in the Authorization header. It is in this response only and cannot be read again."`
	TokenInfo
}

func tokenInfo(rec token.Record[TokenScope]) TokenInfo {
	ti := TokenInfo{
		ID: rec.ID, Name: rec.Name, Hint: rec.Hint, CreatedAt: rec.CreatedAt,
		Permissions: append([]rbac.Permission{}, rec.Scope.Permissions...),
	}
	if !rec.ExpiresAt.IsZero() {
		ti.ExpiresAt = &rec.ExpiresAt
	}
	if !rec.LastUsedAt.IsZero() {
		ti.LastUsedAt = &rec.LastUsedAt
	}
	return ti
}

// issueToken makes an API token whose scope is capped by what the owner
// holds (rbac.Cap). It needs a recent sign-in, and second factor when on.
func (a *API) issueToken(w http.ResponseWriter, r *http.Request, id *identity) error {
	var in IssueTokenRequest
	if err := decode(w, r, &in); err != nil {
		return err
	}
	u := id.user
	if err := a.stepUp(id, u.TOTPEnabled); err != nil {
		return err
	}
	v := apperr.Validation{}
	v.Check(in.Name != "", "name", "name is required")
	for i, p := range in.Permissions {
		v.Check(p.Object != "" && p.Action != "", fmt.Sprintf("permissions[%d]", i), "object and action are required")
	}
	ttl := a.set.tokenTTL
	if in.ExpiresIn != 0 {
		ok := in.ExpiresIn > 0 && in.ExpiresIn <= int64(a.set.tokenMaxTTL/time.Second)
		// The token manager has bounds of its own, which it does not tell.
		v.Check(ok, "expires_in", "must be positive and at most %s; the token settings of the server may set narrower limits", a.set.tokenMaxTTL)
		if ok {
			ttl = time.Duration(in.ExpiresIn) * time.Second
		}
	}
	if err := v.Err(); err != nil {
		return err
	}
	have := a.cfg.RBAC.Permissions(u.ID, a.cfg.Domain)
	want := in.Permissions
	if len(want) == 0 {
		want = have
	}
	granted := rbac.Cap(have, want)
	if len(granted) == 0 {
		a.audit(r, &u, "token.issue", audit.OutcomeDenied, "scope_not_held", audit.Target{}, nil)
		return apperr.New(apperr.CodeForbidden, "you do not hold any of the requested permissions")
	}
	raw, rec, err := a.cfg.Tokens.Issue(a.changeContext(r.Context(), r, relied{user: u}), token.IssueInput[TokenScope]{
		Name: in.Name, OwnerID: u.ID, Scope: TokenScope{Permissions: granted}, TTL: ttl,
	})
	switch {
	case errors.Is(err, ErrAccountChanged):
		return a.refuseChange(r, &u, "token.issue", audit.Target{})
	case errors.Is(err, token.ErrInvalidName), errors.Is(err, token.ErrInvalidTTL):
		return apperr.New(apperr.CodeInvalid, "the token name or lifetime is not acceptable")
	case err != nil:
		return a.internal("issue token", err)
	}
	if err := a.confirmSession(r, relied{user: u}); err != nil {
		a.revokeUnseen(r, rec.ID)
		if !errors.Is(err, ErrAccountChanged) {
			return a.internal("confirm account", err)
		}
		a.audit(r, &u, "token.issue", audit.OutcomeFailure, reasonAccountChanged, audit.Target{Kind: "api_token", ID: rec.ID}, nil)
		return apperr.New(apperr.CodeUnauthenticated, "sign in required")
	}
	if err := a.auditHandOut(r, successEvent{user: u, action: "token.issue", target: audit.Target{Kind: "api_token", ID: rec.ID}}); err != nil {
		a.revokeUnseen(r, rec.ID)
		return err
	}
	writeJSON(w, http.StatusCreated, IssuedToken{Token: raw, TokenInfo: tokenInfo(rec)})
	return nil
}

// revokeUnseen revokes a new token the client is not going to get. Nobody has
// seen it, so a failure is only logged. The context carries no ChangeCheck: the
// revocation must pass whatever the session is.
func (a *API) revokeUnseen(r *http.Request, tokenID string) {
	if err := a.cfg.Tokens.Revoke(context.WithoutCancel(r.Context()), tokenID); err != nil {
		a.set.log.WarnContext(r.Context(), "webapi: revoke refused token", "err", err)
	}
}

// confirmChange checks, directly before a change is stored, that the session
// that asks for it is still live and the account still as in was. A refusal is
// audited as action on t and answers 401. When neither can be told, the change
// is refused with an internal error.
func (a *API) confirmChange(r *http.Request, was relied, action string, t audit.Target) error {
	err := a.confirmSession(r, was)
	if errors.Is(err, ErrAccountChanged) {
		return a.refuseChange(r, &was.user, action, t)
	}
	if err != nil {
		return a.internal("confirm account", err)
	}
	return nil
}

// refuseChange audits a change of u's account that is refused because the
// session ended or the account changed, and returns the 401 to answer with.
func (a *API) refuseChange(r *http.Request, u *User, action string, t audit.Target) error {
	a.audit(r, u, action, audit.OutcomeFailure, reasonAccountChanged, t, nil)
	return apperr.New(apperr.CodeUnauthenticated, "sign in required")
}

// confirmSession checks that the request's session is still live and the
// account still as in was. It returns what [API.confirm] does, with
// [ErrAccountChanged] for a session that has ended too.
func (a *API) confirmSession(r *http.Request, was relied) error {
	raw, _ := a.cookie.Value(r)
	_, err := a.cfg.Sessions.Validate(r.Context(), raw)
	if errors.Is(err, session.ErrUnauthorized) {
		return ErrAccountChanged
	}
	if err != nil {
		return fmt.Errorf("validate session: %w", err)
	}
	_, err = a.confirm(r.Context(), was)
	return err
}

func (a *API) listTokens(w http.ResponseWriter, r *http.Request, id *identity) error {
	recs, err := a.cfg.Tokens.List(r.Context(), token.Filter{OwnerID: id.user.ID})
	if err != nil {
		return a.internal("list tokens", err)
	}
	out := make([]TokenInfo, 0, len(recs))
	for _, rec := range recs {
		out = append(out, tokenInfo(rec))
	}
	writeJSON(w, http.StatusOK, out)
	return nil
}

func (a *API) revokeToken(w http.ResponseWriter, r *http.Request, id *identity) error {
	tid := r.PathValue("id")
	rec, err := a.cfg.Tokens.Get(r.Context(), tid)
	// Someone else's token looks like a missing one.
	if errors.Is(err, token.ErrNotFound) || (err == nil && rec.OwnerID != id.user.ID) {
		return apperr.New(apperr.CodeNotFound, "no such token")
	}
	if err != nil {
		return a.internal("get token", err)
	}
	if err := a.confirmChange(r, relied{user: id.user}, "token.revoke", audit.Target{Kind: "api_token", ID: tid}); err != nil {
		return err
	}
	revoked := successEvent{user: id.user, action: "token.revoke", target: audit.Target{Kind: "api_token", ID: tid}}
	ctx, done := a.recordContext(a.changeContext(r.Context(), r, relied{user: id.user}), r, revoked)
	err = a.cfg.Tokens.Revoke(ctx, tid)
	if errors.Is(err, ErrAccountChanged) {
		return a.refuseChange(r, &id.user, "token.revoke", audit.Target{Kind: "api_token", ID: tid})
	}
	if err != nil {
		return a.internal("revoke token", err)
	}
	if !done.done() {
		a.auditSuccess(r, revoked)
	}
	w.WriteHeader(http.StatusNoContent)
	return nil
}
