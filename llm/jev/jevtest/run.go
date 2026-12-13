package jevtest

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/aurimasniekis/go-x/llm/core"
	"github.com/aurimasniekis/go-x/llm/jev"
)

type mood string

const (
	calm  mood = "calm"
	angry mood = "angry"
)

// Run is a conformance suite for a configured client: it starts a [Server],
// asks newClient for a client that talks to it with [APIKey], and checks
// the behavior callers rely on: typed answers of every question type,
// request encoding, error classification and the typed validation error.
// Use it when you wrap or reconfigure the client (a custom HTTP client, a
// proxy base URL) to make sure nothing on the way changes the protocol.
//
// The client must try a call at most once or retry quickly: Run does not
// script transient failures.
func Run(t *testing.T, newClient func(t *testing.T, s *Server) *jev.Client) {
	t.Helper()
	setup := func(t *testing.T) (*Server, *jev.Client) {
		t.Helper()
		s := NewServer(t)
		return s, newClient(t, s)
	}

	t.Run("answers", func(t *testing.T) {
		s, c := setup(t)
		tone := jev.Choice("tone", "What is the tone?", jev.Opt(calm, "neutral"), jev.Opt(angry, "upset"))
		urg := jev.Score("urgency", "How urgent?", "low", "medium", "high")
		bill := jev.Noul("billing", "Is this about billing?")
		s.Enqueue(OK("jev-1.0.0", 120, 12, map[string]Answer{
			"tone":    Choice("angry", 0.9, map[string]float64{"angry": 0.8, "calm": 0.2}),
			"urgency": Score(1.7, 0.55, []string{"low", "medium", "high"}, []float64{0.1, 0.1, 0.8}),
			"billing": Noul(0.98),
		}))
		res, err := c.Decide(t.Context(), jev.Text("charged twice"), tone, urg, bill)
		if err != nil {
			t.Fatalf("Decide: %v", err)
		}
		if ta, err := tone.Answer(res); err != nil || ta.Value != angry || ta.Probability(calm) != 0.2 {
			t.Errorf("tone = %+v, %v", ta, err)
		}
		if ua, err := urg.Answer(res); err != nil || ua.Score != 1.7 || len(ua.Levels) != 3 {
			t.Errorf("urgency = %+v, %v", ua, err)
		}
		if ba, err := bill.Answer(res); err != nil || ba.Probability != 0.98 {
			t.Errorf("billing = %+v, %v", ba, err)
		}
		if res.Usage.Input == nil || *res.Usage.Input != 120 || res.Model != "jev-1.0.0" {
			t.Errorf("usage = %+v, model %q", res.Usage, res.Model)
		}
		calls := s.Calls()
		if len(calls) != 1 || len(calls[0].Questions) != 3 || calls[0].Questions["tone"].Type != "choice" {
			t.Errorf("server saw %+v", calls)
		}
	})

	t.Run("default answers", func(t *testing.T) {
		_, c := setup(t)
		tone := jev.Choice("tone", "?", jev.Opt(calm, ""), jev.Opt(angry, ""))
		res, err := c.Decide(t.Context(), jev.Lines("a", "b"), tone)
		if err != nil {
			t.Fatalf("Decide: %v", err)
		}
		if a, err := tone.Answer(res); err != nil || a.Probability(calm) != 0.5 {
			t.Errorf("answer = %+v, %v", a, err)
		}
	})

	t.Run("models", func(t *testing.T) {
		_, c := setup(t)
		got, err := c.Models(t.Context())
		if err != nil || len(got) == 0 {
			t.Errorf("Models = %+v, %v", got, err)
		}
	})

	t.Run("canceled", func(t *testing.T) {
		_, c := setup(t)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, err := c.Decide(ctx, jev.Text("x"), jev.Noul("q", "?")); !errors.Is(err, core.ErrCanceled) {
			t.Errorf("canceled: %v, want ErrCanceled", err)
		}
	})

	t.Run("errors", func(t *testing.T) {
		s, c := setup(t)
		q := jev.Noul("q", "?")
		s.Enqueue(Fail(http.StatusUnauthorized, "Invalid API key"))
		if _, err := c.Decide(t.Context(), jev.Text("x"), q); !errors.Is(err, core.ErrAuthentication) {
			t.Errorf("401: %v, want ErrAuthentication", err)
		}
		s.Enqueue(Invalid([]any{"body", "state"}, "Field required", "missing"))
		_, err := c.Decide(t.Context(), jev.Text("x"), q)
		var ve *jev.ValidationError
		if !errors.Is(err, core.ErrInvalidRequest) || !errors.As(err, &ve) || ve.Issues[0].Loc != "body.state" {
			t.Errorf("422: %v, want ValidationError", err)
		}
		s.Enqueue(Fail(http.StatusBadRequest, "max_tokens_exceeded"))
		if _, err := c.Decide(t.Context(), jev.Text("x"), q); !errors.Is(err, core.ErrContextLength) {
			t.Errorf("max tokens: %v, want ErrContextLength", err)
		}
	})
}
