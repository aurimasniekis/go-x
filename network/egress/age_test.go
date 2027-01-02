package egress_test

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/clock"
	gateway "github.com/aurimasniekis/go-x/gateway/core"
	"github.com/aurimasniekis/go-x/network/egress"
	"github.com/aurimasniekis/go-x/policy/live"
)

// loaded is a live value that was confirmed now and is never confirmed again.
func loaded(tb testing.TB, c clock.Clock, maxAge time.Duration, rules *egress.Rules) *live.Value[*egress.Rules] {
	tb.Helper()
	v, err := live.New(func(context.Context, uint64) (live.Snapshot[*egress.Rules], error) {
		return live.Snapshot[*egress.Rules]{Value: rules, Sequence: 1}, nil
	}, live.WithClock(c), live.WithMaxAge(maxAge), live.WithInterval(maxAge/2))
	if err != nil {
		tb.Fatal(err)
	}
	if _, err := v.GetFresh(context.Background(), 0); err != nil {
		tb.Fatal(err)
	}
	return v
}

func TestRevalidateFollowsTheAge(t *testing.T) {
	t.Parallel()
	c := &clock.Fake{}
	c.Set(time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC))
	allowed := compile(t, grant(pol("p", allow("a", toHost))))
	main := loaded(t, c, 40*time.Second, allowed)
	stop := loaded(t, c, 10*time.Minute, emergency(t))
	c.Advance(15 * time.Second)
	// Sources that say nothing about their age, whatever a *live.Value says.
	silentMain := struct{ egress.Source }{main}
	silentStop := struct{ egress.Source }{stop}

	for name, tc := range map[string]struct {
		main, stop egress.Source
		opts       []egress.Option
		want       time.Duration
	}{
		"plain live values":            {main, stop, nil, 25 * time.Second},
		"a longer age than its own":    {egress.Aged(main, time.Hour), stop, nil, 25 * time.Second},
		"a longer one than the other":  {main, egress.Aged(loaded(t, c, 5*time.Second, emergency(t)), time.Hour), nil, 5 * time.Second},
		"a shorter age than its own":   {egress.Aged(main, 20*time.Second), stop, nil, 5 * time.Second},
		"what is left of the shorter":  {egress.Aged(main, 40*time.Second), egress.Aged(stop, 10*time.Minute), nil, 25 * time.Second},
		"either way round":             {egress.Aged(main, 40*time.Second), egress.Aged(loaded(t, c, 5*time.Second, emergency(t)), 5*time.Second), nil, 5 * time.Second},
		"never over the ceiling":       {egress.Aged(loaded(t, c, time.Hour, allowed), time.Hour), egress.Aged(stop, 10*time.Minute), nil, time.Minute},
		"a ceiling of one's own":       {egress.Aged(main, 40*time.Second), egress.Aged(stop, 10*time.Minute), []egress.Option{egress.WithRevalidate(3 * time.Second)}, 3 * time.Second},
		"age of the rules unknown":     {silentMain, egress.Aged(stop, 10*time.Minute), nil, time.Second},
		"age of the emergency unknown": {egress.Aged(main, 40*time.Second), silentStop, nil, time.Second},
		"no word of a confirmation":    {egress.Aged(serve(allowed), time.Hour), egress.Aged(serve(emergency(t)), time.Hour), nil, time.Second},
	} {
		d, err := egress.New(tc.main, tc.stop, append(tc.opts, egress.WithClock(c))...)
		if err != nil {
			t.Fatal(name, err)
		}
		if v := decide(t, d, requestOp("GET", "/"), true); !v.Allow || v.Revalidate != tc.want {
			t.Errorf("%s: %+v, want %s", name, v, tc.want)
		}
	}
}

func TestAgeThatCannotBe(t *testing.T) {
	t.Parallel()
	good := egress.Aged(serve(emergency(t)), time.Second)
	for _, age := range []time.Duration{0, -time.Second} {
		bad := egress.Aged(serve(emergency(t)), age)
		for _, pair := range [][2]egress.Source{{bad, good}, {good, bad}} {
			if _, err := egress.New(pair[0], pair[1]); !errors.Is(err, egress.ErrInvalidOption) {
				t.Errorf("age %s: %v", age, err)
			}
		}
		d, err := egress.New(good, good, egress.WithDomains(func(gateway.Identity) (egress.Source, error) {
			return egress.Aged(serve(compile(t, grant())), age), nil
		}))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := d.Decide(t.Context(), requestOp("GET", "/"), true); !errors.Is(err, egress.ErrPolicyUnavailable) {
			t.Errorf("domain of age %s: %v", age, err)
		}
	}
	if egress.Aged(nil, time.Second) != nil {
		t.Error("a nil source became one")
	}
	if _, err := egress.New(good, good, egress.WithRevalidate(time.Millisecond)); !errors.Is(err, egress.ErrInvalidOption) {
		t.Errorf("WithRevalidate below a second: %v", err)
	}
}

