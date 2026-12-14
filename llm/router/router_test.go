package router_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/backoff"
	"github.com/aurimasniekis/go-x/clock"
	"github.com/aurimasniekis/go-x/llm/core"
	"github.com/aurimasniekis/go-x/llm/core/coretest"
	"github.com/aurimasniekis/go-x/llm/router"
)

func TestConformance(t *testing.T) {
	t.Parallel()
	coretest.Conformance(t, func(_ *testing.T, s coretest.Scenario) core.Provider {
		r, err := router.New([]router.Candidate{{Provider: coretest.FakeFor(s)}},
			router.WithName("fake"),
			router.WithRetry(router.RetryPolicy{MaxAttempts: 1}),
			router.WithCooldown(router.CooldownPolicy{Disabled: true}))
		if err != nil {
			panic(err)
		}
		return r
	})
}

func TestNewValidation(t *testing.T) {
	t.Parallel()
	fake := coretest.NewFake()
	tests := []struct {
		name  string
		cands []router.Candidate
		opts  []router.Option
	}{
		{"no candidates", nil, nil},
		{"nil provider", []router.Candidate{{Name: "a"}}, nil},
		{"negative weight", []router.Candidate{{Provider: fake, Weight: -1}}, nil},
		{"duplicate names", []router.Candidate{{Provider: fake}, {Provider: fake}}, nil},
		{"empty name option", []router.Candidate{{Provider: fake}}, []router.Option{router.WithName("")}},
		{"bad strategy", []router.Candidate{{Provider: fake}}, []router.Option{router.WithStrategy(99)}},
		{"negative attempts", []router.Candidate{{Provider: fake}}, []router.Option{router.WithRetry(router.RetryPolicy{MaxAttempts: -1})}},
		{"negative max retry after", []router.Candidate{{Provider: fake}}, []router.Option{router.WithRetry(router.RetryPolicy{MaxRetryAfter: -1})}},
		{"bad backoff", []router.Candidate{{Provider: fake}}, []router.Option{router.WithRetry(router.RetryPolicy{Backoff: backoff.Policy{Jitter: 2}})}},
		{"negative cooldown", []router.Candidate{{Provider: fake}}, []router.Option{router.WithCooldown(router.CooldownPolicy{Max: -1})}},
		{"nil clock", []router.Candidate{{Provider: fake}}, []router.Option{router.WithClock(nil)}},
		{"nil rand", []router.Candidate{{Provider: fake}}, []router.Option{router.WithRand(nil)}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if _, err := router.New(tt.cands, tt.opts...); !errors.Is(err, router.ErrInvalidOption) {
				t.Errorf("New error = %v, want ErrInvalidOption", err)
			}
		})
	}
}

func TestDefaultNames(t *testing.T) {
	t.Parallel()
	var dec router.Decision
	r := newRouter(t, []router.Candidate{
		{Provider: named("p", okStep("x"))},
		{Provider: named("p"), Model: "big"},
	}, router.WithObserver(func(d router.Decision) { dec = d }))
	if r.Name() != "router" {
		t.Errorf("Name = %q, want router", r.Name())
	}
	if _, err := gen(t, r); err != nil {
		t.Fatal(err)
	}
	if got := dec.Tried[0].Candidate; got != "p" || !slices.Equal(dec.Order, []string{"p", "p/big"}) {
		t.Errorf("candidate = %q, order = %v", got, dec.Order)
	}
}

func TestFirstCandidateServes(t *testing.T) {
	t.Parallel()
	a, b := named("a", okStep("from a")), named("b", okStep("from b"))
	r := newRouter(t, []router.Candidate{{Provider: a}, {Provider: b}})
	got, err := gen(t, r)
	if err != nil || got != "from a" {
		t.Fatalf("Generate = %q, %v", got, err)
	}
	if len(b.Calls()) != 0 {
		t.Errorf("b was called")
	}
}

func TestModelOverride(t *testing.T) {
	t.Parallel()
	a := named("a", okStep("x"))
	r := newRouter(t, []router.Candidate{{Provider: a, Model: "other"}})
	if _, err := gen(t, r); err != nil {
		t.Fatal(err)
	}
	if got := a.Calls()[0].Model; got != "other" {
		t.Errorf("model = %q, want other", got)
	}
}

func TestNilRequest(t *testing.T) {
	t.Parallel()
	r := newRouter(t, []router.Candidate{{Provider: named("a")}})
	if _, err := r.Generate(context.Background(), nil); !errors.Is(err, core.ErrInvalidRequest) {
		t.Errorf("error = %v, want invalid request", err)
	}
}

