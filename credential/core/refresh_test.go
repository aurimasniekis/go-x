package credential_test

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	credential "github.com/aurimasniekis/go-x/credential/core"
	"github.com/aurimasniekis/go-x/credential/core/credentialtest"
	"github.com/aurimasniekis/go-x/redact"
)

func staticFunc(value, user string) func(context.Context, string) (credential.Material, error) {
	return func(context.Context, string) (credential.Material, error) {
		return credential.Material{Secret: redact.NewSecret(value), Username: user, Version: "1"}, nil
	}
}

func TestRefreshRunsOnceAndSurvivesCancel(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var calls atomic.Int32
		release := make(chan struct{})
		var ended error
		b := newBroker(t, []credential.Binding{binding(credential.Func(
			func(ctx context.Context, _ string) (credential.Material, error) {
				calls.Add(1)
				<-release
				ended = ctx.Err()
				return credential.Material{Secret: redact.NewSecret(secret), Version: "1"}, ended
			}))})

		ctx, cancel := context.WithCancel(t.Context())
		first := make(chan error)
		go func() {
			_, _, err := attach(ctx, t, b)
			first <- err
		}()
		synctest.Wait()

		var wg sync.WaitGroup
		for range 20 {
			wg.Go(func() {
				got, _, err := attach(t.Context(), t, b)
				if err != nil || got != "Bearer "+secret {
					t.Errorf("follower: %q %v", got, err)
				}
			})
		}
		synctest.Wait()

		cancel()
		if err := <-first; !errors.Is(err, context.Canceled) || !errors.Is(err, credential.ErrUnavailable) {
			t.Errorf("canceled caller: %v", err)
		}
		close(release)
		wg.Wait()
		if ended != nil {
			t.Errorf("the provider's context ended with the caller's: %v", ended)
		}
		if n := calls.Load(); n != 1 {
			t.Errorf("provider calls = %d, want 1", n)
		}
	})
}

func TestUnauthorizedLeadsToOneNewVersion(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		p := credentialtest.New("v1", "v2", "v3")
		slow := credential.Func(func(ctx context.Context, stale string) (credential.Material, error) {
			time.Sleep(time.Second)
			return p.Material(ctx, stale)
		})
		b := newBroker(t, []credential.Binding{binding(slow)})

		dones := make([]func(int), 10)
		for i := range dones {
			got, done, err := attach(t.Context(), t, b)
			if err != nil || got != "Bearer v1" {
				t.Fatalf("attach: %q %v", got, err)
			}
			dones[i] = done
		}
		for _, done := range dones[:5] {
			done(http.StatusUnauthorized)
		}
		var wg sync.WaitGroup
		for range 10 {
			wg.Go(func() {
				if got, _, err := attach(t.Context(), t, b); err != nil || got != "Bearer v2" {
					t.Errorf("after 401: %q %v", got, err)
				}
			})
		}
		wg.Wait()
		// Late answers about the old version change nothing.
		for _, done := range dones[5:] {
			done(http.StatusUnauthorized)
		}
		got, done, err := attach(t.Context(), t, b)
		if err != nil || got != "Bearer v2" || p.Refreshes() != 1 {
			t.Errorf("got %q %v, refreshes %d", got, err, p.Refreshes())
		}
		// Other statuses refuse nothing, and only the first call counts.
		done(http.StatusForbidden)
		done(http.StatusUnauthorized)
		if got, _, err := attach(t.Context(), t, b); got != "Bearer v2" {
			t.Errorf("after 403: %q %v", got, err)
		}
	})
}

// A 401 that arrives while a call without a stale version is running must not
// hand that call's old material to later requests.
func TestRefusalDuringAFlight(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		p := credentialtest.New("v1", "v2")
		var hold atomic.Bool
		release := make(chan struct{})
		b := newBroker(t, []credential.Binding{binding(credential.Func(
			func(ctx context.Context, stale string) (credential.Material, error) {
				m, err := p.Material(ctx, stale)
				if hold.Load() && stale == "" {
					<-release
				}
				return m, err
			}))})
		_, done, err := attach(t.Context(), t, b)
		if err != nil {
			t.Fatal(err)
		}
		hold.Store(true)
		get := func(result chan<- string) {
			got, _, err := attach(t.Context(), t, b)
			if err != nil {
				t.Error(err)
			}
			result <- got
		}
		before, after := make(chan string, 1), make(chan string, 1)
		go get(before)
		synctest.Wait()
		done(http.StatusUnauthorized)
		go get(after) // joins the running call
		synctest.Wait()
		close(release)
		if a, z := <-before, <-after; a != "Bearer v1" || z != "Bearer v2" {
			t.Errorf("before the refusal got %q, after it %q", a, z)
		}
	})
}

