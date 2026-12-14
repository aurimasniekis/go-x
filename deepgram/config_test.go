package deepgram_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/deepgram"
	"github.com/aurimasniekis/go-x/speech"
)

var errCanceled = context.Canceled

func contextWithCancel(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithCancel(ctx)
}

func TestNewValidation(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		key  string
		opts []deepgram.Option
		ok   bool
	}{
		{"defaults", "k", nil, true},
		{"empty key", "  ", nil, false},
		{"empty model", "k", []deepgram.Option{deepgram.WithModel(" ")}, false},
		{"bad rate", "k", []deepgram.Option{deepgram.WithSampleRate(0)}, false},
		{"negative endpointing", "k", []deepgram.Option{deepgram.WithEndpointing(-time.Second)}, false},
		{"short utterance end", "k", []deepgram.Option{deepgram.WithUtteranceEnd(500 * time.Millisecond)}, false},
		{"negative utterance end", "k", []deepgram.Option{deepgram.WithUtteranceEnd(-time.Second)}, false},
		{"utterance end off", "k", []deepgram.Option{deepgram.WithUtteranceEnd(0)}, true},
		{"base url without host", "k", []deepgram.Option{deepgram.WithBaseURL("/v1")}, false},
		{"base url scheme", "k", []deepgram.Option{deepgram.WithBaseURL("ftp://example.com")}, false},
		{"ws base url", "k", []deepgram.Option{deepgram.WithBaseURL("wss://example.com/proxy/")}, true},
		{"logger and clock", "k", []deepgram.Option{deepgram.WithLogger(slog.New(slog.DiscardHandler)), deepgram.WithFlushTimeout(time.Second)}, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := deepgram.New(tc.key, tc.opts...)
			if (err == nil) != tc.ok {
				t.Fatalf("New = %v, want ok=%v", err, tc.ok)
			}
			if err != nil && !errors.Is(err, speech.ErrInvalidOption) {
				t.Errorf("error %v does not wrap ErrInvalidOption", err)
			}
		})
	}
}

// TestKeyIsRedacted: no way of printing a Client, or of reading the logs of a
// stream, reveals the key.
func TestKeyIsRedacted(t *testing.T) {
	t.Parallel()
	var logs bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	srv := serve(t, listen(t, &recorder{}, nil))
	c := newClient(t, srv, deepgram.WithLogger(logger))
	outputs := []string{
		fmt.Sprint(c), fmt.Sprintf("%v %+v %#v %s %q %d", c, c, c, c, c, c), c.String(), c.GoString(),
	}
	var slogOut bytes.Buffer
	slog.New(slog.NewJSONHandler(&slogOut, nil)).Info("client", "c", c)
	outputs = append(outputs, slogOut.String())

	s, err := c.Recognize(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	_ = s.Write(t.Context(), frame())
	_ = s.CloseSend(t.Context())
	_, _ = events(t, s)
	_ = s.Close()
	outputs = append(outputs, logs.String())
	for _, o := range outputs {
		if strings.Contains(o, testKey) {
			t.Errorf("the key leaked into %q", o)
		}
	}
	if !strings.Contains(fmt.Sprint(c), "[REDACTED]") || !strings.Contains(slogOut.String(), "base_url") {
		t.Errorf("print = %q, slog = %q", fmt.Sprint(c), slogOut.String())
	}
	if !strings.Contains(logs.String(), "recognition connected") {
		t.Errorf("no debug log: %q", logs.String())
	}
	var zero deepgram.Client
	slogOut.Reset()
	slog.New(slog.NewJSONHandler(&slogOut, nil)).Info("client", "c", zero)
	if !strings.Contains(slogOut.String(), "deepgram") {
		t.Errorf("zero client logs %q", slogOut.String())
	}
}
