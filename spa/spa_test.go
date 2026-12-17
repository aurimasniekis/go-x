package spa_test

import (
	"errors"
	"io/fs"
	"mime"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/aurimasniekis/go-x/spa"
)

const shellHTML = "<!doctype html><html><head><title>App</title>" +
	"<script type=\"module\" src=\"/assets/app-1a2b.js\"></script>" +
	"<link rel=\"stylesheet\" href=\"/assets/app-1a2b.css\"></head><body><div id=\"root\"></div></body></html>"

func testTree() fstest.MapFS {
	return fstest.MapFS{
		"index.html":               {Data: []byte(shellHTML)},
		"favicon.svg":              {Data: []byte("<svg xmlns=\"http://www.w3.org/2000/svg\"/>")},
		"robots.txt":               {Data: []byte("User-agent: *\n")},
		"sw.js":                    {Data: []byte("self.addEventListener('fetch', () => {})")},
		"manifest.webmanifest":     {Data: []byte("{\"name\":\"App\"}")},
		"assets/app-1a2b.js":       {Data: []byte("console.log('app')")},
		"assets/app-1a2b.css":      {Data: []byte("body{margin:0}")},
		"assets/sw.js":             {Data: []byte("// not the root worker")},
		"docs/guide/index.html":    {Data: []byte("<p>static page</p>")},
		"noext":                    {Data: []byte("plain bytes")},
		".env":                     {Data: []byte("TOKEN=not-real")},
		".gitkeep":                 {},
		".well-known/security.txt": {Data: []byte("Contact: mailto:security@example.com")},
		"assets/.cache/x.js":       {Data: []byte("hidden")},
	}
}

func newHandler(tb testing.TB, files fstest.MapFS, opts ...spa.Option) *spa.Handler {
	tb.Helper()
	h, err := spa.New(files, opts...)
	if err != nil {
		tb.Fatalf("New: %v", err)
	}
	return h
}