var allKinds = []core.ErrorKind{
	core.ErrorKindInvalidRequest, core.ErrorKindAuthentication, core.ErrorKindPermission, core.ErrorKindNotFound,
	core.ErrorKindRateLimited, core.ErrorKindOverloaded, core.ErrorKindContextLength, core.ErrorKindContentFilter,
	core.ErrorKindQuotaExhausted, core.ErrorKindUnsupported, core.ErrorKindUpstream, core.ErrorKindTimeout,
	core.ErrorKindCanceled, core.ErrorKindProtocol, core.ErrorKindNetwork,
}

func TestFailoverMatrix(t *testing.T) {
	t.Parallel()
	for _, kind := range allKinds {
		want := slices.Contains(router.DefaultFailoverKinds(), kind)
		for _, executed := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/executed=%v", kind, executed), func(t *testing.T) {
				t.Parallel()
				a := named("a", coretest.Step{Err: &core.Error{Kind: kind, Executed: executed}})
				b := named("b", okStep("from b"))
				r := newRouter(t, []router.Candidate{{Provider: a}, {Provider: b}},
					router.WithRetry(router.RetryPolicy{MaxAttempts: 1}))
				got, err := gen(t, r)
				failedOver := err == nil && got == "from b"
				if failedOver != (want && !executed) {
					t.Errorf("failed over = %v (err %v), want %v", failedOver, err, want && !executed)
				}
				if err != nil && !errors.Is(err, kind.Err()) {
					t.Errorf("error %v does not match kind %s", err, kind)
				}
				if executed && len(b.Calls()) != 0 {
					t.Errorf("ambiguous failure was replayed on b")
				}
			})
		}
	}
}

func TestRetryMatrix(t *testing.T) {
	t.Parallel()
	retried := []core.ErrorKind{
		core.ErrorKindRateLimited, core.ErrorKindOverloaded, core.ErrorKindUpstream,
		core.ErrorKindNetwork, core.ErrorKindTimeout, core.ErrorKindProtocol,
	}
	for _, kind := range allKinds {
		want := slices.Contains(retried, kind)
		t.Run(string(kind), func(t *testing.T) {
			t.Parallel()
			a := named("a", failStep(kind), okStep("again"))
			r := newRouter(t, []router.Candidate{{Provider: a}}, router.WithClock(newClock()), router.WithRand(zeroRand),
				router.WithCooldown(router.CooldownPolicy{Disabled: true}))
			got, err := gen(t, r)
			if (err == nil && got == "again") != want {
				t.Errorf("retried = %v, want %v (err %v)", err == nil, want, err)
			}
		})
	}
}

func TestAmbiguousNeverReplayed(t *testing.T) {
	t.Parallel()
	a := named("a", ambiguousStep(core.ErrorKindTimeout), okStep("replayed"))
	b := named("b", okStep("from b"))
	var dec router.Decision
	r := newRouter(t, []router.Candidate{{Provider: a}, {Provider: b}}, router.WithClock(newClock()),
		router.WithObserver(func(d router.Decision) { dec = d }))
	_, err := gen(t, r)
	if !errors.Is(err, core.ErrTimeout) {
		t.Fatalf("error = %v, want timeout", err)
	}
	if len(a.Calls()) != 1 || len(b.Calls()) != 0 {
		t.Errorf("calls a=%d b=%d, want 1 and 0", len(a.Calls()), len(b.Calls()))
	}
	if len(dec.Tried) != 1 || !dec.Tried[0].Ambiguous || dec.Tried[0].Next != router.NextReturn {
		t.Errorf("decision = %+v", dec.Tried)
	}
}

func TestUnclassifiedErrorIsAmbiguous(t *testing.T) {
	t.Parallel()
	a := named("a", coretest.Step{Err: errors.New("boom")})
	b := named("b", okStep("from b"))
	r := newRouter(t, []router.Candidate{{Provider: a}, {Provider: b}}, router.WithClock(newClock()))
	if _, err := gen(t, r); err == nil || len(b.Calls()) != 0 || len(a.Calls()) != 1 {
		t.Errorf("err=%v a=%d b=%d", err, len(a.Calls()), len(b.Calls()))
	}
}

func TestRetryAmbiguousOptIn(t *testing.T) {
	t.Parallel()
	a := named("a", ambiguousStep(core.ErrorKindTimeout), ambiguousStep(core.ErrorKindTimeout), ambiguousStep(core.ErrorKindTimeout))
	b := named("b", okStep("from b"))
	r := newRouter(t, []router.Candidate{{Provider: a}, {Provider: b}}, router.WithClock(newClock()),
		router.WithRetry(router.RetryPolicy{RetryAmbiguous: true}))
	got, err := gen(t, r)
	if err != nil || got != "from b" || len(a.Calls()) != 3 {
		t.Errorf("got %q, %v, a calls %d", got, err, len(a.Calls()))
	}
}

