package oauthclient_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/oauth2"

	"github.com/aurimasniekis/go-x/auth/oauthclient"
)

func TestConnectAndRefresh(t *testing.T) {
	t.Parallel()
	for name, newStore := range stores() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, newStore(t))
			ctx := t.Context()
			if _, err := e.m.Token(ctx, owner); !errors.Is(err, oauthclient.ErrNotConnected) {
				t.Fatalf("Token before connect = %v, want ErrNotConnected", err)
			}
			e.connect(t, owner)
			a, err := e.m.Account(ctx, owner)
			if err != nil {
				t.Fatal(err)
			}
			want := e.clock.Now().Add(time.Hour)
			if a.State != oauthclient.StateConnected || !a.ExpiresAt.Equal(want) || !a.ConnectedAt.Equal(e.clock.Now()) ||
				!slices.Equal(a.Scopes, []string{"read", "write"}) || a.Provider != oauthclient.DefaultProvider {
				t.Fatalf("Account = %+v", a)
			}
			first := e.token(t)

			e.clock.Advance(time.Hour - 2*time.Minute)
			if got := e.token(t); got != first || len(e.p.refreshed()) != 0 {
				t.Fatalf("refreshed before the leeway: %q", got)
			}
			e.clock.Advance(90 * time.Second)
			e.p.set(func() { e.p.scope = "read" })
			second := e.token(t)
			if second == first {
				t.Fatal("not refreshed within the leeway")
			}
			// The rotated refresh token was stored: the next refresh uses it,
			// and the provider would reject the old one.
			e.clock.Advance(time.Hour)
			if third := e.token(t); third == second {
				t.Fatal("not refreshed after expiry")
			}
			used := e.p.refreshed()
			if len(used) != 2 || used[0] == used[1] {
				t.Fatalf("refresh tokens used = %v", used)
			}
			if a, _ = e.m.Account(ctx, owner); !slices.Equal(a.Scopes, []string{"read"}) {
				t.Fatalf("Scopes = %v, want the reported ones", a.Scopes)
			}
			e.p.set(func() {
				if !slices.Equal(e.p.basicAuth, []bool{true, true, true}) {
					t.Errorf("client authentication = %v, want one header request each", e.p.basicAuth)
				}
			})
		})
	}
}

func TestSingleFlight(t *testing.T) {
	t.Parallel()
	for name, newStore := range stores() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, newStore(t))
			e.connect(t, owner)
			e.connect(t, "user-2")
			e.clock.Advance(2 * time.Hour)

			const callers = 32
			var once sync.Once
			arrived, release := make(chan struct{}), make(chan struct{})
			e.p.set(func() {
				e.p.onRefresh = func() {
					once.Do(func() { close(arrived) })
					<-release
				}
			})
			got := make([]string, callers)
			var wg sync.WaitGroup
			for i := range callers {
				wg.Go(func() {
					tok, err := e.m.Token(context.Background(), owner)
					if err != nil {
						t.Error(err)
						return
					}
					got[i] = tok.AccessToken
				})
			}
			<-arrived
			close(release)
			wg.Wait()
			if n := len(e.p.refreshed()); n != 1 {
				t.Fatalf("%d refreshes for %d callers, want 1", n, callers)
			}
			for _, g := range got {
				if g != got[0] || g == "" {
					t.Fatalf("callers got different tokens: %v", got)
				}
			}

			// Many requests reporting the same rejected token refresh once.
			for range callers {
				wg.Go(func() {
					tok, err := e.m.Refresh(context.Background(), owner, got[0])
					if err != nil || tok.AccessToken == got[0] {
						t.Errorf("Refresh = %v, %v", tok, err)
					}
				})
			}
			wg.Wait()
			if n := len(e.p.refreshed()); n != 2 {
				t.Fatalf("%d refreshes, want 2", n)
			}
		})
	}
}

func TestWaiterAndLeaderCancel(t *testing.T) {
	t.Parallel()
	e := newEnv(t, oauthclient.NewMemoryStore())
	e.connect(t, owner)
	e.clock.Advance(2 * time.Hour)
	arrived, release := make(chan struct{}), make(chan struct{})
	e.p.set(func() {
		e.p.onRefresh = func() {
			close(arrived)
			<-release
		}
	})
	ctx, cancel := context.WithCancel(context.Background())
	leader := make(chan error, 1)
	go func() {
		_, err := e.m.Token(ctx, owner)
		leader <- err
	}()
	<-arrived

	waiting, stop := context.WithCancel(context.Background())
	waiter := make(chan error, 1)
	go func() {
		_, err := e.m.Token(waiting, owner)
		waiter <- err
	}()
	stop()
	if err := <-waiter; !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled waiter = %v", err)
	}
	// Canceling the caller that runs the refresh does not abort it: the
	// rotated token would be lost.
	cancel()
	close(release)
	if err := <-leader; err != nil {
		t.Fatalf("leader = %v", err)
	}
	if _, err := e.m.Token(ctx, owner); !errors.Is(err, context.Canceled) {
		t.Fatalf("Token with a done context = %v", err)
	}
	e.p.set(func() { e.p.onRefresh = nil })
	e.clock.Advance(2 * time.Hour)
	e.token(t)
}

