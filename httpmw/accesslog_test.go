package httpmw_test

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/httpmw"
)

// stepClock returns a Now that starts at a fixed time and advances by step
// on every call.
func stepClock(step time.Duration) func() time.Time {
	t := time.Date(2026, 1, 2, 3, 4, 5, 0, time.FixedZone("X", 3600))
	return func() time.Time {
		now := t
		t = t.Add(step)
		return now
	}
}

func TestAccessLogRecord(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		handler   http.HandlerFunc
		recover   bool
		want      httpmw.Record
		wantPanic bool
	}{
		{
			name:    "nothing written",
			handler: func(http.ResponseWriter, *http.Request) {},
			want:    httpmw.Record{Status: 200},
		},
		{
			name: "status and body",
			handler: func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte("gone"))
			},
			want: httpmw.Record{Status: 404, Bytes: 4},
		},
		{
			name:      "panic passes through",
			handler:   func(http.ResponseWriter, *http.Request) { panic("boom") },
			want:      httpmw.Record{Status: 0, Panicked: true},
			wantPanic: true,
		},
		{
			name:    "recovered panic is a 500",
			handler: func(http.ResponseWriter, *http.Request) { panic("boom") },
			recover: true,
			want:    httpmw.Record{Status: 500, Bytes: 68},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var got httpmw.Record
			var h http.Handler = tt.handler
			if tt.recover {
				h = httpmw.Recover(nil, nil)(h)
			}
			h = httpmw.AccessLog(httpmw.AccessLogConfig{
				Hook: func(rec *httpmw.Record) { got = *rec },
				Now:  stepClock(1500 * time.Microsecond),
			})(h)
			r := newRequest(t, http.MethodPut, "/a/b?secret=1", nil)
			r = r.WithContext(httpmw.WithClientIP(httpmw.WithRequestID(r.Context(), "rid"), netip.MustParseAddr("192.0.2.1")))
			panicked := false
			func() {
				defer func() { panicked = recover() != nil }()
				h.ServeHTTP(httptest.NewRecorder(), r)
			}()
			if panicked != tt.wantPanic {
				t.Fatalf("panicked = %v, want %v", panicked, tt.wantPanic)
			}
			want := tt.want
			want.Start = time.Date(2026, 1, 2, 2, 4, 5, 0, time.UTC)
			want.Duration = 1500 * time.Microsecond
			want.Method = http.MethodPut
			want.Path = "/a/b"
			want.RequestID = "rid"
			want.ClientIP = netip.MustParseAddr("192.0.2.1")
			if got != want {
				t.Errorf("record = %+v\nwant     %+v", got, want)
			}
			if got.Start.Location() != time.UTC {
				t.Errorf("Start not in UTC: %v", got.Start)
			}
		})
	}
}

func TestAccessLogLine(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	mux := http.NewServeMux()
	mux.HandleFunc("GET /items/{id}", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("item")) })
	mux.HandleFunc("GET /fail", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) })
	h := httpmw.Chain(
		httpmw.RequestID(httpmw.RequestIDConfig{New: func() string { return "rid-7" }}),
		httpmw.Resolver{}.Middleware,
		httpmw.AccessLog(httpmw.AccessLogConfig{Logger: log, Now: stepClock(2 * time.Millisecond)}),
	)(mux)

	tests := []struct {
		path string
		want map[string]any
	}{
		{path: "/items/42?token=x", want: map[string]any{
			"level": "INFO", "msg": "http request", "method": "GET", "path": "/items/42", "pattern": "GET /items/{id}",
			"status": 200.0, "bytes": 4.0, "duration_ms": 2.0, "request_id": "rid-7", "client_ip": "192.0.2.1",
		}},
		{path: "/fail", want: map[string]any{"level": "ERROR", "status": 503.0, "pattern": "GET /fail"}},
		{path: "/missing", want: map[string]any{"level": "INFO", "status": 404.0, "pattern": nil}},
	}
	for _, tt := range tests {
		buf.Reset()
		h.ServeHTTP(httptest.NewRecorder(), newRequest(t, http.MethodGet, tt.path, nil))
		var line map[string]any
		if err := json.Unmarshal(buf.Bytes(), &line); err != nil {
			t.Fatalf("%s: %q: %v", tt.path, buf.String(), err)
		}
		for k, v := range tt.want {
			if line[k] != v {
				t.Errorf("%s: %s = %v, want %v", tt.path, k, line[k], v)
			}
		}
		for _, k := range []string{"panicked", "hijacked"} {
			if _, has := line[k]; has {
				t.Errorf("%s: unexpected %s", tt.path, k)
			}
		}
	}
}

func TestAccessLogLevel(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&buf, nil))
	h := httpmw.AccessLog(httpmw.AccessLogConfig{
		Logger: log,
		Level: func(rec *httpmw.Record) slog.Level {
			if rec.Path == "/healthz" {
				return slog.LevelDebug
			}
			return httpmw.DefaultLevel(rec)
		},
	})(ok())
	h.ServeHTTP(httptest.NewRecorder(), newRequest(t, http.MethodGet, "/healthz", nil))
	if buf.Len() != 0 {
		t.Errorf("health check logged: %s", buf.String())
	}
	h.ServeHTTP(httptest.NewRecorder(), newRequest(t, http.MethodGet, "/", nil))
	if buf.Len() == 0 {
		t.Error("request not logged")
	}
}

func TestAccessLogPanicLine(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	h := httpmw.AccessLog(httpmw.AccessLogConfig{Logger: slog.New(slog.NewJSONHandler(&buf, nil))})(
		http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }))
	func() {
		defer func() { _ = recover() }()
		h.ServeHTTP(httptest.NewRecorder(), newRequest(t, http.MethodGet, "/", nil))
	}()
	var line map[string]any
	if err := json.Unmarshal(buf.Bytes(), &line); err != nil {
		t.Fatal(err)
	}
	if line["level"] != "ERROR" || line["panicked"] != true || line["status"] != 0.0 {
		t.Errorf("line = %v", line)
	}
}

func TestDefaultLevel(t *testing.T) {
	t.Parallel()
	tests := []struct {
		rec  httpmw.Record
		want slog.Level
	}{
		{rec: httpmw.Record{Status: 200}, want: slog.LevelInfo},
		{rec: httpmw.Record{Status: 499}, want: slog.LevelInfo},
		{rec: httpmw.Record{Status: 500}, want: slog.LevelError},
		{rec: httpmw.Record{Panicked: true}, want: slog.LevelError},
	}
	for _, tt := range tests {
		if got := httpmw.DefaultLevel(&tt.rec); got != tt.want {
			t.Errorf("DefaultLevel(%+v) = %v, want %v", tt.rec, got, tt.want)
		}
	}
}
