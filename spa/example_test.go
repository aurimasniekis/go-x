package spa_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing/fstest"

	"github.com/aurimasniekis/go-x/spa"
)

// ui stands in for a built frontend. In a real program it is embedded:
//
//	//go:embed all:dist
//	var dist embed.FS
//
//	ui := spa.Sub(dist, "dist")
func ui() fstest.MapFS {
	return fstest.MapFS{
		"index.html":         {Data: []byte(`<!doctype html><head><script type="module" src="/assets/app-3f9c.js"></script></head>`)},
		"assets/app-3f9c.js": {Data: []byte("console.log('ready')")},
		"favicon.svg":        {Data: []byte("<svg/>")},
	}
}

// get sends a GET request to h and returns the recorded response.
func get(h http.Handler, target string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, target, nil) //nolint:noctx // examples keep requests short
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// Mount the UI at the root of a mux, next to the API. Client-side routes get
// the shell, hashed assets are immutable, and a missing asset is a 404 rather
// than the shell.
func Example() {
	h, err := spa.New(ui(), spa.WithAPIPrefix("/api"))
	if err != nil {
		panic(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/health", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok"))
	})
	mux.Handle("/", h)

	for _, target := range []string{"/projects/7", "/assets/app-3f9c.js", "/assets/gone.js", "/api/health", "/api/missing"} {
		rec := get(mux, target)
		fmt.Printf("%s %d %q\n", target, rec.Code, rec.Header().Get("Cache-Control"))
	}
	// Output:
	// /projects/7 200 "no-cache"
	// /assets/app-3f9c.js 200 "public, max-age=31536000, immutable"
	// /assets/gone.js 404 ""
	// /api/health 200 ""
	// /api/missing 404 ""
}

// Add a per-request CSP nonce to the shell and send a policy that allows only
// the tags carrying it. Here middleware would normally generate the nonce
// with spa.NewNonce and keep it in the request context; a fixed value keeps
// the output stable.
func ExampleWithNonce() {
	h, err := spa.New(ui(),
		spa.WithNonce(func(*http.Request) string { return "cmVxdWVzdC0x" }, "csp-nonce"),
		spa.WithCSP("script-src 'self' 'nonce-"+spa.NoncePlaceholder+"'"),
	)
	if err != nil {
		panic(err)
	}
	rec := get(h, "/")
	fmt.Println(rec.Header().Get("Content-Security-Policy"))
	fmt.Println(rec.Header().Get("Cache-Control"))
	fmt.Println(rec.Body.String())
	// Output:
	// script-src 'self' 'nonce-cmVxdWVzdC0x'
	// no-store
	// <!doctype html><head><meta name="csp-nonce" content="cmVxdWVzdC0x"><script nonce="cmVxdWVzdC0x" type="module" src="/assets/app-3f9c.js"></script></head>
}

// With ETags, a browser revalidating the shell or a file gets a 304 without a
// body when nothing changed.
func ExampleWithETag() {
	h, err := spa.New(ui(), spa.WithETag())
	if err != nil {
		panic(err)
	}
	first := get(h, "/favicon.svg")

	req := httptest.NewRequest(http.MethodGet, "/favicon.svg", nil) //nolint:noctx // examples keep requests short
	req.Header.Set("If-None-Match", first.Header().Get("ETag"))
	again := httptest.NewRecorder()
	h.ServeHTTP(again, req)

	fmt.Println(first.Code, first.Header().Get("Cache-Control"))
	fmt.Println(again.Code, again.Body.Len())
	// Output:
	// 200 public, max-age=3600
	// 304 0
}

// Revalidate files that keep their name across builds, such as a service
// worker, so that browsers pick up a new version on the next load.
func ExampleWithRevalidate() {
	files := ui()
	files["sw.js"] = &fstest.MapFile{Data: []byte("self.skipWaiting()")}
	h, err := spa.New(files, spa.WithRevalidate("sw.js"))
	if err != nil {
		panic(err)
	}
	fmt.Println(get(h, "/sw.js").Header().Get("Cache-Control"))
	// Output: no-cache
}

// Answer errors in the application's own format, here a JSON envelope.
func ExampleWithErrorHandler() {
	h, err := spa.New(ui(), spa.WithErrorHandler(func(w http.ResponseWriter, _ *http.Request, status int) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{
			"code": status, "message": http.StatusText(status),
		}})
	}))
	if err != nil {
		panic(err)
	}
	rec := get(h, "/missing.png")
	fmt.Print(rec.Code, " ", rec.Body.String())
	// Output: 404 {"error":{"code":404,"message":"Not Found"}}
}

// Serve a second entry page from the same tree with its own handler. The main
// handler hides it, so it is never served or used as a fallback.
func ExampleWithShell() {
	files := ui()
	files["tg.html"] = &fstest.MapFile{Data: []byte("<!doctype html><title>tg</title>")}
	mainUI, err := spa.New(files, spa.WithHidden("tg.html"))
	if err != nil {
		panic(err)
	}
	tgUI, err := spa.New(files, spa.WithShell("tg.html"), spa.WithHidden("index.html"))
	if err != nil {
		panic(err)
	}
	fmt.Println(get(mainUI, "/tg.html").Code, get(mainUI, "/route").Body.Len() > 40)
	fmt.Println(get(tgUI, "/route").Body.String())
	fmt.Println(get(tgUI, "/index.html").Code)
	// Output:
	// 404 true
	// <!doctype html><title>tg</title>
	// 404
}

// WithHidden answers a 404 for the named files and directories.
func ExampleWithHidden() {
	files := ui()
	files["tg.html"] = &fstest.MapFile{Data: []byte("<title>tg</title>")}
	h, err := spa.New(files, spa.WithHidden("tg.html", "private"))
	if err != nil {
		panic(err)
	}
	for _, target := range []string{"/tg.html", "/private/x.txt", "/favicon.svg"} {
		fmt.Println(target, get(h, target).Code)
	}
	// Output:
	// /tg.html 404
	// /private/x.txt 404
	// /favicon.svg 200
}

// A binary built before the frontend has no index.html. Routes then get the
// WithNotBuilt handler (by default a 503), so the problem is easy to spot.
func ExampleWithNotBuilt() {
	empty := fstest.MapFS{".gitkeep": {}}
	h, err := spa.New(empty, spa.WithNotBuilt(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "the web UI is not built: run the frontend build, then go build", http.StatusServiceUnavailable)
	})))
	if err != nil {
		panic(err)
	}
	rec := get(h, "/")
	fmt.Println(h.Built(), rec.Code)
	fmt.Print(rec.Body.String())
	// Output:
	// false 503
	// the web UI is not built: run the frontend build, then go build
}

// Sub narrows an embedded tree to the bundler's output directory.
func ExampleSub() {
	embedded := fstest.MapFS{"web/dist/index.html": {Data: []byte("<!doctype html>")}}
	h, err := spa.New(spa.Sub(embedded, "web/dist"))
	if err != nil {
		panic(err)
	}
	fmt.Println(h.Built())
	// Output: true
}