func TestReauthRequired(t *testing.T) {
	t.Parallel()
	for name, newStore := range stores() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, newStore(t))
			ctx := t.Context()
			e.connect(t, owner)
			e.clock.Advance(2 * time.Hour)
			e.p.set(func() { e.p.refresh = map[string]bool{} })

			_, err := e.m.Token(ctx, owner)
			var te *oauthclient.TokenError
			if !errors.Is(err, oauthclient.ErrReauthRequired) || !errors.As(err, &te) || te.Code != "invalid_grant" {
				t.Fatalf("Token = %v", err)
			}
			// Another manager sees the stored state too.
			for _, m := range []*oauthclient.Manager{e.m, e.m, e.manager(t, e.store)} {
				if _, err := m.Token(ctx, owner); !errors.Is(err, oauthclient.ErrReauthRequired) {
					t.Fatalf("Token = %v, want ErrReauthRequired", err)
				}
				if _, err := m.Refresh(ctx, owner, "x"); !errors.Is(err, oauthclient.ErrReauthRequired) {
					t.Fatalf("Refresh = %v, want ErrReauthRequired", err)
				}
			}
			if n := len(e.p.refreshed()); n != 1 {
				t.Fatalf("stale token presented %d times, want once", n)
			}
			a, err := e.m.Account(ctx, owner)
			if err != nil || a.State != oauthclient.StateReauthRequired || a.ReauthReason != "invalid_grant" {
				t.Fatalf("Account = %+v, %v", a, err)
			}

			// A denied or failed connect leaves the state alone.
			u, err := e.m.Connect(ctx, owner)
			if err != nil {
				t.Fatal(err)
			}
			q := e.p.authorize(t, u)
			q.Set("code", "wrong")
			if _, err := e.m.Callback(ctx, owner, q); !errors.As(err, &te) || te.Op != "exchange" {
				t.Fatalf("Callback = %v", err)
			}
			if _, err := e.m.Token(ctx, owner); !errors.Is(err, oauthclient.ErrReauthRequired) {
				t.Fatalf("after failed connect: %v", err)
			}

			e.connect(t, owner)
			if a, _ = e.m.Account(ctx, owner); a.State != oauthclient.StateConnected || a.ReauthReason != "" {
				t.Fatalf("after reconnect: %+v", a)
			}
			e.token(t)
		})
	}
}

func TestClassifier(t *testing.T) {
	t.Parallel()
	custom := func(err error) bool {
		var re *oauth2.RetrieveError
		return errors.As(err, &re) && re.ErrorCode == "consent_required"
	}
	e := newEnv(t, oauthclient.NewMemoryStore(), oauthclient.WithClassifier(custom), oauthclient.WithClassifier(nil))
	e.connect(t, owner)
	e.clock.Advance(2 * time.Hour)
	e.p.set(func() {
		e.p.fail = func(int) (int, string) { return http.StatusForbidden, `{"error":"consent_required"}` }
	})
	if _, err := e.m.Token(t.Context(), owner); !errors.Is(err, oauthclient.ErrReauthRequired) {
		t.Fatalf("Token = %v", err)
	}
	if a, _ := e.m.Account(t.Context(), owner); a.ReauthReason != "consent_required" {
		t.Fatalf("Account = %+v", a)
	}
}

