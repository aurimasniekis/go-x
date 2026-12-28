package webapi

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/auth/oidc"
	"github.com/aurimasniekis/go-x/auth/session"
)

// linker returns the store's [IdentityLinker] when SSO is on and the store
// supports linking.
func (a *API) linker() (IdentityLinker, bool) {
	if a.set.oidc == nil {
		return nil, false
	}
	l, ok := a.cfg.Users.(IdentityLinker)
	return l, ok
}

// IdentityInfo is a linked SSO identity in API responses. The subject is not
// part of it: the ID names the link in DELETE /identities/{id}.
type IdentityInfo struct {
	ID       string `json:"id" doc:"Names the link in authUnlinkIdentity. It is not the subject by which the provider knows the user."`
	Issuer   string `json:"issuer" doc:"The OIDC issuer URL of the identity provider."`
	Provider string `json:"provider" doc:"The provider ID. It can name a provider that is not configured any more, or be empty."`
	// Label is the provider's button text, empty when no configured provider
	// matches the identity.
	Label    string    `json:"label" doc:"The button text of the provider, empty when no configured provider matches."`
	LinkedAt time.Time `json:"linked_at"`
}

// identityID names a link without exposing the subject: a keyed digest of the
// pair (HMAC-SHA-256 under the API's recovery key, truncated). Unkeyed, the ID
// would be the same in every deployment and a low-entropy subject, such as a
// numeric provider user ID, could be recovered from audit records by guessing.
func (a *API) identityID(issuer, subject string) string {
	m := hmac.New(sha256.New, a.cfg.RecoveryKey)
	m.Write([]byte("webapi identity id v1\x00" + issuer + "\x00" + subject))
	return hex.EncodeToString(m.Sum(nil)[:16])
}

func (a *API) identityInfo(i Identity) IdentityInfo {
	info := IdentityInfo{ID: a.identityID(i.Issuer, i.Subject), Issuer: i.Issuer, Provider: i.ProviderID, LinkedAt: i.LinkedAt}
	for k := range a.set.providers {
		p := &a.set.providers[k]
		if p.ID == i.ProviderID || (i.ProviderID == "" && p.Issuer == i.Issuer) {
			info.Provider = p.ID
			info.Label = a.providerLabel(p)
			break
		}
	}
	return info
}

func (a *API) listIdentities(w http.ResponseWriter, r *http.Request, id *identity) error {
	l, _ := a.linker()
	list, err := l.Identities(r.Context(), id.user.ID)
	if err != nil {
		return a.internal("list identities", err)
	}
	doc := IdentityList{Identities: make([]IdentityInfo, 0, len(list))}
	for _, i := range list {
		doc.Identities = append(doc.Identities, a.identityInfo(i))
	}
	writeJSON(w, http.StatusOK, doc)
	return nil
}

// unlinkIdentity removes one identity of the signed-in user. It refuses to
// remove the last way to sign in: an account without a password keeps at
// least one identity. The check here gives the early answer; the store
// enforces the same rule atomically ([IdentityLinker.UnlinkIdentity]), so two
// concurrent unlinks cannot both pass it.
func (a *API) unlinkIdentity(w http.ResponseWriter, r *http.Request, id *identity) error {
	l, _ := a.linker()
	if err := a.stepUp(id, id.user.TOTPEnabled); err != nil {
		return err
	}
	list, err := l.Identities(r.Context(), id.user.ID)
	if err != nil {
		return a.internal("list identities", err)
	}
	want := r.PathValue("id")
	var target *Identity
	for i := range list {
		if a.identityID(list[i].Issuer, list[i].Subject) == want {
			target = &list[i]
			break
		}
	}
	if target == nil {
		return apperr.New(apperr.CodeNotFound, "no such identity")
	}
	t := audit.Target{Kind: "identity", ID: want}
	if id.user.PasswordHash == "" && len(list) < 2 {
		return a.lastSignIn(r, id, t)
	}
	if err := a.confirmChange(r, relied{user: id.user}, "identity.unlink", t); err != nil {
		return err
	}
	ctx, unlinked := a.recordContext(a.changeContext(r.Context(), r, relied{user: id.user}), r,
		successEvent{user: id.user, action: "identity.unlink", target: t, details: map[string]any{"issuer": target.Issuer}})
	if err := l.UnlinkIdentity(ctx, id.user.ID, target.Issuer, target.Subject); err != nil {
		if errors.Is(err, ErrAccountChanged) {
			return a.refuseChange(r, &id.user, "identity.unlink", t)
		}
		if errors.Is(err, ErrLastSignInMethod) {
			return a.lastSignIn(r, id, t)
		}
		return a.internal("unlink identity", err)
	}
	// End the other sessions that signed in through this identity's issuer:
	// a session records the issuer, not the subject, so a second identity of
	// the same issuer loses its sessions too. The current session stays: the
	// user just proved themselves in it.
	// The identity is gone, so asking again cannot end them: it runs also
	// when the client has left.
	ended, err := a.endIssuerSessions(r.WithContext(context.WithoutCancel(r.Context())), id, target.Issuer)
	// When the store wrote the event with the unlink, the sessions have one of
	// their own.
	action, detail := "identity.unlink", map[string]any{"issuer": target.Issuer, "sessions_ended": ended}
	if unlinked.done() {
		action = "identity.unlink_sessions"
	}
	if err != nil {
		if unlinked.done() {
			a.audit(r, &id.user, action, audit.OutcomeFailure, reasonInternalError, t, detail)
		}
		return a.internal("end sessions of unlinked identity", err)
	}
	a.audit(r, &id.user, action, audit.OutcomeSuccess, "", t, detail)
	w.WriteHeader(http.StatusNoContent)
	return nil
}

