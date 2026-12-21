package httpmw_test

import (
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/httpmw"
)

func TestLimitBody(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		body        string
		unknownLen  bool
		onError     httpmw.ErrorFunc
		wantCode    int
		wantCalled  bool
		wantReadErr bool
	}{
		{name: "within limit", body: "12345678", wantCode: 200, wantCalled: true},
		{name: "empty", body: "", wantCode: 200, wantCalled: true},
		{name: "declared too large", body: "123456789", wantCode: 413},
		{name: "undeclared too large", body: "123456789", unknownLen: true, wantCode: 413, wantCalled: true, wantReadErr: true},
		{name: "undeclared within limit", body: "1234", unknownLen: true, wantCode: 200, wantCalled: true},
		{
			name: "custom error writer", body: "123456789",
			onError:  func(w http.ResponseWriter, _ *http.Request, _ int) { w.WriteHeader(http.StatusBadRequest) },
			wantCode: 400,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			called, readErr := false, false
			h := httpmw.LimitBody(8, tt.onError)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				called = true
				if _, err := io.ReadAll(r.Body); err != nil {
					if _, isMax := errors.AsType[*http.MaxBytesError](err); isMax {
						readErr = true
						w.WriteHeader(http.StatusRequestEntityTooLarge)
						return
					}
					t.Errorf("read: %v", err)
				}
			}))
			r := newRequest(t, http.MethodPost, "/", strings.NewReader(tt.body))
			if tt.unknownLen {
				r.ContentLength = -1
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != tt.wantCode || called != tt.wantCalled || readErr != tt.wantReadErr {
				t.Errorf("code=%d called=%v readErr=%v, want %d %v %v", w.Code, called, readErr, tt.wantCode, tt.wantCalled, tt.wantReadErr)
			}
		})
	}
}

func TestLimitBodyFunc(t *testing.T) {
	t.Parallel()
	limit := func(r *http.Request) int64 {
		switch r.URL.Path {
		case "/import":
			return 16
		case "/tiny":
			return 2
		case "/negative":
			return -1
		case "/unlimited":
			return math.MaxInt64
		}
		return 0
	}
	tests := []struct {
		name       string
		path       string
		size       int
		unknownLen bool
		wantCode   int
		wantCalled bool
		wantLimit  int64 // of the *http.MaxBytesError the handler reads
	}{
		{name: "default within", path: "/", size: 8, wantCode: 200, wantCalled: true},
		{name: "default declared too large", path: "/", size: 9, wantCode: 413},
		{name: "default streaming too large", path: "/", size: 9, unknownLen: true, wantCode: 413, wantCalled: true, wantLimit: 8},
		{name: "raised within", path: "/import", size: 16, wantCode: 200, wantCalled: true},
		{name: "raised streaming within", path: "/import", size: 16, unknownLen: true, wantCode: 200, wantCalled: true},
		{name: "raised declared too large", path: "/import", size: 17, wantCode: 413},
		{name: "raised streaming too large", path: "/import", size: 17, unknownLen: true, wantCode: 413, wantCalled: true, wantLimit: 16},
		{name: "lowered declared too large", path: "/tiny", size: 3, wantCode: 413},
		{name: "negative means default", path: "/negative", size: 9, wantCode: 413},
		{name: "max int64 declared", path: "/unlimited", size: 100, wantCode: 200, wantCalled: true},
		{name: "max int64 streaming", path: "/unlimited", size: 100, unknownLen: true, wantCode: 200, wantCalled: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			called, gotLimit := false, int64(0)
			h := httpmw.LimitBodyFunc(8, limit, nil)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				called = true
				got, err := io.ReadAll(r.Body)
				if maxErr, ok := errors.AsType[*http.MaxBytesError](err); ok {
					gotLimit = maxErr.Limit
					w.WriteHeader(http.StatusRequestEntityTooLarge)
					return
				}
				if err != nil || len(got) != tt.size {
					t.Errorf("read %d bytes, err %v, want %d", len(got), err, tt.size)
				}
			}))
			r := newRequest(t, http.MethodPost, tt.path, strings.NewReader(strings.Repeat("x", tt.size)))
			if tt.unknownLen {
				r.ContentLength = -1
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != tt.wantCode || called != tt.wantCalled || gotLimit != tt.wantLimit {
				t.Errorf("code=%d called=%v limit=%d, want %d %v %d", w.Code, called, gotLimit, tt.wantCode, tt.wantCalled, tt.wantLimit)
			}
		})
	}
}

func TestLimitBodyFuncCustomErrorWriter(t *testing.T) {
	t.Parallel()
	h := httpmw.LimitBodyFunc(1, func(*http.Request) int64 { return 0 },
		func(w http.ResponseWriter, _ *http.Request, _ int) { w.WriteHeader(http.StatusBadRequest) },
	)(http.NotFoundHandler())
	w := httptest.NewRecorder()
	h.ServeHTTP(w, newRequest(t, http.MethodPost, "/", strings.NewReader("too long")))
	if w.Code != http.StatusBadRequest {
		t.Errorf("code = %d, want 400", w.Code)
	}
}

func TestLimitBodyFuncPanics(t *testing.T) {
	t.Parallel()
	zero := func(*http.Request) int64 { return 0 }
	tests := []struct {
		name  string
		n     int64
		limit func(*http.Request) int64
	}{
		{name: "zero default", n: 0, limit: zero},
		{name: "negative default", n: -1, limit: zero},
		{name: "nil function", n: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			defer func() {
				if recover() == nil {
					t.Error("LimitBodyFunc did not panic")
				}
			}()
			httpmw.LimitBodyFunc(tt.n, tt.limit, nil)
		})
	}
}

func TestLimitBodyPanicsOnNonPositive(t *testing.T) {
	t.Parallel()
	for _, n := range []int64{0, -1} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("LimitBody(%d) did not panic", n)
				}
			}()
			httpmw.LimitBody(n, nil)
		}()
	}
}
