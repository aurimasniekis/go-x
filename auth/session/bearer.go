package session

import (
	"errors"
	"net/http"
	"strings"
)

// BearerConfig configures [Manager.BearerMiddleware].
type BearerConfig struct {
	// Prefix is a fixed text every token the application hands out
	// starts with, such as "acme_s_", which lets secret scanners
	// recognize leaked tokens. The middleware requires and strips it
	// before looking the session up; the application adds it to the
	// token [Manager.Create] returns. Default: none.
	Prefix string
	// OnError answers a request whose bearer token is refused or cannot
	// be checked. err is [ErrUnauthorized] for a refused token and a
	// store or check error otherwise. Default: 401 Unauthorized with a
	// "WWW-Authenticate: Bearer error=\"invalid_token\"" header for a refused token, and 500
	// Internal Server Error otherwise.
	OnError func(w http.ResponseWriter, r *http.Request, err error)
}

// BearerMiddleware returns HTTP middleware for clients that send the
// session token in an "Authorization: Bearer" header instead of a
// cookie (native apps, embedded web views, API clients). For every
// request it:
//
//  1. without a bearer Authorization header, calls the next handler with
//     no session;
//  2. with one, authenticates the token ([Manager.Authenticate], so
//     [WithCheck] applies and the use is recorded); a refused token goes
//     to [BearerConfig.OnError] and the next handler is not called;
//  3. otherwise calls the next handler with the session in the request
//     context ([FromContext]).
//
// Browsers do not attach an Authorization header on their own, so
// there is no ambient authority to forge and the middleware does no
// Origin or CSRF checks; do not mount it on routes that also accept the
// session cookie. The middleware authenticates but does not authorize:
// handlers decide whether a request needs a session.
//
// Revoke such sessions per user ([Manager.RevokeUser]) or per
// caller-defined scope ([Session.Scope], [Manager.RevokeScope]).
func (m *Manager) BearerMiddleware(cfg BearerConfig) func(http.Handler) http.Handler {
	if cfg.OnError == nil {
		cfg.OnError = defaultBearerError
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			token, ok := bearerToken(r)
			if !ok {
				next.ServeHTTP(w, r)
				return
			}
			token, ok = strings.CutPrefix(token, cfg.Prefix)
			if !ok {
				cfg.OnError(w, r, ErrUnauthorized)
				return
			}
			s, err := m.Authenticate(r.Context(), token)
			if err != nil {
				cfg.OnError(w, r, err)
				return
			}
			next.ServeHTTP(w, r.WithContext(NewContext(r.Context(), s)))
		})
	}
}

// bearerToken returns the credentials of r's "Authorization: Bearer"
// header, and whether there is one. The scheme is case-insensitive
// (RFC 9110, section 11.1) and any number of spaces may follow it
// (RFC 7235, section 2.1). The prefix and token are compared only by
// the digest lookup that follows, so nothing here depends on secrets.
func bearerToken(r *http.Request) (string, bool) {
	scheme, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	if !strings.EqualFold(scheme, "Bearer") {
		return "", false
	}
	// "Bearer" alone, or with only spaces, is a bearer credential
	// without a token: refused, not anonymous (RFC 6750, section 3.1).
	return strings.TrimSpace(token), true
}

// defaultBearerError writes 401 for a refused token and 500 otherwise.
func defaultBearerError(w http.ResponseWriter, _ *http.Request, err error) {
	if errors.Is(err, ErrUnauthorized) {
		w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
		http.Error(w, http.StatusText(http.StatusUnauthorized), http.StatusUnauthorized)
		return
	}
	http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
}
