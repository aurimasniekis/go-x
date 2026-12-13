package oauth

import (
	"net/url"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/ratelimit"
)

func TestRetryAfterSecondsClampsForever(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		d    time.Duration
		want string
	}{
		{"zero", 0, "1"},
		{"fraction", 1500 * time.Millisecond, "2"},
		{"forever", ratelimit.Forever, "86400"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := retryAfterSeconds(tc.d); got != tc.want {
				t.Fatalf("retryAfterSeconds(%v) = %s, want %s", tc.d, got, tc.want)
			}
		})
	}
}

func TestPurgePrunesDefaultClientAuthBackoff(t *testing.T) {
	t.Parallel()
	now := time.Date(2030, 6, 1, 12, 0, 0, 0, time.UTC)
	srv, err := New[struct{}](NewMemoryStore[struct{}](),
		WithIssuer("https://auth.example.com"),
		WithClock(func() time.Time { return now }),
		WithStaticClients(StaticClient{ID: "svc", RedirectURIs: []string{"https://app.example.org/cb"}, Secret: "0123456789abcdef0123456789abcdef"}),
	)
	if err != nil {
		t.Fatal(err)
	}
	form := url.Values{"grant_type": {"authorization_code"}, "client_id": {"svc"}, "client_secret": {"wrong"}}
	if _, oerr := srv.Token(t.Context(), "192.0.2.10", form, nil); oerr == nil {
		t.Fatal("wrong secret accepted")
	}
	key := "oauth-ip:" + ratelimit.IPKey("192.0.2.10")
	if _, ok, _ := srv.backoffStore.Get(t.Context(), key); !ok {
		t.Fatal("no backoff entry recorded")
	}
	now = now.Add(ratelimit.DefaultDecay + time.Hour)
	if err := srv.Purge(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := srv.backoffStore.Get(t.Context(), key); ok {
		t.Fatal("stale backoff entry survived Purge")
	}
}
