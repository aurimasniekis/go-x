package credential_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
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

// net/http, not the broker, resends an idempotent request when a reused
// connection drops before an answer.
func TestTransportBaseMayResend(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		disable bool
		handled int32
	}{
		"keep-alives":    {false, 3},
		"no keep-alives": {true, 2},
	} {
		var handled atomic.Int32
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if handled.Add(1) != 2 {
				return
			}
			conn, _, err := http.NewResponseController(w).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			_ = conn.Close()
		}))
		t.Cleanup(srv.Close)
		transport, ok := srv.Client().Transport.(*http.Transport)
		if !ok {
			t.Fatal("not an http.Transport")
		}
		base := transport.Clone()
		base.DisableKeepAlives = tt.disable
		t.Cleanup(base.CloseIdleConnections)
		bd := binding(credential.Static(secret))
		bd.Hosts = []string{"127.0.0.1"}
		rt := newBroker(t, []credential.Binding{bd}).Transport("acme", "api", base)
		for range 2 {
			res, err := rt.RoundTrip(newRequest(t, srv.URL))
			if err != nil {
				continue
			}
			_, _ = io.Copy(io.Discard, res.Body)
			_ = res.Body.Close()
		}
		if got := handled.Load(); got != tt.handled {
			t.Errorf("%s: the upstream handled %d requests, want %d", name, got, tt.handled)
		}
	}
}

// bindAs binds every pool to tenant in one new broker.
func bindAs(tenant string, pools ...*credential.Pool) error {
	bindings := make([]credential.Binding, len(pools))
	for i, p := range pools {
		bindings[i] = pooled(p)
		bindings[i].Tenant, bindings[i].Ref = tenant, strconv.Itoa(i)
	}
	_, err := credential.New(bindings)
	return err
}

func TestPoolRefusedSetTiesNothing(t *testing.T) {
	t.Parallel()
	free, taken := newPool(t, members("a")), newPool(t, members("b"))
	if err := bindAs("other", taken); err != nil {
		t.Fatal(err)
	}
	if err := bindAs("wrong", free, taken); !errors.Is(err, credential.ErrInvalidBinding) {
		t.Fatalf("a set with a taken pool: %v", err)
	}
	two := []credential.Binding{pooled(free), pooled(free)}
	two[1].Tenant = "second"
	if _, err := credential.New(two); !errors.Is(err, credential.ErrInvalidBinding) {
		t.Fatalf("one pool for two tenants: %v", err)
	}
	if err := bindAs("right", free); err != nil {
		t.Errorf("the refused set tied the pool: %v", err)
	}
}

func TestReplaceWithoutRecordTiesNothing(t *testing.T) {
	t.Parallel()
	down := errors.New("down")
	b := newBroker(t, nil, credential.WithAudit(audit.New(audit.SinkFunc(
		func(context.Context, audit.Event) error { return down }))))
	p := newPool(t, members("a"))
	if err := b.Replace(t.Context(), []credential.Binding{pooled(p)}); !errors.Is(err, credential.ErrAudit) {
		t.Fatalf("Replace: %v", err)
	}
	if err := bindAs("other", p); err != nil {
		t.Errorf("the unused set tied the pool: %v", err)
	}
}

// Another broker takes a pool while the record of Replace is written.
func TestReplaceLosesAPoolWhileRecording(t *testing.T) {
	t.Parallel()
	free, contested := newPool(t, members("a")), newPool(t, members("b"))
	var events []audit.Event
	rec := audit.New(audit.SinkFunc(func(_ context.Context, e audit.Event) error {
		if len(events) == 0 {
			if err := bindAs("other", contested); err != nil {
				return err
			}
		}
		events = append(events, e)
		return nil
	}))
	b := newBroker(t, nil, credential.WithAudit(rec))
	second := pooled(contested)
	second.Ref = "second"
	err := b.Replace(t.Context(), []credential.Binding{pooled(free), second})
	if !errors.Is(err, credential.ErrInvalidBinding) {
		t.Fatalf("Replace: %v", err)
	}
	if len(events) != 2 || events[1].Outcome != audit.OutcomeFailure || events[1].Reason != "pool_bound" {
		t.Errorf("events %+v", events)
	}
	if _, _, err := attach(t.Context(), t, b); !errors.Is(err, credential.ErrUnknownRef) {
		t.Errorf("the old set does not serve: %v", err)
	}
	if err := bindAs("third", free); err != nil {
		t.Errorf("the unused set tied a pool: %v", err)
	}
}

