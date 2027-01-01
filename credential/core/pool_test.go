package credential_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/audit"
	credential "github.com/aurimasniekis/go-x/credential/core"
	"github.com/aurimasniekis/go-x/redact"
)

// fakeClock is safe for concurrent use.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func newClock() *fakeClock { return &fakeClock{now: time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)} }

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func members(names ...string) []credential.Member {
	out := make([]credential.Member, len(names))
	for i, n := range names {
		out[i] = credential.Member{Name: n, Provider: credential.Static(secret + "-" + n)}
	}
	return out
}

func newPool(tb testing.TB, m []credential.Member, opts ...credential.PoolOption) *credential.Pool {
	tb.Helper()
	p, err := credential.NewPool(m, opts...)
	if err != nil {
		tb.Fatalf("NewPool: %v", err)
	}
	return p
}

func pooled(p *credential.Pool) credential.Binding {
	b := binding(nil)
	b.Pool = p
	return b
}

// take attaches once and returns the member whose secret went on the request.
func take(t *testing.T, b *credential.Broker) (string, func(int)) {
	t.Helper()
	header, done, err := attach(t.Context(), t, b)
	if err != nil {
		t.Fatalf("Attach: %v", err)
	}
	return strings.TrimPrefix(header, "Bearer "+secret+"-"), done
}

// takeAll attaches n times, answering each with status.
func takeAll(t *testing.T, b *credential.Broker, n, status int) string {
	t.Helper()
	var got []string
	for range n {
		name, done := take(t, b)
		done(status)
		got = append(got, name)
	}
	return strings.Join(got, " ")
}

func TestPoolStrategies(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		strategy credential.Strategy
		want     string // after a, b, c were taken and b was then limited and has recovered
		first    string
	}{
		{"ordered", credential.Ordered, "a a a a", "a a a"},
		{"round robin", credential.RoundRobin, "a b c a", "a b c"},
		{"least recently used", credential.LeastRecentlyUsed, "a b c a", "a b c"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			b := newBroker(t, []credential.Binding{pooled(newPool(t, members("a", "b", "c"),
				credential.WithStrategy(tt.strategy)))})
			if got := takeAll(t, b, 3, http.StatusOK); got != tt.first {
				t.Errorf("first: %q, want %q", got, tt.first)
			}
			if got := takeAll(t, b, 4, http.StatusOK); got != tt.want {
				t.Errorf("then: %q, want %q", got, tt.want)
			}
		})
	}
}

// Round robin and least recently used differ once a member has rested.
func TestPoolAfterRest(t *testing.T) {
	t.Parallel()
	for strategy, want := range map[credential.Strategy]string{
		credential.RoundRobin:        "c a b",
		credential.LeastRecentlyUsed: "a c b",
	} {
		clock := newClock()
		b := newBroker(t, []credential.Binding{pooled(newPool(t, members("a", "b", "c"),
			credential.WithStrategy(strategy)))}, credential.WithClock(clock.Now))
		takeAll(t, b, 1, http.StatusTooManyRequests) // a rests
		if got := takeAll(t, b, 3, http.StatusOK); got != "b c b" {
			t.Errorf("strategy %d, while a rests: %q", strategy, got)
		}
		clock.Add(credential.DefaultRateLimitCooldown)
		if got := takeAll(t, b, 3, http.StatusOK); got != want {
			t.Errorf("strategy %d: %q, want %q", strategy, got, want)
		}
	}
}

func TestPoolCooldown(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		status int
		opts   []credential.PoolOption
		rest   time.Duration
	}{
		{"401", 401, nil, credential.DefaultRefusedCooldown},
		{"429", 429, nil, credential.DefaultRateLimitCooldown},
		{"403 by default", 403, nil, 0},
		{"500 by default", 500, nil, 0},
		{"no response", 0, nil, 0},
		{"403 set", 403, []credential.PoolOption{credential.WithCooldown(403, time.Hour)}, time.Hour},
		{"401 off", 401, []credential.PoolOption{credential.WithCooldown(401, 0)}, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			clock := newClock()
			p := newPool(t, members("a", "b"), tt.opts...)
			b := newBroker(t, []credential.Binding{pooled(p)}, credential.WithClock(clock.Now))
			first, done := take(t, b)
			done(tt.status)
			done(429) // a later call does nothing
			next, _ := take(t, b)
			want := "a"
			if tt.rest > 0 {
				want = "b"
			}
			if first != "a" || next != want {
				t.Fatalf("took %s then %s, want a then %s", first, next, want)
			}
			if tt.rest == 0 {
				return
			}
			if got := p.Stats()[0]; got.Cooled != 1 || !got.CoolingUntil.Equal(clock.Now().Add(tt.rest)) {
				t.Errorf("stats %+v", got)
			}
			clock.Add(tt.rest - time.Nanosecond)
			if got, _ := take(t, b); got != "b" {
				t.Errorf("just before the end: %s", got)
			}
			clock.Add(time.Nanosecond)
			if got, _ := take(t, b); got != "a" {
				t.Errorf("after the cooldown: %s", got)
			}
		})
	}
}

