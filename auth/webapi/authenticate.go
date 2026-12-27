package webapi

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/aurimasniekis/go-x/audit"
)

// Authenticate is one middleware chain for routes that both the app's pages
// and API clients call. A request with an Authorization header that uses the
// Bearer scheme takes the token path of [API.Bearer] only: a bad or empty
// token is 401 with WWW-Authenticate, and the cookie is never read. That
// holds for any of several Authorization headers, though the token is read
// from the first one only, so a Bearer value in a later one is 401. Every other
// request takes the [API.Browser] chain, with its origin and CSRF checks.
// Guard the routes with [API.RequireAuth] and friends, which work after
// either path; [Principal.FromToken] tells them apart. Do not stack it with
// [API.Browser] or [API.Bearer], and do not wrap [API.Handler] in it.
func (a *API) Authenticate() func(http.Handler) http.Handler {
	browser := a.Browser()
	return func(next http.Handler) http.Handler {
		cookie, bearer := browser(next), a.bearer(next, true)
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if usesBearer(r) {
				bearer.ServeHTTP(w, r)
				return
			}
			cookie.ServeHTTP(w, r)
		})
	}
}

// usesBearer reports whether any Authorization header names the Bearer
// scheme, with or without a token.
func usesBearer(r *http.Request) bool {
	return slices.ContainsFunc(r.Header.Values("Authorization"), func(v string) bool {
		if i := strings.IndexAny(v, " \t"); i >= 0 {
			v = v[:i]
		}
		return strings.EqualFold(v, "Bearer")
	})
}

// withMeta puts the request's audit metadata on its context.
func (a *API) withMeta(r *http.Request) *http.Request {
	return r.WithContext(a.metaContext(r.Context(), r))
}

// metaContext adds what the API knows about r to the audit metadata on ctx.
// audit.WithMeta lets the new fields replace those already there, so only the
// missing ones are passed: what code earlier in the chain set always wins.
// Context values come from the application, never from the request itself.
func (a *API) metaContext(ctx context.Context, r *http.Request) context.Context {
	have := audit.MetaFrom(ctx)
	var add audit.Meta
	if !have.IP.IsValid() {
		add.IP = a.ip(r)
	}
	if have.UserAgent == "" {
		add.UserAgent = r.UserAgent()
	}
	if have.Via == "" {
		add.Via = "http"
	}
	return audit.WithMeta(ctx, add)
}

// withIdentity puts id and the check of its credential on the request's
// context and, unless it is a session still waiting for its second factor, the
// caller as the audit actor.
func withIdentity(r *http.Request, id *identity, check CallerCheck) *http.Request {
	ctx := context.WithValue(r.Context(), ctxKey{}, id)
	ctx = ContextWithCallerCheck(ctx, check)
	if !id.p.Limited {
		actor := audit.Actor{Kind: audit.KindUser, ID: id.p.UserID, Name: id.p.Username, Via: "session", Run: id.p.SessionID}
		if id.p.FromToken() {
			actor.Via, actor.Run = "token", id.p.TokenID
		}
		ctx = audit.WithActor(ctx, actor)
	}
	return r.WithContext(ctx)
}