func TestLossErrorFailsOver(t *testing.T) {
	t.Parallel()
	a := named("a", coretest.Step{Err: &core.LossError{Losses: []core.Loss{{Feature: "f", Severity: core.SeverityReject}}}})
	b := named("b", okStep("from b"))
	r := newRouter(t, []router.Candidate{{Provider: a}, {Provider: b}})
	if got, err := gen(t, r); err != nil || got != "from b" || len(a.Calls()) != 1 {
		t.Errorf("got %q, %v", got, err)
	}
}

func TestBackoffAndRetryAfter(t *testing.T) {
	t.Parallel()
	clk := newClock()
	a := named("a",
		failStep(core.ErrorKindUpstream),
		coretest.Step{Err: &core.Error{Kind: core.ErrorKindRateLimited, RetryAfter: 7 * time.Second}},
		okStep("done"))
	var dec router.Decision
	r2 := newRouter(t, []router.Candidate{{Provider: a}}, router.WithClock(clk), router.WithRand(zeroRand),
		router.WithObserver(func(d router.Decision) { dec = d }))
	got, err := gen(t, r2)
	if err != nil || got != "done" {
		t.Fatalf("got %q, %v", got, err)
	}
	if want := []time.Duration{500 * time.Millisecond, 7 * time.Second}; !slices.Equal(clk.Waits(), want) {
		t.Errorf("waits = %v, want %v", clk.Waits(), want)
	}
	if len(dec.Tried) != 3 || dec.Tried[0].Next != router.NextRetry || dec.Tried[0].Wait != 500*time.Millisecond ||
		dec.Tried[2].Next != router.NextDone || dec.Tried[2].Number != 3 {
		t.Errorf("decision = %+v", dec.Tried)
	}
}

func TestRetryAfterTooLongFailsOver(t *testing.T) {
	t.Parallel()
	clk := newClock()
	a := named("a", coretest.Step{Err: &core.Error{Kind: core.ErrorKindRateLimited, RetryAfter: time.Hour}})
	b := named("b", okStep("from b"))
	var dec router.Decision
	r := newRouter(t, []router.Candidate{{Provider: a}, {Provider: b}}, router.WithClock(clk),
		router.WithObserver(func(d router.Decision) { dec = d }))
	got, err := gen(t, r)
	if err != nil || got != "from b" || len(clk.Waits()) != 0 {
		t.Fatalf("got %q, %v, waits %v", got, err, clk.Waits())
	}
	if len(dec.Notes) == 0 || !strings.Contains(dec.Notes[0], "Retry-After") {
		t.Errorf("notes = %v", dec.Notes)
	}
	// The cooldown is capped at an hour.
	if st := r.Status("a"); !st.Unavailable || st.Until != clk.Now().Add(time.Hour) {
		t.Errorf("status = %+v", st)
	}
}

func TestAttemptsExhaustedThenFailover(t *testing.T) {
	t.Parallel()
	a := named("a", failStep(core.ErrorKindUpstream), failStep(core.ErrorKindUpstream))
	b := named("b", okStep("from b"))
	r := newRouter(t, []router.Candidate{{Provider: a}, {Provider: b}}, router.WithClock(newClock()),
		router.WithRetry(router.RetryPolicy{MaxAttempts: 2}))
	if got, err := gen(t, r); err != nil || got != "from b" || len(a.Calls()) != 2 {
		t.Errorf("got %q, %v, a calls %d", got, err, len(a.Calls()))
	}
}

func TestAllFailReturnsLastError(t *testing.T) {
	t.Parallel()
	a := named("a", failStep(core.ErrorKindOverloaded))
	b := named("b", coretest.Step{Err: &core.Error{Kind: core.ErrorKindRateLimited, Provider: "b", Status: 429}})
	r := newRouter(t, []router.Candidate{{Provider: a}, {Provider: b}}, router.WithRetry(router.RetryPolicy{MaxAttempts: 1}))
	_, err := gen(t, r)
	var ce *core.Error
	if !errors.As(err, &ce) || ce.Kind != core.ErrorKindRateLimited || !errors.Is(err, core.ErrRateLimited) {
		t.Fatalf("error = %v", err)
	}
	dec, ok := router.DecisionOf(err)
	if !ok || len(dec.Tried) != 2 || dec.Tried[0].Next != router.NextFailover || dec.Tried[1].Next != router.NextReturn {
		t.Fatalf("decision = %+v", dec)
	}
	if !strings.Contains(err.Error(), "after 2 attempts") {
		t.Errorf("message = %q", err)
	}
	if _, ok := router.DecisionOf(errors.New("x")); ok {
		t.Errorf("DecisionOf found a decision in a plain error")
	}
}