// A zero live.Value states no positive age, and no declared one replaces that.
func TestZeroLiveValue(t *testing.T) {
	t.Parallel()
	good := serve(emergency(t))
	zero := &live.Value[*egress.Rules]{}
	for name, bad := range map[string]egress.Source{"plain": zero, "aged": egress.Aged(zero, time.Minute)} {
		for _, pair := range [][2]egress.Source{{bad, good}, {good, bad}} {
			if _, err := egress.New(pair[0], pair[1]); !errors.Is(err, egress.ErrInvalidOption) {
				t.Errorf("%s: %v", name, err)
			}
		}
		d, err := egress.New(good, good, egress.WithDomains(func(gateway.Identity) (egress.Source, error) {
			return bad, nil
		}))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := d.Decide(t.Context(), requestOp("GET", "/"), true); !errors.Is(err, egress.ErrPolicyUnavailable) {
			t.Errorf("%s as a domain: %v", name, err)
		}
	}
}

// timers tells what the gateway waits for.
type timers struct {
	*clock.Fake
	asked chan time.Duration
}

func (c timers) After(d time.Duration) <-chan time.Time {
	ch := c.Fake.After(d)
	c.asked <- d
	return ch
}

// An open stream ends when the policy it runs under passes its maximum age,
// although the gateway's own interval is longer.
func TestFlowEndsByTheMaximumAge(t *testing.T) {
	t.Parallel()
	c := timers{Fake: &clock.Fake{}, asked: make(chan time.Duration, 100)}
	c.Set(time.Now())
	const maxAge = 30 * time.Second
	main := loaded(t, c.Fake, maxAge, compile(t, grant(pol("p", allow("a", toHost)))))
	stop := loaded(t, c.Fake, maxAge, emergency(t))
	d, err := egress.New(egress.Aged(main, maxAge), egress.Aged(stop, maxAge), egress.WithClock(c.Fake))
	if err != nil {
		t.Fatal(err)
	}
	e := newEnv(t, d, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "line\n")
		_ = http.NewResponseController(w).Flush()
		<-r.Context().Done()
	}, gateway.WithClock(c), gateway.WithRevalidate(time.Hour))
	c.Advance(10 * time.Second)

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, e.up.URL("/stream"), nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := e.proxy.Client(t, "agent", e.ca.Pool()).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if _, err := io.ReadFull(resp.Body, make([]byte, len("line\n"))); err != nil {
		t.Fatal(err)
	}
	await := func(want time.Duration) {
		t.Helper()
		deadline := time.After(20 * time.Second)
		for {
			select {
			case got := <-c.asked:
				if got == want {
					return
				}
			case <-deadline:
				t.Fatalf("the gateway does not wait %s", want)
			}
		}
	}
	// The flow of the connection and that of the request each wait.
	await(20 * time.Second)
	c.Advance(20 * time.Second) // exactly the maximum age: still served
	await(time.Second)
	c.Advance(time.Second)
	_, err = io.Copy(io.Discard, resp.Body)
	if timeout, ok := errors.AsType[net.Error](err); err == nil || ok && timeout.Timeout() {
		t.Fatalf("the stream was not cut: %v", err)
	}
}

// redecisions tells of every open request that is decided again.
type redecisions struct {
	gateway.Decider
	seen chan struct{}
}

func (r redecisions) Decide(ctx context.Context, op gateway.Operation, first bool) (gateway.Verdict, error) {
	if !first && op.Protocol != gateway.ProtocolConnect {
		r.seen <- struct{}{}
	}
	return r.Decider.Decide(ctx, op, first)
}

// A declared age longer than the gateway's interval does not make checks rarer.
func TestAgeDoesNotDelayTheGatewaysCheck(t *testing.T) {
	t.Parallel()
	c := timers{Fake: &clock.Fake{}, asked: make(chan time.Duration, 100)}
	c.Set(time.Now())
	const interval = 10 * time.Second
	main := loaded(t, c.Fake, time.Minute, compile(t, grant(pol("p", allow("a", toHost)))))
	stop := loaded(t, c.Fake, time.Minute, emergency(t))
	d, err := egress.New(egress.Aged(main, time.Minute), egress.Aged(stop, time.Minute), egress.WithClock(c.Fake))
	if err != nil {
		t.Fatal(err)
	}
	seen := make(chan struct{}, 100)
	e := newEnv(t, redecisions{d, seen}, func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, "line\n")
		_ = http.NewResponseController(w).Flush()
		<-r.Context().Done()
	}, gateway.WithClock(c), gateway.WithRevalidate(interval),
		// The default is 10 s too, and would pass for a wait of the interval.
		gateway.WithDecideTimeout(time.Hour))

	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, e.up.URL("/stream"), nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := e.proxy.Client(t, "agent", e.ca.Pool()).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if _, err := io.ReadFull(resp.Body, make([]byte, len("line\n"))); err != nil {
		t.Fatal(err)
	}
	deadline := time.After(20 * time.Second)
	// The flow of the connection and that of the request each wait.
	for waiting := 0; waiting < 2; {
		select {
		case got := <-c.asked:
			if got == interval {
				waiting++
			}
		case <-deadline:
			t.Fatalf("the gateway does not wait %s", interval)
		}
	}
	c.Advance(interval)
	select {
	case <-seen:
	case <-deadline:
		t.Fatal("the request was not decided again")
	}
}
