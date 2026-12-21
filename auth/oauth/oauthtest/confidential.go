package oauthtest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/oauth"
)

// secretStore is a store that also keeps confidential clients.
type secretStore[S any] interface {
	oauth.Store[S]
	oauth.ClientSecretStore
}

func (s suite[S]) secrets(t *testing.T) secretStore[S] {
	t.Helper()
	st, ok := s.store(t).(secretStore[S])
	if !ok {
		t.Skip("the store does not implement oauth.ClientSecretStore")
	}
	return st
}

func confidentialClient() oauth.Client {
	c := client(0, base)
	c.AuthMethod = "client_secret_post"
	// Digests are opaque bytes, not text.
	c.SecretDigest = []byte{0, 1, 0xff, '\'', 2}
	return c
}

// sameClient compares two clients, treating a nil and an empty digest alike
// and times by the instant they name.
func sameClient(t *testing.T, what string, got, want oauth.Client) {
	t.Helper()
	if !bytes.Equal(got.SecretDigest, want.SecretDigest) || !bytes.Equal(got.OldSecretDigest, want.OldSecretDigest) ||
		!got.OldSecretExpiresAt.Equal(want.OldSecretExpiresAt) || got.OldSecretExpiresAt.IsZero() != want.OldSecretExpiresAt.IsZero() ||
		!got.LastUsedAt.Equal(want.LastUsedAt) || got.LastUsedAt.IsZero() != want.LastUsedAt.IsZero() {
		t.Fatalf("%s: got %+v, want %+v", what, got, want)
	}
	got.SecretDigest, got.OldSecretDigest, got.OldSecretExpiresAt, got.LastUsedAt = nil, nil, time.Time{}, time.Time{}
	want.SecretDigest, want.OldSecretDigest, want.OldSecretExpiresAt, want.LastUsedAt = nil, nil, time.Time{}, time.Time{}
	equal(t, what, got, want)
}