func TestContextEndsDuringWait(t *testing.T) {
	t.Parallel()
	clk := clock.NewFake(time.Now())
	a := named("a", failStep(core.ErrorKindUpstream), okStep("never"))
	r := newRouter(t, []router.Candidate{{Provider: a}}, router.WithClock(clk), router.WithRand(zeroRand))
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { _, err := r.Generate(ctx, request()); done <- err }()
	if err := clk.AwaitWaiters(ctx, 1); err != nil {
		t.Fatal(err)
	}
	cancel()
	err := <-done
	if !errors.Is(err, core.ErrCanceled) || !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v, want canceled", err)
	}
	if len(a.Calls()) != 1 {
		t.Errorf("a calls = %d, want 1", len(a.Calls()))
	}
}

func TestContextDeadlineMapsToTimeout(t *testing.T) {
	t.Parallel()
	clk := clock.NewFake(time.Now())
	a := named("a", failStep(core.ErrorKindUpstream))
	r := newRouter(t, []router.Candidate{{Provider: a}}, router.WithClock(clk))
	ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := r.Generate(ctx, request()); done <- err }()
	if err := clk.AwaitWaiters(t.Context(), 1); err != nil {
		t.Fatal(err)
	}
	cancel()
	if err := <-done; !errors.Is(err, core.ErrCanceled) {
		t.Errorf("error = %v", err)
	}
}

func TestCapabilityFilter(t *testing.T) {
	t.Parallel()
	noVision := named("novision", okStep("blind"))
	unsure := named("unsure", okStep("maybe"))
	var dec router.Decision
	r := newRouter(t, []router.Candidate{
		{Provider: noVision, Capabilities: core.Capabilities{Vision: core.No}},
		{Provider: unsure, Capabilities: core.Capabilities{Tools: core.Yes}},
	}, router.WithObserver(func(d router.Decision) { dec = d }))
	req := &core.Request{Model: "m", Messages: []core.Message{{Role: core.RoleUser, Parts: []core.Part{core.Text("see"), core.ImageURL("https://example.com/a.png")}}}}
	resp, err := r.Generate(context.Background(), req)
	if err != nil || resp.Text() != "maybe" {
		t.Fatalf("got %v, %v", resp, err)
	}
	if len(dec.Skipped) != 1 || dec.Skipped[0].Reason != router.SkipCapability || !strings.Contains(dec.Skipped[0].Detail, "vision") {
		t.Errorf("skipped = %+v", dec.Skipped)
	}
	if len(dec.Notes) != 1 || !strings.Contains(dec.Notes[0], "vision") {
		t.Errorf("notes = %v", dec.Notes)
	}
}

func TestStreamingCapabilityOnlyForStream(t *testing.T) {
	t.Parallel()
	a := named("a", okStep("a-text"), okStep("a-stream"))
	b := named("b", okStep("b-text"))
	r := newRouter(t, []router.Candidate{
		{Provider: a, Capabilities: core.Capabilities{Streaming: core.No}},
		{Provider: b},
	})
	got, err := gen(t, r)
	if err != nil || got != "a-text" {
		t.Fatalf("Generate = %q, %v", got, err)
	}
	resp, err := core.Collect(r.Stream(context.Background(), request()))
	if err != nil || resp.Text() != "b-text" {
		t.Fatalf("Stream = %v, %v", resp, err)
	}
}

func TestNoCandidates(t *testing.T) {
	t.Parallel()
	r := newRouter(t, []router.Candidate{{Provider: named("a"), Capabilities: core.Capabilities{Tools: core.No}}})
	req := request()
	req.Tools = []core.Tool{{Name: "t", Parameters: []byte(`{"type":"object"}`)}}
	_, err := r.Generate(context.Background(), req)
	if !errors.Is(err, router.ErrNoCandidates) {
		t.Fatalf("error = %v", err)
	}
	if dec, _ := router.DecisionOf(err); len(dec.Skipped) != 1 || len(dec.Tried) != 0 {
		t.Errorf("decision = %+v", dec)
	}
}

func TestCooldown(t *testing.T) {
	t.Parallel()
	clk := newClock()
	a := named("a", coretest.Step{Err: &core.Error{Kind: core.ErrorKindRateLimited, RetryAfter: 10 * time.Second}}, okStep("a again"))
	b := named("b", okStep("b1"), okStep("b2"), okStep("b3"))
	var dec router.Decision
	r := newRouter(t, []router.Candidate{{Provider: a}, {Provider: b}}, router.WithClock(clk),
		router.WithRetry(router.RetryPolicy{MaxAttempts: 1}), router.WithObserver(func(d router.Decision) { dec = d }))

	if got, _ := gen(t, r); got != "b1" {
		t.Fatalf("first = %q", got)
	}
	if st := r.Status("a"); !st.Unavailable || st.Until != clk.Now().Add(10*time.Second) || st.Reason == "" {
		t.Errorf("status = %+v", st)
	}
	if got, _ := gen(t, r); got != "b2" {
		t.Fatalf("during cooldown = %q", got)
	}
	if len(dec.Skipped) != 1 || dec.Skipped[0].Reason != router.SkipCooldown || dec.Skipped[0].Until.IsZero() {
		t.Errorf("skipped = %+v", dec.Skipped)
	}
	clk.Advance(11 * time.Second)
	if got, _ := gen(t, r); got != "a again" {
		t.Fatalf("after cooldown = %q", got)
	}
	if st := r.Status("a"); st.Unavailable {
		t.Errorf("success did not clear the cooldown: %+v", st)
	}
	if st := r.Status("nope"); st.Unavailable {
		t.Errorf("unknown candidate unavailable")
	}
}

