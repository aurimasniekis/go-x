package session

import (
	"net/http"
	"time"
)

// HostPrefix is the cookie name prefix browsers only accept on cookies
// set over HTTPS with Path=/ and no Domain, which keeps sibling
// subdomains and plain-HTTP responses from setting or overwriting them.
const HostPrefix = "__Host-"

// Cookie describes the session cookie. The zero value is a cookie named
// "session" for plain HTTP; set Secure in production. Cookies are always
// HttpOnly with Path=/ and no Domain.
type Cookie struct {
	// Name is the cookie name without prefix, such as "acme_session".
	// Default: "session".
	Name string
	// Secure marks the cookie Secure and adds [HostPrefix] to its name.
	// Set it whenever the application is served over HTTPS; leave it off
	// only for local development over plain HTTP.
	Secure bool
	// MaxAge, when positive, makes the cookie persist for that long
	// (rounded down to seconds). Zero, the default, gives a browser
	// session cookie, dropped when the browser closes; the server-side
	// lifetimes apply either way.
	MaxAge time.Duration
	// SameSite is the cookie's SameSite mode. Default:
	// [http.SameSiteLaxMode], which sends the cookie on top-level
	// navigations from other sites but not on their form posts or
	// fetches.
	SameSite http.SameSite
}

// FullName returns the name the cookie is set under: Name (or
// "session") with [HostPrefix] when Secure.
func (c Cookie) FullName() string {
	name := c.Name
	if name == "" {
		name = "session"
	}
	if c.Secure {
		return HostPrefix + name
	}
	return name
}

// New returns the cookie that carries token. Set it with
// [http.SetCookie] after [Manager.Create] or [Manager.Rotate].
func (c Cookie) New(token string) *http.Cookie {
	hc := c.base() //nolint:gosec // Secure is off only by the caller's choice, for plain-HTTP development; HttpOnly and SameSite are always set
	hc.Value = token
	if c.MaxAge > 0 {
		hc.MaxAge = max(int(c.MaxAge/time.Second), 1)
	}
	return hc
}

// Clear returns a cookie that makes the browser delete the session
// cookie. Set it when signing out and when the cookie's session is
// refused, but not when the session was rotated: a late response would
// delete the new cookie (see [Manager.Middleware]).
func (c Cookie) Clear() *http.Cookie {
	hc := c.base() //nolint:gosec // as in New
	hc.MaxAge = -1
	return hc
}

// Value returns the session token in r's cookie, and whether there is a
// non-empty one. It does not check the token.
func (c Cookie) Value(r *http.Request) (string, bool) {
	hc, err := r.Cookie(c.FullName())
	if err != nil || hc.Value == "" {
		return "", false
	}
	return hc.Value, true
}

// base returns the attributes shared by New and Clear.
func (c Cookie) base() *http.Cookie {
	ss := c.SameSite
	if ss == 0 {
		ss = http.SameSiteLaxMode
	}
	return &http.Cookie{ //nolint:gosec // Secure follows Cookie.Secure, see New
		Name:     c.FullName(),
		Path:     "/",
		Secure:   c.Secure,
		HttpOnly: true,
		SameSite: ss,
	}
}
