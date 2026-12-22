package oauthtest

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/oauth"
)

// managedStore is a store that also keeps managed clients.
type managedStore[S any] interface {
	oauth.Store[S]
	oauth.ManagedClientStore
}

func (s suite[S]) managed(t *testing.T) managedStore[S] {
	t.Helper()
	st, ok := s.store(t).(managedStore[S])
	if !ok {
		t.Skip("the store does not implement oauth.ManagedClientStore")
	}
	return st
}

// managedClient is the i-th sample managed client, created at.
func managedClient(i int, at time.Time) oauth.Client {
	c := client(i, at)
	c.ID, c.Managed = fmt.Sprintf("managed-%02d", i), true
	return c
}

// fullClient is a managed client of st with every field it has to keep.
func fullClient[S any](st oauth.Store[S], i int) oauth.Client {
	c := managedClient(i, base)
	c.NoRefresh, c.LastUsedAt = true, base.Add(time.Minute)
	if _, ok := st.(oauth.GrantStore[S]); ok {
		c.Scopes = []string{"read", "write"}
	}
	if _, ok := st.(oauth.ClientSecretStore); ok {
		c.AuthMethod = "client_secret_basic"
		c.SecretDigest, c.OldSecretDigest = []byte{0, 1, 0xff}, []byte("old")
		c.OldSecretExpiresAt = base.Add(time.Hour)
	}
	return c
}

func (s suite[S]) managedRoundTrip(t *testing.T) {
	t.Helper()
	st, ctx := s.managed(t), t.Context()
	want := fullClient[S](st, 0)
	if err := st.InsertClient(ctx, want); err != nil {
		t.Fatal(err)
	}
	sameClient(t, "managed client", readClient(t, st, want.ID), want)
	other := want
	other.Name = "Impostor"
	if err := st.InsertClient(ctx, other); !errors.Is(err, oauth.ErrClientExists) {
		t.Fatalf("inserting a taken ID: err = %v, want ErrClientExists", err)
	}
	sameClient(t, "after a refused insert", readClient(t, st, want.ID), want)

	// Of concurrent inserts of one ID exactly one wins.
	var won atomic.Int32
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			err := st.InsertClient(ctx, managedClient(1, base))
			if err == nil {
				won.Add(1)
			} else if !errors.Is(err, oauth.ErrClientExists) {
				t.Errorf("InsertClient: %v", err)
			}
		})
	}
	wg.Wait()
	if won.Load() != 1 {
		t.Fatalf("%d concurrent inserts of one ID succeeded, want exactly 1", won.Load())
	}
}

// edit changes the editable fields of c, and every other field too, which an
// update must ignore.
func edit(c oauth.Client) (in, want oauth.Client) {
	want = c
	want.Name, want.URI, want.NoRefresh = "Renamed", "", !c.NoRefresh
	want.RedirectURIs = []string{"https://other.example/cb"}
	if len(c.Scopes) > 0 {
		want.Scopes = []string{"read"}
	}
	in = want
	in.CreatedAt, in.LastUsedAt, in.Managed = base.Add(time.Hour), time.Time{}, false
	in.AuthMethod, in.SecretDigest, in.OldSecretDigest, in.OldSecretExpiresAt = "", []byte("stolen"), nil, time.Time{}
	return in, want
}

func (s suite[S]) managedUpdate(t *testing.T) {
	t.Helper()
	st, ctx := s.managed(t), t.Context()
	c := fullClient[S](st, 0)
	if err := st.InsertClient(ctx, c); err != nil {
		t.Fatal(err)
	}
	in, want := edit(c)
	if err := st.UpdateClient(ctx, in); err != nil {
		t.Fatal(err)
	}
	sameClient(t, "updated client (only the editable fields)", readClient(t, st, c.ID), want)
	notFound(t, "UpdateClient", st.UpdateClient(ctx, managedClient(9, base)))
	_, err := st.Client(ctx, managedClient(9, base).ID)
	notFound(t, "Client after updating a missing one", err)
}

func (s suite[S]) managedDelete(t *testing.T) {
	t.Helper()
	st, ctx := s.managed(t), t.Context()
	for i := range 2 {
		if err := st.InsertClient(ctx, managedClient(i, base)); err != nil {
			t.Fatal(err)
		}
	}
	id := managedClient(0, base).ID
	if err := st.DeleteClient(ctx, id); err != nil {
		t.Fatal(err)
	}
	_, err := st.Client(ctx, id)
	notFound(t, "deleted client", err)
	notFound(t, "DeleteClient twice", st.DeleteClient(ctx, id))
	readClient(t, st, managedClient(1, base).ID)

	cctx, cancel := contextCanceled(t)
	defer cancel()
	if err := st.DeleteClient(cctx, managedClient(1, base).ID); err == nil {
		t.Fatal("DeleteClient with a canceled context succeeded")
	}
}

