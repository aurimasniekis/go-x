package httpmw_test

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/httpmw"
)

// A typical stack, outermost first: request IDs and the client address
// first so everything after can log them, then the security headers, the
// access log right around the recovered handler and the ServeMux.
func ExampleChain() {
	trusted, err := httpmw.ParsePrefixes("10.0.0.0/8") // the load balancer's subnet
	if err != nil {
		panic(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/hello", func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, "hello %s", httpmw.ClientIPFrom(r.Context()))
	})

	handler := httpmw.Chain(
		httpmw.RequestID(httpmw.RequestIDConfig{}),
		httpmw.Resolver{Trusted: trusted}.Middleware,
		httpmw.SecurityHeaders(httpmw.SecurityConfig{HSTS: true}),
		httpmw.NoStore("/api/"),
		httpmw.AccessLog(httpmw.AccessLogConfig{Logger: slog.Default()}),
		httpmw.Recover(slog.Default(), nil),
		httpmw.LimitBody(1<<20, nil),
	)(mux)

	r := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/api/hello", nil)
	r.RemoteAddr = "10.0.0.5:41000"
	r.Header.Set("X-Forwarded-For", "203.0.113.7")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)

	fmt.Println(w.Code, w.Body)
	fmt.Println("Cache-Control:", w.Header().Get("Cache-Control"))
	fmt.Println("has request ID:", len(w.Header().Get("X-Request-ID")) == 26)
	// Output:
	// 200 hello 203.0.113.7
	// Cache-Control: no-store
	// has request ID: true
}

// RequestID stores the ID in the context and echoes it on the response.
// Handlers pass it on to logs and outgoing calls.
func ExampleRequestID() {
	handler := httpmw.RequestID(httpmw.RequestIDConfig{
		TrustIncoming: true, // only behind a gateway that sets X-Request-ID
	})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintln(w, "handling", httpmw.RequestIDFrom(r.Context()))
	}))

	r := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/", nil)
	r.Header.Set("X-Request-ID", "gw-1234")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	fmt.Print(w.Body)
	fmt.Println("X-Request-ID:", w.Header().Get("X-Request-ID"))
	// Output:
	// handling gw-1234
	// X-Request-ID: gw-1234
}

// Resolve believes X-Forwarded-For only from trusted proxies and takes the
// right-most address a trusted proxy reported, so entries a client adds on
// the left are ignored.
func ExampleResolver() {
	rs := httpmw.Resolver{Trusted: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8")}}

	r := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/", nil)
	r.Header.Set("X-Forwarded-For", "192.0.2.66, 203.0.113.7") // 192.0.2.66 was sent by the client

	r.RemoteAddr = "10.0.0.5:41000" // the proxy
	fmt.Println("via proxy:", rs.Resolve(r))

	r.RemoteAddr = "198.51.100.9:41000" // a direct connection
	fmt.Println("direct:   ", rs.Resolve(r))
	// Output:
	// via proxy: 203.0.113.7
	// direct:    198.51.100.9
}

// Behind Cloudflare, list its edge networks; a request arriving from one of
// them takes the client from CF-Connecting-IP.
func ExampleResolver_cloudflare() {
	edges, err := httpmw.ParsePrefixes(strings.Split("198.51.100.0/24, 2001:db8:cf::/48", ",")...)
	if err != nil {
		panic(err)
	}
	rs := httpmw.Resolver{Cloudflare: edges}

	r := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/", nil)
	r.RemoteAddr = "198.51.100.20:443"
	r.Header.Set("CF-Connecting-IP", "203.0.113.7")
	fmt.Println(rs.Resolve(r))
	// Output:
	// 203.0.113.7
}

// ParsePrefixes reads proxy networks from configuration text.
func ExampleParsePrefixes() {
	prefixes, err := httpmw.ParsePrefixes(strings.Split("10.1.2.3/8, 192.0.2.10, ::1", ",")...)
	fmt.Println(prefixes, err)

	_, err = httpmw.ParsePrefixes("proxy.example.com")
	fmt.Println(err)
	// Output:
	// [10.0.0.0/8 192.0.2.10/32 ::1/128] <nil>
	// httpmw: invalid prefix: "proxy.example.com"
}

// Recover answers a panic with a 500 problem document; the panic value only
// goes to the log.
func ExampleRecover() {
	handler := httpmw.Recover(nil, nil)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		panic("database password was wrong")
	}))
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/", nil))
	fmt.Println(w.Code, w.Header().Get("Content-Type"))
	fmt.Print(w.Body)
	// Output:
	// 500 application/problem+json
	// {"type":"about:blank","title":"Internal Server Error","status":500}
}

