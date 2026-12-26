package webhook_test

import (
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aurimasniekis/go-x/backoff"
	"github.com/aurimasniekis/go-x/clock"
	"github.com/aurimasniekis/go-x/webhook"
)

// fakeNetwork answers 200 at once, except for hosts that are dead: those
// requests hang until the sender gives up. It lets Run work in a synctest
// bubble, where time is virtual.
type fakeNetwork struct {
	mu    sync.Mutex
	dead  map[string]bool
	hosts []string // of every request, in order
}

func newFakeNetwork(f *fixture) *fakeNetwork {
	n := &fakeNetwork{dead: map[string]bool{}}
	f.hooks.UseTransport(n)
	return n
}

func (n *fakeNetwork) RoundTrip(req *http.Request) (*http.Response, error) {
	n.mu.Lock()
	n.hosts = append(n.hosts, req.URL.Hostname())
	dead := n.dead[req.URL.Hostname()]
	n.mu.Unlock()
	if dead {
		<-req.Context().Done()
		return nil, req.Context().Err()
	}
	return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
}

func (n *fakeNetwork) kill(hosts ...string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, h := range hosts {
		n.dead[h] = true
	}
}

func (n *fakeNetwork) all() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return slices.Clone(n.hosts)
}

func (n *fakeNetwork) count(host string) int {
	c := 0
	for _, h := range n.all() {
		if h == host {
			c++
		}
	}
	return c
}

// Events of a healthy endpoint are sent at the same virtual instant they are
// enqueued, with more dead endpoints than slots and through their retry
// rounds.
func TestDeadReceiversDoNotDelayAHealthyOne(t *testing.T) {
	t.Parallel()
	for _, dead := range []int{2, 12} {
		t.Run(fmt.Sprint(dead, " dead"), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f := newFixture(t, webhook.WithClock(clock.System()))
				network := newFakeNetwork(f)
				f.endpoint(t, "https://healthy.example.com", "healthy")
				for i := range dead {
					host := fmt.Sprintf("dead%d.example.com", i)
					network.kill(host)
					f.endpoint(t, "https://"+host, "dead")
				}
				for range 10 {
					f.enqueue(t, webhook.Event{Type: "dead"})
				}
				run(t, f.hooks)
				// Until every dead endpoint had its first send, one may have to wait.
				time.Sleep(time.Duration(dead) * webhook.DefaultTimeout)
				for i := range dead {
					if network.count(fmt.Sprintf("dead%d.example.com", i)) == 0 {
						t.Fatalf("dead endpoint %d got no turn", i)
					}
				}
				for round := range 10 {
					fresh := fmt.Sprintf("fresh%d", round)
					f.endpoint(t, "https://"+fresh+".example.com", fresh)
					f.enqueue(t, webhook.Event{Type: "healthy"})
					f.enqueue(t, webhook.Event{Type: fresh})
					synctest.Wait() // no time passes
					if got := network.count("healthy.example.com"); got != round+1 {
						t.Fatalf("round %d: healthy endpoint got %d", round, got)
					}
					if network.count(fresh+".example.com") != 1 {
						t.Fatalf("round %d: new endpoint got nothing", round)
					}
					time.Sleep(97 * time.Second)
				}
			})
		})
	}
}

// Endpoints that answered so far and then die with a backlog do not take every
// slot either.
func TestReceiversDyingTogether(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t, webhook.WithClock(clock.System()))
		network := newFakeNetwork(f)
		f.endpoint(t, "https://a.example.com", "x")
		f.endpoint(t, "https://b.example.com", "x")
		f.endpoint(t, "https://healthy.example.com", "healthy")
		run(t, f.hooks)
		f.enqueue(t, webhook.Event{Type: "x"})
		synctest.Wait()
		network.kill("a.example.com", "b.example.com")
		for range 20 {
			f.enqueue(t, webhook.Event{Type: "x"})
		}
		synctest.Wait()
		// One send each, and three additional ones between them.
		if got := network.count("a.example.com") + network.count("b.example.com") - 2; got != 5 {
			t.Errorf("%d sends hang", got)
		}
		f.enqueue(t, webhook.Event{Type: "healthy"})
		synctest.Wait()
		if network.count("healthy.example.com") != 1 {
			t.Error("the healthy endpoint waits")
		}
	})
}

func TestEndpointsTakeTurns(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	network := newFakeNetwork(f)
	for _, host := range []string{"a", "b", "c"} {
		f.endpoint(t, "https://"+host+".example.com")
	}
	f.enqueue(t, webhook.Event{Type: "x"})
	f.enqueue(t, webhook.Event{Type: "y"})
	f.drain(t, 6)
	want := []string{"c.example.com", "b.example.com", "a.example.com", "c.example.com", "b.example.com", "a.example.com"}
	if got := network.all(); !slices.Equal(got, want) {
		t.Errorf("order = %v", got)
	}
}

// Rows written while the clock was two days ahead do not wait two days.
func TestClockWasAhead(t *testing.T) {
	t.Parallel()
	f := newFixture(t)
	r := newReceiver(t)
	f.endpoint(t, r.URL)
	ahead := f.open(t, local(), webhook.WithClock(clock.NewFake(start.Add(48*time.Hour))))
	enqueue(t, f.db, ahead, webhook.Event{Type: "a"})
	enqueue(t, f.db, ahead, webhook.Event{Type: "b"})
	if _, ok, err := ahead.ClaimOne(t.Context()); !ok || err != nil { // and its sender died
		t.Fatal(ok, err)
	}
	f.drain(t, 2)

	// A pause that the backoff can produce is kept.
	r.status.Store(http.StatusInternalServerError)
	f.hooks = f.open(t, local(), webhook.WithBackoff(backoff.Policy{Base: time.Hour, Max: time.Hour}))
	f.enqueue(t, webhook.Event{Type: "c"})
	f.drain(t, 1)
	f.drain(t, 0)
}

func TestExpiredSecretIsForgotten(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := newFixture(t, webhook.WithClock(clock.System()))
		e, _ := f.endpoint(t, "https://a.example.com")
		if _, err := f.hooks.RotateSecret(t.Context(), f.db.Write(), e.ID, 90*time.Minute); err != nil {
			t.Fatal(err)
		}
		run(t, f.hooks)
		state := func() (stored, reported bool) {
			t.Helper()
			synctest.Wait()
			err := f.db.Read().QueryRowContext(t.Context(),
				"SELECT previous_secret IS NOT NULL OR previous_expires_at <> 0 FROM webhook_endpoints").Scan(&stored)
			if err != nil {
				t.Fatal(err)
			}
			list, err := f.hooks.Endpoints(t.Context(), f.db.Read())
			if err != nil {
				t.Fatal(err)
			}
			return stored, !list[0].PreviousSecretExpiresAt.IsZero()
		}
		time.Sleep(80 * time.Minute)
		if stored, reported := state(); !stored || !reported {
			t.Error("forgotten during the overlap", stored, reported)
		}
		time.Sleep(11 * time.Minute)
		if _, reported := state(); reported {
			t.Error("an expired secret is reported")
		}
		time.Sleep(time.Hour)
		if stored, _ := state(); stored {
			t.Error("an expired secret is still stored")
		}
	})
}