// sessionIssuerKey is the [session.Session.Data] key under which an SSO
// sign-in records the issuer it went through. A provider ID alone does not
// say which issuer it stood for once the settings have changed.
const sessionIssuerKey = "webapi.oidc_issuer"

// endIssuerSessions revokes the user's sessions, other than the current one,
// that were created by an SSO sign-in through issuer, and those that may
// have been (see mayBeFromIssuer).
func (a *API) endIssuerSessions(r *http.Request, id *identity, issuer string) (int, error) {
	list, err := a.cfg.Sessions.List(r.Context(), id.user.ID)
	if err != nil {
		return 0, err
	}
	var n int
	for i := range list {
		s := &list[i]
		if s.ID == id.sess.ID || s.Method != "oidc" || !a.mayBeFromIssuer(s, issuer) {
			continue
		}
		switch err := a.cfg.Sessions.RevokeID(r.Context(), id.user.ID, s.ID, "identity_unlinked"); {
		case err == nil:
			n++
		case errors.Is(err, session.ErrNotFound):
		default:
			return n, err
		}
	}
	return n, nil
}

// mayBeFromIssuer reports whether an SSO session was, or may have been,
// signed in through issuer. The recorded issuer decides. A session without
// one, from an earlier version, holds a provider ID or an issuer URL as its
// Provider: an ID that no configured provider has (it was renamed or removed)
// could have stood for any issuer, so it counts as a match.
func (a *API) mayBeFromIssuer(s *session.Session, issuer string) bool {
	if v, ok := s.Data[sessionIssuerKey]; ok {
		return v == issuer
	}
	if p, ok := a.findProvider(s.Provider); ok {
		return p.Issuer == issuer
	}
	// A provider ID cannot contain ':', so this is another issuer's URL.
	return s.Provider == issuer || !strings.Contains(s.Provider, "://")
}

func (a *API) lastSignIn(r *http.Request, id *identity, t audit.Target) error {
	a.audit(r, &id.user, "identity.unlink", audit.OutcomeDenied, "last_sign_in_method", t, nil)
	return apperr.New(apperr.CodeConflict, "this is the only way to sign in to the account: set a password or link another identity first")
}

// holdsIdentity reports whether the user has the identity linked.
func holdsIdentity(ctx context.Context, l IdentityLinker, userID, issuer, subject string) (bool, error) {
	list, err := l.Identities(ctx, userID)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(list, func(i Identity) bool { return i.Issuer == issuer && i.Subject == subject }), nil
}

// unlinkRefused removes a link that must not stay and reports whether it did.
// It runs also when the client has left.
func (a *API) unlinkRefused(r *http.Request, l IdentityLinker, userID, issuer, subject string) bool {
	if err := l.UnlinkIdentity(context.WithoutCancel(r.Context()), userID, issuer, subject); err != nil {
		a.set.log.ErrorContext(r.Context(), "webapi: unlink refused identity: it stays linked", "user_id", userID, "err", err)
		return false
	}
	return true
}