// Brokers that bind the same pools at the same time: one wins all of them. The
// set is large, so that their binding overlaps.
func TestPoolBoundOnceInParallel(t *testing.T) {
	t.Parallel()
	for round := range 200 {
		forward := make([]*credential.Pool, 64)
		backward := make([]*credential.Pool, len(forward))
		for i := range forward {
			forward[i] = newPool(t, members("a"))
			backward[len(backward)-1-i] = forward[i]
		}
		var errs [4]error
		var wg sync.WaitGroup
		start := make(chan struct{})
		for i := range errs {
			wg.Go(func() {
				pools := forward
				if i%2 == 1 {
					pools = backward
				}
				<-start
				errs[i] = bindAs("tenant-"+strconv.Itoa(i), pools...)
			})
		}
		close(start)
		wg.Wait()
		winner, won := "", 0
		for i, err := range errs {
			if err == nil {
				winner, won = "tenant-"+strconv.Itoa(i), won+1
			}
		}
		if won != 1 {
			t.Fatalf("round %d: %d brokers got the pools", round, won)
		}
		if err := bindAs(winner, forward...); err != nil {
			t.Fatalf("round %d: the winner does not have every pool: %v", round, err)
		}
	}
}

// newVersionPerCall signs or mints anew on every call.
func newVersionPerCall() credential.Provider {
	var n atomic.Int64
	return credential.Func(func(context.Context, string) (credential.Material, error) {
		return credential.Material{
			Secret: redact.NewSecret(secret + "-a"), Version: strconv.FormatInt(n.Add(1), 10),
		}, nil
	})
}

// Overlapping requests get every 401 for a version that a later call replaced.
func TestPoolCoolsAMemberWithAVersionPerCall(t *testing.T) {
	t.Parallel()
	pool := func(t *testing.T) (*credential.Pool, *credential.Broker) {
		t.Helper()
		p := newPool(t, []credential.Member{{Name: "a", Provider: newVersionPerCall()}, members("b")[0]})
		return p, newBroker(t, []credential.Binding{pooled(p)})
	}
	t.Run("two late refusals in a row", func(t *testing.T) {
		t.Parallel()
		p, b := pool(t)
		_, first := take(t, b)
		_, second := take(t, b)
		take(t, b)
		first(401)
		if got := p.Stats()[0].Cooled; got != 0 {
			t.Fatalf("one late refusal cooled the member %d times", got)
		}
		second(401)
		if got, _ := take(t, b); got != "b" || p.Stats()[0].Cooled != 1 {
			t.Errorf("took %s, stats %+v", got, p.Stats()[0])
		}
	})
	for _, status := range []int{200, 302} {
		t.Run(fmt.Sprintf("success %d between", status), func(t *testing.T) {
			t.Parallel()
			p, b := pool(t)
			_, first := take(t, b)
			_, second := take(t, b)
			_, third := take(t, b)
			take(t, b)
			first(401)
			second(status)
			third(401)
			if got := p.Stats()[0].Cooled; got != 0 {
				t.Errorf("cooled %d times", got)
			}
		})
	}
	t.Run("no success in a failure or no response", func(t *testing.T) {
		t.Parallel()
		p, b := pool(t)
		var done []func(int)
		for range 5 {
			_, d := take(t, b)
			done = append(done, d)
		}
		done[0](401)
		done[1](500)
		done[2](0)
		done[3](401)
		if got := p.Stats()[0].Cooled; got != 1 {
			t.Errorf("cooled %d times", got)
		}
	})
}