// A shorter cooldown does not cut a longer one.
func TestPoolCooldownDoesNotShrink(t *testing.T) {
	t.Parallel()
	clock := newClock()
	p := newPool(t, members("a", "b"))
	b := newBroker(t, []credential.Binding{pooled(p)}, credential.WithClock(clock.Now))
	_, one := take(t, b)
	_, two := take(t, b)
	one(401)
	two(429)
	if got := p.Stats()[0].CoolingUntil; !got.Equal(clock.Now().Add(credential.DefaultRefusedCooldown)) {
		t.Errorf("cooling until %v", got)
	}
}

func TestPoolExhausted(t *testing.T) {
	t.Parallel()
	clock := newClock()
	var sink audit.MemorySink
	rec := audit.New(&sink)
	b := newBroker(t, []credential.Binding{pooled(newPool(t, members("a", "b")))},
		credential.WithClock(clock.Now), credential.WithAudit(rec))
	takeAll(t, b, 2, http.StatusTooManyRequests)
	header, done, err := attach(t.Context(), t, b)
	if !errors.Is(err, credential.ErrPoolExhausted) || !errors.Is(err, credential.ErrUnavailable) {
		t.Fatalf("Attach: %v", err)
	}
	if header != "" || done != nil {
		t.Error("a refused request got a credential")
	}
	events := sink.Events()
	if last := events[len(events)-1]; last.Reason != "pool_exhausted" || last.Outcome != audit.OutcomeFailure {
		t.Errorf("event %+v", last)
	}
	if got := events[0].Details["member"]; got != "a" {
		t.Errorf("member of the first use: %v", got)
	}
	clock.Add(credential.DefaultRateLimitCooldown)
	if got, _ := take(t, b); got != "a" {
		t.Errorf("after the cooldown: %s", got)
	}
}

// A provider that fails is passed over at once, and rests.
func TestPoolProviderFailure(t *testing.T) {
	t.Parallel()
	clock := newClock()
	boom := errors.New("boom " + secret)
	var calls atomic.Int64
	broken := credential.Func(func(context.Context, string) (credential.Material, error) {
		calls.Add(1)
		return credential.Material{}, boom
	})
	p := newPool(t, []credential.Member{{Name: "broken", Provider: broken}, members("b")[0]})
	b := newBroker(t, []credential.Binding{pooled(p)}, credential.WithClock(clock.Now))
	if got := takeAll(t, b, 3, http.StatusOK); got != "b b b" || calls.Load() != 1 {
		t.Errorf("took %q with %d calls", got, calls.Load())
	}
	clock.Add(credential.DefaultFailureCooldown)
	takeAll(t, b, 1, http.StatusOK)
	if got := p.Stats()[0]; calls.Load() != 2 || got.Failed != 2 {
		t.Errorf("calls %d, stats %+v", calls.Load(), got)
	}

	only := newBroker(t, []credential.Binding{pooled(newPool(t,
		[]credential.Member{{Name: "broken", Provider: broken}}, credential.WithFailureCooldown(0)))})
	_, _, err := attach(t.Context(), t, only)
	if !errors.Is(err, boom) || !errors.Is(err, credential.ErrPoolExhausted) {
		t.Errorf("Attach: %v", err)
	}
	if text := fmt.Sprintf("%v %+v %#v %q", err, err, err, err); strings.Contains(text, secret) {
		t.Errorf("the error shows the secret: %s", text)
	}
}

