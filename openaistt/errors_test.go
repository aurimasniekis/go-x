package openaistt_test

import (
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/openaistt"
	"github.com/aurimasniekis/go-x/speech"
)

func TestErrorMapping(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		status int
		body   string
		want   error
		fatal  bool
	}{
		{"invalid key", 401, `{"error":{"message":"Incorrect API key","type":"invalid_request_error","code":"invalid_api_key"}}`, speech.ErrUnauthorized, true},
		{"forbidden", 403, `{"error":{"message":"no access","type":"permission_error"}}`, speech.ErrUnauthorized, true},
		{"quota on 429", 429, `{"error":{"message":"You exceeded your current quota","type":"insufficient_quota","code":"insufficient_quota"}}`, speech.ErrQuotaExceeded, true},
		{"payment", 402, `{}`, speech.ErrQuotaExceeded, true},
		{"rate limit", 429, `{"error":{"message":"slow down","type":"requests","code":"rate_limit_exceeded"}}`, speech.ErrRateLimited, false},
		{"bare 429", 429, `busy`, speech.ErrRateLimited, false},
		{"invalid request", 400, `{"error":{"message":"Unsupported file","type":"invalid_request_error","code":null}}`, speech.ErrInvalidRequest, true},
		{"model not found", 404, `{"error":{"message":"model not found","code":"model_not_found"}}`, speech.ErrInvalidRequest, true},
		{"too large", 413, `{"error":"too big"}`, speech.ErrInvalidRequest, true},
		{"timeout", 408, `{}`, speech.ErrUnavailable, false},
		{"server", 503, `oops`, speech.ErrUnavailable, false},
		{"server error type", 500, `{"error":{"message":"boom","type":"server_error"}}`, speech.ErrUnavailable, false},
		{"whisper.cpp", 500, `{"error":"failed to process audio"}`, speech.ErrUnavailable, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			cl := newClient(t, serve(t, status(tc.status, tc.body)), openaistt.WithName("groq"))
			_, err := cl.Transcribe(t.Context(), loud(1600))
			var pe *speech.ProviderError
			if !errors.As(err, &pe) || pe.Provider != "groq" || pe.Status != tc.status {
				t.Fatalf("error %v is not a groq ProviderError with status %d", err, tc.status)
			}
			if !errors.Is(err, tc.want) {
				t.Errorf("%v does not match %v", err, tc.want)
			}
			if speech.IsFatal(err) != tc.fatal || speech.IsTemporary(err) == tc.fatal {
				t.Errorf("fatal=%v temporary=%v, want fatal=%v", speech.IsFatal(err), speech.IsTemporary(err), tc.fatal)
			}
		})
	}
}

func TestErrorDetails(t *testing.T) {
	t.Parallel()
	cl := newClient(t, serve(t, status(401, `{"error":{"message":"Incorrect API key provided","type":"invalid_request_error","code":"invalid_api_key"}}`)))
	_, err := cl.Transcribe(t.Context(), loud(1600))
	var pe *speech.ProviderError
	if !errors.As(err, &pe) || pe.Code != "invalid_api_key" || pe.Message != "Incorrect API key provided" {
		t.Errorf("error = %#v", pe)
	}
}

func TestConnectionRefused(t *testing.T) {
	t.Parallel()
	srv := serve(t, status(200, "{}"))
	cl := newClient(t, srv)
	srv.Close()
	_, err := cl.Transcribe(t.Context(), loud(1600))
	if !errors.Is(err, speech.ErrUnavailable) || !speech.IsTemporary(err) {
		t.Errorf("err = %v", err)
	}
}

// TestKeyNeverLeaks checks that the key is removed from errors even when the
// server echoes it, and from everything a Client prints.
func TestKeyNeverLeaks(t *testing.T) {
	t.Parallel()
	srv := serve(t, status(401, `{"error":{"message":"Incorrect API key provided: `+testKey+`","code":"invalid_api_key"}}`))
	var logs strings.Builder
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	cl := newClient(t, srv, openaistt.WithLogger(logger))
	_, err := cl.Transcribe(t.Context(), loud(1600))
	if err == nil {
		t.Fatal("no error")
	}
	var pe *speech.ProviderError
	if !errors.As(err, &pe) {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(err.Error(), testKey) || strings.Contains(pe.Message, testKey) {
		t.Errorf("key in error: %v", err)
	}
	logger.Info("client", "client", cl)
	for _, s := range []string{
		fmt.Sprint(cl), fmt.Sprintf("%v %+v %#v %s %q", cl, cl, cl, cl, cl), logs.String(),
	} {
		if strings.Contains(s, testKey) {
			t.Errorf("key in output %q", s)
		}
	}
	if !strings.Contains(logs.String(), "base_url") || !strings.Contains(logs.String(), "transcribe") {
		t.Errorf("logs = %q", logs.String())
	}
}

func TestTransportErrorScrubbed(t *testing.T) {
	t.Parallel()
	srv := serve(t, status(200, "{}"))
	cl, err := openaistt.New(testKey, openaistt.WithBaseURL(srv.URL+"/"+testKey))
	if err != nil {
		t.Fatal(err)
	}
	srv.Close()
	_, err = cl.Transcribe(t.Context(), loud(1600))
	if err == nil || strings.Contains(err.Error(), testKey) {
		t.Errorf("err = %v", err)
	}
}
