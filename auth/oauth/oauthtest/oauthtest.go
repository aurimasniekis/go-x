package oauthtest

import (
	"errors"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/oauth"
)

// base is the creation time of the first record of every check.
var base = time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC) //nolint:gochecknoglobals // constant time value

// Run checks the store returned by newStore against the [oauth.Store]
// contract, in subtests. The subtests of grant administration are skipped for
// a store that does not implement [oauth.GrantStore], those of confidential
// clients for
// a store that does not implement [oauth.ClientSecretStore], those of managed
// clients for one that does not implement [oauth.ManagedClientStore], those of
// repeated refresh tokens for one that does not implement
// [oauth.RefreshRepeatStore], and the
// checks that overlap two client updates for one that does not implement
// [ClientUpdateHooker]. newStore must return a new, empty store on each
// call and should register its cleanup with t.Cleanup. scope returns a
// distinct sample grant payload for each i; payloads are compared with
// [reflect.DeepEqual] after a round trip, so it should return values the
// store reproduces exactly.
func Run[S any](t *testing.T, newStore func(t *testing.T) oauth.Store[S], scope func(i int) S) {
	t.Helper()
	s := suite[S]{newStore: newStore, scope: scope}
	checks := []struct {
		name string
		fn   func(t *testing.T)
	}{
		{"ClientRoundTrip", s.clientRoundTrip},
		{"ClientNotFound", s.clientNotFound},
		{"UnusedClients", s.unusedClients},
		{"RequestTake", s.requestTake},
		{"RequestTakeOnce", s.requestTakeOnce},
		{"CodeTake", s.codeTake},
		{"GrantRoundTrip", s.grantRoundTrip},
		{"GrantRevoke", s.grantRevoke},
		{"GrantList", s.grantList},
		{"TokenRoundTrip", s.tokenRoundTrip},
		{"RefreshUsedOnce", s.refreshUsedOnce},
		{"Purge", s.purge},
		{"GrantStoreFields", s.grantFields},
		{"FindGrants", s.findGrants},
		{"FindGrantsPages", s.pageGrants},
		{"FindGrantsLimits", s.grantLimits},
		{"RevokeGrants", s.revokeGrants},
		{"TouchGrant", s.touchGrant},
		{"PurgeEndlessGrants", s.purgeEndless},
		{"GrantStoreTxUnsupported", s.grantTxUnsupported},
		{"CanceledContext", s.canceled},
		{"ConfidentialClientRoundTrip", s.confidentialRoundTrip},
		{"RotateClientSecret", s.rotateClientSecret},
		{"RotateClientSecretConcurrent", s.rotateClientSecretConcurrent},
		{"ClientUpdatesInterleaved", s.clientUpdatesInterleaved},
		{"MarkClientUsed", s.markClientUsed},
		{"ConfidentialClientFlow", s.confidentialFlow},
		{"ManagedClientRoundTrip", s.managedRoundTrip},
		{"ManagedClientUpdate", s.managedUpdate},
		{"ManagedClientDelete", s.managedDelete},
		{"ManagedClientsNotEvicted", s.managedNotEvicted},
		{"ManagedClientUpdateConcurrent", s.managedUpdateConcurrent},
		{"ManagedClientUpdateInterleaved", s.managedUpdateInterleaved},
		{"ManagedClientTxUnsupported", s.managedTxUnsupported},
		{"ManagedClientFlow", s.managedFlow},
		{"FindClients", s.findClients},
		{"RepeatRoundTrip", s.repeatRoundTrip},
		{"RotateRefreshOnce", s.rotateRefreshOnce},
		{"ClaimRepeat", s.claimRepeat},
		{"ClaimRepeatLimit", s.claimRepeatLimit},
		{"AdoptReplacement", s.adoptReplacement},
		{"MarkReplacementUsed", s.markReplacementUsed},
		{"PurgeKeepsRepeated", s.purgeKeepsRepeated},
		{"RefreshRepeatFlow", s.refreshRepeatFlow},
		{"RefreshRepeatTxUnsupported", s.refreshRepeatTxUnsupported},
	}
	for _, c := range checks {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			c.fn(t)
		})
	}
}