func TestTransientErrors(t *testing.T) {
	t.Parallel()
	const secret = "SECRET-IN-BODY"
	tests := []struct {
		name   string
		status int
		body   string
		times  int // failing attempts
		calls  int
		ok     bool
		delays []time.Duration
	}{
		{name: "server error then success", status: 503, times: 2, calls: 3, ok: true, delays: []time.Duration{time.Second, 2 * time.Second}},
		{name: "rate limited", status: 429, times: 1, calls: 2, ok: true, delays: []time.Duration{2 * time.Second}},
		{name: "server errors exhaust", status: 500, body: secret, times: 9, calls: 3, delays: []time.Duration{time.Second, 2 * time.Second}},
		{name: "client error is not retried", status: 401, body: `{"error":"invalid_client","x":"` + secret + `"}`, times: 9, calls: 1},
		{name: "malformed code is dropped", status: 400, body: `{"error":"<script>"}`, times: 9, calls: 1},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, oauthclient.NewMemoryStore(),
				oauthclient.WithRetry(3, oauthclientPolicy()))
			e.connect(t, owner)
			e.clock.Advance(2 * time.Hour)
			e.p.set(func() {
				e.p.fail = func(call int) (int, string) {
					if call > tc.times {
						return 0, ""
					}
					return tc.status, tc.body
				}
			})
			_, err := e.m.Token(t.Context(), owner)
			if (err == nil) != tc.ok {
				t.Fatalf("Token = %v", err)
			}
			if err != nil {
				var te *oauthclient.TokenError
				if !errors.As(err, &te) || te.StatusCode != tc.status || strings.Contains(err.Error(), secret) ||
					strings.Contains(err.Error(), "<script>") {
					t.Fatalf("error = %v", err)
				}
			}
			if n := len(e.p.refreshed()); n != tc.calls {
				t.Fatalf("calls = %d, want %d", n, tc.calls)
			}
			if got := e.clock.slept(); !slices.Equal(got, tc.delays) {
				t.Fatalf("delays = %v, want %v", got, tc.delays)
			}
			// The account stays connected and recovers.
			e.p.set(func() { e.p.fail = nil })
			e.token(t)
		})
	}
}

func TestTransientKeepsValidToken(t *testing.T) {
	t.Parallel()
	e := newEnv(t, oauthclient.NewMemoryStore())
	e.connect(t, owner)
	first := e.token(t)
	e.clock.Advance(time.Hour - 30*time.Second)
	e.p.set(func() { e.p.fail = func(int) (int, string) { return 500, "" } })
	if got := e.token(t); got != first {
		t.Fatalf("token = %q, want the still valid %q", got, first)
	}
	// A rejected or expired token is not handed out again.
	if _, err := e.m.Refresh(t.Context(), owner, first); err == nil {
		t.Fatal("Refresh returned the rejected token")
	}
	e.clock.Advance(time.Minute)
	if _, err := e.m.Token(t.Context(), owner); err == nil {
		t.Fatal("Token returned an expired token")
	}
}

func TestUnreachableProvider(t *testing.T) {
	t.Parallel()
	e := newEnv(t, oauthclient.NewMemoryStore())
	e.connect(t, owner)
	e.clock.Advance(2 * time.Hour)
	e.p.srv.Close()
	_, err := e.m.Token(t.Context(), owner)
	if err == nil || errors.Is(err, oauthclient.ErrReauthRequired) || len(e.clock.slept()) != 2 {
		t.Fatalf("Token = %v after %v", err, e.clock.slept())
	}
}

func TestSaveFailureKeepsRotatedToken(t *testing.T) {
	t.Parallel()
	for name, newStore := range stores() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := &flaky{Store: newStore(t)}
			e := newEnv(t, st)
			e.connect(t, owner)
			first := e.token(t)
			e.clock.Advance(2 * time.Hour)

			st.set("replace", 100)
			for range 2 {
				if _, err := e.m.Token(t.Context(), owner); !errors.Is(err, errBroken) {
					t.Fatalf("Token = %v: a token was used before it was saved", err)
				}
			}
			if n := len(e.p.refreshed()); n != 1 {
				t.Fatalf("refreshes = %d: the replaced token must not be used again", n)
			}
			st.set("replace", 0)
			if got := e.token(t); got == first || len(e.p.refreshed()) != 1 {
				t.Fatalf("token = %q after %d refreshes", got, len(e.p.refreshed()))
			}
			e.clock.Advance(2 * time.Hour)
			e.token(t) // the saved refresh token works
		})
	}
}

func TestSaveFailureKeepsReauth(t *testing.T) {
	t.Parallel()
	st := &flaky{Store: oauthclient.NewMemoryStore()}
	e := newEnv(t, st)
	ctx := t.Context()
	e.connect(t, owner)
	e.p.set(func() { e.p.refresh = map[string]bool{} })
	first := e.token(t)
	st.set("replace", 100)
	_, err := e.m.Refresh(ctx, owner, first)
	if !errors.Is(err, oauthclient.ErrReauthRequired) || !errors.Is(err, errBroken) {
		t.Fatalf("Refresh = %v", err)
	}
	if a, _ := e.m.Account(ctx, owner); a.State != oauthclient.StateReauthRequired {
		t.Fatalf("Account = %+v", a)
	}
	if _, err := e.m.Token(ctx, owner); !errors.Is(err, errBroken) {
		t.Fatalf("Token = %v", err)
	}
	st.set("replace", 0)
	if _, err := e.m.Token(ctx, owner); !errors.Is(err, oauthclient.ErrReauthRequired) {
		t.Fatalf("Token = %v", err)
	}
	if n := len(e.p.refreshed()); n != 1 {
		t.Fatalf("refreshes = %d", n)
	}
}

