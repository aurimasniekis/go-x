package apperr_test

import (
	"net/http"
	"testing"

	"github.com/aurimasniekis/go-x/apperr"
)

func TestHTTPStatus(t *testing.T) {
	t.Parallel()

	tests := []struct {
		code apperr.Code
		want int
	}{
		{apperr.CodeInvalid, http.StatusUnprocessableEntity},
		{apperr.CodeNotFound, http.StatusNotFound},
		{apperr.CodeAlreadyExists, http.StatusConflict},
		{apperr.CodeConflict, http.StatusConflict},
		{apperr.CodePrecondition, http.StatusPreconditionFailed},
		{apperr.CodePreconditionRequired, http.StatusPreconditionRequired},
		{apperr.CodeUnauthenticated, http.StatusUnauthorized},
		{apperr.CodeReauthRequired, http.StatusUnauthorized},
		{apperr.CodeMFARequired, http.StatusUnauthorized},
		{apperr.CodeForbidden, http.StatusForbidden},
		{apperr.CodeRateLimited, http.StatusTooManyRequests},
		{apperr.CodeTooLarge, http.StatusRequestEntityTooLarge},
		{apperr.CodeUnavailable, http.StatusServiceUnavailable},
		{apperr.CodeCanceled, 499},
		{apperr.CodeDeadlineExceeded, http.StatusGatewayTimeout},
		{apperr.CodeInternal, http.StatusInternalServerError},
		{"", http.StatusInternalServerError},
		{"session_expired", http.StatusBadRequest},
	}
	for _, tt := range tests {
		t.Run(string(tt.code), func(t *testing.T) {
			t.Parallel()
			if got := apperr.HTTPStatus(tt.code); got != tt.want {
				t.Errorf("HTTPStatus(%q) = %d, want %d", tt.code, got, tt.want)
			}
		})
	}
}

func TestCodeForStatus(t *testing.T) {
	t.Parallel()

	tests := []struct {
		status int
		want   apperr.Code
	}{
		{0, ""},
		{http.StatusOK, ""},
		{http.StatusFound, ""},
		{http.StatusBadRequest, apperr.CodeInvalid},
		{http.StatusUnprocessableEntity, apperr.CodeInvalid},
		{http.StatusUnauthorized, apperr.CodeUnauthenticated},
		{http.StatusForbidden, apperr.CodeForbidden},
		{http.StatusNotFound, apperr.CodeNotFound},
		{http.StatusConflict, apperr.CodeConflict},
		{http.StatusPreconditionFailed, apperr.CodePrecondition},
		{http.StatusPreconditionRequired, apperr.CodePreconditionRequired},
		{http.StatusRequestEntityTooLarge, apperr.CodeTooLarge},
		{http.StatusTooManyRequests, apperr.CodeRateLimited},
		{499, apperr.CodeCanceled},
		{http.StatusInternalServerError, apperr.CodeInternal},
		{http.StatusBadGateway, apperr.CodeInternal},
		{http.StatusServiceUnavailable, apperr.CodeUnavailable},
		{http.StatusGatewayTimeout, apperr.CodeDeadlineExceeded},
		{799, apperr.CodeInternal},
		{http.StatusMethodNotAllowed, "method_not_allowed"},
		{http.StatusUnsupportedMediaType, "unsupported_media_type"},
		{http.StatusTeapot, "i_m_a_teapot"},
		{http.StatusRequestURITooLong, "request_uri_too_long"},
		{460, apperr.CodeInvalid},
	}
	for _, tt := range tests {
		t.Run(http.StatusText(tt.status), func(t *testing.T) {
			t.Parallel()
			if got := apperr.CodeForStatus(tt.status); got != tt.want {
				t.Errorf("CodeForStatus(%d) = %q, want %q", tt.status, got, tt.want)
			}
		})
	}
}

// TestStatusRoundTrip checks that every built-in code survives a trip to
// its status and back, except the codes that share a status.
// TestStatusOwnCodes documents that a custom code equal to a 4xx reason
// phrase in snake case maps to that status.
func TestStatusOwnCodes(t *testing.T) {
	t.Parallel()

	for code, want := range map[apperr.Code]int{"gone": 410, "locked": 423, "payment_required": 402} {
		if got := apperr.HTTPStatus(code); got != want {
			t.Errorf("HTTPStatus(%q) = %d, want %d", code, got, want)
		}
	}
	if got := apperr.HTTPStatus(apperr.CodeForStatus(400)); got != 422 {
		t.Errorf("400 comes back as %d, want 422 as documented", got)
	}
	if got := apperr.HTTPStatus(apperr.CodeForStatus(502)); got != 500 {
		t.Errorf("502 comes back as %d, want 500 as documented", got)
	}
}

func TestStatusRoundTrip(t *testing.T) {
	t.Parallel()

	codes := []apperr.Code{
		apperr.CodeInvalid, apperr.CodeNotFound, apperr.CodeConflict, apperr.CodePrecondition,
		apperr.CodePreconditionRequired, apperr.CodeUnauthenticated, apperr.CodeForbidden,
		apperr.CodeRateLimited, apperr.CodeTooLarge, apperr.CodeUnavailable, apperr.CodeCanceled,
		apperr.CodeDeadlineExceeded, apperr.CodeInternal,
	}
	for _, c := range codes {
		if got := apperr.CodeForStatus(apperr.HTTPStatus(c)); got != c {
			t.Errorf("CodeForStatus(HTTPStatus(%q)) = %q", c, got)
		}
	}
	// Every status with text: 4xx codes map back to their status (except
	// 400 and 422, which share invalid, and 409), 5xx ones to the family.
	for s := 400; s < 600; s++ {
		if http.StatusText(s) == "" {
			continue
		}
		got := apperr.HTTPStatus(apperr.CodeForStatus(s))
		want := s
		switch {
		case s == 400:
			want = 422
		case s >= 500 && s != 503 && s != 504:
			want = 500
		}
		if got != want {
			t.Errorf("HTTPStatus(CodeForStatus(%d)) = %d, want %d", s, got, want)
		}
	}
	if got := apperr.CodeForStatus(apperr.HTTPStatus(apperr.CodeAlreadyExists)); got != apperr.CodeConflict {
		t.Errorf("already_exists comes back as %q, want conflict", got)
	}
}