type suite[S any] struct {
	newStore func(t *testing.T) oauth.Store[S]
	scope    func(i int) S
}

func (s suite[S]) store(t *testing.T) oauth.Store[S] {
	t.Helper()
	st := s.newStore(t)
	if st == nil {
		t.Fatal("newStore returned nil")
	}
	return st
}

func notFound(t *testing.T, what string, err error) {
	t.Helper()
	if !errors.Is(err, oauth.ErrNotFound) {
		t.Fatalf("%s: err = %v, want ErrNotFound", what, err)
	}
}

func equal(t *testing.T, what string, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s: got %+v, want %+v", what, got, want)
	}
}

func client(i int, at time.Time) oauth.Client {
	return oauth.Client{
		ID: "client-" + string(rune('a'+i)), Name: "Client", URI: "https://client.example/",
		RedirectURIs: []string{"https://client.example/cb", "http://127.0.0.1/cb"}, CreatedAt: at, NoRefresh: i%2 == 1,
	}
}

func (s suite[S]) clientRoundTrip(t *testing.T) {
	t.Helper()
	st, ctx := s.store(t), t.Context()
	c := client(0, base)
	c.LastUsedAt = base.Add(time.Hour)
	if err := st.PutClient(ctx, c); err != nil {
		t.Fatal(err)
	}
	got, err := st.Client(ctx, c.ID)
	if err != nil {
		t.Fatal(err)
	}
	equal(t, "client", got, c)
	c.Name = "Renamed"
	c.LastUsedAt = time.Time{}
	if err := st.PutClient(ctx, c); err != nil {
		t.Fatal(err)
	}
	got, _ = st.Client(ctx, c.ID)
	equal(t, "replaced client", got, c)
}

func (s suite[S]) clientNotFound(t *testing.T) {
	t.Helper()
	_, err := s.store(t).Client(t.Context(), "missing")
	notFound(t, "Client", err)
}

func (s suite[S]) unusedClients(t *testing.T) {
	t.Helper()
	st, ctx := s.store(t), t.Context()
	for i := range 4 {
		c := client(i, base.Add(time.Duration(i)*time.Minute))
		if i == 0 {
			c.LastUsedAt = base.Add(time.Hour) // used: never evicted
		}
		if err := st.PutClient(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	n, err := st.CountUnusedClients(ctx)
	if err != nil || n != 3 {
		t.Fatalf("CountUnusedClients = %d, %v; want 3", n, err)
	}
	if err := st.EvictOldestUnused(ctx, 2); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Client(ctx, client(1, base).ID); !errors.Is(err, oauth.ErrNotFound) {
		t.Fatalf("oldest unused client survived: %v", err)
	}
	if _, err := st.Client(ctx, client(2, base).ID); !errors.Is(err, oauth.ErrNotFound) {
		t.Fatalf("second oldest unused client survived: %v", err)
	}
	for _, i := range []int{0, 3} {
		if _, err := st.Client(ctx, client(i, base).ID); err != nil {
			t.Fatalf("client %d was evicted: %v", i, err)
		}
	}
	if err := st.EvictOldestUnused(ctx, 10); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Client(ctx, client(0, base).ID); err != nil {
		t.Fatalf("used client evicted: %v", err)
	}
	if n, _ := st.CountUnusedClients(ctx); n != 0 {
		t.Fatalf("CountUnusedClients = %d, want 0", n)
	}
}

func request(i int) oauth.PendingRequest {
	return oauth.PendingRequest{
		ClientID: "client-a", ClientName: "Client", ClientURI: "https://client.example/",
		ClientSource: oauth.SourceMetadata, RedirectURI: "http://127.0.0.1:5000/cb", State: "state",
		CodeChallenge: "challenge", Scopes: []string{"read", "write"}, Resource: "https://api.example/mcp",
		CreatedAt: base, ExpiresAt: base.Add(time.Duration(i+1) * time.Minute), NoRefresh: i%2 == 1,
	}
}

func (s suite[S]) requestTake(t *testing.T) {
	t.Helper()
	st, ctx := s.store(t), t.Context()
	d := []byte{1, 2, 3}
	if err := st.PutRequest(ctx, d, request(0)); err != nil {
		t.Fatal(err)
	}
	got, err := st.Request(ctx, d)
	if err != nil {
		t.Fatal(err)
	}
	equal(t, "request", got, request(0))
	if _, err := st.Request(ctx, d); err != nil {
		t.Fatalf("Request must not consume: %v", err)
	}
	_, err = st.Request(ctx, []byte{9})
	notFound(t, "Request", err)
	got, err = st.TakeRequest(ctx, d)
	if err != nil {
		t.Fatal(err)
	}
	equal(t, "taken request", got, request(0))
}

func (s suite[S]) requestTakeOnce(t *testing.T) {
	t.Helper()
	st, ctx := s.store(t), t.Context()
	d := []byte("handle")
	if err := st.PutRequest(ctx, d, request(0)); err != nil {
		t.Fatal(err)
	}
	var won atomic.Int32
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if _, err := st.TakeRequest(ctx, d); err == nil {
				won.Add(1)
			} else if !errors.Is(err, oauth.ErrNotFound) {
				t.Errorf("TakeRequest: %v", err)
			}
		})
	}
	wg.Wait()
	if won.Load() != 1 {
		t.Fatalf("%d concurrent TakeRequest calls succeeded, want exactly 1", won.Load())
	}
	_, err := st.Request(ctx, d)
	notFound(t, "Request after take", err)
}

