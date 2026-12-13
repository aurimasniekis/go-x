package router_test

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/llm/core"
	"github.com/aurimasniekis/go-x/llm/router"
)

func TestCanceledContextDoesNotPanic(t *testing.T) {
	t.Parallel()
	a, b := named("a", okStep("a")), named("b", okStep("b"))
	r := newRouter(t, []router.Candidate{{Provider: a}, {Provider: b}})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := r.Generate(ctx, request())
	if !errors.Is(err, context.Canceled) && !errors.Is(err, core.ErrCanceled) {
		t.Errorf("Generate error = %v", err)
	}
	if dec, ok := router.DecisionOf(err); !ok || len(dec.Tried) != 0 {
		t.Errorf("decision = %+v", dec)
	}
	_, err = core.Collect(r.Stream(ctx, request()))
	if err == nil {
		t.Error("Stream: want an error")
	}
}

func TestCanceledBetweenCandidatesKeepsFailover(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	a := named("a", failStep(core.ErrorKindUpstream))
	// The context ends right after the router decides to fail over.
	log := slog.New(cancelHandler{cancel: cancel})
	r := newRouter(t, []router.Candidate{{Provider: a}, {Provider: named("b", okStep("b"))}},
		router.WithLogger(log), router.WithRetry(router.RetryPolicy{MaxAttempts: 1}))
	_, err := r.Generate(ctx, request())
	dec, ok := router.DecisionOf(err)
	if !ok || len(dec.Tried) != 1 {
		t.Fatalf("err = %v, decision = %+v", err, dec)
	}
	if dec.Tried[0].Next != router.NextFailover {
		t.Errorf("Next = %q, want failover", dec.Tried[0].Next)
	}
}

// cancelHandler cancels a context when the router logs a failover.
type cancelHandler struct{ cancel func() }

func (cancelHandler) Enabled(context.Context, slog.Level) bool { return true }
func (h cancelHandler) Handle(_ context.Context, rec slog.Record) error {
	if strings.Contains(rec.Message, "failing over") {
		h.cancel()
	}
	return nil
}
func (h cancelHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h cancelHandler) WithGroup(string) slog.Handler      { return h }

func TestNestedRouterFailsOver(t *testing.T) {
	t.Parallel()
	inner := newRouter(t, []router.Candidate{{Provider: named("x", okStep("x"))}},
		router.WithName("inner"),
		router.WithHealth(healthFunc(func(string) router.Status { return router.Status{Unavailable: true} })))
	outer := newRouter(t, []router.Candidate{{Name: "inner", Provider: inner}, {Provider: named("b", okStep("from b"))}})
	got, err := gen(t, outer)
	if err != nil || got != "from b" {
		t.Fatalf("got %q, err %v", got, err)
	}
}

func TestNoCandidatesMessageHasOnePrefix(t *testing.T) {
	t.Parallel()
	r := newRouter(t, []router.Candidate{{Provider: named("a"), Capabilities: core.Capabilities{Tools: core.No}}})
	req := request()
	req.Tools = []core.Tool{{Name: "t", Parameters: []byte(`{"type":"object"}`)}}
	_, err := r.Generate(context.Background(), req)
	if err == nil || strings.Count(err.Error(), "router:") != 1 {
		t.Errorf("error = %v", err)
	}
}

func TestLimiterDenialCarriesRetryAfter(t *testing.T) {
	t.Parallel()
	clk := newClock()
	bucket, err := router.NewTokenBucket(1, 1)
	if err != nil {
		t.Fatal(err)
	}
	r := newRouter(t, []router.Candidate{{Provider: named("a", okStep("a1"))}}, router.WithClock(clk), router.WithLimiter(bucket))
	if _, err := gen(t, r); err != nil {
		t.Fatal(err)
	}
	_, err = gen(t, r)
	ce, ok := errors.AsType[*core.Error](err)
	if !errors.Is(err, router.ErrNoCandidates) || !ok || ce.RetryAfter != time.Second || ce.Executed {
		t.Errorf("error = %v (%+v)", err, ce)
	}
}

func TestCooldownNeverShortened(t *testing.T) {
	t.Parallel()
	clk := newClock()
	var r *router.Router
	calls := 0
	a := &funcProvider{generate: func() error {
		calls++
		if calls == 2 {
			return &core.Error{Kind: core.ErrorKindAuthentication}
		}
		// A concurrent call fails with a persistent kind meanwhile.
		_, _ = r.Generate(context.Background(), request())
		return &core.Error{Kind: core.ErrorKindRateLimited, RetryAfter: 2 * time.Second}
	}}
	r = newRouter(t, []router.Candidate{{Provider: a}}, router.WithClock(clk), router.WithRetry(router.RetryPolicy{MaxAttempts: 1}))
	_, _ = gen(t, r)
	if st := r.Status("a"); !st.Unavailable || st.Until.Sub(clk.Now()) != router.DefaultPersistentCooldown {
		t.Errorf("cooldown = %v, want %v", st.Until.Sub(clk.Now()), router.DefaultPersistentCooldown)
	}
}

// funcProvider fails every Generate call with the error generate returns.
type funcProvider struct {
	core.Provider
	generate func() error
}

func (f *funcProvider) Name() string { return "a" }

func (f *funcProvider) Generate(context.Context, *core.Request) (*core.Response, error) {
	return nil, f.generate()
}

func TestSelectorDuplicateNote(t *testing.T) {
	t.Parallel()
	var dec router.Decision
	r := newRouter(t, []router.Candidate{{Provider: named("a", okStep("x"))}},
		router.WithSelector(func(_ *core.Request, cs []router.Candidate) []router.Candidate { return append(cs, cs...) }),
		router.WithObserver(func(d router.Decision) { dec = d }))
	if _, err := gen(t, r); err != nil {
		t.Fatal(err)
	}
	if len(dec.Notes) != 1 || !strings.Contains(dec.Notes[0], "duplicate") {
		t.Errorf("notes = %v", dec.Notes)
	}
}