// ssoLinked completes a link flow: the flow must belong to the signed-in
// user and this very session. The identity is linked by (issuer, subject)
// only, never by e-mail address. Finishing needs the second factor when the
// account has it on: the session must have passed one, however long ago (the
// start asked for a recent one). The session and the account are checked
// before the link and again after it: a link outlives the sessions that a
// password reset ends, so one this request made is taken back when the second
// check fails.
func (a *API) ssoLinked(w http.ResponseWriter, r *http.Request, res *oidc.Result, dest string) {
	l, ok := a.linker()
	id := identityFrom(r.Context())
	if !ok || id == nil || id.p.Limited || id.p.FromToken() || res.SessionID != id.sess.ID || res.UserID != id.user.ID || !res.Reauth {
		a.audit(r, nil, "identity.link", audit.OutcomeFailure, "session_mismatch", audit.Target{}, nil)
		a.ssoFailed(w, r, flowLink, "failed")
		return
	}
	t := audit.Target{Kind: "identity", ID: a.identityID(res.Claims.Issuer, res.Claims.Subject)}
	refused := func(detail map[string]any) {
		a.audit(r, &id.user, "identity.link", audit.OutcomeFailure, reasonAccountChanged, t, detail)
		a.ssoFailed(w, r, flowLink, "failed")
	}
	broken := func(detail map[string]any, what string, err error) {
		a.ssoBroken(w, r, flowLink, &id.user, t, detail, a.internal(what, err))
	}
	// The start needed a second factor if two-factor was on then. A session
	// that has never passed one cannot finish once it is on.
	if id.user.TOTPEnabled && id.sess.MFAAt.IsZero() {
		refused(map[string]any{"provider": res.ProviderID})
		return
	}
	if err := a.confirmSession(r, relied{user: id.user}); errors.Is(err, ErrAccountChanged) {
		refused(map[string]any{"provider": res.ProviderID})
		return
	} else if err != nil {
		broken(map[string]any{"provider": res.ProviderID}, "confirm account", err)
		return
	}
	// Only a link that this request makes may be taken back.
	held, err := holdsIdentity(r.Context(), l, id.user.ID, res.Claims.Issuer, res.Claims.Subject)
	if err != nil {
		broken(map[string]any{"provider": res.ProviderID}, "list identities", err)
		return
	}
	linkedEvent := successEvent{user: id.user, action: "identity.link", target: t, details: map[string]any{"provider": res.ProviderID, "issuer": res.Claims.Issuer}}
	ctx, linked := a.recordContext(a.changeContext(r.Context(), r, relied{user: id.user}), r, linkedEvent)
	// takeBack removes the link this request made. When its success is already
	// stored, detail says that it was taken back.
	takeBack := func(detail map[string]any) bool {
		if !a.unlinkRefused(r, l, id.user.ID, res.Claims.Issuer, res.Claims.Subject) {
			return false
		}
		if linked.done() {
			detail["taken_back"] = true
		}
		return true
	}
	err = l.LinkIdentity(ctx, id.user.ID, res.Claims.Issuer, res.Claims.Subject)
	switch {
	case errors.Is(err, ErrAccountChanged):
		// Refused by the store: nothing was written, nothing to take back.
		refused(map[string]any{"provider": res.ProviderID})
		return
	case errors.Is(err, ErrIdentityLinked):
		a.audit(r, &id.user, "identity.link", audit.OutcomeDenied, "linked_elsewhere", t, map[string]any{"provider": res.ProviderID})
		a.ssoFailed(w, r, flowLink, "linked_elsewhere")
		return
	case err != nil:
		// The link may have been written all the same.
		detail := map[string]any{"provider": res.ProviderID}
		if !held && !takeBack(detail) && linked.done() {
			detail["link_kept"] = true
		}
		broken(detail, "link identity", err)
		return
	}
	if err := a.confirmSession(r, relied{user: id.user}); err != nil {
		detail := map[string]any{"provider": res.ProviderID}
		if !held {
			if takeBack(detail) {
				// A sign-in through the new link may have come in meanwhile.
				done := r.WithContext(context.WithoutCancel(r.Context()))
				if _, serr := a.endIssuerSessions(done, id, res.Claims.Issuer); serr != nil {
					a.set.log.WarnContext(r.Context(), "webapi: end sessions of refused identity", "err", serr)
				}
			} else {
				detail["link_kept"] = true
			}
		}
		if !errors.Is(err, ErrAccountChanged) {
			broken(detail, "confirm account", err)
			return
		}
		refused(detail)
		return
	}
	if !linked.done() {
		a.auditSuccess(r, linkedEvent)
	}
	http.Redirect(w, r, dest, http.StatusSeeOther)
}