func (s suite[S]) codeTake(t *testing.T) {
	t.Helper()
	st, ctx := s.store(t), t.Context()
	d := []byte("code")
	rec := oauth.CodeRecord{
		GrantID: "g1", ClientID: "client-a", RedirectURI: "https://client.example/cb",
		CodeChallenge: "challenge", CreatedAt: base, ExpiresAt: base.Add(time.Minute),
	}
	_, err := st.TakeCode(ctx, d, base.Add(time.Second))
	notFound(t, "TakeCode before put", err)
	_, err = st.Code(ctx, d)
	notFound(t, "Code before put", err)
	if err := st.PutCode(ctx, d, rec); err != nil {
		t.Fatal(err)
	}
	peeked, err := st.Code(ctx, d)
	if err != nil {
		t.Fatal(err)
	}
	equal(t, "Code", peeked, rec)
	if again, err := st.Code(ctx, d); err != nil || !again.UsedAt.IsZero() {
		t.Fatalf("Code must not mark the code used: %v, UsedAt %v", err, again.UsedAt)
	}
	first, err := st.TakeCode(ctx, d, base.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	equal(t, "first take", first, rec)
	second, err := st.TakeCode(ctx, d, base.Add(time.Second))
	if err != nil {
		t.Fatalf("a second TakeCode must still find the record: %v", err)
	}
	if second.UsedAt.IsZero() {
		t.Fatal("second TakeCode returned a zero UsedAt: replay is not detectable")
	}
	if !second.UsedAt.Equal(base.Add(time.Second)) {
		t.Fatalf("UsedAt = %v, want the time given to TakeCode", second.UsedAt)
	}
	second.UsedAt = time.Time{}
	equal(t, "second take (other fields)", second, rec)
	used, err := st.Code(ctx, d)
	must(t, "Code after TakeCode", err)
	equal(t, "Code after TakeCode: UsedAt", used.UsedAt.UTC(), base.Add(time.Second).UTC())

	// Exactly one concurrent taker sees a zero UsedAt.
	d2 := []byte("code-2")
	if err := st.PutCode(ctx, d2, rec); err != nil {
		t.Fatal(err)
	}
	var firsts atomic.Int32
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if r, err := st.TakeCode(ctx, d2, base.Add(time.Second)); err == nil && r.UsedAt.IsZero() {
				firsts.Add(1)
			}
		})
	}
	wg.Wait()
	if firsts.Load() != 1 {
		t.Fatalf("%d concurrent TakeCode calls saw a first use, want exactly 1", firsts.Load())
	}
}