func do(tb testing.TB, h http.Handler, method, target string, hdr ...string) *httptest.ResponseRecorder {
	tb.Helper()
	req := httptest.NewRequestWithContext(tb.Context(), method, target, nil)
	for i := 0; i+1 < len(hdr); i += 2 {
		req.Header.Set(hdr[i], hdr[i+1])
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestRouting(t *testing.T) {
	t.Parallel()
	h := newHandler(t, testTree(), spa.WithAPIPrefix("/api"))
	tests := []struct {
		name   string
		method string
		target string
		status int
		body   string // substring; "" checks nothing
		shell  bool
	}{
		{"root", "GET", "/", 200, "<title>App</title>", true},
		{"index.html", "GET", "/index.html", 200, "<title>App</title>", true},
		{"deep link", "GET", "/projects/42/settings", 200, "<title>App</title>", true},
		{"trailing slash", "GET", "/a/b/", 200, "<title>App</title>", true},
		{"query", "GET", "/search?q=x.js", 200, "<title>App</title>", true},
		{"directory", "GET", "/docs/guide", 200, "<title>App</title>", true},
		{"encoded dot dot", "GET", "/%2e%2e/etc/passwd", 200, "<title>App</title>", true},
		{"dot dot to route", "GET", "/x/../settings", 200, "<title>App</title>", true},
		{"asset", "GET", "/assets/app-1a2b.js", 200, "console.log('app')", false},
		{"nested index", "GET", "/docs/guide/index.html", 200, "static page", false},
		{"top-level file", "GET", "/favicon.svg", 200, "<svg", false},
		{"file without extension", "GET", "/noext", 200, "plain bytes", false},
		{"double slash", "GET", "//assets//app-1a2b.js", 200, "console.log('app')", false},
		{"missing asset", "GET", "/assets/missing.js", 404, "", false},
		{"missing asset without extension", "GET", "/assets/chunk", 404, "", false},
		{"immutable dir", "GET", "/assets/", 404, "", false},
		{"missing file with extension", "GET", "/users/report.pdf", 404, "", false},
		{"dot file", "GET", "/.env", 404, "", false},
		{"empty dot file", "GET", "/.gitkeep", 404, "", false},
		{"dot directory", "GET", "/.well-known/security.txt", 404, "", false},
		{"dot directory route", "GET", "/.well-known", 404, "", false},
		{"nested dot directory", "GET", "/assets/.cache/x.js", 404, "", false},
		{"api root", "GET", "/api", 404, "", false},
		{"api path", "GET", "/api/v1/users", 404, "", false},
		{"api with dot dot", "GET", "/api/../api/x", 404, "", false},
		{"api double slash", "GET", "//api/x", 404, "", false},
		{"api write", "DELETE", "/api/x", 404, "", false},
		{"not api", "GET", "/apiary", 200, "<title>App</title>", true},
		{"post", "POST", "/", 405, "", false},
		{"put asset", "PUT", "/assets/app-1a2b.js", 405, "", false},
		{"options", "OPTIONS", "/", 405, "", false},
		{"head", "HEAD", "/", 200, "", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			rec := do(t, h, tt.method, tt.target)
			if rec.Code != tt.status {
				t.Fatalf("status = %d, want %d; body %q", rec.Code, tt.status, rec.Body.String())
			}
			if tt.body != "" && !strings.Contains(rec.Body.String(), tt.body) {
				t.Errorf("body = %q, want it to contain %q", rec.Body.String(), tt.body)
			}
			if got := strings.Contains(rec.Body.String(), "<title>App</title>"); got != (tt.shell && tt.method != "HEAD") {
				t.Errorf("shell served = %v, want %v", got, tt.shell)
			}
			if strings.Contains(rec.Body.String(), "not-real") || strings.Contains(rec.Body.String(), "hidden") {
				t.Errorf("leaked a dot file: %q", rec.Body.String())
			}
			if rec.Code == 405 && rec.Header().Get("Allow") != "GET, HEAD" {
				t.Errorf("Allow = %q", rec.Header().Get("Allow"))
			}
			if tt.method == "HEAD" && rec.Body.Len() != 0 {
				t.Errorf("HEAD body = %q", rec.Body.String())
			}
		})
	}
}

// TestWebManifestType checks that a manifest is served as application/manifest+json
// even when the system MIME table maps the extension to something else. It is
// not parallel: it changes the process-wide MIME table and restores it.
func TestWebManifestType(t *testing.T) { //nolint:paralleltest // changes the process-wide MIME table and restores it
	const want = "application/manifest+json"
	if err := mime.AddExtensionType(".webmanifest", "text/plain"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := mime.AddExtensionType(".webmanifest", want); err != nil {
			t.Error(err)
		}
	})
	h := newHandler(t, testTree())
	rec := do(t, h, "GET", "/manifest.webmanifest")
	if rec.Code != 200 {
		t.Fatalf("status = %d", rec.Code)
	}
	if got := rec.Header().Get("Content-Type"); got != want {
		t.Errorf("Content-Type = %q, want %q", got, want)
	}
}