// Recover and LimitBody take an ErrorFunc to render errors in the
// application's own format.
func ExampleErrorFunc() {
	jsonError := func(w http.ResponseWriter, _ *http.Request, status int) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = fmt.Fprintf(w, "{\"error\":{\"code\":%d}}\n", status)
	}
	handler := httpmw.LimitBody(4, jsonError)(http.NotFoundHandler())

	r := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/", strings.NewReader("too long"))
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	fmt.Print(w.Code, " ", w.Body)
	// Output:
	// 413 {"error":{"code":413}}
}

// The nonce goes into inline script and style elements; the default policy
// allows only those and the page's own files.
func ExampleSecurityHeaders() {
	handler := httpmw.SecurityHeaders(httpmw.SecurityConfig{
		CSP: func(r *http.Request, nonce string) string {
			return httpmw.DefaultCSP(nonce) + "; report-to csp"
		},
	})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprintf(w, "<script nonce=%q>start()</script>", httpmw.Nonce(r.Context()))
	}))
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/", nil))

	nonce := strings.Split(w.Body.String(), "\"")[1]
	csp := strings.ReplaceAll(w.Header().Get("Content-Security-Policy"), nonce, "N")
	fmt.Println(strings.ReplaceAll(csp, "; ", ";\n"))
	fmt.Println("X-Frame-Options:", w.Header().Get("X-Frame-Options"))
	// Output:
	// default-src 'self';
	// script-src 'self' 'nonce-N';
	// style-src 'self' 'nonce-N';
	// img-src 'self' data:;
	// font-src 'self';
	// connect-src 'self';
	// object-src 'none';
	// base-uri 'none';
	// form-action 'self';
	// frame-ancestors 'none';
	// report-to csp
	// X-Frame-Options: DENY
}

// NoStore marks API and account responses as uncacheable.
func ExampleNoStore() {
	handler := httpmw.NoStore("/api/", "/account")(http.NotFoundHandler())
	for _, path := range []string{"/api/items", "/account/keys", "/static/app.css"} {
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequestWithContext(context.Background(), http.MethodGet, path, nil))
		fmt.Printf("%-16s %q\n", path, w.Header().Get("Cache-Control"))
	}
	// Output:
	// /api/items       "no-store"
	// /account/keys    "no-store"
	// /static/app.css  ""
}

// LimitBody refuses a declared oversize body at once; a body without a
// Content-Length fails while the handler reads it.
func ExampleLimitBody() {
	handler := httpmw.LimitBody(8, nil)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.ReadAll(r.Body); err != nil {
			http.Error(w, "too large", http.StatusRequestEntityTooLarge)
			return
		}
		_, _ = fmt.Fprint(w, "stored")
	}))

	for _, body := range []string{"small", "much too large"} {
		r := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/", strings.NewReader(body))
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		fmt.Println(w.Code)
	}
	// Output:
	// 200
	// 413
}

