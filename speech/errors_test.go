package speech_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/speech"
)

func TestProviderErrorClasses(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		err       error
		is        error
		fatal     bool
		temporary bool
	}{
		{"401", &speech.ProviderError{Status: http.StatusUnauthorized}, speech.ErrUnauthorized, true, false},
		{"403", &speech.ProviderError{Status: http.StatusForbidden}, speech.ErrUnauthorized, true, false},
		{"402", &speech.ProviderError{Status: http.StatusPaymentRequired}, speech.ErrQuotaExceeded, true, false},
		{"429", &speech.ProviderError{Status: http.StatusTooManyRequests}, speech.ErrRateLimited, false, true},
		{"503", &speech.ProviderError{Status: http.StatusServiceUnavailable}, speech.ErrUnavailable, false, true},
		{"400", &speech.ProviderError{Status: http.StatusBadRequest}, speech.ErrInvalidRequest, true, false},
		{"explicit cause wins", &speech.ProviderError{Status: 500, Err: speech.ErrQuotaExceeded}, speech.ErrQuotaExceeded, true, false},
		{"wrapped", fmt.Errorf("open: %w", &speech.ProviderError{Err: speech.ErrSessionEnded}), speech.ErrSessionEnded, false, true},
		{"unclassified", errors.New("connection reset"), nil, false, true},
		{"closed", speech.ErrClosed, speech.ErrClosed, false, false},
		{"canceled", context.Canceled, context.Canceled, false, false},
		{"deadline", fmt.Errorf("x: %w", context.DeadlineExceeded), context.DeadlineExceeded, false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if tt.is != nil && !errors.Is(tt.err, tt.is) {
				t.Errorf("errors.Is(%v, %v) = false", tt.err, tt.is)
			}
			if got := speech.IsFatal(tt.err); got != tt.fatal {
				t.Errorf("IsFatal = %v", got)
			}
			if got := speech.IsTemporary(tt.err); got != tt.temporary {
				t.Errorf("IsTemporary = %v", got)
			}
		})
	}
	if speech.IsFatal(nil) || speech.IsTemporary(nil) {
		t.Error("nil is neither fatal nor temporary")
	}
}

func TestProviderErrorMessage(t *testing.T) {
	t.Parallel()
	e := &speech.ProviderError{Provider: "acme", Status: 401, Code: "auth_error", Message: "bad key"}
	if got, want := e.Error(), "speech acme: status 401: auth_error: bad key"; got != want {
		t.Errorf("Error = %q, want %q", got, want)
	}
	if got := (&speech.ProviderError{Err: speech.ErrUnavailable}).Error(); !strings.Contains(got, "unavailable") {
		t.Errorf("Error = %q", got)
	}
	if (&speech.ProviderError{}).Unwrap() != nil {
		t.Error("empty ProviderError has a cause")
	}
}

func TestEventKindString(t *testing.T) {
	t.Parallel()
	for k, want := range map[speech.EventKind]string{
		speech.SpeechStarted: "speech_started", speech.Partial: "partial", speech.Final: "final", 0: "unknown",
	} {
		if k.String() != want {
			t.Errorf("%d = %q, want %q", k, k.String(), want)
		}
	}
}