func readClient[S any](t *testing.T, st oauth.Store[S], id string) oauth.Client {
	t.Helper()
	c, err := st.Client(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func (s suite[S]) confidentialRoundTrip(t *testing.T) {
	t.Helper()
	st, ctx := s.secrets(t), t.Context()
	c := confidentialClient()
	c.OldSecretDigest, c.OldSecretExpiresAt = []byte("old"), base.Add(time.Hour)
	if err := st.PutClient(ctx, c); err != nil {
		t.Fatal(err)
	}
	sameClient(t, "confidential client", readClient(t, st, c.ID), c)
	c = client(0, base) // a public client has no secret fields
	if err := st.PutClient(ctx, c); err != nil {
		t.Fatal(err)
	}
	sameClient(t, "replaced by a public client", readClient(t, st, c.ID), c)
}

func (s suite[S]) rotateClientSecret(t *testing.T) {
	t.Helper()
	st, ctx := s.secrets(t), t.Context()
	want := confidentialClient()
	if err := st.PutClient(ctx, want); err != nil {
		t.Fatal(err)
	}
	until := base.Add(time.Hour)
	steps := []struct {
		name        string
		digest, old string
		until       time.Time
	}{
		{"with a grace period", "second", string(want.SecretDigest), until},
		{"again, dropping the oldest", "third", "second", until.Add(time.Hour)},
		{"without a grace period", "fourth", "", time.Time{}},
		{"with a grace period after none", "fifth", "fourth", until},
	}
	for _, step := range steps {
		if err := st.RotateClientSecret(ctx, want.ID, []byte(step.digest), step.until); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		want.SecretDigest, want.OldSecretDigest, want.OldSecretExpiresAt = []byte(step.digest), []byte(step.old), step.until
		sameClient(t, step.name, readClient(t, st, want.ID), want)
	}
	notFound(t, "RotateClientSecret", st.RotateClientSecret(ctx, "missing", []byte("x"), until))
	_, err := st.Client(ctx, "missing")
	notFound(t, "Client after rotating a missing one", err)
}

// rotationRounds is how often two rotations are raced against each other.
const rotationRounds = 200

// Concurrent rotations must be applied one after the other: the old digest is
// the one the other rotation wrote. This finds a store that is not atomic only
// when the two happen to overlap; see [ClientUpdateHooker].
func (s suite[S]) rotateClientSecretConcurrent(t *testing.T) {
	t.Helper()
	st, ctx := s.secrets(t), t.Context()
	c := confidentialClient()
	if err := st.PutClient(ctx, c); err != nil {
		t.Fatal(err)
	}
	for i := range rotationRounds {
		first, second := []byte{'a', byte(i)}, []byte{'b', byte(i)}
		start := make(chan struct{})
		var wg sync.WaitGroup
		for _, digest := range [][]byte{first, second} {
			wg.Go(func() {
				<-start
				if err := st.RotateClientSecret(ctx, c.ID, digest, base.Add(time.Hour)); err != nil {
					t.Errorf("RotateClientSecret: %v", err)
				}
			})
		}
		used := base.Add(time.Duration(i+1) * time.Minute)
		wg.Go(func() {
			<-start
			if err := st.MarkClientUsed(ctx, c.ID, used); err != nil {
				t.Errorf("MarkClientUsed: %v", err)
			}
		})
		close(start)
		wg.Wait()
		got := readClient(t, st, c.ID)
		inOrder := func(old, current []byte) bool {
			return bytes.Equal(got.OldSecretDigest, old) && bytes.Equal(got.SecretDigest, current)
		}
		if !inOrder(first, second) && !inOrder(second, first) {
			t.Fatalf("round %d: secret %v, old %v: want the digests of both rotations", i, got.SecretDigest, got.OldSecretDigest)
		}
		if !got.LastUsedAt.Equal(used) {
			t.Fatalf("round %d: LastUsedAt = %v: a concurrent rotation overwrote it", i, got.LastUsedAt)
		}
	}
}

func (s suite[S]) markClientUsed(t *testing.T) {
	t.Helper()
	st, ctx := s.secrets(t), t.Context()
	want := confidentialClient()
	want.OldSecretDigest, want.OldSecretExpiresAt = []byte("old"), base.Add(time.Hour)
	if err := st.PutClient(ctx, want); err != nil {
		t.Fatal(err)
	}
	want.LastUsedAt = base.Add(time.Minute)
	if err := st.MarkClientUsed(ctx, want.ID, want.LastUsedAt); err != nil {
		t.Fatal(err)
	}
	sameClient(t, "used client", readClient(t, st, want.ID), want)
	if n, err := st.CountUnusedClients(ctx); err != nil || n != 0 {
		t.Fatalf("CountUnusedClients = %d, %v; want 0", n, err)
	}
	notFound(t, "MarkClientUsed", st.MarkClientUsed(ctx, "missing", base))

	cctx, cancel := contextCanceled(t)
	defer cancel()
	if err := st.MarkClientUsed(cctx, want.ID, base); err == nil {
		t.Fatal("MarkClientUsed with a canceled context succeeded")
	}
	if err := st.RotateClientSecret(cctx, want.ID, []byte("x"), base); err == nil {
		t.Fatal("RotateClientSecret with a canceled context succeeded")
	}
}

// confidentialFlow runs a server on the store: the secret is kept only as a
// digest, authenticates, and follows rotation.
func (s suite[S]) confidentialFlow(t *testing.T) {
	t.Helper()
	st, ctx := s.secrets(t), t.Context()
	var mu sync.Mutex
	now := base
	srv, err := oauth.New[S](st, oauth.WithIssuer("https://auth.example.com"), oauth.WithDCR(0),
		oauth.WithConfidentialClients(), oauth.WithClock(func() time.Time {
			mu.Lock()
			defer mu.Unlock()
			return now
		}))
	if err != nil {
		t.Fatal(err)
	}
	const ip, redirect, verifier = "192.0.2.1", "https://client.example/cb", "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"
	reg, oerr := srv.Register(ctx, ip, oauth.Registration{
		RedirectURIs: []string{redirect}, TokenEndpointAuthMethod: "client_secret_basic",
	})
	if oerr != nil {
		t.Fatal(oerr)
	}
	stored := readClient(t, st, reg.ClientID)
	if stored.AuthMethod != "client_secret_basic" || len(stored.SecretDigest) == 0 ||
		bytes.Contains(stored.SecretDigest, []byte(reg.ClientSecret)) {
		t.Fatal("the client must be stored with a digest of its secret, not the secret")
	}
	sum := sha256.Sum256([]byte(verifier))
	handle, oerr := srv.Authorize(ctx, ip, oauth.AuthorizeParams{
		ResponseType: "code", ClientID: reg.ClientID, RedirectURI: redirect,
		CodeChallenge: base64.RawURLEncoding.EncodeToString(sum[:]), CodeChallengeMethod: "S256",
	})
	if oerr != nil {
		t.Fatal(oerr)
	}
	loc, err := srv.Decide(ctx, handle, "user-1", true, s.scope(0))
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(loc)
	if err != nil {
		t.Fatal(err)
	}
	if readClient(t, st, reg.ClientID).LastUsedAt.IsZero() {
		t.Fatal("approval did not mark the client used")
	}
	form := url.Values{
		"grant_type": {"authorization_code"}, "code": {u.Query().Get("code")},
		"redirect_uri": {redirect}, "code_verifier": {verifier},
	}
	if _, oerr := srv.Token(ctx, ip, form, &oauth.ClientAuth{ID: reg.ClientID, Secret: "wrong"}); oerr == nil || oerr.Code != oauth.CodeInvalidClient {
		t.Fatalf("wrong secret: %v", oerr)
	}
	if _, oerr := srv.Token(ctx, ip, form, &oauth.ClientAuth{ID: reg.ClientID, Secret: reg.ClientSecret}); oerr != nil {
		t.Fatal(oerr)
	}

	rotated, err := srv.RotateClientSecret(ctx, reg.ClientID, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	check := func(secret string) *oauth.Error { return revoke(ctx, srv, ip, reg.ClientID, secret) }
	if oerr := check(reg.ClientSecret); oerr != nil {
		t.Fatalf("old secret in the grace period: %v", oerr)
	}
	if oerr := check(rotated); oerr != nil {
		t.Fatalf("new secret: %v", oerr)
	}
	mu.Lock()
	now = now.Add(time.Hour)
	mu.Unlock()
	if oerr := check(reg.ClientSecret); oerr == nil || oerr.Code != oauth.CodeInvalidClient {
		t.Fatalf("old secret after the grace period: %v", oerr)
	}
	if oerr := check(rotated); oerr != nil {
		t.Fatalf("new secret after the grace period: %v", oerr)
	}
	if _, err := srv.RotateClientSecret(ctx, reg.ClientID+"x", 0); !errors.Is(err, oauth.ErrNotFound) {
		t.Fatalf("rotate a malformed ID: %v", err)
	}
}

// revoke authenticates a client at the revocation endpoint, which accepts an
// unknown token.
func revoke[S any](ctx context.Context, srv *oauth.Server[S], ip, id, secret string) *oauth.Error {
	return srv.Revoke(ctx, ip, url.Values{"token": {"x"}}, &oauth.ClientAuth{ID: id, Secret: secret})
}