func TestProviderCannotRefresh(t *testing.T) {
	t.Parallel()
	b := newBroker(t, []credential.Binding{binding(credential.Static(secret))})
	for range 3 {
		got, done, err := attach(t.Context(), t, b)
		if err != nil || got != "Bearer "+secret {
			t.Fatalf("attach: %q %v", got, err)
		}
		done(http.StatusUnauthorized)
	}
}

func TestRefreshFails(t *testing.T) {
	t.Parallel()
	p := credentialtest.New("v1")
	b := newBroker(t, []credential.Binding{binding(p)})
	_, done, err := attach(t.Context(), t, b)
	if err != nil {
		t.Fatal(err)
	}
	done(http.StatusUnauthorized)
	for range 2 {
		if got, _, err := attach(t.Context(), t, b); !errors.Is(err, credential.ErrUnavailable) || got != "" {
			t.Errorf("refused and not refreshable: %q %v", got, err)
		}
	}
}

func TestExpiry(t *testing.T) {
	t.Parallel()
	now := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	tests := []struct {
		name     string
		versions []string // returned in turn; the last repeats
		expired  []bool
		want     string
		calls    int
	}{
		{name: "fresh", versions: []string{"1"}, expired: []bool{false}, want: "1", calls: 1},
		{name: "newer is fresh", versions: []string{"1", "2"}, expired: []bool{true, false}, want: "2", calls: 2},
		{name: "same again", versions: []string{"1"}, expired: []bool{true}, calls: 2},
		{name: "always expired", versions: []string{"1", "2", "3"}, expired: []bool{true, true, true}, calls: 2},
		{name: "no version", versions: []string{""}, expired: []bool{true}, calls: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			calls := 0
			p := credential.Func(func(context.Context, string) (credential.Material, error) {
				i := min(calls, len(tt.versions)-1)
				calls++
				m := credential.Material{Secret: redact.NewSecret(tt.versions[i]), Version: tt.versions[i]}
				m.ExpiresAt = now.Add(time.Hour)
				if tt.expired[i] {
					m.ExpiresAt = now
				}
				return m, nil
			})
			b := newBroker(t, []credential.Binding{binding(p)}, credential.WithClock(func() time.Time { return now }))
			got, _, err := attach(t.Context(), t, b)
			if tt.want == "" {
				if !errors.Is(err, credential.ErrUnavailable) || got != "" {
					t.Errorf("got %q %v, want ErrUnavailable", got, err)
				}
			} else if err != nil || got != "Bearer "+tt.want {
				t.Errorf("got %q %v", got, err)
			}
			if calls != tt.calls {
				t.Errorf("calls = %d, want %d", calls, tt.calls)
			}
		})
	}
}

func TestExpiryByTheWallClock(t *testing.T) {
	t.Parallel()
	old := credential.Func(func(context.Context, string) (credential.Material, error) {
		return credential.Material{Secret: redact.NewSecret(secret), ExpiresAt: time.Unix(1, 0)}, nil
	})
	b := newBroker(t, []credential.Binding{binding(old)})
	if _, _, err := attach(t.Context(), t, b); !errors.Is(err, credential.ErrUnavailable) {
		t.Errorf("error = %v", err)
	}
}

func TestProviderTimeout(t *testing.T) {
	t.Parallel()
	for name, obeys := range map[string]bool{"obeys the context": true, "ignores the context": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var calls atomic.Int32
				release := make(chan struct{})
				b := newBroker(t, []credential.Binding{binding(credential.Func(
					func(ctx context.Context, _ string) (credential.Material, error) {
						calls.Add(1)
						if obeys {
							<-ctx.Done()
							return credential.Material{}, ctx.Err()
						}
						<-release
						return credential.Material{Secret: redact.NewSecret(secret)}, nil
					}))}, credential.WithTimeout(time.Minute))
				for range 2 {
					start := time.Now()
					_, _, err := attach(t.Context(), t, b)
					if !errors.Is(err, credential.ErrUnavailable) || !errors.Is(err, context.DeadlineExceeded) {
						t.Errorf("error = %v", err)
					}
					if waited := time.Since(start); waited > time.Minute {
						t.Errorf("waited %v", waited)
					}
					synctest.Wait() // let a provider that obeys return
				}
				// A provider that has not returned is not called again.
				want := int32(1)
				if obeys {
					want = 2
				}
				if n := calls.Load(); n != want {
					t.Errorf("calls = %d, want %d", n, want)
				}
				close(release)
			})
		})
	}
}

func TestProviderPanics(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	b := newBroker(t, []credential.Binding{binding(credential.Func(
		func(context.Context, string) (credential.Material, error) {
			if calls.Add(1) == 1 {
				panic("bad " + secret)
			}
			return credential.Material{Secret: redact.NewSecret(secret)}, nil
		}))})
	if _, _, err := attach(t.Context(), t, b); !errors.Is(err, credential.ErrUnavailable) {
		t.Fatalf("error = %v", err)
	}
	if _, _, err := attach(t.Context(), t, b); err != nil {
		t.Fatalf("after a panic: %v", err)
	}
}
