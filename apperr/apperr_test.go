package apperr_test

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"testing"

	"github.com/aurimasniekis/go-x/apperr"
)

func TestCodeOf(t *testing.T) {
	t.Parallel()

	base := apperr.New(apperr.CodeNotFound, "no such widget")
	tests := []struct {
		name string
		err  error
		want apperr.Code
	}{
		{"nil", nil, ""},
		{"plain", errors.New("boom"), apperr.CodeInternal},
		{"direct", base, apperr.CodeNotFound},
		{"fmt wrapped", fmt.Errorf("load: %w", base), apperr.CodeNotFound},
		{"twice wrapped", fmt.Errorf("a: %w", fmt.Errorf("b: %w", base)), apperr.CodeNotFound},
		{"outer wins", apperr.Wrap(apperr.CodeUnavailable, base, "backend down"), apperr.CodeUnavailable},
		{"empty code defers inward", &apperr.Error{Message: "context only", Err: base}, apperr.CodeNotFound},
		{"empty code without inner", &apperr.Error{Message: "nothing"}, apperr.CodeInternal},
		{"empty code over plain", &apperr.Error{Err: fs.ErrNotExist}, apperr.CodeInternal},
		{"nil pointer in chain", fmt.Errorf("x: %w", (*apperr.Error)(nil)), apperr.CodeInternal},
		{"joined", errors.Join(errors.New("other"), base), apperr.CodeNotFound},
		{"join skips empty-code sibling", errors.Join(&apperr.Error{Err: errors.New("x")}, base), apperr.CodeNotFound},
		{"canceled", context.Canceled, apperr.CodeCanceled},
		{"wrapped canceled", fmt.Errorf("query: %w", context.Canceled), apperr.CodeCanceled},
		{"deadline", context.DeadlineExceeded, apperr.CodeDeadlineExceeded},
		{"classified canceled", apperr.Wrap(apperr.CodeUnavailable, context.Canceled, "x"), apperr.CodeUnavailable},
		{"empty code over canceled", &apperr.Error{Err: context.Canceled}, apperr.CodeCanceled},
		{"custom code", apperr.New("reauth_required", "sign in again"), "reauth_required"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := apperr.CodeOf(tt.err); got != tt.want {
				t.Errorf("CodeOf() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestErrorString(t *testing.T) {
	t.Parallel()

	cause := errors.New("disk full")
	tests := []struct {
		name string
		err  *apperr.Error
		want string
	}{
		{"message", apperr.New(apperr.CodeConflict, "name %q taken", "web"), `name "web" taken`},
		{"message and cause", apperr.Wrap(apperr.CodeUnavailable, cause, "storage unavailable"), "storage unavailable: disk full"},
		{"code only", &apperr.Error{Code: apperr.CodeForbidden}, "forbidden"},
		{"code and cause", &apperr.Error{Code: apperr.CodeInternal, Err: cause}, "internal_error: disk full"},
		{"cause only", &apperr.Error{Err: cause}, "disk full"},
		{"empty", &apperr.Error{}, "apperr: unclassified error"},
		{"nil", nil, "apperr: <nil>"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := tt.err.Error(); got != tt.want {
				t.Errorf("Error() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestWrapKeepsCause(t *testing.T) {
	t.Parallel()

	err := apperr.Wrap(apperr.CodeNotFound, fs.ErrNotExist, "no config")
	if !errors.Is(err, fs.ErrNotExist) {
		t.Error("errors.Is does not see the cause")
	}
	if got, ok := errors.AsType[*apperr.Error](fmt.Errorf("x: %w", err)); !ok || got != err {
		t.Errorf("errors.AsType = %v, %v", got, ok)
	}
	noCause := apperr.Wrap(apperr.CodeNotFound, nil, "gone")
	if noCause.Unwrap() != nil {
		t.Error("Wrap(nil) has a cause")
	}
}
