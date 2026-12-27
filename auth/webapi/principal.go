package webapi

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/auth/rbac"
	"github.com/aurimasniekis/go-x/auth/session"
	"github.com/aurimasniekis/go-x/auth/token"
)

// Principal is who a request acts as, the same type for cookie sessions and
// API tokens. Get it with [PrincipalFrom] behind [API.Browser] or
// [API.Bearer].
type Principal struct {
	// UserID, Username and DisplayName identify the account.
	UserID      string
	Username    string
	DisplayName string
	// Roles are the user's roles in the service's RBAC domain. Empty for
	// token principals and for limited sessions.
	Roles []rbac.Role
	// Permissions are what the request may do: all the user holds for a
	// session, the token's scope capped by what the owner holds now for a
	// token. Empty for limited sessions.
	Permissions []rbac.Permission
	// SessionID is set for cookie sessions, TokenID for API tokens.
	SessionID string
	TokenID   string
	// Limited marks a session that passed the password but not yet the
	// second factor. Such a principal has no permissions.
	Limited bool
}

// Can reports whether the principal holds the permission (wildcards in the
// held permissions count).
func (p Principal) Can(perm rbac.Permission) bool {
	return rbac.Covers(p.Permissions, []rbac.Permission{perm})
}

// FromToken reports whether the principal authenticated with an API token.
func (p Principal) FromToken() bool { return p.TokenID != "" }

type ctxKey struct{}

// identity is what the middleware resolved: the principal, the user as
// loaded for this request and, for cookie requests, the session.
type identity struct {
	p    Principal
	user User
	sess session.Session
}

// PrincipalFrom returns the principal [API.Browser] or [API.Bearer] put on
// the request's context.
func PrincipalFrom(ctx context.Context) (Principal, bool) {
	id, ok := ctx.Value(ctxKey{}).(*identity)
	if !ok {
		return Principal{}, false
	}
	return id.p, true
}

func identityFrom(ctx context.Context) *identity {
	id, _ := ctx.Value(ctxKey{}).(*identity)
	return id
}

func (a *API) sessionIdentity(u User, s session.Session) *identity {
	p := Principal{
		UserID: u.ID, Username: u.Username, DisplayName: displayName(u), SessionID: s.ID, Limited: s.Limited,
	}
	if !s.Limited {
		p.Roles = a.cfg.RBAC.RolesIn(u.ID, a.cfg.Domain)
		p.Permissions = a.cfg.RBAC.Permissions(u.ID, a.cfg.Domain)
	}
	return &identity{p: p, user: u, sess: s}
}

func displayName(u User) string {
	if u.DisplayName != "" {
		return u.DisplayName
	}
	return u.Username
}

// Browser is the middleware chain for routes a browser calls with the
// session cookie: it refuses an unsafe request that is not provably
// same-origin, refuses an unsafe request with a session whose CSRF token
// (header X-CSRF-Token) is missing or wrong, authenticates the session,
// loads the user and puts a [Principal] on the context. A request without a
// valid session continues without a principal: guard routes with
// [API.RequireAuth]. A limited session carries a principal without
// permissions. A user that no longer exists has no principal.
//
// It also completes the request's audit metadata (audit.WithMeta) and, for a
// fully signed-in session, sets the actor (audit.WithActor: user ID and
// username, Via "session", Run the session ID), so events the service records
// under the request's context are attributed. [API.Handler] already includes
// it; do not stack it twice.
//
// Metadata that code earlier in the chain put on the context wins, field by
// field; the chain only fills what is empty: IP from [WithClientIP],
// UserAgent from the User-Agent header and Via "http". It never sets or
// changes RequestID and CorrelationID. The events the API records itself
// carry the same metadata. An earlier IP is used for audit only: throttling,
// sessions and token checks always take the address from [WithClientIP].
// So code that sets metadata must not copy it from values the client
// controls, such as an untrusted X-Forwarded-For.
func (a *API) Browser() func(http.Handler) http.Handler {
	mw := a.cfg.Sessions.Middleware(session.MiddlewareConfig{
		Cookie: a.cookie, Origin: a.cfg.PublicURL, LoopbackAlias: a.set.loopback,
		OnError: func(w http.ResponseWriter, r *http.Request, err error) {
			switch {
			case errors.Is(err, session.ErrCrossOrigin):
				a.audit(r, nil, "request.blocked", audit.OutcomeDenied, "cross_origin", audit.Target{}, nil)
				a.fail(w, r, apperr.New(CodeCSRFFailed, "cross-origin request refused"))
			case errors.Is(err, session.ErrCSRF):
				a.audit(r, nil, "request.blocked", audit.OutcomeDenied, "csrf", audit.Target{}, nil)
				a.fail(w, r, apperr.New(CodeCSRFFailed, "missing or invalid CSRF token: fetch /me for a new one"))
			default:
				a.fail(w, r, a.internal("session middleware", err))
			}
		},
	})
	return func(next http.Handler) http.Handler {
		h := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			if s, ok := session.FromContext(r.Context()); ok {
				u, err := a.cfg.Users.UserByID(r.Context(), s.UserID)
				switch {
				case err == nil:
					// Read the cookie before the handler can change r.Header.
					raw, _ := a.cookie.Value(r)
					r = withIdentity(r, a.sessionIdentity(u, s), a.sessionCheck(raw))
				case !errors.Is(err, ErrNotFound):
					a.fail(w, r, a.internal("load user", err))
					return
				}
			}
			next.ServeHTTP(w, r)
		}))
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { h.ServeHTTP(w, a.withMeta(r)) })
	}
}