func (s suite[S]) findClients(t *testing.T) {
	t.Helper()
	st, ctx := s.managed(t), t.Context()
	// Managed 0, 1 and 2 and self-registered 3; 1 and 2 share a time.
	var all []oauth.Client
	for i, at := range []time.Time{base, base.Add(time.Minute), base.Add(time.Minute), base.Add(2 * time.Minute)} {
		c := managedClient(i, at)
		var err error
		if i == 3 {
			c.Managed = false
			err = st.PutClient(ctx, c)
		} else {
			err = st.InsertClient(ctx, c)
		}
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, c)
	}
	yes, no := true, false
	for _, tc := range []struct {
		name string
		f    oauth.ClientFilter
		want []int
	}{
		{"every client, newest first", oauth.ClientFilter{}, []int{3, 2, 1, 0}},
		{"managed", oauth.ClientFilter{Managed: &yes}, []int{2, 1, 0}},
		{"self-registered", oauth.ClientFilter{Managed: &no}, []int{3}},
		{"limit", oauth.ClientFilter{Limit: 2}, []int{3, 2}},
		{"after a cursor", oauth.ClientFilter{Before: oauth.Cursor{At: all[2].CreatedAt, ID: all[2].ID}}, []int{1, 0}},
		{"past the end", oauth.ClientFilter{Before: oauth.Cursor{At: all[0].CreatedAt, ID: all[0].ID}}, nil},
	} {
		got, err := st.FindClients(ctx, tc.f)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if len(got) != len(tc.want) {
			t.Fatalf("%s: got %d clients %+v, want %d", tc.name, len(got), got, len(tc.want))
		}
		for i := range got {
			sameClient(t, tc.name, got[i], all[tc.want[i]])
		}
	}
}

func (s suite[S]) managedNotEvicted(t *testing.T) {
	t.Helper()
	st, ctx := s.managed(t), t.Context()
	unused, used := managedClient(0, base), managedClient(1, base)
	used.LastUsedAt = base.Add(time.Hour)
	for _, err := range []error{st.InsertClient(ctx, unused), st.InsertClient(ctx, used)} {
		if err != nil {
			t.Fatal(err)
		}
	}
	dynamic := client(2, base.Add(time.Minute))
	if err := st.PutClient(ctx, dynamic); err != nil {
		t.Fatal(err)
	}
	if n, err := st.CountUnusedClients(ctx); err != nil || n != 1 {
		t.Fatalf("CountUnusedClients = %d, %v; want 1: managed clients are not counted", n, err)
	}
	if err := st.EvictOldestUnused(ctx, 10); err != nil {
		t.Fatal(err)
	}
	_, err := st.Client(ctx, dynamic.ID)
	notFound(t, "unused self-registered client", err)
	readClient(t, st, unused.ID)
	readClient(t, st, used.ID)
}

// Updates racing rotations must not restore a secret. This finds a store that
// writes secrets in UpdateClient only when the two happen to overlap; see
// [ClientUpdateHooker].
func (s suite[S]) managedUpdateConcurrent(t *testing.T) {
	t.Helper()
	st, ok := s.managed(t).(interface {
		managedStore[S]
		oauth.ClientSecretStore
	})
	if !ok {
		t.Skip("the store does not implement oauth.ClientSecretStore")
	}
	ctx := t.Context()
	c := fullClient[S](st, 0)
	if err := st.InsertClient(ctx, c); err != nil {
		t.Fatal(err)
	}
	for i := range rotationRounds {
		digest := []byte{'r', byte(i)}
		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Go(func() {
			<-start
			if err := st.RotateClientSecret(ctx, c.ID, digest, time.Time{}); err != nil {
				t.Errorf("RotateClientSecret: %v", err)
			}
		})
		wg.Go(func() {
			<-start
			if err := st.UpdateClient(ctx, c); err != nil {
				t.Errorf("UpdateClient: %v", err)
			}
		})
		close(start)
		wg.Wait()
		if got := readClient(t, st, c.ID); !slices.Equal(got.SecretDigest, digest) {
			t.Fatalf("round %d: secret %v: an update restored an old secret", i, got.SecretDigest)
		}
	}
}