// A caller that gives up does not cool a member down.
func TestPoolCanceledCaller(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	release := make(chan struct{})
	slow := credential.Func(func(context.Context, string) (credential.Material, error) {
		cancel()
		<-release
		return credential.Material{}, errors.New("late")
	})
	p := newPool(t, []credential.Member{{Name: "slow", Provider: slow}, members("b")[0]})
	b := newBroker(t, []credential.Binding{pooled(p)})
	_, _, err := attach(ctx, t, b)
	close(release)
	if !errors.Is(err, context.Canceled) || errors.Is(err, credential.ErrPoolExhausted) {
		t.Errorf("Attach: %v", err)
	}
	stats := p.Stats()
	if !stats[0].CoolingUntil.IsZero() || stats[0].Failed != 0 || stats[1].Chosen != 0 {
		t.Errorf("stats %+v", stats)
	}
}

// A refused version is passed to that member's provider, and a late 401 for an
// older version does not cool the member down.
func TestPoolRefresh(t *testing.T) {
	t.Parallel()
	clock := newClock()
	var version atomic.Int64
	version.Store(1)
	var stales sync.Map
	refreshable := credential.Func(func(_ context.Context, stale string) (credential.Material, error) {
		if stale != "" {
			stales.Store(stale, true)
			version.Add(1)
		}
		v := strconv.FormatInt(version.Load(), 10)
		return credential.Material{Secret: redact.NewSecret(secret + "-v" + v), Version: v}, nil
	})
	p := newPool(t, []credential.Member{{Name: "r", Provider: refreshable}, members("b")[0]})
	b := newBroker(t, []credential.Binding{pooled(p)}, credential.WithClock(clock.Now))
	_, early := take(t, b)
	_, late := take(t, b)
	early(401)
	if got, _ := take(t, b); got != "b" {
		t.Fatalf("while resting: %s", got)
	}
	clock.Add(credential.DefaultRefusedCooldown)
	if got, _ := take(t, b); got != "v2" {
		t.Fatalf("after the cooldown: %s", got)
	}
	if _, ok := stales.Load("1"); !ok {
		t.Error("the provider was not told of the refusal")
	}
	late(401) // of version 1
	if got, _ := take(t, b); got != "v2" {
		t.Errorf("after a late 401: %s", got)
	}
}

func TestPoolNeverCrossesTenantOrHosts(t *testing.T) {
	t.Parallel()
	p := newPool(t, members("a"))
	b := newBroker(t, []credential.Binding{pooled(p)})

	other := func(edit func(*credential.Binding)) []credential.Binding {
		bd := pooled(p)
		edit(&bd)
		return []credential.Binding{bd}
	}
	refused := map[string][]credential.Binding{
		"another tenant":  other(func(bd *credential.Binding) { bd.Tenant = "globex" }),
		"no tenant":       other(func(bd *credential.Binding) { bd.Tenant = "" }),
		"more hosts":      other(func(bd *credential.Binding) { bd.Hosts = append(slices.Clone(bd.Hosts), "evil.example") }),
		"fewer hosts":     other(func(bd *credential.Binding) { bd.Hosts = bd.Hosts[:1] }),
		"both in one set": {pooled(p), other(func(bd *credential.Binding) { bd.Tenant, bd.Ref = "globex", "x" })[0]},
	}
	for name, set := range refused {
		if _, err := credential.New(set); !errors.Is(err, credential.ErrInvalidBinding) {
			t.Errorf("New, %s: %v", name, err)
		}
		if err := b.Replace(t.Context(), set); !errors.Is(err, credential.ErrInvalidBinding) {
			t.Errorf("Replace, %s: %v", name, err)
		}
	}
	same := other(func(bd *credential.Binding) {
		bd.Ref = "api2"
		bd.Hosts = slices.Clone(bd.Hosts)
		slices.Reverse(bd.Hosts)
	})
	if err := b.Replace(t.Context(), append(same, pooled(p))); err != nil {
		t.Errorf("the same tenant and hosts: %v", err)
	}
	for _, tt := range []struct{ tenant, url string }{
		{"globex", "https://api.example.com/"},
		{"acme", "https://evil.example/"},
	} {
		req := newRequest(t, tt.url)
		if _, err := b.Attach(t.Context(), tt.tenant, "api", req); err == nil || req.Header.Get("Authorization") != "" {
			t.Errorf("%s %s: %v", tt.tenant, tt.url, err)
		}
	}
	if got := p.Stats()[0].Chosen; got != 0 {
		t.Errorf("a refused request chose a member %d times", got)
	}
}