// Bearer is the middleware chain for API routes called with an API token in
// "Authorization: Bearer": it reads no cookie and checks no origin or CSRF
// token (a browser never sends this header by itself), authenticates the
// token, loads the owner and puts a [Principal] with the token's scope capped
// by the owner's current permissions on the context. A request without the
// header continues without a principal; a bad token gets 401 with
// WWW-Authenticate. It treats audit metadata as [API.Browser] does, and sets the
// actor with Via "token" and Run the token's record ID, never the token
// itself. Do not mount it on routes that also take [API.Browser]; use
// [API.Authenticate] there.
func (a *API) Bearer() func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler { return a.bearer(next, false) }
}

// bearer is the token path. With required, a request without a token is
// refused like one with a bad token.
func (a *API) bearer(next http.Handler, required bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		r = a.withMeta(r)
		raw, present := bearerToken(r)
		if !present && !required {
			next.ServeHTTP(w, r)
			return
		}
		id, err := a.tokenIdentity(r, raw)
		if err != nil {
			if errors.Is(err, token.ErrInvalid) || apperr.CodeOf(err) == apperr.CodeUnauthenticated {
				w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
				err = apperr.New(apperr.CodeUnauthenticated, "invalid or expired token")
			}
			a.fail(w, r, err)
			return
		}
		next.ServeHTTP(w, withIdentity(r, id, a.tokenCheck(id.p.TokenID)))
	})
}

func bearerToken(r *http.Request) (string, bool) {
	h := r.Header.Get("Authorization")
	scheme, raw, ok := strings.Cut(h, " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return "", false
	}
	return strings.TrimSpace(raw), true
}

func (a *API) tokenIdentity(r *http.Request, raw string) (*identity, error) {
	if a.cfg.Tokens == nil || raw == "" {
		return nil, token.ErrInvalid
	}
	rec, err := a.cfg.Tokens.Authenticate(r.Context(), raw, a.ip(r))
	if err != nil {
		if errors.Is(err, token.ErrInvalid) {
			return nil, token.ErrInvalid
		}
		return nil, a.internal("authenticate token", err)
	}
	u, err := a.cfg.Users.UserByID(r.Context(), rec.OwnerID)
	if errors.Is(err, ErrNotFound) {
		return nil, token.ErrInvalid
	}
	if err != nil {
		return nil, a.internal("load token owner", err)
	}
	// The owner's current permissions cap the scope: a token never outlives
	// a permission its owner lost.
	perms := rbac.Cap(a.cfg.RBAC.Permissions(u.ID, a.cfg.Domain), rec.Scope.Permissions)
	return &identity{user: u, p: Principal{
		UserID: u.ID, Username: u.Username, DisplayName: displayName(u), Permissions: perms, TokenID: rec.ID,
	}}, nil
}

// RequireAuth refuses requests without a fully signed-in principal: 401
// unauthenticated without one, 401 mfa_required for a limited session.
func (a *API) RequireAuth(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := fullIdentity(r); err != nil {
			a.fail(w, r, err)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// RequirePermission is [API.RequireAuth] plus 403 forbidden unless the
// principal holds perm.
func (a *API) RequirePermission(perm rbac.Permission) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			id, err := fullIdentity(r)
			if err == nil && !id.p.Can(perm) {
				err = apperr.New(apperr.CodeForbidden, "you do not have permission for this")
			}
			if err != nil {
				a.fail(w, r, err)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// RequireRecent is the step-up guard for sensitive routes of the service: it
// answers 401 reauth_required when the session's last password sign-in is
// older than the session manager's reauthentication window, and, with
// needMFA, 401 mfa_required when its last second factor is. The SPA then
// shows a modal, calls POST /reauth and retries. API tokens never pass: 403.
func (a *API) RequireRecent(needMFA bool) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			id, err := fullIdentity(r)
			if err == nil {
				err = a.stepUp(id, needMFA)
			}
			if err != nil {
				a.fail(w, r, err)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// fullIdentity returns the identity of a request whose principal is fully
// signed in.
func fullIdentity(r *http.Request) (*identity, error) {
	id := identityFrom(r.Context())
	switch {
	case id == nil:
		return nil, apperr.New(apperr.CodeUnauthenticated, "sign in required")
	case id.p.Limited:
		return nil, apperr.New(apperr.CodeMFARequired, "second factor required")
	}
	return id, nil
}

// stepUp checks the session is recent enough.
func (a *API) stepUp(id *identity, needMFA bool) error {
	if id.p.FromToken() {
		return apperr.New(apperr.CodeForbidden, "this action needs a browser session, not an API token")
	}
	switch err := a.cfg.Sessions.RequireRecent(id.sess, needMFA); {
	case err == nil:
		return nil
	case errors.Is(err, session.ErrMFARequired):
		return apperr.New(apperr.CodeMFARequired, "a recent second factor is required: POST /reauth with a code")
	default:
		return apperr.New(apperr.CodeReauthRequired, "a recent sign-in is required: POST /reauth with your password")
	}
}