func TestCooldownDurations(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		err    *core.Error
		policy router.CooldownPolicy
		want   time.Duration // zero: no cooldown
	}{
		{"default", &core.Error{Kind: core.ErrorKindUpstream}, router.CooldownPolicy{}, router.DefaultCooldown},
		{"custom default", &core.Error{Kind: core.ErrorKindOverloaded}, router.CooldownPolicy{Default: time.Minute}, time.Minute},
		{"auth", &core.Error{Kind: core.ErrorKindAuthentication}, router.CooldownPolicy{}, router.DefaultPersistentCooldown},
		{"permission", &core.Error{Kind: core.ErrorKindPermission}, router.CooldownPolicy{Persistent: time.Hour}, time.Hour},
		{"quota", &core.Error{Kind: core.ErrorKindQuotaExhausted}, router.CooldownPolicy{}, router.DefaultPersistentCooldown},
		{"retry after", &core.Error{Kind: core.ErrorKindRateLimited, RetryAfter: 3 * time.Second}, router.CooldownPolicy{}, 3 * time.Second},
		{"capped", &core.Error{Kind: core.ErrorKindRateLimited, RetryAfter: 5 * time.Minute}, router.CooldownPolicy{Max: time.Minute}, time.Minute},
		{"invalid request", &core.Error{Kind: core.ErrorKindInvalidRequest}, router.CooldownPolicy{}, 0},
		{"context length", &core.Error{Kind: core.ErrorKindContextLength}, router.CooldownPolicy{}, 0},
		{"not found", &core.Error{Kind: core.ErrorKindNotFound}, router.CooldownPolicy{}, 0},
		{"disabled", &core.Error{Kind: core.ErrorKindUpstream}, router.CooldownPolicy{Disabled: true}, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			clk := newClock()
			r := newRouter(t, []router.Candidate{{Provider: named("a", coretest.Step{Err: tt.err})}},
				router.WithClock(clk), router.WithCooldown(tt.policy), router.WithRetry(router.RetryPolicy{MaxAttempts: 1}))
			_, _ = gen(t, r)
			st := r.Status("a")
			if tt.want == 0 {
				if st.Unavailable {
					t.Errorf("unexpected cooldown %+v", st)
				}
				return
			}
			if !st.Unavailable || st.Until.Sub(clk.Now()) != tt.want {
				t.Errorf("cooldown = %v, want %v", st.Until.Sub(clk.Now()), tt.want)
			}
		})
	}
}

func TestAllCoolingReturnsClassifiedError(t *testing.T) {
	t.Parallel()
	clk := newClock()
	a := named("a", coretest.Step{Err: &core.Error{Kind: core.ErrorKindRateLimited, RetryAfter: 20 * time.Second, Executed: false}})
	r := newRouter(t, []router.Candidate{{Provider: a}}, router.WithClock(clk), router.WithRetry(router.RetryPolicy{MaxAttempts: 1}))
	_, _ = gen(t, r)
	clk.Advance(5 * time.Second)
	_, err := gen(t, r)
	var ce *core.Error
	if !errors.Is(err, router.ErrNoCandidates) || !errors.Is(err, core.ErrRateLimited) || !errors.As(err, &ce) {
		t.Fatalf("error = %v", err)
	}
	if ce.RetryAfter != 15*time.Second || ce.Executed {
		t.Errorf("RetryAfter = %v Executed = %v, want 15s false", ce.RetryAfter, ce.Executed)
	}
	if len(a.Calls()) != 1 {
		t.Errorf("a was called during its cooldown")
	}
}

type healthFunc func(string) router.Status

func (f healthFunc) Health(c string) router.Status { return f(c) }

func TestHealth(t *testing.T) {
	t.Parallel()
	clk := newClock()
	a, b := named("a", okStep("from a")), named("b", okStep("from b"))
	remaining := 0.2
	state := router.Status{Unavailable: true, Reason: "out of quota", Remaining: &remaining}
	var dec router.Decision
	r := newRouter(t, []router.Candidate{{Provider: a}, {Provider: b}}, router.WithClock(clk),
		router.WithHealth(healthFunc(func(c string) router.Status {
			if c == "a" {
				return state
			}
			return router.Status{}
		})), router.WithObserver(func(d router.Decision) { dec = d }))
	if got, _ := gen(t, r); got != "from b" {
		t.Fatalf("got %q", got)
	}
	if len(dec.Skipped) != 1 || dec.Skipped[0].Reason != router.SkipHealth || dec.Skipped[0].Detail != "out of quota" {
		t.Errorf("skipped = %+v", dec.Skipped)
	}
	state = router.Status{Unavailable: true, Until: clk.Now().Add(-time.Minute)}
	if got, _ := gen(t, r); got != "from a" {
		t.Errorf("a stale unavailable status was not ignored: %q", got)
	}
}

