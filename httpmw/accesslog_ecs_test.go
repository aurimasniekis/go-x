package httpmw_test

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/httpmw"
)

func TestAccessLogHookGetsCopy(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	h := httpmw.AccessLog(httpmw.AccessLogConfig{
		Logger: slog.New(slog.NewJSONHandler(&buf, nil)),
		Hook: func(rec *httpmw.Record) {
			rec.Path = "/changed"
			rec.Status = 599
		},
	})(ok())
	h.ServeHTTP(httptest.NewRecorder(), newRequest(t, http.MethodGet, "/real", nil))
	var line map[string]any
	if err := json.Unmarshal(buf.Bytes(), &line); err != nil {
		t.Fatal(err)
	}
	if line["path"] != "/real" || line["status"] != 200.0 || line["level"] != "INFO" {
		t.Errorf("hook changed the log: %v", line)
	}
}

func TestAccessLogECS(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	mux := http.NewServeMux()
	mux.HandleFunc("GET /items/{id}", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("item")) })
	h := httpmw.Chain(
		httpmw.RequestID(httpmw.RequestIDConfig{New: func() string { return "rid-7" }}),
		httpmw.Resolver{}.Middleware,
		httpmw.AccessLog(httpmw.AccessLogConfig{
			Logger: slog.New(slog.NewJSONHandler(&buf, nil)),
			Now:    stepClock(2 * time.Millisecond),
			ECS:    true,
		}),
	)(mux)
	h.ServeHTTP(httptest.NewRecorder(), newRequest(t, http.MethodGet, "/items/42", nil))
	var line map[string]any
	if err := json.Unmarshal(buf.Bytes(), &line); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"http.request.method": "GET", "url.path": "/items/42", "http.route": "GET /items/{id}",
		"http.response.status_code": 200.0, "http.response.body.bytes": 4.0,
		"event.duration": 2e6, "http.request.id": "rid-7", "client.ip": "192.0.2.1",
	}
	for k, v := range want {
		if line[k] != v {
			t.Errorf("%s = %v, want %v", k, line[k], v)
		}
	}
	for _, k := range []string{"method", "path", "status", "bytes", "duration_ms", "request_id", "client_ip", "pattern"} {
		if _, has := line[k]; has {
			t.Errorf("plain key %s present in ECS mode", k)
		}
	}
}