// A 401 is on its way while Replace turns the pool into a single provider.
func TestPoolReplacedByProviderDuringRequest(t *testing.T) {
	t.Parallel()
	b := newBroker(t, []credential.Binding{pooled(newPool(t, members("a")))})
	sent := 0
	base := roundTripper(func(*http.Request) (*http.Response, error) {
		sent++
		if err := b.Replace(context.Background(),
			[]credential.Binding{binding(credential.Static("other"))}); err != nil {
			t.Error(err)
		}
		return &http.Response{StatusCode: http.StatusUnauthorized, Body: http.NoBody}, nil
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

// Replace installs a pool while the provider refreshes after a 401. Nothing is
// sent again, and no use of the pool is chosen, recorded or observed.
func TestPoolInstalledDuringRefresh(t *testing.T) {
	t.Parallel()
	p := newPool(t, members("a"))
	var b *credential.Broker
	provider := credential.Func(func(ctx context.Context, stale string) (credential.Material, error) {
		if stale == "" {
			return credential.Material{Secret: redact.NewSecret("one"), Version: "1"}, nil
		}
		if err := b.Replace(ctx, []credential.Binding{pooled(p)}); err != nil {
			t.Error(err)
		}
		return credential.Material{Secret: redact.NewSecret("two"), Version: "2"}, nil
	})
	var events audit.MemorySink
	var observed []credential.Observation
	b = newBroker(t, []credential.Binding{binding(provider)}, credential.WithAudit(audit.New(&events)),
		credential.WithObserver(func(_ context.Context, o credential.Observation) { observed = append(observed, o) }))
	sent := 0
	base := roundTripper(func(*http.Request) (*http.Response, error) {
		sent++
		return &http.Response{StatusCode: http.StatusUnauthorized, Body: http.NoBody}, nil
	})
	res, err := b.Transport("acme", "api", base).RoundTrip(newRequest(t, "https://api.example.com/"))
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if sent != 1 || res.StatusCode != http.StatusUnauthorized {
		t.Errorf("sent %d, status %d", sent, res.StatusCode)
	}
	uses := 0
	for _, e := range events.Events() {
		if e.Action == "credential.use" && e.Outcome == audit.OutcomeSuccess {
			uses++
		}
	}
	if got := p.Stats()[0].Chosen; got != 0 || uses != 1 || len(observed) != 2 {
		t.Errorf("chosen %d, successful uses %d, observations %+v", got, uses, observed)
	}
}

// A clock that jumped ahead and was corrected does not keep a member resting.
func TestPoolRestIsCapped(t *testing.T) {
	t.Parallel()
	clock := newClock()
	p := newPool(t, members("a"))
	b := newBroker(t, []credential.Binding{pooled(p)}, credential.WithClock(clock.Now))
	const year = 365 * 24 * time.Hour
	clock.Add(year)
	takeAll(t, b, 1, http.StatusTooManyRequests)
	clock.Add(-year)
	if _, _, err := attach(t.Context(), t, b); !errors.Is(err, credential.ErrPoolExhausted) {
		t.Fatalf("Attach: %v", err)
	}
	// The longest cooldown of this pool is the one for 401.
	want := clock.Now().Add(credential.DefaultRefusedCooldown)
	if got := p.Stats()[0].CoolingUntil; !got.Equal(want) {
		t.Errorf("cooling until %v, want %v", got, want)
	}
	clock.Add(credential.DefaultRefusedCooldown)
	take(t, b)
}

func TestPoolEventsNameTheMember(t *testing.T) {
	t.Parallel()
	var events audit.MemorySink
	p := newPool(t, []credential.Member{{Name: "bad", Provider: credential.Static("a\nb")}})
	b := newBroker(t, []credential.Binding{pooled(p)}, credential.WithAudit(audit.New(&events)))
	if _, _, err := attach(t.Context(), t, b); !errors.Is(err, credential.ErrScheme) {
		t.Fatalf("Attach: %v", err)
	}
	good := newBroker(t, []credential.Binding{pooled(newPool(t, members("good")))},
		credential.WithAudit(audit.New(&events)))
	takeAll(t, good, 1, http.StatusUnauthorized)
	got := map[string]any{}
	for _, e := range events.Events() {
		got[e.Reason] = e.Details["member"]
	}
	if got["scheme_failed"] != "bad" || got["upstream_refused"] != "good" {
		t.Errorf("members by reason %v", got)
	}
}

func TestPoolObservesPassedOver(t *testing.T) {
	t.Parallel()
	var seen []credential.Observation
	failing := credential.Static("")
	p := newPool(t, []credential.Member{{Name: "x", Provider: failing}, {Name: "y", Provider: failing}, members("z")[0]})
	b := newBroker(t, []credential.Binding{pooled(p)},
		credential.WithObserver(func(_ context.Context, o credential.Observation) { seen = append(seen, o) }))
	take(t, b)
	if len(seen) != 1 || seen[0].PassedOver != 2 || seen[0].Member != "z" {
		t.Errorf("observations %+v", seen)
	}
}

func TestPoolCanceledChoosesNobody(t *testing.T) {
	t.Parallel()
	p := newPool(t, members("a"))
	b := newBroker(t, []credential.Binding{pooled(p)})
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, err := attach(ctx, t, b); !errors.Is(err, context.Canceled) {
		t.Errorf("Attach: %v", err)
	}
	if got := p.Stats()[0]; got.Chosen != 0 || got.Failed != 0 {
		t.Errorf("stats %+v", got)
	}
}

func TestPoolPrintsNoMember(t *testing.T) {
	t.Parallel()
	p := newPool(t, members("zebra"))
	text := fmt.Sprintf("%v %+v %#v %s %q %d", p, p, p, p, p, p)
	if strings.Contains(text, "zebra") {
		t.Errorf("a member shows: %s", text)
	}
}

func TestReplaceEventKeepsAPoolWithLongNames(t *testing.T) {
	t.Parallel()
	names := make([]string, 40)
	for i := range names {
		names[i] = fmt.Sprintf("%0250d", i)
	}
	var events audit.MemorySink
	b := newBroker(t, nil, credential.WithAudit(audit.New(&events)))
	if err := b.Replace(t.Context(), []credential.Binding{pooled(newPool(t, members(names...)))}); err != nil {
		t.Fatal(err)
	}
	d := events.Events()[0].Details
	listed, ok := d["bindings"].([]any)
	if !ok || len(listed) != 1 || d["omitted"] != 0 {
		t.Fatalf("details %.300v", d)
	}
	item, ok := listed[0].(map[string]any)
	if !ok || item["ref"] != "api" || item["members_omitted"] != 40 || item["members"] != nil {
		t.Errorf("listed %.300v", listed[0])
	}
}