func (s suite[S]) grant(i int) oauth.Grant[S] {
	return oauth.Grant[S]{
		ID: "grant-" + string(rune('a'+i)), ClientID: "client-a", ClientName: "Client", UserID: "user-1",
		Resource: "https://api.example/mcp", Scopes: []string{"read", "write"}, Scope: s.scope(i),
		CreatedAt: base.Add(time.Duration(i) * time.Minute), ExpiresAt: base.Add(24 * time.Hour), NoRefresh: i%2 == 1,
	}
}

func (s suite[S]) grantRoundTrip(t *testing.T) {
	t.Helper()
	st, ctx := s.store(t), t.Context()
	g := s.grant(0)
	if err := st.PutGrant(ctx, g); err != nil {
		t.Fatal(err)
	}
	got, err := st.Grant(ctx, g.ID)
	if err != nil {
		t.Fatal(err)
	}
	equal(t, "grant", got, g)
	if !got.RevokedAt.IsZero() {
		t.Fatal("new grant is revoked")
	}
	_, err = st.Grant(ctx, "missing")
	notFound(t, "Grant", err)
}

func (s suite[S]) grantRevoke(t *testing.T) {
	t.Helper()
	st, ctx := s.store(t), t.Context()
	g := s.grant(0)
	if err := st.PutGrant(ctx, g); err != nil {
		t.Fatal(err)
	}
	at := base.Add(time.Hour)
	if err := st.RevokeGrant(ctx, g.ID, at); err != nil {
		t.Fatal(err)
	}
	if err := st.RevokeGrant(ctx, g.ID, at.Add(time.Hour)); err != nil {
		t.Fatalf("revoking twice: %v", err)
	}
	got, _ := st.Grant(ctx, g.ID)
	if !got.RevokedAt.Equal(at) {
		t.Fatalf("RevokedAt = %v, want the first revocation %v", got.RevokedAt, at)
	}
	notFound(t, "RevokeGrant", st.RevokeGrant(ctx, "missing", at))
}

func (s suite[S]) grantList(t *testing.T) {
	t.Helper()
	st, ctx := s.store(t), t.Context()
	for i := range 3 {
		if err := st.PutGrant(ctx, s.grant(i)); err != nil {
			t.Fatal(err)
		}
	}
	other := s.grant(3)
	other.UserID = "user-2"
	if err := st.PutGrant(ctx, other); err != nil {
		t.Fatal(err)
	}
	if err := st.RevokeGrant(ctx, s.grant(1).ID, base); err != nil {
		t.Fatal(err)
	}
	got, err := st.ListGrants(ctx, "user-1")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID != s.grant(2).ID || got[1].ID != s.grant(0).ID {
		t.Fatalf("ListGrants = %+v, want grants c and a (newest first, revoked omitted)", got)
	}
	got, err = st.ListGrants(ctx, "nobody")
	if err != nil || len(got) != 0 {
		t.Fatalf("ListGrants(nobody) = %v, %v", got, err)
	}
}

func token(id string, kind oauth.TokenKind) oauth.TokenRecord {
	return oauth.TokenRecord{ID: id, Kind: kind, GrantID: "grant-a", CreatedAt: base, ExpiresAt: base.Add(time.Hour)}
}

func (s suite[S]) tokenRoundTrip(t *testing.T) {
	t.Helper()
	st, ctx := s.store(t), t.Context()
	at, rt := token("t1", oauth.KindAccess), token("t2", oauth.KindRefresh)
	if err := st.PutToken(ctx, []byte("d1"), at); err != nil {
		t.Fatal(err)
	}
	if err := st.PutToken(ctx, []byte("d2"), rt); err != nil {
		t.Fatal(err)
	}
	got, err := st.TokenByDigest(ctx, []byte("d1"))
	if err != nil {
		t.Fatal(err)
	}
	equal(t, "access token", got, at)
	got, _ = st.TokenByDigest(ctx, []byte("d2"))
	equal(t, "refresh token", got, rt)
	_, err = st.TokenByDigest(ctx, []byte("missing"))
	notFound(t, "TokenByDigest", err)
}

