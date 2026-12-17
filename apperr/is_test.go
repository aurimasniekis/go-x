package apperr_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/aurimasniekis/go-x/apperr"
)

func TestSentinels(t *testing.T) {
	t.Parallel()

	sentinels := []struct {
		code apperr.Code
		err  *apperr.Error
	}{
		{apperr.CodeInvalid, apperr.ErrInvalid},
		{apperr.CodeNotFound, apperr.ErrNotFound},
		{apperr.CodeAlreadyExists, apperr.ErrAlreadyExists},
		{apperr.CodeConflict, apperr.ErrConflict},
		{apperr.CodePrecondition, apperr.ErrPrecondition},
		{apperr.CodePreconditionRequired, apperr.ErrPreconditionRequired},
		{apperr.CodeUnauthenticated, apperr.ErrUnauthenticated},
		{apperr.CodeReauthRequired, apperr.ErrReauthRequired},
		{apperr.CodeMFARequired, apperr.ErrMFARequired},
		{apperr.CodeForbidden, apperr.ErrForbidden},
		{apperr.CodeRateLimited, apperr.ErrRateLimited},
		{apperr.CodeTooLarge, apperr.ErrTooLarge},
		{apperr.CodeUnavailable, apperr.ErrUnavailable},
		{apperr.CodeCanceled, apperr.ErrCanceled},
		{apperr.CodeDeadlineExceeded, apperr.ErrDeadlineExceeded},
		{apperr.CodeInternal, apperr.ErrInternal},
	}
	for _, tt := range sentinels {
		t.Run(string(tt.code), func(t *testing.T) {
			t.Parallel()

			if tt.err.Code != tt.code {
				t.Fatalf("sentinel code = %q, want %q", tt.err.Code, tt.code)
			}
			built := fmt.Errorf("handle: %w", apperr.New(tt.code, "some %s", "message"))
			if !errors.Is(built, tt.err) {
				t.Errorf("errors.Is(%v, sentinel) = false", built)
			}
			if !errors.Is(apperr.Wrap(tt.code, errors.New("cause"), "x"), tt.err) {
				t.Error("wrapped error does not match its sentinel")
			}
			for _, other := range sentinels {
				if other.code != tt.code && errors.Is(built, other.err) {
					t.Errorf("%q matches the %q sentinel", tt.code, other.code)
				}
			}
		})
	}
}

func TestErrorIs(t *testing.T) {
	t.Parallel()

	var nilErr *apperr.Error
	tests := []struct {
		name   string
		err    error
		target error
		want   bool
	}{
		{"same code", apperr.New(apperr.CodeNotFound, "x"), apperr.ErrNotFound, true},
		{"other code", apperr.New(apperr.CodeNotFound, "x"), apperr.ErrConflict, false},
		{"custom code", apperr.New("custom", "x"), &apperr.Error{Code: "custom"}, true},
		{"target message ignored", apperr.New(apperr.CodeNotFound, "x"), apperr.New(apperr.CodeNotFound, "y"), true},
		{"empty code", &apperr.Error{Message: "x"}, &apperr.Error{Message: "y"}, false},
		{"non-apperr target", apperr.New(apperr.CodeNotFound, "x"), errors.New("not found"), false},
		{"nil target", apperr.New(apperr.CodeNotFound, "x"), nil, false},
		{"nil typed target", apperr.New(apperr.CodeNotFound, "x"), nilErr, false},
		{"nil receiver", nilErr, apperr.ErrNotFound, false},
		{"wrapped by fmt", fmt.Errorf("a: %w", apperr.New(apperr.CodeForbidden, "x")), apperr.ErrForbidden, true},
		{"inner code matches too", apperr.Wrap(apperr.CodeInternal, apperr.New(apperr.CodeNotFound, "x"), "y"), apperr.ErrNotFound, true},
		{"plain error", errors.New("boom"), apperr.ErrInternal, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := errors.Is(tt.err, tt.target); got != tt.want {
				t.Errorf("errors.Is = %v, want %v", got, tt.want)
			}
		})
	}
}