func TestLimiter(t *testing.T) {
	t.Parallel()
	clk := newClock()
	bucket, err := router.NewTokenBucket(1, 1)
	if err != nil {
		t.Fatal(err)
	}
	a := named("a", okStep("a1"), okStep("a2"))
	b := named("b", okStep("b1"), okStep("b2"))
	var dec router.Decision
	r := newRouter(t, []router.Candidate{{Provider: a}, {Provider: b}}, router.WithClock(clk), router.WithLimiter(bucket),
		router.WithObserver(func(d router.Decision) { dec = d }))
	if got, _ := gen(t, r); got != "a1" {
		t.Fatalf("first = %q", got)
	}
	if got, _ := gen(t, r); got != "b1" {
		t.Fatalf("second = %q", got)
	}
	if len(dec.Skipped) != 1 || dec.Skipped[0].Reason != router.SkipLimiter || dec.Skipped[0].Until != clk.Now().Add(time.Second) {
		t.Errorf("skipped = %+v", dec.Skipped)
	}
	// Both candidates are now empty.
	_, err = gen(t, r)
	if !errors.Is(err, router.ErrNoCandidates) {
		t.Errorf("error = %v, want ErrNoCandidates", err)
	}
	clk.Advance(time.Second)
	if got, _ := gen(t, r); got != "a2" {
		t.Errorf("after refill = %q", got)
	}
}

func TestLimiterDeniesRetry(t *testing.T) {
	t.Parallel()
	bucket, _ := router.NewTokenBucket(1, 1)
	a := named("a", failStep(core.ErrorKindUpstream), okStep("never"))
	b := named("b", okStep("from b"))
	var dec router.Decision
	r := newRouter(t, []router.Candidate{{Provider: a}, {Provider: b}}, router.WithClock(newClock()), router.WithLimiter(bucket),
		router.WithObserver(func(d router.Decision) { dec = d }))
	if got, err := gen(t, r); err != nil || got != "from b" {
		t.Fatalf("got %q, %v", got, err)
	}
	if len(a.Calls()) != 1 || len(dec.Notes) == 0 {
		t.Errorf("a calls %d, notes %v", len(a.Calls()), dec.Notes)
	}
}

func TestTokenBucket(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		rate  float64
		burst int
	}{{0, 1}, {-1, 1}, {1, 0}} {
		if _, err := router.NewTokenBucket(tt.rate, tt.burst); !errors.Is(err, router.ErrInvalidOption) {
			t.Errorf("NewTokenBucket(%v, %d) error = %v", tt.rate, tt.burst, err)
		}
	}
	b, _ := router.NewTokenBucket(2, 3)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	for i := range 3 {
		if ok, _ := b.Allow("x", now); !ok {
			t.Fatalf("burst request %d denied", i)
		}
	}
	ok, in := b.Allow("x", now)
	if ok || in != 500*time.Millisecond {
		t.Errorf("Allow = %v, %v; want denied, 500ms", ok, in)
	}
	if ok, _ := b.Allow("y", now); !ok {
		t.Errorf("another key shares the bucket")
	}
	if ok, _ := b.Allow("x", now.Add(500*time.Millisecond)); !ok {
		t.Errorf("not refilled after 500ms")
	}
	if ok, _ := b.Allow("x", now.Add(-time.Hour)); ok {
		t.Errorf("time going backwards refilled the bucket")
	}
	if ok, _ := b.Allow("x", now.Add(time.Hour)); !ok {
		t.Errorf("not refilled after an hour")
	}
}

func called(fakes ...*coretest.Fake) []int {
	out := make([]int, len(fakes))
	for i, f := range fakes {
		out[i] = len(f.Calls())
	}
	return out
}