func (s suite[S]) refreshUsedOnce(t *testing.T) {
	t.Helper()
	st, ctx := s.store(t), t.Context()
	if err := st.PutToken(ctx, []byte("d"), token("r1", oauth.KindRefresh)); err != nil {
		t.Fatal(err)
	}
	_, err := st.MarkRefreshUsed(ctx, "missing", base)
	notFound(t, "MarkRefreshUsed", err)
	var firsts atomic.Int32
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			first, err := st.MarkRefreshUsed(ctx, "r1", base.Add(time.Minute))
			if err != nil {
				t.Errorf("MarkRefreshUsed: %v", err)
			}
			if first {
				firsts.Add(1)
			}
		})
	}
	wg.Wait()
	if firsts.Load() != 1 {
		t.Fatalf("%d concurrent calls reported the first use, want exactly 1", firsts.Load())
	}
	got, _ := st.TokenByDigest(ctx, []byte("d"))
	if !got.UsedAt.Equal(base.Add(time.Minute)) {
		t.Fatalf("UsedAt = %v, want %v", got.UsedAt, base.Add(time.Minute))
	}
}

func (s suite[S]) purge(t *testing.T) {
	t.Helper()
	st, ctx := s.store(t), t.Context()
	cutoff := base.Add(time.Hour)
	old, fresh := base.Add(time.Minute), base.Add(2*time.Hour)

	oldReq, freshReq := request(0), request(0)
	oldReq.ExpiresAt, freshReq.ExpiresAt = old, fresh
	oldCode := oauth.CodeRecord{GrantID: "g", ExpiresAt: old, CreatedAt: base}
	freshCode := oauth.CodeRecord{GrantID: "g", ExpiresAt: fresh, CreatedAt: base}
	oldTok, freshTok := token("old", oauth.KindAccess), token("fresh", oauth.KindAccess)
	oldTok.ExpiresAt, freshTok.ExpiresAt = old, fresh
	expired, live, revoked := s.grant(0), s.grant(1), s.grant(2)
	expired.ExpiresAt, live.ExpiresAt, revoked.ExpiresAt = old, fresh, fresh

	for _, err := range []error{
		st.PutRequest(ctx, []byte("oldreq"), oldReq), st.PutRequest(ctx, []byte("freshreq"), freshReq),
		st.PutCode(ctx, []byte("oldcode"), oldCode), st.PutCode(ctx, []byte("freshcode"), freshCode),
		st.PutToken(ctx, []byte("oldtok"), oldTok), st.PutToken(ctx, []byte("freshtok"), freshTok),
		st.PutGrant(ctx, expired), st.PutGrant(ctx, live), st.PutGrant(ctx, revoked),
		st.RevokeGrant(ctx, revoked.ID, old),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := st.Purge(ctx, cutoff); err != nil {
		t.Fatal(err)
	}
	_, err := st.Request(ctx, []byte("oldreq"))
	notFound(t, "expired request", err)
	_, err = st.TakeCode(ctx, []byte("oldcode"), base)
	notFound(t, "expired code", err)
	_, err = st.TokenByDigest(ctx, []byte("oldtok"))
	notFound(t, "expired token", err)
	_, err = st.Grant(ctx, expired.ID)
	notFound(t, "expired grant", err)
	_, err = st.Grant(ctx, revoked.ID)
	notFound(t, "long revoked grant", err)
	if _, err := st.Request(ctx, []byte("freshreq")); err != nil {
		t.Fatalf("fresh request purged: %v", err)
	}
	if _, err := st.TakeCode(ctx, []byte("freshcode"), base); err != nil {
		t.Fatalf("fresh code purged: %v", err)
	}
	if _, err := st.TokenByDigest(ctx, []byte("freshtok")); err != nil {
		t.Fatalf("fresh token purged: %v", err)
	}
	if _, err := st.Grant(ctx, live.ID); err != nil {
		t.Fatalf("live grant purged: %v", err)
	}
}

func (s suite[S]) canceled(t *testing.T) {
	t.Helper()
	st := s.store(t)
	ctx, cancel := contextCanceled(t)
	defer cancel()
	if err := st.PutClient(ctx, client(0, base)); err == nil {
		t.Fatal("PutClient with a canceled context succeeded")
	}
	if _, err := st.Client(ctx, "x"); err == nil {
		t.Fatal("Client with a canceled context succeeded")
	}
}
