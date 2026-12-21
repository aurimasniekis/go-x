package httpmw_test

import (
	"bytes"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/httpmw"
)

// readFromWriter records what its ReadFrom received.
type readFromWriter struct {
	httptest.ResponseRecorder
	src io.Reader
}

func (w *readFromWriter) ReadFrom(src io.Reader) (int64, error) {
	w.src = src
	return io.Copy(struct{ io.Writer }{&w.ResponseRecorder}, src)
}

func TestStatusWriterReadFromDelegates(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(path, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })

	inner := &readFromWriter{ResponseRecorder: *httptest.NewRecorder()}
	sw := httpmw.NewStatusWriter(inner)
	n, err := sw.ReadFrom(f)
	if err != nil || n != 5 {
		t.Fatalf("ReadFrom = %d, %v", n, err)
	}
	if inner.src != io.Reader(f) {
		t.Fatalf("inner ReadFrom got %T, want the original *os.File", inner.src)
	}
	if sw.BytesWritten() != 5 || sw.Status() != 200 {
		t.Fatalf("status %d bytes %d", sw.Status(), sw.BytesWritten())
	}
}

func TestLimitBodyClosesConnectionBehindWrappers(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		wrap func(http.Handler) http.Handler
	}{
		{"direct", func(h http.Handler) http.Handler { return h }},
		{"behind AccessLog and Recover", func(h http.Handler) http.Handler {
			return httpmw.AccessLog(httpmw.AccessLogConfig{})(httpmw.Recover(nil, nil)(h))
		}},
	}
	limits := []struct {
		name  string
		limit func(http.Handler) http.Handler
	}{
		{"LimitBody", httpmw.LimitBody(4, nil)},
		{"LimitBodyFunc", httpmw.LimitBodyFunc(2, func(*http.Request) int64 { return 4 }, nil)},
	}
	for _, tt := range tests {
		for _, l := range limits {
			t.Run(tt.name+"/"+l.name, func(t *testing.T) {
				t.Parallel()
				h := tt.wrap(l.limit(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if _, err := io.Copy(io.Discard, r.Body); err != nil {
						w.WriteHeader(http.StatusRequestEntityTooLarge)
					}
				})))
				srv := httptest.NewServer(h) // loopback only
				t.Cleanup(srv.Close)
				// An unknown length (chunked) body, so only MaxBytesReader can refuse it.
				req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL,
					io.NopCloser(strings.NewReader(strings.Repeat("x", 1000))))
				if err != nil {
					t.Fatal(err)
				}
				resp, err := srv.Client().Do(req)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = resp.Body.Close() }()
				if resp.StatusCode != http.StatusRequestEntityTooLarge || !resp.Close {
					t.Fatalf("status %d, Close %v: the connection must be closed after the 413", resp.StatusCode, resp.Close)
				}
			})
		}
	}
}

func TestAccessLogRedactPath(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	var hookPath string
	h := httpmw.AccessLog(httpmw.AccessLogConfig{
		Logger:     slog.New(slog.NewTextHandler(&buf, nil)),
		RedactPath: func(p string) string { return strings.Split(p, "/")[1] + "/{redacted}" },
		Hook:       func(rec *httpmw.Record) { hookPath = rec.Path },
	})(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/reset/s3cret-token", nil))
	if strings.Contains(buf.String(), "s3cret-token") {
		t.Fatalf("token logged: %s", buf.String())
	}
	if hookPath != "reset/{redacted}" || !strings.Contains(buf.String(), "reset/{redacted}") {
		t.Fatalf("hook %q, log %s", hookPath, buf.String())
	}
}

func TestRequestIDInvalidNewFallsBack(t *testing.T) {
	t.Parallel()
	for _, bad := range []string{"", "has space", "new\nline", strings.Repeat("a", httpmw.MaxRequestIDLen+1)} {
		h := httpmw.RequestID(httpmw.RequestIDConfig{New: func() string { return bad }})(
			http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil))
		got := rec.Header().Get(httpmw.RequestIDHeader)
		if got == "" || got == bad || len(got) != 26 {
			t.Fatalf("New returned %q, header %q", bad, got)
		}
	}
	h := httpmw.RequestID(httpmw.RequestIDConfig{New: func() string { return "ok-1" }})(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil))
	if rec.Header().Get(httpmw.RequestIDHeader) != "ok-1" {
		t.Fatal("valid custom ID was replaced")
	}
}
