package session

import (
	"errors"
	"net/http"
)

// DefaultCSRFHeader is the request header the middleware reads the CSRF
// token from unless [MiddlewareConfig.CSRFHeader] says otherwise.
const DefaultCSRFHeader = "X-CSRF-Token"

// MiddlewareConfig configures [Manager.Middleware].
type MiddlewareConfig struct {
	// Cookie is the session cookie.
	Cookie Cookie
	// Origin is the application's public origin, such as
	// "https://app.example.com". Required: unsafe requests must come
	// from it (see [SameOrigin]).
	Origin string
	// LoopbackAlias accepts loopback aliases of Origin (see
	// [SameOrigin]). For local development only.
	LoopbackAlias bool
	// CSRFHeader is the request header that carries the CSRF token.
	// Default: [DefaultCSRFHeader].
	CSRFHeader string
	// CSRFFormField is the name of an HTML form field that carries the
	// CSRF token when the CSRFHeader is absent from the request. Only
	// application/x-www-form-urlencoded bodies are read (the middleware
	// calls [http.Request.ParseForm], so handlers can still read the
	// form); multipart forms must use the header. Default: none, only
	// the header counts.
	CSRFFormField string
	// OnError answers a request the middleware refuses or cannot check.
	// err wraps [ErrCrossOrigin] or [ErrCSRF] for refused requests, and
	// is a store error otherwise. Default: 403 Forbidden for refusals and
	// 500 Internal Server Error otherwise, with the status text as body.
	OnError func(w http.ResponseWriter, r *http.Request, err error)
}

// Middleware returns HTTP middleware that loads the request's session
// and guards unsafe requests. For every request it:
//
//  1. refuses an unsafe request (any method but GET, HEAD, OPTIONS and
//     TRACE) that is not provably same-origin ([SameOrigin]) with
//     [ErrCrossOrigin], whether or not it has a session, which also
//     stops cross-site sign-in forms;
//  2. without a session cookie, calls the next handler with no session;
//  3. with a cookie whose session is refused, clears the cookie and
//     calls the next handler with no session;
//  4. with a valid session, refuses an unsafe request whose CSRF header
//     (or, without the header, form field) does not hold
//     [Manager.CSRFToken] with [ErrCSRF];
//  5. otherwise calls the next handler with the session in the request
//     context ([FromContext]), its use recorded ([Manager.Authenticate]).
//
// Safe methods must not change state; the middleware does not guard
// them. The middleware authenticates but does not authorize: handlers
// decide whether a request needs a session, and must not let a limited
// session ([Session.Limited]) past the second-factor pages.
//
// Mount it on the routes browsers use. Clients that authenticate with
// bearer tokens send no Origin header, so route them around it.
//
// It panics if cfg.Origin is not an http or https origin: a
// configuration error that would otherwise refuse every unsafe request.
func (m *Manager) Middleware(cfg MiddlewareConfig) func(http.Handler) http.Handler {
	if _, ok := parseOrigin(cfg.Origin, true); !ok {
		panic("session: MiddlewareConfig.Origin is not an http or https origin")
	}
	if cfg.CSRFHeader == "" {
		cfg.CSRFHeader = DefaultCSRFHeader
	}
	if cfg.OnError == nil {
		cfg.OnError = defaultOnError
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			unsafe := !safeMethod(r.Method)
			if unsafe && !SameOrigin(r, cfg.Origin, cfg.LoopbackAlias) {
				cfg.OnError(w, r, ErrCrossOrigin)
				return
			}
			token, ok := cfg.Cookie.Value(r)
			if !ok {
				next.ServeHTTP(w, r)
				return
			}
			s, err := m.authenticate(r.Context(), token, func(s Session) error {
				if unsafe && !m.VerifyCSRF(s, csrfValue(r, &cfg)) {
					return ErrCSRF
				}
				return nil
			})
			switch {
			case errors.Is(err, ErrCSRF):
				cfg.OnError(w, r, ErrCSRF)
				return
			case errors.Is(err, ErrUnauthorized):
				http.SetCookie(w, cfg.Cookie.Clear())
				next.ServeHTTP(w, r)
				return
			case err != nil:
				cfg.OnError(w, r, err)
				return
			}
			next.ServeHTTP(w, r.WithContext(NewContext(r.Context(), s)))
		})
	}
}

// csrfValue returns the CSRF token the request carries: the header, or
// else the form field when one is configured.
func csrfValue(r *http.Request, cfg *MiddlewareConfig) string {
	if v := r.Header.Get(cfg.CSRFHeader); v != "" || cfg.CSRFFormField == "" {
		return v
	}
	if r.ParseForm() != nil {
		return ""
	}
	return r.PostForm.Get(cfg.CSRFFormField)
}

// safeMethod reports whether method is one that must not change state.
func safeMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodTrace:
		return true
	}
	return false
}

// defaultOnError writes 403 for refusals and 500 for other errors.
func defaultOnError(w http.ResponseWriter, _ *http.Request, err error) {
	code := http.StatusInternalServerError
	if errors.Is(err, ErrCrossOrigin) || errors.Is(err, ErrCSRF) {
		code = http.StatusForbidden
	}
	http.Error(w, http.StatusText(code), code)
}
