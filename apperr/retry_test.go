package apperr_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/apperr"
)

func TestWithRetryAfterHeader(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		d    time.Duration
		pw   apperr.ProblemWriter
		want string
	}{
		{name: "whole seconds", d: 30 * time.Second, want: "30"},
		{name: "rounds up", d: 1500 * time.Millisecond, want: "2"},
		{name: "wins over default", d: time.Second, pw: apperr.ProblemWriter{RetryAfter: time.Minute}, want: "1"},
		{name: "zero sends none", d: 0, want: ""},
		{name: "negative uses default", d: -time.Second, pw: apperr.ProblemWriter{RetryAfter: time.Minute}, want: "60"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			rec := httptest.NewRecorder()
			r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
			if err := tt.pw.Write(rec, r, apperr.ErrRateLimited.WithRetryAfter(tt.d)); err != nil {
				t.Fatal(err)
			}
			if rec.Code != http.StatusTooManyRequests {
				t.Errorf("status = %d, want 429", rec.Code)
			}
			if got := rec.Header().Get("Retry-After"); got != tt.want {
				t.Errorf("Retry-After = %q, want %q", got, tt.want)
			}
		})
	}
	t.Cleanup(func() {
		if got := apperr.ErrRateLimited.RetryAfter; got != 0 {
			t.Errorf("ErrRateLimited.RetryAfter = %v, want 0", got)
		}
	})
}

func TestWithRetryAfterCopies(t *testing.T) {
	t.Parallel()

	cause := errors.New("bucket empty")
	orig := &apperr.Error{
		Code:       apperr.CodeRateLimited,
		Message:    "slow down",
		Fields:     []apperr.FieldError{{Field: "a", Message: "b"}},
		RetryAfter: time.Second,
		Err:        cause,
	}
	got := orig.WithRetryAfter(time.Minute)
	if got == orig {
		t.Fatal("WithRetryAfter returned the original")
	}
	if got.RetryAfter != time.Minute || got.Code != orig.Code || got.Message != orig.Message {
		t.Errorf("copy = %#v", got)
	}
	if !errors.Is(got, cause) || !errors.Is(got, apperr.ErrRateLimited) {
		t.Error("copy does not match the cause and the code sentinel")
	}
	got.Fields[0].Field = "changed"
	if orig.RetryAfter != time.Second || orig.Fields[0].Field != "a" {
		t.Errorf("original changed: %#v", orig)
	}
}

func TestWithRetryAfterNil(t *testing.T) {
	t.Parallel()

	var e *apperr.Error
	if got := e.WithRetryAfter(time.Second); got != nil {
		t.Errorf("WithRetryAfter on nil = %#v, want nil", got)
	}
}