// Replace keeps the state of a pool that stays.
func TestPoolReplaceKeepsCooldown(t *testing.T) {
	t.Parallel()
	p := newPool(t, members("a", "b"))
	b := newBroker(t, []credential.Binding{pooled(p)})
	takeAll(t, b, 1, http.StatusUnauthorized)
	if err := b.Replace(t.Context(), []credential.Binding{pooled(p)}); err != nil {
		t.Fatal(err)
	}
	if got, _ := take(t, b); got != "b" {
		t.Errorf("took %s", got)
	}
}

func TestPoolTransportNeverReplays(t *testing.T) {
	t.Parallel()
	for _, status := range []int{http.StatusUnauthorized, http.StatusTooManyRequests} {
		var mu sync.Mutex
		var seen []string
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			defer mu.Unlock()
			seen = append(seen, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "+secret+"-"))
			w.WriteHeader(status)
		}))
		t.Cleanup(srv.Close)
		bd := pooled(newPool(t, members("a", "b")))
		bd.Hosts = []string{"127.0.0.1"}
		client := &http.Client{Transport: newBroker(t, []credential.Binding{bd}).
			Transport("acme", "api", srv.Client().Transport)}
		for range 2 {
			res, err := client.Do(newRequest(t, srv.URL))
			if err != nil {
				t.Fatal(err)
			}
			_ = res.Body.Close()
			if res.StatusCode != status {
				t.Errorf("status %d", res.StatusCode)
			}
		}
		mu.Lock()
		if got := strings.Join(seen, " "); got != "a b" {
			t.Errorf("%d: the upstream saw %q, want one request each of a and b", status, got)
		}
		mu.Unlock()
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// A binding that becomes a pool while a 401 is on its way is not replayed.
func TestPoolReplacedDuringRequest(t *testing.T) {
	t.Parallel()
	b := newBroker(t, []credential.Binding{binding(credential.Static(secret))})
	sent := 0
	base := roundTripFunc(func(*http.Request) (*http.Response, error) {
		sent++
		if err := b.Replace(context.Background(),
			[]credential.Binding{pooled(newPool(t, members("a")))}); err != nil {
			t.Error(err)
		}
		return &http.Response{StatusCode: http.StatusUnauthorized, Body: io.NopCloser(strings.NewReader(""))}, nil
	})
	res, err := b.Transport("acme", "api", base).RoundTrip(newRequest(t, "https://api.example.com/"))
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if sent != 1 || res.StatusCode != http.StatusUnauthorized {
		t.Errorf("sent %d, status %d", sent, res.StatusCode)
	}
}

func TestPoolParallel(t *testing.T) {
	t.Parallel()
	for _, strategy := range []credential.Strategy{
		credential.Ordered, credential.RoundRobin, credential.LeastRecentlyUsed,
	} {
		p := newPool(t, members("a", "b", "c", "d"), credential.WithStrategy(strategy))
		b := newBroker(t, []credential.Binding{pooled(p)})
		var wg sync.WaitGroup
		var mu sync.Mutex
		count := map[string]int{}
		for range 100 {
			wg.Go(func() {
				header, done, err := attach(t.Context(), t, b)
				if err != nil {
					t.Errorf("Attach: %v", err)
					return
				}
				done(http.StatusOK)
				mu.Lock()
				defer mu.Unlock()
				count[header]++
			})
		}
		wg.Wait()
		var chosen uint64
		for _, s := range p.Stats() {
			chosen += s.Chosen
		}
		if chosen != 100 {
			t.Errorf("strategy %d: chosen %d times", strategy, chosen)
		}
		if strategy != credential.Ordered {
			for header, n := range count {
				if n != 25 {
					t.Errorf("strategy %d: a member served %d of 100 (%d headers)", strategy, n, len(header))
				}
			}
		}
	}
}

