package spa

import (
	"fmt"
	"io/fs"
	"net/http"
	"strings"
)

// Option configures a [Handler] built by [New].
type Option func(*config)

// ErrorFunc writes an error response with the given status: 404 (no such file
// or route, a dot file, an API path), 405 (a method other than GET or HEAD;
// the Allow header is already set), 500 (the nonce function returned an
// invalid nonce) or 503 (the UI is not built and no [WithNotBuilt] handler is
// set).
type ErrorFunc func(w http.ResponseWriter, r *http.Request, status int)

type config struct {
	apiPrefixes []string
	immutable   []string
	revalidate  map[string]bool
	etag        bool
	csp         string
	nonce       bool
	nonceFunc   func(*http.Request) string
	nonceMeta   string
	notBuilt    http.Handler
	onError     ErrorFunc
	shell       string
	hidden      []string
	err         error
}

func (c *config) fail(format string, args ...any) {
	if c.err == nil {
		c.err = fmt.Errorf("%w: %s", ErrInvalidOption, fmt.Sprintf(format, args...))
	}
}

// cleanPrefix turns "/api/", "api" or "/api" into "api"; ok is false for an
// empty or invalid prefix.
func cleanPrefix(p string) (string, bool) {
	p = strings.Trim(p, "/")
	return p, p != "" && fs.ValidPath(p)
}

// WithShell sets the file that is the shell, served for client-side routes,
// instead of the default "index.html". name is a slash-separated path in the
// tree, such as "tg.html"; leading slashes are ignored. A file called
// index.html is then an ordinary file. New returns [ErrInvalidOption] for an
// empty or invalid name.
func WithShell(name string) Option {
	return func(c *config) {
		clean, ok := cleanPrefix(name)
		if !ok {
			c.fail("invalid shell %q", name)
			return
		}
		c.shell = clean
	}
}

// WithHidden hides files or directories: a request for a name or anything
// under it is a 404, with any extension or none, and the file is never served
// or used as the shell. Use it for a shell that another handler serves, such
// as a second entry page. Each name is a path in the tree such as "tg.html";
// leading and trailing slashes are ignored. Calls add up. The default hides
// nothing besides dot files. New returns [ErrInvalidOption] for an empty or
// invalid name, or when the shell itself is hidden.
func WithHidden(names ...string) Option {
	return func(c *config) {
		for _, n := range names {
			clean, ok := cleanPrefix(n)
			if !ok {
				c.fail("invalid hidden name %q", n)
				return
			}
			c.hidden = append(c.hidden, clean)
		}
	}
}

// WithAPIPrefix reserves path prefixes for an API: a request for a prefix or
// anything under it, with any method, is a 404 and never the shell. Each
// prefix is a path such as "/api"; leading and trailing slashes are ignored
// and only whole segments match ("/api" does not reserve "/apiary"). Calls
// add up. The default reserves nothing. New returns [ErrInvalidOption] for an
// empty or invalid prefix.
func WithAPIPrefix(prefixes ...string) Option {
	return func(c *config) {
		for _, p := range prefixes {
			clean, ok := cleanPrefix(p)
			if !ok {
				c.fail("invalid API prefix %q", p)
				return
			}
			c.apiPrefixes = append(c.apiPrefixes, clean)
		}
	}
}

// WithImmutablePrefix replaces the directories whose files are cached for a
// year as immutable ("public, max-age=31536000, immutable"). Use it for the
// bundler's content-hashed output only. A request under one of them that
// names no file is a 404, even without an extension. The default is
// "assets/"; WithImmutablePrefix() with no arguments makes no file immutable.
// New returns [ErrInvalidOption] for an empty or invalid prefix.
func WithImmutablePrefix(prefixes ...string) Option {
	return func(c *config) {
		c.immutable = c.immutable[:0]
		for _, p := range prefixes {
			clean, ok := cleanPrefix(p)
			if !ok {
				c.fail("invalid immutable prefix %q", p)
				return
			}
			c.immutable = append(c.immutable, clean+"/")
		}
	}
}

// WithRevalidate names files that keep their name across builds and must be
// revalidated on every use ("no-cache"), such as a service worker
// ("sw.js"), so that updates are found, or a web app manifest
// ("manifest.webmanifest"). Names are paths in the tree, with or without a
// leading slash. This rule wins over the immutable prefixes. Calls add up; the
// default names nothing (the shell is always revalidated). New returns
// [ErrInvalidOption] for an invalid name.
func WithRevalidate(names ...string) Option {
	return func(c *config) {
		for _, n := range names {
			clean := strings.TrimPrefix(n, "/")
			if clean == "" || !fs.ValidPath(clean) {
				c.fail("invalid revalidate name %q", n)
				return
			}
			if c.revalidate == nil {
				c.revalidate = map[string]bool{}
			}
			c.revalidate[clean] = true
		}
	}
}

// WithETag adds a strong ETag (the first 128 bits of the SHA-256 of the
// content, in hex) to every file and to the shell when it has no nonce, and
// answers a matching If-None-Match with 304 Not Modified. The default sends
// no ETag.
func WithETag() Option {
	return func(c *config) { c.etag = true }
}

// WithCSP sends policy as the Content-Security-Policy header of the shell.
// Every [NoncePlaceholder] in it is replaced by the request's nonce, which
// needs [WithNonce]. The default sends no policy; [StrictCSP] and
// [NonceCSP] are ready-made ones. New returns [ErrInvalidOption] for a
// policy with control characters, or one with the placeholder but without
// WithNonce.
func WithCSP(policy string) Option {
	return func(c *config) {
		if strings.ContainsFunc(policy, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
			c.fail("CSP contains control characters")
			return
		}
		c.csp = policy
	}
}

// WithNonce injects a CSP nonce into the shell on every request: a
// nonce="…" attribute on every script, style and link tag, and, when metaName
// is not empty, a <meta name="metaName" content="…"> as the first element of
// the head (or before the first such tag when there is no head tag), for UI
// libraries that read it to create style elements. The shell is then sent
// with "no-store" and without an ETag, because its body differs on each
// request.
//
// fn returns the request's nonce, typically one that middleware generated
// with [NewNonce] and also put into its own CSP header. A nil fn makes the
// handler generate a fresh nonce for each request; use [WithCSP] with
// [NoncePlaceholder] to send it. A nonce must be 1 to 256 base64 or base64url
// characters; any other value, an empty one included, fails the request with
// 500 instead of serving a shell the policy would block. New returns
// [ErrInvalidOption] when metaName contains characters other than letters,
// digits, "-", "_", "." and ":".
func WithNonce(fn func(*http.Request) string, metaName string) Option {
	return func(c *config) {
		for _, r := range metaName {
			if !isNameChar(r) {
				c.fail("invalid nonce meta name %q", metaName)
				return
			}
		}
		c.nonce = true
		c.nonceFunc = fn
		c.nonceMeta = metaName
	}
}

func isNameChar(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' ||
		r == '-' || r == '_' || r == '.' || r == ':'
}

// WithNotBuilt sets the handler for routes when the tree has no index.html,
// for example a page that tells the developer to build the frontend. Files
// that do exist are still served. The default, or a nil h, answers with the
// error function and status 503.
func WithNotBuilt(h http.Handler) Option {
	return func(c *config) { c.notBuilt = h }
}

// WithErrorHandler sets the function that writes error responses, for example
// to use the application's JSON error envelope. The default, or a nil fn,
// writes a short plain-text message with [http.Error].
func WithErrorHandler(fn ErrorFunc) Option {
	return func(c *config) { c.onError = fn }
}