func TestHeaders(t *testing.T) {
	t.Parallel()
	h := newHandler(t, testTree(), spa.WithRevalidate("/sw.js", "manifest.webmanifest"))
	tests := []struct {
		target string
		cache  string
		ctype  string
	}{
		{"/", "no-cache", "text/html; charset=utf-8"},
		{"/route", "no-cache", "text/html; charset=utf-8"},
		{"/assets/app-1a2b.js", "public, max-age=31536000, immutable", "text/javascript"},
		{"/assets/app-1a2b.css", "public, max-age=31536000, immutable", "text/css"},
		{"/assets/sw.js", "public, max-age=31536000, immutable", "text/javascript"},
		{"/sw.js", "no-cache", "text/javascript"},
		{"/manifest.webmanifest", "no-cache", "application/manifest+json"},
		{"/favicon.svg", "public, max-age=3600", "image/svg+xml"},
		{"/robots.txt", "public, max-age=3600", "text/plain"},
		{"/noext", "public, max-age=3600", "text/plain"},
	}
	for _, tt := range tests {
		t.Run(tt.target, func(t *testing.T) {
			t.Parallel()
			rec := do(t, h, "GET", tt.target)
			if rec.Code != 200 {
				t.Fatalf("status = %d", rec.Code)
			}
			if got := rec.Header().Get("Cache-Control"); got != tt.cache {
				t.Errorf("Cache-Control = %q, want %q", got, tt.cache)
			}
			if got := rec.Header().Get("Content-Type"); !strings.HasPrefix(got, tt.ctype) || got == "" {
				t.Errorf("Content-Type = %q, want prefix %q", got, tt.ctype)
			}
			if got := rec.Header().Get("X-Content-Type-Options"); got != "nosniff" {
				t.Errorf("X-Content-Type-Options = %q", got)
			}
			for _, k := range []string{"ETag", "Content-Security-Policy"} {
				if got := rec.Header().Get(k); got != "" {
					t.Errorf("%s = %q, want none by default", k, got)
				}
			}
		})
	}
}

func TestPlainFileNamedLikeImmutablePrefix(t *testing.T) {
	t.Parallel()
	// A plain file named like an immutable directory must not get the
	// year-long immutable cache: a browser would keep a stale copy.
	plain := fstest.MapFS{
		"index.html": {Data: []byte(shellHTML)},
		"assets":     {Data: []byte("plain file")},
	}
	h := newHandler(t, plain)
	rec := do(t, h, "GET", "/assets")
	if rec.Code != 200 {
		t.Fatalf("status = %d, want 200", rec.Code)
	}
	if got := rec.Header().Get("Cache-Control"); got != "public, max-age=3600" {
		t.Errorf("Cache-Control = %q, want the default rule", got)
	}
	if got := rec.Body.String(); got != "plain file" {
		t.Errorf("body = %q, want the file", got)
	}

	// Without such a file, the bare directory name is still not a route:
	// it is a 404, as is anything under it.
	dirs := newHandler(t, testTree())
	for _, target := range []string{"/assets", "/assets/"} {
		if got := do(t, dirs, "GET", target).Code; got != 404 {
			t.Errorf("GET %s: status = %d, want 404", target, got)
		}
	}
}

func TestImmutablePrefix(t *testing.T) {
	t.Parallel()
	files := testTree()
	files["static/js/main.abc.js"] = &fstest.MapFile{Data: []byte("x")}
	tests := []struct {
		name   string
		opts   []spa.Option
		target string
		status int
		cache  string
	}{
		{"replaced", []spa.Option{spa.WithImmutablePrefix("/static/")}, "/static/js/main.abc.js", 200, "public, max-age=31536000, immutable"},
		{"old prefix is ordinary", []spa.Option{spa.WithImmutablePrefix("static")}, "/assets/app-1a2b.js", 200, "public, max-age=3600"},
		{"old prefix route", []spa.Option{spa.WithImmutablePrefix("static")}, "/assets/chunk", 200, "no-cache"},
		{"missing under new prefix", []spa.Option{spa.WithImmutablePrefix("static")}, "/static/chunk", 404, ""},
		{"none", []spa.Option{spa.WithImmutablePrefix()}, "/assets/app-1a2b.js", 200, "public, max-age=3600"},
		{"several", []spa.Option{spa.WithImmutablePrefix("static", "assets")}, "/assets/app-1a2b.js", 200, "public, max-age=31536000, immutable"},
		{"revalidate wins", []spa.Option{spa.WithRevalidate("assets/sw.js")}, "/assets/sw.js", 200, "no-cache"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			rec := do(t, newHandler(t, files, tt.opts...), "GET", tt.target)
			if rec.Code != tt.status {
				t.Fatalf("status = %d, want %d", rec.Code, tt.status)
			}
			if tt.cache != "" && rec.Header().Get("Cache-Control") != tt.cache {
				t.Errorf("Cache-Control = %q, want %q", rec.Header().Get("Cache-Control"), tt.cache)
			}
		})
	}
}