func TestStrategies(t *testing.T) {
	t.Parallel()
	cheap := &core.Pricing{Currency: "USD", Input: "1", Output: "2"}
	dear := &core.Pricing{Currency: "USD", Input: "10", Output: "20"}
	steps := func() []coretest.Step { return []coretest.Step{okStep("x"), okStep("x"), okStep("x"), okStep("x")} }
	tests := []struct {
		name  string
		build func(a, b, c router.Candidate) []router.Candidate
		opts  []router.Option
		calls [][]int // calls per request, a, b, c cumulative after each request
	}{
		{
			"ordered", func(a, b, c router.Candidate) []router.Candidate { return []router.Candidate{a, b, c} }, nil,
			[][]int{{1, 0, 0}, {2, 0, 0}},
		},
		{"priority", func(a, b, c router.Candidate) []router.Candidate {
			a.Priority, b.Priority, c.Priority = 2, 0, 1
			return []router.Candidate{a, b, c}
		}, nil, [][]int{{0, 1, 0}, {0, 2, 0}}},
		{
			"round robin", func(a, b, c router.Candidate) []router.Candidate { return []router.Candidate{a, b, c} },
			[]router.Option{router.WithStrategy(router.RoundRobin)},
			[][]int{{1, 0, 0}, {1, 1, 0}, {1, 1, 1}, {2, 1, 1}},
		},
		{"round robin within priority", func(a, b, c router.Candidate) []router.Candidate {
			c.Priority = -1
			return []router.Candidate{a, b, c}
		}, []router.Option{router.WithStrategy(router.RoundRobin)}, [][]int{{0, 0, 1}, {0, 0, 2}}},
		{
			"weighted first pick", func(a, b, c router.Candidate) []router.Candidate {
				a.Weight, b.Weight, c.Weight = 1, 3, 0
				return []router.Candidate{a, b, c}
			},
			[]router.Option{router.WithStrategy(router.Weighted), router.WithRand(func() float64 { return 0.5 })},
			[][]int{{0, 1, 0}},
		},
		{
			"weighted low draw", func(a, b, c router.Candidate) []router.Candidate {
				a.Weight, b.Weight = 1, 3
				return []router.Candidate{a, b, c}
			},
			[]router.Option{router.WithStrategy(router.Weighted), router.WithRand(func() float64 { return 0 })},
			[][]int{{1, 0, 0}},
		},
		{
			"weighted high draw", func(a, b, c router.Candidate) []router.Candidate {
				return []router.Candidate{a, b, c}
			},
			[]router.Option{router.WithStrategy(router.Weighted), router.WithRand(func() float64 { return 0.99 })},
			[][]int{{0, 0, 1}},
		},
		{"cheapest", func(a, b, c router.Candidate) []router.Candidate {
			a.Pricing, b.Pricing = dear, cheap
			return []router.Candidate{a, b, c}
		}, []router.Option{router.WithStrategy(router.Cheapest)}, [][]int{{0, 1, 0}}},
		{"cheapest unpriced last", func(a, b, c router.Candidate) []router.Candidate {
			c.Pricing = dear
			return []router.Candidate{a, b, c}
		}, []router.Option{router.WithStrategy(router.Cheapest)}, [][]int{{0, 0, 1}}},
		{
			"selector", func(a, b, c router.Candidate) []router.Candidate { return []router.Candidate{a, b, c} },
			[]router.Option{router.WithSelector(func(_ *core.Request, cs []router.Candidate) []router.Candidate {
				return []router.Candidate{cs[2], {Name: "ghost"}}
			})},
			[][]int{{0, 0, 1}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			a, b, c := named("a", steps()...), named("b", steps()...), named("c", steps()...)
			cands := tt.build(router.Candidate{Provider: a}, router.Candidate{Provider: b}, router.Candidate{Provider: c})
			r := newRouter(t, cands, tt.opts...)
			for i, want := range tt.calls {
				if _, err := gen(t, r); err != nil {
					t.Fatal(err)
				}
				if got := called(a, b, c); !slices.Equal(got, want) {
					t.Errorf("after request %d calls = %v, want %v", i+1, got, want)
				}
			}
		})
	}
}

func TestSelectorSkipsAndNotes(t *testing.T) {
	t.Parallel()
	var dec router.Decision
	r := newRouter(t, []router.Candidate{{Provider: named("a", okStep("x"))}, {Provider: named("b", okStep("y"))}},
		router.WithSelector(func(_ *core.Request, cs []router.Candidate) []router.Candidate { return cs[1:] }),
		router.WithObserver(func(d router.Decision) { dec = d }))
	if got, _ := gen(t, r); got != "y" {
		t.Errorf("got %q", got)
	}
	if len(dec.Skipped) != 1 || dec.Skipped[0].Reason != router.SkipSelector || !slices.Equal(dec.Order, []string{"b"}) {
		t.Errorf("decision = %+v", dec)
	}
}

