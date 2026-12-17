package spa

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strings"
	"time"
)

// ErrInvalidOption is returned by [New] when an option has an invalid value.
var ErrInvalidOption = errors.New("spa: invalid option")

const (
	// NoncePlaceholder is replaced by the request's nonce in the policy given
	// to [WithCSP].
	NoncePlaceholder = "{nonce}"

	// StrictCSP is a same-origin policy for a bundled UI without a nonce:
	// scripts only from the origin, inline style attributes allowed (many
	// component libraries set them), no framing, no plugins, no base
	// element.
	StrictCSP = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; " +
		"img-src 'self' data:; font-src 'self'; connect-src 'self'; object-src 'none'; " +
		"base-uri 'none'; form-action 'self'; frame-ancestors 'none'"

	// NonceCSP is [StrictCSP] with scripts and style elements also allowed by
	// the request's nonce; use it with [WithNonce].
	NonceCSP = "default-src 'self'; script-src 'self' 'nonce-" + NoncePlaceholder + "'; " +
		"style-src 'self' 'nonce-" + NoncePlaceholder + "'; style-src-attr 'unsafe-inline'; " +
		"img-src 'self' data:; font-src 'self'; connect-src 'self'; object-src 'none'; " +
		"base-uri 'none'; form-action 'self'; frame-ancestors 'none'"
)

const (
	shellName      = "index.html"
	cacheImmutable = "public, max-age=31536000, immutable"
	cacheDefault   = "public, max-age=3600"
	cacheRevalid   = "no-cache"
	cacheNoStore   = "no-store"
	maxNonceLen    = 256
)

type file struct {
	data  []byte
	ctype string
	cache string
	etag  string
}

// Handler serves a single-page application from a file tree; see the package
// documentation for the rules. Build one with [New]. The zero Handler serves
// an empty tree that is not built. A Handler is immutable and safe for
// concurrent use.
type Handler struct {
	files map[string]file
	shell *shell
	etag  string // the shell's ETag, without a nonce
	cfg   config
}

// New reads every regular file of files, except dot files and the contents
// of dot directories, into memory and returns a [Handler] that serves them
// with opts applied. The tree's index.html is the shell, or the file set by [WithShell]. Files are read only
// here: later changes to files are not seen. A nil files is an empty tree.
//
// A symlink is served when it resolves to a regular file; symlinks to
// directories and dangling symlinks are skipped, and the files under a
// symlinked directory are not served. With [os.DirFS] a symlink can point
// outside the root and its target is read, so prefer the FS of an [os.Root]
// for a tree on disk.
//
// New returns [ErrInvalidOption] for an invalid option, and a wrapped
// [fs] error when the tree cannot be walked or a file cannot be read.
func New(files fs.FS, opts ...Option) (*Handler, error) {
	h := &Handler{cfg: config{immutable: []string{"assets/"}, shell: shellName}}
	for _, opt := range opts {
		opt(&h.cfg)
	}
	if h.cfg.err != nil {
		return nil, h.cfg.err
	}
	if !h.cfg.nonce && strings.Contains(h.cfg.csp, NoncePlaceholder) {
		return nil, fmt.Errorf("%w: CSP has %s but WithNonce is not set", ErrInvalidOption, NoncePlaceholder)
	}
	if under(h.cfg.shell, h.cfg.hidden) {
		return nil, fmt.Errorf("%w: shell %q is hidden", ErrInvalidOption, h.cfg.shell)
	}
	if files == nil {
		return h, nil
	}
	h.files = map[string]file{}
	err := fs.WalkDir(files, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if name != "." && strings.HasPrefix(d.Name(), ".") {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if under(name, h.cfg.hidden) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			// Serve a symlink only when its target is a regular file;
			// directories and dangling links are skipped.
			info, statErr := fs.Stat(files, name)
			if statErr != nil || !info.Mode().IsRegular() {
				return nil //nolint:nilerr // a dangling symlink is skipped, not a failure
			}
		} else if !d.Type().IsRegular() {
			return nil
		}
		data, err := fs.ReadFile(files, name)
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		if name == h.cfg.shell {
			h.shell = parseShell(data, h.cfg.nonceMeta)
			if h.cfg.etag {
				h.etag = etagOf(data)
			}
			return nil
		}
		h.files[name] = h.newFile(name, data)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("spa: read files: %w", err)
	}
	return h, nil
}

func (h *Handler) newFile(name string, data []byte) file {
	f := file{data: data, ctype: contentType(name, data), cache: cacheDefault}
	switch {
	case h.cfg.revalidate[name]:
		f.cache = cacheRevalid
	case h.isImmutable(name):
		f.cache = cacheImmutable
	}
	if h.cfg.etag {
		f.etag = etagOf(data)
	}
	return f
}

// contentType returns the Content-Type of the file name. A web app manifest
// is always application/manifest+json, whatever the system MIME table says,
// because browsers need that type to install a PWA. Other files take the type
// of their extension, or else one sniffed from the data.
func contentType(name string, data []byte) string {
	ext := path.Ext(name)
	if strings.EqualFold(ext, ".webmanifest") {
		return "application/manifest+json"
	}
	if ct := mime.TypeByExtension(ext); ct != "" {
		return ct
	}
	return http.DetectContentType(data)
}

func etagOf(data []byte) string {
	sum := sha256.Sum256(data)
	return `"` + hex.EncodeToString(sum[:16]) + `"`
}

// Built reports whether the tree has the shell (index.html by default), that is whether routes
// get the shell rather than the not-built response.
func (h *Handler) Built() bool {
	return h.shell != nil
}