func TestETag(t *testing.T) {
	t.Parallel()
	h := newHandler(t, testTree(), spa.WithETag())
	for _, target := range []string{"/", "/deep/link", "/favicon.svg", "/assets/app-1a2b.js"} {
		t.Run(target, func(t *testing.T) {
			t.Parallel()
			rec := do(t, h, "GET", target)
			etag := rec.Header().Get("ETag")
			if len(etag) != 34 || etag[0] != '"' || etag[33] != '"' {
				t.Fatalf("ETag = %q, want a quoted 32-digit hex value", etag)
			}
			again := do(t, h, "GET", target, "If-None-Match", etag)
			if again.Code != http.StatusNotModified || again.Body.Len() != 0 {
				t.Errorf("conditional GET = %d %q, want 304 and no body", again.Code, again.Body.String())
			}
			other := do(t, h, "GET", target, "If-None-Match", `"0000"`)
			if other.Code != 200 {
				t.Errorf("non-matching If-None-Match = %d, want 200", other.Code)
			}
		})
	}
	if a, b := do(t, h, "GET", "/").Header().Get("ETag"), do(t, h, "GET", "/favicon.svg").Header().Get("ETag"); a == b {
		t.Errorf("shell and favicon share ETag %s", a)
	}
}

func TestCSP(t *testing.T) {
	t.Parallel()
	h := newHandler(t, testTree(), spa.WithCSP(spa.StrictCSP))
	if got := do(t, h, "GET", "/").Header().Get("Content-Security-Policy"); got != spa.StrictCSP {
		t.Errorf("shell CSP = %q", got)
	}
	if got := do(t, h, "GET", "/assets/app-1a2b.js").Header().Get("Content-Security-Policy"); got != "" {
		t.Errorf("asset CSP = %q, want none", got)
	}
}

func TestNonce(t *testing.T) {
	t.Parallel()
	const nonce = "bm9uY2UtZm9yLXRlc3Rz"
	h := newHandler(t, testTree(),
		spa.WithNonce(func(*http.Request) string { return nonce }, "csp-nonce"),
		spa.WithCSP(spa.NonceCSP),
		spa.WithETag(),
	)
	rec := do(t, h, "GET", "/settings")
	want := "<!doctype html><html><head><meta name=\"csp-nonce\" content=\"" + nonce + "\"><title>App</title>" +
		"<script nonce=\"" + nonce + "\" type=\"module\" src=\"/assets/app-1a2b.js\"></script>" +
		"<link nonce=\"" + nonce + "\" rel=\"stylesheet\" href=\"/assets/app-1a2b.css\"></head><body><div id=\"root\"></div></body></html>"
	if got := rec.Body.String(); got != want {
		t.Errorf("body\n got %s\nwant %s", got, want)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	if got := rec.Header().Get("ETag"); got != "" {
		t.Errorf("ETag = %q, want none with a nonce", got)
	}
	csp := rec.Header().Get("Content-Security-Policy")
	if !strings.Contains(csp, "'nonce-"+nonce+"'") || strings.Contains(csp, spa.NoncePlaceholder) {
		t.Errorf("CSP = %q", csp)
	}
	if got := do(t, h, "GET", "/assets/app-1a2b.js").Header().Get("ETag"); got == "" {
		t.Error("assets lost their ETag")
	}
}

func TestNonceGenerated(t *testing.T) {
	t.Parallel()
	h := newHandler(t, testTree(), spa.WithNonce(nil, ""), spa.WithCSP("script-src 'nonce-{nonce}'"))
	nonces := map[string]bool{}
	for range 3 {
		rec := do(t, h, "GET", "/")
		csp := rec.Header().Get("Content-Security-Policy")
		nonce := strings.TrimSuffix(strings.TrimPrefix(csp, "script-src 'nonce-"), "'")
		if len(nonce) < 20 || !strings.Contains(rec.Body.String(), `<script nonce="`+nonce+`"`) {
			t.Fatalf("CSP %q does not match body %q", csp, rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), "<meta") {
			t.Error("meta tag added without a meta name")
		}
		nonces[nonce] = true
	}
	if len(nonces) != 3 {
		t.Errorf("nonces repeat: %v", nonces)
	}
}

func TestInvalidNonce(t *testing.T) {
	t.Parallel()
	for _, nonce := range []string{"", "a\"b", "a b", "<x>", "a;b", "=", "a=b", "a==b=", "a===", strings.Repeat("a", 257)} {
		h := newHandler(t, testTree(), spa.WithNonce(func(*http.Request) string { return nonce }, "n"))
		rec := do(t, h, "GET", "/")
		if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), "<title>") {
			t.Errorf("nonce %q: %d %q, want 500 without the shell", nonce, rec.Code, rec.Body.String())
		}
	}
}