func TestAmbiguousCommit(t *testing.T) {
	t.Parallel()
	st := &flaky{Store: oauthclient.NewMemoryStore()}
	e := newEnv(t, st)
	e.connect(t, owner)
	e.clock.Advance(2 * time.Hour)
	st.set("ambiguous", 1)
	e.token(t)
	if n := len(e.p.refreshed()); n != 1 {
		t.Fatalf("refreshes = %d", n)
	}
}

// Another process changes the record while a refresh is in flight: the
// result of the refresh is discarded.
func TestChangedDuringRefresh(t *testing.T) {
	t.Parallel()
	for name, newStore := range stores() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for _, action := range []string{"reconnect", "disconnect", "reconnect then refused"} {
				e := newEnv(t, newStore(t))
				other := e.manager(t, e.store)
				e.connect(t, owner)
				e.clock.Advance(2 * time.Hour)
				var once sync.Once
				e.p.set(func() {
					if action == "reconnect then refused" {
						e.p.fail = func(int) (int, string) { return 400, invalidGrant }
					}
					e.p.onRefresh = func() {
						once.Do(func() {
							if action == "disconnect" {
								if err := other.Disconnect(context.Background(), owner); err != nil {
									t.Error(err)
								}
								return
							}
							u, err := other.Connect(context.Background(), owner)
							if err != nil {
								t.Error(err)
								return
							}
							if _, err := other.Callback(context.Background(), owner, e.p.authorize(t, u)); err != nil {
								t.Error(err)
							}
						})
					}
				})
				_, err := e.m.Token(t.Context(), owner)
				if action == "disconnect" {
					if !errors.Is(err, oauthclient.ErrNotConnected) {
						t.Fatalf("%s: Token = %v", action, err)
					}
				} else if err != nil {
					t.Fatalf("%s: Token = %v", action, err)
				}
			}
		})
	}
}

func TestNoRefreshToken(t *testing.T) {
	t.Parallel()
	e := newEnv(t, oauthclient.NewMemoryStore())
	e.p.set(func() { e.p.noRefresh = true })
	e.connect(t, owner)
	first := e.token(t)
	e.clock.Advance(time.Hour - time.Second)
	if got := e.token(t); got != first {
		t.Fatalf("token = %q", got)
	}
	e.clock.Advance(time.Second)
	if _, err := e.m.Token(t.Context(), owner); !errors.Is(err, oauthclient.ErrReauthRequired) {
		t.Fatalf("Token = %v", err)
	}
	if a, _ := e.m.Account(t.Context(), owner); a.ReauthReason != "no_refresh_token" {
		t.Fatalf("Account = %+v", a)
	}
}

func TestLifetimeAndKeptRefreshToken(t *testing.T) {
	t.Parallel()
	e := newEnv(t, oauthclient.NewMemoryStore(), oauthclient.WithDefaultLifetime(10*time.Minute),
		oauthclient.WithLeeway(0))
	e.p.set(func() { e.p.expiresIn, e.p.keepRefresh = 0, false })
	e.connect(t, owner)
	e.p.set(func() { e.p.keepRefresh = true })
	first := e.token(t)
	e.clock.Advance(10 * time.Minute)
	second := e.token(t)
	e.clock.Advance(10 * time.Minute)
	third := e.token(t)
	used := e.p.refreshed()
	if first == second || second == third || len(used) != 2 || used[0] != used[1] {
		t.Fatalf("tokens %q %q %q, refresh tokens %v", first, second, third, used)
	}
}

func TestProvidersShareAStore(t *testing.T) {
	t.Parallel()
	e := newEnv(t, newSQLiteStore(t))
	e.connect(t, owner)
	other := e.manager(t, e.store, oauthclient.WithProvider("other"))
	if _, err := other.Token(t.Context(), owner); !errors.Is(err, oauthclient.ErrNotConnected) {
		t.Fatalf("other provider = %v", err)
	}
}

func TestSealedForItsRecord(t *testing.T) {
	t.Parallel()
	e := newEnv(t, oauthclient.NewMemoryStore())
	ctx := t.Context()
	e.connect(t, owner)
	r, err := e.store.Get(ctx, oauthclient.DefaultProvider, owner)
	if err != nil {
		t.Fatal(err)
	}
	// Copied to another owner, the sealed tokens do not open.
	r.Owner = "mallory"
	if err := e.store.Put(ctx, r); err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.Token(ctx, "mallory"); err == nil {
		t.Fatal("copied tokens were accepted")
	}
	e.clock.Advance(2 * time.Hour)
	if _, err := e.m.Token(ctx, "mallory"); err == nil || len(e.p.refreshed()) != 0 {
		t.Fatalf("copied refresh token was used: %v", err)
	}
}
