package httpmw_test

import (
	"errors"
	"io"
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