func TestSymlinks(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	write := func(name, data string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("index.html", shellHTML)
	write("real.txt", "real file")
	if err := os.Mkdir(filepath.Join(dir, "realdir"), 0o750); err != nil {
		t.Fatal(err)
	}
	for link, target := range map[string]string{"file.txt": "real.txt", "linkdir": "realdir", "dangling.txt": "missing.txt"} {
		if err := os.Symlink(target, filepath.Join(dir, link)); err != nil {
			t.Skipf("symlinks unsupported: %v", err)
		}
	}
	h, err := spa.New(os.DirFS(dir))
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	tests := []struct {
		name, path string
		code       int
		body       string
	}{
		{"symlink to file", "/file.txt", http.StatusOK, "real file"},
		{"symlink to directory", "/linkdir", http.StatusOK, "<title>"},
		{"dangling symlink", "/dangling.txt", http.StatusNotFound, ""},
	}
	for _, tt := range tests {
		rec := do(t, h, "GET", tt.path)
		if rec.Code != tt.code || !strings.Contains(rec.Body.String(), tt.body) {
			t.Errorf("%s: %d %q, want %d containing %q", tt.name, rec.Code, rec.Body.String(), tt.code, tt.body)
		}
	}
}

func TestNotBuilt(t *testing.T) {
	t.Parallel()
	files := fstest.MapFS{".gitkeep": {}, "favicon.svg": {Data: []byte("<svg/>")}}
	h := newHandler(t, files, spa.WithAPIPrefix("api"))
	if h.Built() {
		t.Error("Built() = true without index.html")
	}
	if rec := do(t, h, "GET", "/route"); rec.Code != 503 || !strings.Contains(rec.Body.String(), "not built") {
		t.Errorf("route: %d %q", rec.Code, rec.Body.String())
	}
	if rec := do(t, h, "GET", "/index.html"); rec.Code != 503 {
		t.Errorf("/index.html: %d", rec.Code)
	}
	if rec := do(t, h, "GET", "/favicon.svg"); rec.Code != 200 {
		t.Errorf("existing file: %d", rec.Code)
	}
	if rec := do(t, h, "GET", "/api/x"); rec.Code != 404 {
		t.Errorf("api: %d", rec.Code)
	}
	custom := newHandler(t, files, spa.WithNotBuilt(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("run the frontend build"))
	})))
	if rec := do(t, custom, "GET", "/"); rec.Code != 200 || rec.Body.String() != "run the frontend build" {
		t.Errorf("custom: %d %q", rec.Code, rec.Body.String())
	}
	if !newHandler(t, testTree()).Built() {
		t.Error("Built() = false with index.html")
	}
}