func TestPoolShowsNoSecret(t *testing.T) {
	t.Parallel()
	var sink audit.MemorySink
	rec := audit.New(&sink)
	var mu sync.Mutex
	var seen []credential.Observation
	p := newPool(t, members("a", "b"))
	bd := pooled(p)
	b := newBroker(t, []credential.Binding{bd}, credential.WithAudit(rec),
		credential.WithObserver(func(_ context.Context, o credential.Observation) {
			mu.Lock()
			defer mu.Unlock()
			seen = append(seen, o)
		}))
	takeAll(t, b, 2, http.StatusUnauthorized)
	_, _, exhausted := attach(t.Context(), t, b)
	if err := b.Replace(t.Context(), []credential.Binding{bd}); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if seen[0].Member != "a" || seen[1].Cooldown != credential.DefaultRefusedCooldown || seen[1].Member != "a" {
		t.Errorf("observations %+v", seen[:2])
	}
	text := fmt.Sprintf("%v %+v %#v %v %+v %#v %v %+v %v %+v %v %+v",
		p, p, p, p.Stats(), seen, sink.Events(), b, bd.Pool, exhausted, exhausted, members("a"), bd)
	if strings.Contains(text, secret) {
		t.Errorf("a secret shows: %s", text)
	}
	replaced := sink.Events()[len(sink.Events())-1]
	if !strings.Contains(fmt.Sprint(replaced.Details), "members:[a b]") {
		t.Errorf("replace event %v", replaced.Details)
	}
}

func TestNewPoolRefuses(t *testing.T) {
	t.Parallel()
	ok := members("a")
	tests := []struct {
		name    string
		members []credential.Member
		opts    []credential.PoolOption
		want    error
	}{
		{"no members", nil, nil, credential.ErrInvalidBinding},
		{"no name", []credential.Member{{Provider: ok[0].Provider}}, nil, credential.ErrInvalidBinding},
		{"long name", members(strings.Repeat("x", 257)), nil, credential.ErrInvalidBinding},
		{"no provider", []credential.Member{{Name: "a"}}, nil, credential.ErrInvalidBinding},
		{"name twice", members("a", "a"), nil, credential.ErrInvalidBinding},
		{"strategy", ok, []credential.PoolOption{credential.WithStrategy(9)}, credential.ErrInvalidOption},
		{"status", ok, []credential.PoolOption{credential.WithCooldown(200, time.Second)}, credential.ErrInvalidOption},
		{"duration", ok, []credential.PoolOption{credential.WithCooldown(429, -1)}, credential.ErrInvalidOption},
		{"failure", ok, []credential.PoolOption{credential.WithFailureCooldown(-1)}, credential.ErrInvalidOption},
	}
	for _, tt := range tests {
		if _, err := credential.NewPool(tt.members, tt.opts...); !errors.Is(err, tt.want) {
			t.Errorf("%s: %v", tt.name, err)
		}
	}
	both := pooled(newPool(t, ok, nil))
	both.Provider = ok[0].Provider
	for name, bd := range map[string]credential.Binding{"both": both, "zero pool": pooled(&credential.Pool{})} {
		if _, err := credential.New([]credential.Binding{bd}); !errors.Is(err, credential.ErrInvalidBinding) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// A member whose provider does not return is passed over after the timeout.
func TestPoolHangingProvider(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	hanging := credential.Func(func(context.Context, string) (credential.Material, error) {
		<-release
		return credential.Material{}, errors.New("late")
	})
	p := newPool(t, []credential.Member{{Name: "hanging", Provider: hanging}, members("b")[0]})
	b := newBroker(t, []credential.Binding{pooled(p)}, credential.WithTimeout(500*time.Millisecond))
	if got, _ := take(t, b); got != "b" {
		t.Errorf("took %s", got)
	}
	if got := p.Stats()[0].Failed; got != 1 {
		t.Errorf("failed %d times", got)
	}
}

// A scheme that fails refuses the request: it does not move on or cool down.
func TestPoolSchemeFailure(t *testing.T) {
	t.Parallel()
	p := newPool(t, []credential.Member{{Name: "bad", Provider: credential.Static("a\nb")}, members("b")[0]})
	b := newBroker(t, []credential.Binding{pooled(p)})
	for range 2 {
		if _, _, err := attach(t.Context(), t, b); !errors.Is(err, credential.ErrScheme) {
			t.Errorf("Attach: %v", err)
		}
	}
	if got := p.Stats(); got[0].Chosen != 2 || !got[0].CoolingUntil.IsZero() || got[1].Chosen != 0 {
		t.Errorf("stats %+v", got)
	}
}

// The members are copied.
func TestNewPoolCopies(t *testing.T) {
	t.Parallel()
	m := members("a")
	p := newPool(t, m)
	m[0] = members("z")[0]
	if got, _ := take(t, newBroker(t, []credential.Binding{pooled(p)})); got != "a" {
		t.Errorf("took %s", got)
	}
}
