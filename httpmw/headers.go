package httpmw

import (
	"context"
	"crypto/rand"
	"net/http"
	"strings"
)

// HSTSValue is the Strict-Transport-Security value [SecurityHeaders] sends
// when HSTS is on: two years, subdomains included.
const HSTSValue = "max-age=63072000; includeSubDomains"

// PermissionsPolicyValue is the Permissions-Policy value [SecurityHeaders]
// sends: no camera, microphone, geolocation, payment or USB access.
const PermissionsPolicyValue = "camera=(), microphone=(), geolocation=(), payment=(), usb=()"

// SecurityConfig configures [SecurityHeaders]. The zero value sends the
// default headers with [DefaultCSP] and no HSTS.
type SecurityConfig struct {
	// HSTS sends Strict-Transport-Security: [HSTSValue]. Turn it on only
	// when the site is served over HTTPS and every subdomain is too.
	// Default: off.
	HSTS bool

	// CSP returns the Content-Security-Policy for a request, given the
	// request's nonce; "" sends no CSP header. Use it to add sources a page
	// needs (a CDN for images, say) or a different policy per path.
	// Default: [DefaultCSP].
	CSP func(r *http.Request, nonce string) string
}

type nonceKey struct{}

// SecurityHeaders returns middleware that makes a fresh CSP nonce for every
// request, stores it in the request context (see [Nonce]) and sets these
// response headers before calling the next handler:
//
//	Content-Security-Policy:      cfg.CSP(r, nonce), default DefaultCSP(nonce)
//	X-Content-Type-Options:       nosniff
//	X-Frame-Options:              DENY
//	Referrer-Policy:              no-referrer
//	Cross-Origin-Opener-Policy:   same-origin
//	Cross-Origin-Resource-Policy: same-origin
//	Permissions-Policy:           PermissionsPolicyValue
//	Strict-Transport-Security:    HSTSValue, only with cfg.HSTS
//
// A handler can change or delete any of them before it writes the response,
// for example to allow framing on one page.
//
// The nonce is 26 random characters from A-Z and 2-7 (128 bits from
// crypto/rand). The returned middleware is safe for concurrent use if cfg.CSP
// is.
func SecurityHeaders(cfg SecurityConfig) func(http.Handler) http.Handler {
	csp := cfg.CSP
	if csp == nil {
		csp = func(_ *http.Request, nonce string) string { return DefaultCSP(nonce) }
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			nonce := rand.Text()
			h := w.Header()
			if v := csp(r, nonce); v != "" {
				h.Set("Content-Security-Policy", v)
			}
			h.Set("X-Content-Type-Options", "nosniff")
			h.Set("X-Frame-Options", "DENY")
			h.Set("Referrer-Policy", "no-referrer")
			h.Set("Cross-Origin-Opener-Policy", "same-origin")
			h.Set("Cross-Origin-Resource-Policy", "same-origin")
			h.Set("Permissions-Policy", PermissionsPolicyValue)
			if cfg.HSTS {
				h.Set("Strict-Transport-Security", HSTSValue)
			}
			next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), nonceKey{}, nonce)))
		})
	}
}

// DefaultCSP returns a strict Content-Security-Policy for a same-origin web
// application: everything from the page's own origin only, scripts and
// style elements also when they carry the nonce, images also from data:
// URLs, no plugins, no framing by other sites, no <base> and forms posting
// only to the own origin.
func DefaultCSP(nonce string) string {
	n := " 'nonce-" + nonce + "'"
	return "default-src 'self'; script-src 'self'" + n + "; style-src 'self'" + n +
		"; img-src 'self' data:; font-src 'self'; connect-src 'self'; object-src 'none'" +
		"; base-uri 'none'; form-action 'self'; frame-ancestors 'none'"
}

// Nonce returns the CSP nonce [SecurityHeaders] made for the request, or ""
// outside it. Put it in the nonce attribute of inline <script> and <style>
// elements: <script nonce="{{.Nonce}}">.
func Nonce(ctx context.Context) string {
	n, _ := ctx.Value(nonceKey{}).(string)
	return n
}

// NoStore returns middleware that sets Cache-Control: no-store on responses
// to requests whose URL path starts with one of prefixes, or on every
// response when no prefix is given. Use it for API, login and account pages
// that must never be kept by browsers or shared caches. Prefixes are plain
// string prefixes: "/api/" matches "/api/users" but not "/api".
//
// The header is set before the next handler runs, which may change it. The
// returned middleware is safe for concurrent use.
func NoStore(prefixes ...string) func(http.Handler) http.Handler {
	prefixes = append([]string(nil), prefixes...)
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if hasPrefix(r.URL.Path, prefixes) {
				w.Header().Set("Cache-Control", "no-store")
			}
			next.ServeHTTP(w, r)
		})
	}
}

func hasPrefix(path string, prefixes []string) bool {
	if len(prefixes) == 0 {
		return true
	}
	for _, p := range prefixes {
		if strings.HasPrefix(path, p) {
			return true
		}
	}
	return false
}