// ServeHTTP serves the file, shell or error response for r; see the package
// documentation for the rules.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
	if under(name, h.cfg.apiPrefixes) {
		h.fail(w, r, http.StatusNotFound)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD")
		h.fail(w, r, http.StatusMethodNotAllowed)
		return
	}
	if hasDotSegment(name) || under(name, h.cfg.hidden) {
		h.fail(w, r, http.StatusNotFound)
		return
	}
	if f, ok := h.files[name]; ok {
		hdr := w.Header()
		hdr.Set("Content-Type", f.ctype)
		hdr.Set("Cache-Control", f.cache)
		hdr.Set("X-Content-Type-Options", "nosniff")
		if f.etag != "" {
			hdr.Set("ETag", f.etag)
		}
		http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(f.data))
		return
	}
	if name != "" && name != h.cfg.shell && (h.inImmutableDir(name) || path.Ext(name) != "") {
		h.fail(w, r, http.StatusNotFound)
		return
	}
	h.serveShell(w, r)
}

func (h *Handler) serveShell(w http.ResponseWriter, r *http.Request) {
	if h.shell == nil {
		if h.cfg.notBuilt != nil {
			h.cfg.notBuilt.ServeHTTP(w, r)
			return
		}
		h.fail(w, r, http.StatusServiceUnavailable)
		return
	}
	hdr := w.Header()
	var body []byte
	if h.cfg.nonce {
		nonce := ""
		if h.cfg.nonceFunc != nil {
			nonce = h.cfg.nonceFunc(r)
		} else {
			nonce = NewNonce()
		}
		if !validNonce(nonce) {
			h.fail(w, r, http.StatusInternalServerError)
			return
		}
		body = h.shell.render(nonce)
		hdr.Set("Cache-Control", cacheNoStore)
		if h.cfg.csp != "" {
			hdr.Set("Content-Security-Policy", strings.ReplaceAll(h.cfg.csp, NoncePlaceholder, nonce))
		}
	} else {
		body = h.shell.doc
		hdr.Set("Cache-Control", cacheRevalid)
		if h.etag != "" {
			hdr.Set("ETag", h.etag)
		}
		if h.cfg.csp != "" {
			hdr.Set("Content-Security-Policy", h.cfg.csp)
		}
	}
	hdr.Set("Content-Type", "text/html; charset=utf-8")
	hdr.Set("X-Content-Type-Options", "nosniff")
	http.ServeContent(w, r, h.cfg.shell, time.Time{}, bytes.NewReader(body))
}

func (h *Handler) fail(w http.ResponseWriter, r *http.Request, status int) {
	if h.cfg.onError != nil {
		h.cfg.onError(w, r, status)
		return
	}
	msg := http.StatusText(status)
	if status == http.StatusServiceUnavailable {
		msg = "web UI is not built"
	}
	http.Error(w, msg, status)
}

// isImmutable reports whether the file name is inside an immutable prefix.
// A plain file whose name only matches a prefix's directory name, such as a
// file called "assets", is not immutable.
func (h *Handler) isImmutable(name string) bool {
	for _, p := range h.cfg.immutable {
		if strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

// inImmutableDir reports whether name is an immutable prefix's directory, such
// as "assets", or is inside one. A request for such a path that names no file
// is a 404 rather than the shell.
func (h *Handler) inImmutableDir(name string) bool {
	for _, p := range h.cfg.immutable {
		if name == p[:len(p)-1] || strings.HasPrefix(name, p) {
			return true
		}
	}
	return false
}

// under reports whether name is one of prefixes or inside one.
func under(name string, prefixes []string) bool {
	for _, p := range prefixes {
		if name == p || strings.HasPrefix(name, p) && name[len(p)] == '/' {
			return true
		}
	}
	return false
}

// hasDotSegment reports whether a segment of the clean path name starts with a
// dot.
func hasDotSegment(name string) bool {
	return strings.HasPrefix(name, ".") || strings.Contains(name, "/.")
}

// NewNonce returns a fresh random nonce for a Content-Security-Policy: 128
// bits from crypto/rand, as 26 base32 characters, which are valid in a CSP
// nonce source and in an HTML attribute without escaping.
func NewNonce() string {
	return rand.Text()
}

// validNonce reports whether s is a non-empty base64 or base64url value, so it
// needs no escaping in the CSP header or in an HTML attribute.
func validNonce(s string) bool {
	if s == "" || len(s) > maxNonceLen {
		return false
	}
	// Base64 padding is allowed only at the end.
	s = strings.TrimSuffix(strings.TrimSuffix(s, "="), "=")
	if s == "" {
		return false
	}
	for i := range len(s) {
		if !isNonceByte(s[i]) {
			return false
		}
	}
	return true
}

func isNonceByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' ||
		c == '+' || c == '/' || c == '-' || c == '_'
}

// Sub returns the subtree of fsys at dir, typically the build output inside
// an embedded tree:
//
//	//go:embed all:dist
//	var dist embed.FS
//
//	ui := spa.Sub(dist, "dist")
//
// Sub panics when dir is not a valid path (see [fs.ValidPath]), a programmer
// error in a constant. A missing dir gives an empty tree, which [New] serves
// as not built.
func Sub(fsys fs.FS, dir string) fs.FS {
	sub, err := fs.Sub(fsys, dir)
	if err != nil {
		panic(fmt.Sprintf("spa: Sub(%q): %v", dir, err))
	}
	return sub
}