func TestCheapestUsesRequestSize(t *testing.T) {
	t.Parallel()
	// a is cheap per input token but dear per output token; b the reverse.
	a := &core.Pricing{Currency: "USD", Input: "1", Output: "100"}
	b := &core.Pricing{Currency: "USD", Input: "10", Output: "1"}
	for _, tt := range []struct {
		name string
		req  func() *core.Request
		want string
	}{
		{"long prompt short output", func() *core.Request {
			r := request()
			r.Messages = []core.Message{core.User(strings.Repeat("word ", 20000))}
			r.System = []core.Part{core.Text("sys")}
			r.MaxOutputTokens = new(10)
			return r
		}, "a"},
		{"short prompt long output", func() *core.Request {
			r := request()
			r.MaxOutputTokens = new(100000)
			r.Messages = append(r.Messages, core.Message{Role: core.RoleTool, Parts: []core.Part{core.ToolResultText("c", "ok", false)}})
			return r
		}, "b"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			fa, fb := named("a", okStep("a")), named("b", okStep("b"))
			r := newRouter(t, []router.Candidate{{Provider: fa, Pricing: a}, {Provider: fb, Pricing: b}},
				router.WithStrategy(router.Cheapest))
			resp, err := r.Generate(context.Background(), tt.req())
			if err != nil || resp.Text() != tt.want {
				t.Errorf("got %v, %v; want %s", resp, err, tt.want)
			}
		})
	}
}

func TestObserverSeesSuccessAndFailure(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var decs []router.Decision
	r := newRouter(t, []router.Candidate{{Provider: named("a", okStep("x"), failStep(core.ErrorKindInvalidRequest))}},
		router.WithObserver(func(d router.Decision) { mu.Lock(); decs = append(decs, d); mu.Unlock() }))
	_, _ = gen(t, r)
	_, _ = gen(t, r)
	if len(decs) != 2 || decs[0].Tried[0].Next != router.NextDone || decs[1].Tried[0].Err == nil ||
		decs[0].Tried[0].Provider != "a" || decs[0].Tried[0].Model != "m" || decs[0].Tried[0].Started.IsZero() {
		t.Errorf("decisions = %+v", decs)
	}
}

func TestRetryMiddleware(t *testing.T) {
	t.Parallel()
	clk := newClock()
	inner := named("inner", failStep(core.ErrorKindOverloaded), failStep(core.ErrorKindOverloaded), okStep("ok"))
	p := core.Wrap(inner, router.Retry(router.RetryPolicy{MaxAttempts: 3}, router.WithClock(clk), router.WithRand(zeroRand)))
	if p.Name() != "inner" {
		t.Errorf("Name = %q", p.Name())
	}
	resp, err := p.Generate(context.Background(), request())
	if err != nil || resp.Text() != "ok" || len(clk.Waits()) != 2 {
		t.Errorf("got %v, %v, waits %v", resp, err, clk.Waits())
	}
	// No failover and no cooldown: a failing inner provider is called every time.
	bad := named("bad", failStep(core.ErrorKindAuthentication), failStep(core.ErrorKindAuthentication))
	q := router.Retry(router.RetryPolicy{})(bad)
	for range 2 {
		if _, err := q.Generate(context.Background(), request()); !errors.Is(err, core.ErrAuthentication) {
			t.Errorf("error = %v", err)
		}
	}
	if len(bad.Calls()) != 2 {
		t.Errorf("bad calls = %d, want 2", len(bad.Calls()))
	}
}

func TestRetryMiddlewarePanicsOnInvalidPolicy(t *testing.T) {
	t.Parallel()
	defer func() {
		if recover() == nil {
			t.Errorf("no panic")
		}
	}()
	router.Retry(router.RetryPolicy{MaxAttempts: -1})(named("x"))
}

func TestConcurrentUse(t *testing.T) {
	t.Parallel()
	bad := named("bad") // fails every call with a retryable upstream error
	good := coretest.FakeFor(coretest.Scenario{Text: "hi", Stop: core.StopEndTurn})
	good.ProviderName = "good"
	clk := newClock()
	bucket, _ := router.NewTokenBucket(1000, 1000)
	r := newRouter(t, []router.Candidate{{Provider: bad}, {Provider: good}}, router.WithClock(clk),
		router.WithStrategy(router.Weighted), router.WithLimiter(bucket),
		router.WithCooldown(router.CooldownPolicy{Default: time.Nanosecond}),
		router.WithRetry(router.RetryPolicy{MaxAttempts: 2}))
	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			for range 20 {
				if _, err := r.Generate(context.Background(), request()); err != nil {
					t.Errorf("Generate: %v", err)
				}
				if _, err := core.Collect(r.Stream(context.Background(), request())); err != nil {
					t.Errorf("Stream: %v", err)
				}
				clk.Advance(time.Millisecond)
				r.Status("a")
			}
		})
	}
	wg.Wait()
}

func BenchmarkGenerate(b *testing.B) {
	good := coretest.FakeFor(coretest.Scenario{Text: "hi", Stop: core.StopEndTurn})
	r, _ := router.New([]router.Candidate{{Provider: good}})
	req := request()
	for b.Loop() {
		if _, err := r.Generate(context.Background(), req); err != nil {
			b.Fatal(err)
		}
	}
}