// LimitBodyFunc gives an upload route a larger limit inside one global
// chain; every other request gets the default.
func ExampleLimitBodyFunc() {
	uploadLimit := func(r *http.Request) int64 {
		if r.Method == http.MethodPost && r.URL.Path == "/api/import" {
			return 32 // in a real server, for example 90 << 20
		}
		return 0 // the default
	}
	handler := httpmw.Chain(
		httpmw.Recover(nil, nil),
		httpmw.LimitBodyFunc(8, uploadLimit, nil),
	)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.ReadAll(r.Body); err != nil {
			http.Error(w, "too large", http.StatusRequestEntityTooLarge)
			return
		}
		_, _ = fmt.Fprint(w, "stored")
	}))

	for _, path := range []string{"/api/import", "/api/items"} {
		r := httptest.NewRequestWithContext(context.Background(), http.MethodPost, path, strings.NewReader("twenty bytes of data"))
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		fmt.Println(path, w.Code)
	}
	// Output:
	// /api/import 200
	// /api/items 413
}

// AccessLog writes one line per request and hands the same record to a hook
// for metrics.
func ExampleAccessLog() {
	logger := slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{
		ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
			if a.Key == slog.TimeKey {
				return slog.Attr{} // drop the time to keep the output stable
			}
			return a
		},
	}))
	start := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	calls := 0
	now := func() time.Time { // a fake clock: 3ms per request
		calls++
		return start.Add(time.Duration(calls) * 3 * time.Millisecond / 2)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /items/{id}", func(w http.ResponseWriter, _ *http.Request) { _, _ = fmt.Fprint(w, "item") })
	handler := httpmw.Chain(
		httpmw.RequestID(httpmw.RequestIDConfig{New: func() string { return "01JGZB8K7Q" }}),
		httpmw.AccessLog(httpmw.AccessLogConfig{
			Logger: logger,
			Now:    now,
			Hook: func(rec *httpmw.Record) {
				fmt.Println("metric:", rec.Pattern, rec.Status)
			},
		}),
	)(mux)

	r := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/items/7?token=secret", nil)
	handler.ServeHTTP(httptest.NewRecorder(), r)
	// Output:
	// metric: GET /items/{id} 200
	// level=INFO msg="http request" method=GET path=/items/7 pattern="GET /items/{id}" status=200 bytes=4 duration_ms=1.5 request_id=01JGZB8K7Q
}

// With ECS set, AccessLog uses Elastic Common Schema field names and reports
// the duration in nanoseconds.
func ExampleAccessLogConfig_ecs() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
			if a.Key == slog.TimeKey {
				return slog.Attr{} // drop the time to keep the output stable
			}
			return a
		},
	}))
	calls := 0
	start := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	now := func() time.Time { // a fake clock: 2ms per request
		calls++
		return start.Add(time.Duration(calls) * time.Millisecond)
	}
	handler := httpmw.AccessLog(httpmw.AccessLogConfig{Logger: logger, Now: now, ECS: true})(
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = fmt.Fprint(w, "item") }))

	r := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/items/7", nil)
	handler.ServeHTTP(httptest.NewRecorder(), r)
	// Output:
	// {"level":"INFO","msg":"http request","http.request.method":"GET","url.path":"/items/7","http.response.status_code":200,"http.response.body.bytes":4,"event.duration":1000000}
}

// StatusWriter lets custom middleware see what the handler sent.
func ExampleStatusWriter() {
	countErrors := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			sw := httpmw.NewStatusWriter(w)
			next.ServeHTTP(sw, r)
			fmt.Println("status", sw.Status(), "bytes", sw.BytesWritten())
		})
	}
	handler := countErrors(http.NotFoundHandler())
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/", nil))
	// Output:
	// status 404 bytes 19
}

// Problem is the default ErrorFunc: an RFC 9457 problem document.
func ExampleProblem() {
	w := httptest.NewRecorder()
	httpmw.Problem(w, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/", nil), http.StatusRequestEntityTooLarge)
	fmt.Println(w.Code, w.Header().Get("Content-Type"))
	fmt.Print(w.Body)
	// Output:
	// 413 application/problem+json
	// {"type":"about:blank","title":"Request Entity Too Large","status":413}
}
