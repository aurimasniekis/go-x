package elevenlabs_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/coder/websocket"

	"github.com/aurimasniekis/go-x/audio"
	"github.com/aurimasniekis/go-x/elevenlabs"
	"github.com/aurimasniekis/go-x/speech"
	"github.com/aurimasniekis/go-x/speech/speechtest"
)

func TestHandshakeErrors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		status int
		body   string
		want   error
		fatal  bool
	}{
		{"invalid key", 401, `{"detail":{"status":"invalid_api_key","message":"Invalid API key"}}`, speech.ErrUnauthorized, true},
		{"forbidden", 403, `{"detail":"nope"}`, speech.ErrUnauthorized, true},
		{"quota on 401", 401, `{"detail":{"status":"quota_exceeded","message":"You have 0 credits remaining"}}`, speech.ErrQuotaExceeded, true},
		{"payment", 402, `{}`, speech.ErrQuotaExceeded, true},
		{"rate limit", 429, `{"detail":{"status":"too_many_concurrent_requests","message":"slow down"}}`, speech.ErrRateLimited, false},
		{"system busy", 429, `{"detail":{"status":"system_busy"}}`, speech.ErrRateLimited, false},
		{"validation", 422, `{"detail":[{"msg":"bad voice"}]}`, speech.ErrInvalidRequest, true},
		{"server", 503, `oops`, speech.ErrUnavailable, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := serve(t, status(tc.status, tc.body))
			cl := newClient(t, srv)

			check := func(what string, err error) {
				t.Helper()
				var pe *speech.ProviderError
				if !errors.As(err, &pe) || pe.Provider != "elevenlabs" {
					t.Fatalf("%s: error %v is not an elevenlabs ProviderError", what, err)
				}
				if !errors.Is(err, tc.want) {
					t.Errorf("%s: %v does not match %v", what, err, tc.want)
				}
				if speech.IsFatal(err) != tc.fatal || speech.IsTemporary(err) == tc.fatal {
					t.Errorf("%s: fatal=%v temporary=%v, want fatal=%v", what, speech.IsFatal(err), speech.IsTemporary(err), tc.fatal)
				}
			}

			_, err := cl.Recognize(t.Context())
			check("Recognize", err)

			s, err := cl.SynthesizeStream(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = s.Close() }()
			check("Write", s.Write(t.Context(), "hello"))
			_, err = collect(t, s)
			check("Chunks", err)

			_, err = cl.Synthesize(t.Context(), "hello")
			check("Synthesize", err)
			_, err = cl.Transcribe(t.Context(), audio.PCM{Rate: 16000, Samples: make([]int16, 160)})
			check("Transcribe", err)
			_, err = cl.Voices(t.Context())
			check("Voices", err)
		})
	}
}

func TestSynthesisStreamFailures(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		act  func(ctx context.Context, c *websocket.Conn)
		want error
	}{
		{"error message", func(ctx context.Context, c *websocket.Conn) {
			sendMsg(ctx, c, map[string]any{"error": "Invalid API key", "code": 1008})
		}, speech.ErrUnauthorized},
		{"quota message", func(ctx context.Context, c *websocket.Conn) {
			sendMsg(ctx, c, map[string]any{"message": "quota exceeded", "error": "quota_exceeded"})
		}, speech.ErrQuotaExceeded},
		{"policy close for quota", func(_ context.Context, c *websocket.Conn) {
			_ = c.Close(websocket.StatusPolicyViolation, "You have exceeded your quota")
		}, speech.ErrQuotaExceeded},
		{"try again later", func(_ context.Context, c *websocket.Conn) {
			_ = c.Close(websocket.StatusTryAgainLater, "busy")
		}, speech.ErrRateLimited},
		{"internal error close", func(_ context.Context, c *websocket.Conn) {
			_ = c.Close(websocket.StatusInternalError, "boom")
		}, speech.ErrUnavailable},
		{"normal close before the text ended", func(_ context.Context, c *websocket.Conn) {
			_ = c.Close(websocket.StatusNormalClosure, "")
		}, speech.ErrUnavailable},
		{"dropped connection", func(_ context.Context, c *websocket.Conn) { _ = c.CloseNow() }, speech.ErrUnavailable},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv := serve(t, wsHandler(t, func(ctx context.Context, _ *http.Request, c *websocket.Conn) {
				if _, err := readMsg(ctx, c); err != nil {
					return
				}
				tc.act(ctx, c)
			}))
			s, err := newClient(t, srv).SynthesizeStream(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = s.Close() }()
			_, err = collect(t, s)
			if !errors.Is(err, tc.want) {
				t.Errorf("Chunks error = %v, want %v", err, tc.want)
			}
		})
	}
}