func TestZeroAndNil(t *testing.T) {
	t.Parallel()
	for name, h := range map[string]*spa.Handler{"zero": {}, "nil fs": newHandler(t, nil)} {
		if rec := do(t, h, "GET", "/"); rec.Code != 503 {
			t.Errorf("%s: / = %d, want 503", name, rec.Code)
		}
		if rec := do(t, h, "GET", "/a.js"); rec.Code != 404 {
			t.Errorf("%s: /a.js = %d, want 404", name, rec.Code)
		}
	}
}

func TestErrorHandler(t *testing.T) {
	t.Parallel()
	var got []int
	h := newHandler(t, fstest.MapFS{}, spa.WithAPIPrefix("api"),
		spa.WithErrorHandler(func(w http.ResponseWriter, _ *http.Request, status int) {
			got = append(got, status)
			w.WriteHeader(status)
		}))
	for _, c := range []struct{ method, target string }{{"GET", "/api"}, {"POST", "/"}, {"GET", "/x.js"}, {"GET", "/"}} {
		do(t, h, c.method, c.target)
	}
	want := []int{404, 405, 404, 503}
	if len(got) != len(want) {
		t.Fatalf("statuses = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("statuses = %v, want %v", got, want)
		}
	}
}

func TestInvalidOptions(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		opt  spa.Option
	}{
		{"empty API prefix", spa.WithAPIPrefix("/")},
		{"invalid API prefix", spa.WithAPIPrefix("/a/../b")},
		{"empty immutable prefix", spa.WithImmutablePrefix("")},
		{"invalid immutable prefix", spa.WithImmutablePrefix("./x")},
		{"empty revalidate name", spa.WithRevalidate("")},
		{"invalid revalidate name", spa.WithRevalidate("a//b")},
		{"CSP with newline", spa.WithCSP("default-src 'self'\r\nX-Evil: 1")},
		{"CSP placeholder without nonce", spa.WithCSP(spa.NonceCSP)},
		{"bad meta name", spa.WithNonce(nil, "a\"b")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h, err := spa.New(testTree(), tt.opt)
			if !errors.Is(err, spa.ErrInvalidOption) || h != nil {
				t.Errorf("New = %v, %v; want ErrInvalidOption", h, err)
			}
		})
	}
}

// failFS fails to open one file. It has only Open, so fs.WalkDir and
// fs.ReadFile go through it.
type failFS struct {
	files fs.FS
	fail  string
}

func (f failFS) Open(name string) (fs.File, error) {
	if name == f.fail {
		return nil, errReadFailed
	}
	return f.files.Open(name)
}

var errReadFailed = errors.New("read failed")

func TestReadError(t *testing.T) {
	t.Parallel()
	for _, name := range []string{".", "assets", "index.html", "assets/app-1a2b.js"} {
		_, err := spa.New(failFS{testTree(), name})
		if !errors.Is(err, errReadFailed) {
			t.Errorf("failing %s: err = %v, want it to wrap the read error", name, err)
		}
	}
}

func TestSub(t *testing.T) {
	t.Parallel()
	root := fstest.MapFS{"web/dist/index.html": {Data: []byte("<title>x</title>")}}
	sub, err := spa.New(spa.Sub(root, "web/dist"))
	if err != nil || !sub.Built() {
		t.Fatalf("Sub: built=%v err=%v", sub != nil && sub.Built(), err)
	}
	defer func() {
		if recover() == nil {
			t.Error("Sub with an invalid dir did not panic")
		}
	}()
	spa.Sub(root, "../x")
}

func TestNewNonce(t *testing.T) {
	t.Parallel()
	a, b := spa.NewNonce(), spa.NewNonce()
	if a == b || len(a) != 26 {
		t.Errorf("NewNonce = %q, %q", a, b)
	}
}