func (s suite[S]) managedUpdateInterleaved(t *testing.T) {
	t.Helper()
	st, ok := s.managed(t).(hookedManagedStore)
	if !ok {
		t.Skip("the store does not implement oauthtest.ClientUpdateHooker")
	}
	if err := checkManagedInterleaved(t.Context(), st); err != nil {
		t.Fatal(err)
	}
}

func (s suite[S]) managedTxUnsupported(t *testing.T) {
	t.Helper()
	st := s.managed(t)
	if _, ok := st.(oauth.TxStore[S]); ok {
		t.Skip("the store implements oauth.TxStore; RunTx checks it")
	}
	ctx, c := t.Context(), managedClient(0, base)
	for name, err := range map[string]error{
		"InsertClientTx": st.InsertClientTx(ctx, &FakeQuerier{}, c),
		"UpdateClientTx": st.UpdateClientTx(ctx, &FakeQuerier{}, c),
		"DeleteClientTx": st.DeleteClientTx(ctx, &FakeQuerier{}, c.ID),
	} {
		if !errors.Is(err, oauth.ErrTxUnsupported) {
			t.Errorf("%s: err = %v, want ErrTxUnsupported", name, err)
		}
	}
}

// managedFlow runs a server on the store: a managed client is authorized and
// stops working when it is deleted.
func (s suite[S]) managedFlow(t *testing.T) {
	t.Helper()
	st, ctx := s.managed(t), t.Context()
	if _, ok := st.(oauth.GrantStore[S]); !ok {
		t.Skip("managed clients need oauth.GrantStore")
	}
	srv, err := oauth.New[S](st, oauth.WithIssuer("https://auth.example.com"), oauth.WithManagedClients(),
		oauth.WithClock(func() time.Time { return base }))
	if err != nil {
		t.Fatal(err)
	}
	const ip, redirect, verifier = "192.0.2.1", "https://client.example/cb", "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"
	c, _, err := srv.CreateClient(ctx, oauth.ManagedClient{Name: "App", RedirectURIs: []string{redirect}}, false)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256([]byte(verifier))
	handle, oerr := srv.Authorize(ctx, ip, oauth.AuthorizeParams{
		ResponseType: "code", ClientID: c.ID, RedirectURI: redirect,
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
	res, oerr := srv.Token(ctx, ip, url.Values{
		"grant_type": {"authorization_code"}, "code": {u.Query().Get("code")}, "client_id": {c.ID},
		"redirect_uri": {redirect}, "code_verifier": {verifier},
	}, nil)
	if oerr != nil {
		t.Fatal(oerr)
	}
	if err := srv.DeleteClient(ctx, c.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := srv.Authenticate(ctx, res.AccessToken); !errors.Is(err, oauth.ErrInvalidToken) {
		t.Fatalf("access token of a deleted client: %v", err)
	}
}

// hookedManagedStore is a managed client store whose updates can be
// interrupted.
type hookedManagedStore interface {
	hookedStore
	oauth.ManagedClientStore
}

// checkManagedInterleaved overlaps an update of a client with a rotation of
// its secret, both ways round, and checks that neither is lost. A store whose
// UpdateClient never calls the hook writes without reading first; the
// rotation then just follows.
func checkManagedInterleaved(ctx context.Context, st hookedManagedStore) error {
	until := base.Add(time.Hour)
	for i, sc := range []struct {
		name        string
		updateFirst bool
	}{
		{"an update overtaken by a rotation", true},
		{"a rotation overtaken by an update", false},
	} {
		c := confidentialClient()
		c.ID, c.Managed = managedClient(i, base).ID, true
		if err := st.InsertClient(ctx, c); err != nil {
			return fmt.Errorf("%s: %w", sc.name, err)
		}
		renamed := c
		renamed.Name = "Renamed"
		update := func() error { return st.UpdateClient(ctx, renamed) }
		rotate := func() error { return st.RotateClientSecret(ctx, c.ID, []byte("new"), until) }
		var err error
		if sc.updateFirst {
			if err = interrupt(st, update, rotate); errors.Is(err, errNotHooked) {
				err = rotate()
			}
		} else {
			err = interrupt(st, rotate, update)
		}
		if err != nil {
			return fmt.Errorf("%s: %w", sc.name, err)
		}
		got, err := st.Client(ctx, c.ID)
		if err != nil {
			return fmt.Errorf("%s: %w", sc.name, err)
		}
		if string(got.SecretDigest) != "new" || !slices.Equal(got.OldSecretDigest, c.SecretDigest) || got.Name != renamed.Name {
			return fmt.Errorf("%w: %s: secret %q, old %q, name %q", errLostUpdate, sc.name, got.SecretDigest, got.OldSecretDigest, got.Name)
		}
	}
	return nil
}
