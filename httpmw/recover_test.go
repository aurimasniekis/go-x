package httpmw_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/httpmw"
)

func TestRecover(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&buf, nil))
	h := httpmw.RequestID(httpmw.RequestIDConfig{New: func() string { return "rid-1" }})(
		httpmw.Recover(log, nil)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "text/html")
			panic("secret detail")
		})))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, newRequest(t, http.MethodPost, "/items?token=x", nil))

	if w.Code != http.StatusInternalServerError {
		t.Errorf("status = %d, want 500", w.Code)
	}
	if ct := w.Header().Get("Content-Type"); ct != "application/problem+json" {
		t.Errorf("Content-Type = %q", ct)
	}
	if strings.Contains(w.Body.String(), "secret") {
		t.Errorf("panic value leaked to client: %s", w.Body)
	}
	var rec map[string]any
	if err := json.Unmarshal(buf.Bytes(), &rec); err != nil {
		t.Fatalf("log %q: %v", buf.String(), err)
	}
	for k, want := range map[string]any{"msg": "http panic", "level": "ERROR", "panic": "secret detail", "method": "POST", "path": "/items", "request_id": "rid-1"} {
		if rec[k] != want {
			t.Errorf("log %s = %v, want %v", k, rec[k], want)
		}
	}
	if s, _ := rec["stack"].(string); !strings.Contains(s, "recover_test.go") {
		t.Errorf("stack does not name the panicking file: %.200s", s)
	}
}

func TestRecoverCases(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		handler   http.HandlerFunc
		onError   httpmw.ErrorFunc
		wantCode  int
		wantBody  string
		wantPanic error
	}{
		{name: "no panic", handler: func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) }, wantCode: http.StatusTeapot},
		{name: "error value", handler: func(http.ResponseWriter, *http.Request) { panic(errors.New("boom")) }, wantCode: 500},
		{name: "nil panic", handler: func(http.ResponseWriter, *http.Request) { panic(nil) }, wantCode: 500}, //nolint:govet // panic(nil) is a case Recover must handle
		{
			name:    "custom error writer",
			handler: func(http.ResponseWriter, *http.Request) { panic(1) },
			onError: func(w http.ResponseWriter, _ *http.Request, status int) {
				w.WriteHeader(status)
				_, _ = w.Write([]byte("custom"))
			},
			wantCode: 500, wantBody: "custom",
		},
		{name: "abort handler passes through", handler: func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }, wantPanic: http.ErrAbortHandler},
		{
			name:      "panic after headers sent aborts",
			handler:   func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK); panic("late") },
			wantPanic: http.ErrAbortHandler,
		},
		{
			name:      "panic after body written aborts",
			handler:   func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("partial")); panic("late") },
			wantPanic: http.ErrAbortHandler,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := httpmw.Recover(nil, tt.onError)(tt.handler)
			w := httptest.NewRecorder()
			var got any
			func() {
				defer func() { got = recover() }()
				h.ServeHTTP(w, newRequest(t, http.MethodGet, "/", nil))
			}()
			if tt.wantPanic != nil {
				err, isErr := got.(error)
				if !isErr || !errors.Is(err, tt.wantPanic) {
					t.Fatalf("panic = %v, want %v", got, tt.wantPanic)
				}
				return
			}
			if got != nil {
				t.Fatalf("unexpected panic %v", got)
			}
			if w.Code != tt.wantCode {
				t.Errorf("status = %d, want %d", w.Code, tt.wantCode)
			}
			if tt.wantBody != "" && w.Body.String() != tt.wantBody {
				t.Errorf("body = %q, want %q", w.Body, tt.wantBody)
			}
		})
	}
}

func TestProblem(t *testing.T) {
	t.Parallel()
	tests := []struct {
		status int
		title  string
	}{
		{status: 500, title: "Internal Server Error"},
		{status: 413, title: "Request Entity Too Large"},
		{status: 599, title: "Error"},
	}
	for _, tt := range tests {
		t.Run(tt.title, func(t *testing.T) {
			t.Parallel()
			w := httptest.NewRecorder()
			w.Header().Set("Content-Length", "99")
			httpmw.Problem(w, newRequest(t, http.MethodGet, "/", nil), tt.status)
			if w.Code != tt.status {
				t.Errorf("status = %d", w.Code)
			}
			h := w.Header()
			if h.Get("Content-Type") != "application/problem+json" || h.Get("X-Content-Type-Options") != "nosniff" || h.Get("Content-Length") != "" {
				t.Errorf("headers = %v", h)
			}
			var body struct {
				Type   string `json:"type"`
				Title  string `json:"title"`
				Status int    `json:"status"`
			}
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if body.Type != "about:blank" || body.Title != tt.title || body.Status != tt.status {
				t.Errorf("body = %+v", body)
			}
		})
	}
}