// A primary that rejects the key hands the audio to the fallback, which is
// what makes speech.Resilient useful with this provider.
func TestResilientFallback(t *testing.T) {
	t.Parallel()
	srv := serve(t, status(401, `{"detail":{"status":"invalid_api_key","message":"bad"}}`))
	fallback := speechtest.NewRecognizer("fallback", speechtest.Session{Steps: []speechtest.Step{
		{Event: speech.Event{Kind: speech.Final, Text: "from fallback"}, OnCloseSend: true},
	}})
	var health []speech.HealthChange
	var mu sync.Mutex
	r, err := speech.NewResilient(newClient(t, srv), speech.WithFallback(fallback), speech.WithReplay(true),
		speech.WithHealth(func(c speech.HealthChange) { mu.Lock(); health = append(health, c); mu.Unlock() }))
	if err != nil {
		t.Fatal(err)
	}
	s, err := r.Recognize(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	if err := s.Write(t.Context(), audio.PCM{Rate: 16000, Samples: make([]int16, 1600)}); err != nil {
		t.Fatal(err)
	}
	if err := s.CloseSend(t.Context()); err != nil {
		t.Fatal(err)
	}
	var texts []string
	for ev, err := range s.Events(t.Context()) {
		if err != nil {
			t.Fatal(err)
		}
		texts = append(texts, ev.Text)
	}
	if fmt.Sprint(texts) != "[from fallback]" {
		t.Errorf("texts = %v", texts)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(health) == 0 || health[0].Provider != "elevenlabs" || health[0].Healthy {
		t.Errorf("health = %+v", health)
	}
}

// The API key must not appear in errors, logs or printed values, even when
// the server echoes it back.
func TestKeyNeverLeaks(t *testing.T) {
	t.Parallel()
	var logs strings.Builder
	var mu sync.Mutex
	logger := slog.New(slog.NewTextHandler(writerFunc(func(p []byte) (int, error) {
		mu.Lock()
		defer mu.Unlock()
		return logs.Write(p)
	}), &slog.HandlerOptions{Level: slog.LevelDebug}))

	srv := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Upgrade") == "websocket" {
			if r.URL.Path == "/v1/speech-to-text/realtime" {
				http.Error(w, "bad key "+r.Header.Get("xi-api-key"), http.StatusUnauthorized)
				return
			}
			c, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			defer func() { _ = c.CloseNow() }()
			ctx := r.Context()
			_, _ = readMsg(ctx, c)
			sendMsg(ctx, c, map[string]any{"error": "invalid key " + r.Header.Get("xi-api-key")})
			_, _, _ = c.Read(ctx)
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
		_ = json.NewEncoder(w).Encode(map[string]any{"detail": map[string]any{
			"status": "invalid_api_key", "message": "key " + r.Header.Get("xi-api-key") + " rejected",
		}})
	}))
	cl := newClient(t, srv, elevenlabs.WithLogger(logger))

	var errs []error
	_, err := cl.Recognize(t.Context())
	errs = append(errs, err)
	_, err = cl.Synthesize(t.Context(), "hi")
	errs = append(errs, err)
	_, err = cl.Voices(t.Context())
	errs = append(errs, err)
	s, err := cl.SynthesizeStream(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = s.Close() }()
	_ = s.Write(t.Context(), "hi")
	_, err = collect(t, s)
	errs = append(errs, err)

	for i, err := range errs {
		if err == nil {
			t.Errorf("call %d: no error", i)
			continue
		}
		if msg := fmt.Sprintf("%v|%+v|%#v", err, err, err); strings.Contains(msg, testKey) {
			t.Errorf("call %d: error leaks the key: %s", i, msg)
		}
	}
	for _, out := range []string{fmt.Sprint(cl), fmt.Sprintf("%+v", cl), fmt.Sprintf("%#v", cl), fmt.Sprintf("%s", cl)} {
		if strings.Contains(out, testKey) {
			t.Errorf("client prints the key: %s", out)
		}
	}
	var attrs strings.Builder
	slog.New(slog.NewTextHandler(&attrs, nil)).Info("client", "client", cl)
	if strings.Contains(attrs.String(), testKey) || !strings.Contains(attrs.String(), "base_url") {
		t.Errorf("LogValue = %s", attrs.String())
	}
	mu.Lock()
	defer mu.Unlock()
	if strings.Contains(logs.String(), testKey) {
		t.Errorf("logs contain the key: %s", logs.String())
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

func TestNewValidation(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		key  string
		opts []elevenlabs.Option
	}{
		{"empty key", " ", nil},
		{"bad rate", "k", []elevenlabs.Option{elevenlabs.WithOutputRate(12345)}},
		{"bad strategy", "k", []elevenlabs.Option{elevenlabs.WithCommitStrategy("sometimes")}},
		{"bad scheme", "k", []elevenlabs.Option{elevenlabs.WithBaseURL("ftp://x")}},
		{"no host", "k", []elevenlabs.Option{elevenlabs.WithBaseURL("/x")}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := elevenlabs.New(tc.key, tc.opts...); !errors.Is(err, speech.ErrInvalidOption) {
				t.Errorf("New = %v, want ErrInvalidOption", err)
			}
		})
	}
	if _, err := elevenlabs.New("k"); err != nil {
		t.Errorf("New with defaults: %v", err)
	}
}

func TestZeroClient(t *testing.T) {
	t.Parallel()
	var cl elevenlabs.Client
	if cl.Name() != "elevenlabs" {
		t.Errorf("Name = %q", cl.Name())
	}
	if _, err := cl.Recognize(t.Context()); !errors.Is(err, speech.ErrInvalidOption) {
		t.Errorf("Recognize = %v", err)
	}
	if _, err := cl.SynthesizeStream(t.Context()); !errors.Is(err, speech.ErrInvalidOption) {
		t.Errorf("SynthesizeStream = %v", err)
	}
	if _, err := cl.Synthesize(t.Context(), "x"); !errors.Is(err, speech.ErrInvalidOption) {
		t.Errorf("Synthesize = %v", err)
	}
	if _, err := cl.Transcribe(t.Context(), audio.PCM{}); !errors.Is(err, speech.ErrInvalidOption) {
		t.Errorf("Transcribe = %v", err)
	}
	if _, err := cl.Voices(t.Context()); !errors.Is(err, speech.ErrInvalidOption) {
		t.Errorf("Voices = %v", err)
	}
	if fmt.Sprint(cl) == "" || cl.LogValue().String() == "" {
		t.Error("zero client does not print")
	}
}
