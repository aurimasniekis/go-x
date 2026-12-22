package oauthtest

import (
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/oauth"
)

func (s suite[S]) grantStore(t *testing.T) (oauth.Store[S], oauth.GrantStore[S]) {
	t.Helper()
	st := s.store(t)
	gs, ok := st.(oauth.GrantStore[S])
	if !ok {
		t.Skip("store does not implement oauth.GrantStore")
	}
	return st, gs
}

// putGrants stores the grants.
func putGrants[S any](t *testing.T, st oauth.Store[S], gs ...oauth.Grant[S]) {
	t.Helper()
	for _, g := range gs {
		must(t, "PutGrant", st.PutGrant(t.Context(), g))
	}
}

func ids[S any](gs []oauth.Grant[S]) []string {
	out := []string{}
	for _, g := range gs {
		out = append(out, g.ID)
	}
	return out
}

func refIDs(refs []oauth.GrantRef) []string {
	out := []string{}
	for _, r := range refs {
		out = append(out, r.ID)
	}
	slices.Sort(out)
	return out
}

// numbered is a grant of user and client, created at at.
func (s suite[S]) numbered(id, user, client string, at time.Time) oauth.Grant[S] {
	return oauth.Grant[S]{
		ID: id, UserID: user, ClientID: client, ClientName: "Client", Resource: "https://api.example/mcp",
		Scopes: []string{"read"}, Scope: s.scope(1), CreatedAt: at, ExpiresAt: at.Add(24 * time.Hour),
	}
}

// grantFields checks the fields a GrantStore promises to keep.
func (s suite[S]) grantFields(t *testing.T) {
	t.Helper()
	st, _ := s.grantStore(t)
	ctx := t.Context()

	c := client(0, base)
	c.Scopes = []string{"read", "write"}
	must(t, "PutClient", st.PutClient(ctx, c))
	gotClient, err := st.Client(ctx, c.ID)
	must(t, "Client", err)
	equal(t, "client with scopes", gotClient, c)

	g := s.numbered("g", "u", "c", base)
	g.ExpiresAt = time.Time{}
	g.LastUsedAt = base.Add(time.Minute)
	g.RevokedAt, g.RevokeReason = base.Add(time.Hour), "account_closed"
	putGrants(t, st, g)
	got, err := st.Grant(ctx, g.ID)
	must(t, "Grant", err)
	equal(t, "grant", got, g)

	tok := token("t", oauth.KindAccess)
	tok.Scope = "read write"
	must(t, "PutToken", st.PutToken(ctx, []byte("d"), tok))
	gotToken, err := st.TokenByDigest(ctx, []byte("d"))
	must(t, "TokenByDigest", err)
	equal(t, "narrowed token", gotToken, tok)
}

func (s suite[S]) findGrants(t *testing.T) {
	t.Helper()
	st, gs := s.grantStore(t)
	ctx := t.Context()
	at := base.Add(time.Hour)
	ended := s.numbered("a", "u1", "c1", base)
	ended.ExpiresAt = at
	revoked := s.numbered("b", "u1", "c2", base.Add(time.Minute))
	endless := s.numbered("c", "u2", "c1", base.Add(2*time.Minute))
	endless.ExpiresAt = time.Time{}
	live := s.numbered("d", "u1", "c1", base.Add(3*time.Minute))
	putGrants(t, st, ended, revoked, endless, live)
	must(t, "RevokeGrant", st.RevokeGrant(ctx, revoked.ID, base.Add(2*time.Minute)))

	cases := []struct {
		name   string
		filter oauth.GrantFilter
		want   []string
	}{
		{"all", oauth.GrantFilter{}, []string{"d", "c", "b", "a"}},
		{"user", oauth.GrantFilter{UserID: "u1"}, []string{"d", "b", "a"}},
		{"client", oauth.GrantFilter{ClientID: "c1"}, []string{"d", "c", "a"}},
		{"user and client", oauth.GrantFilter{UserID: "u1", ClientID: "c1"}, []string{"d", "a"}},
		{"active", oauth.GrantFilter{ActiveAt: at}, []string{"d", "c"}},
		{"limit", oauth.GrantFilter{Limit: 2}, []string{"d", "c"}},
		{"before", oauth.GrantFilter{Before: oauth.Cursor{At: endless.CreatedAt, ID: endless.ID}}, []string{"b", "a"}},
		{"nobody", oauth.GrantFilter{UserID: "nobody"}, []string{}},
	}
	for i := range cases {
		c := &cases[i]
		got, err := gs.FindGrants(ctx, c.filter)
		must(t, c.name, err)
		equal(t, c.name, ids(got), c.want)
	}
	got, err := gs.FindGrants(ctx, oauth.GrantFilter{UserID: "u2"})
	must(t, "FindGrants", err)
	equal(t, "found grant", got, []oauth.Grant[S]{endless})
}

// pageGrants pages over grants that share creation times.
func (s suite[S]) pageGrants(t *testing.T) {
	t.Helper()
	st, gs := s.grantStore(t)
	var want []string
	for i := range 7 {
		id := fmt.Sprint("g", i)
		putGrants(t, st, s.numbered(id, "u", "c", base.Add(time.Duration(i/3)*time.Second)))
		want = append(want, id)
	}
	slices.Reverse(want) // newest first, then the larger ID
	for _, limit := range []int{1, 2, 3} {
		var got []string
		f := oauth.GrantFilter{Limit: limit}
		for range len(want) + 1 {
			page, err := gs.FindGrants(t.Context(), f)
			must(t, "FindGrants", err)
			if len(page) == 0 {
				break
			}
			got = append(got, ids(page)...)
			last := page[len(page)-1]
			f.Before = oauth.Cursor{At: last.CreatedAt, ID: last.ID}
		}
		equal(t, fmt.Sprint("pages of ", limit), got, want)
	}
}

func (s suite[S]) grantLimits(t *testing.T) {
	t.Helper()
	st, gs := s.grantStore(t)
	for i := range 1001 {
		putGrants(t, st, s.numbered(fmt.Sprintf("g%04d", i), "u", "c", base))
	}
	for limit, want := range map[int]int{0: 100, -1: 100, 1000: 1000, 5000: 1000} {
		got, err := gs.FindGrants(t.Context(), oauth.GrantFilter{Limit: limit})
		must(t, "FindGrants", err)
		equal(t, fmt.Sprint("grants with limit ", limit), len(got), want)
	}
}

func (s suite[S]) revokeGrants(t *testing.T) {
	t.Helper()
	st, gs := s.grantStore(t)
	ctx := t.Context()
	putGrants(t, st,
		s.numbered("a", "u1", "c1", base), s.numbered("b", "u1", "c2", base),
		s.numbered("c", "u2", "c1", base), s.numbered("d", "u2", "c2", base))

	refs, err := gs.RevokeGrants(ctx, oauth.GrantSelector{}, "all", base)
	if !errors.Is(err, oauth.ErrInvalidOption) || len(refs) != 0 {
		t.Fatalf("RevokeGrants with an empty selector = %v, %v; want ErrInvalidOption", refs, err)
	}
	active, err := gs.FindGrants(ctx, oauth.GrantFilter{ActiveAt: base})
	must(t, "FindGrants", err)
	equal(t, "grants after an empty selector", len(active), 4)

	first := base.Add(time.Minute)
	cases := []struct {
		name string
		sel  oauth.GrantSelector
		want []string
	}{
		{"fields are ANDed", oauth.GrantSelector{UserID: "u1", ClientID: "c1"}, []string{"a"}},
		{"grant of another user", oauth.GrantSelector{GrantID: "b", UserID: "u2"}, []string{}},
		{"grant", oauth.GrantSelector{GrantID: "b"}, []string{"b"}},
		{"client", oauth.GrantSelector{ClientID: "c1"}, []string{"c"}},
		{"revoked before", oauth.GrantSelector{UserID: "u1"}, []string{}},
		{"unknown", oauth.GrantSelector{GrantID: "missing"}, []string{}},
	}
	for i := range cases {
		c := &cases[i]
		refs, err := gs.RevokeGrants(ctx, c.sel, c.name, first)
		must(t, c.name, err)
		equal(t, c.name, refIDs(refs), c.want)
	}
	refs, err = gs.RevokeGrants(ctx, oauth.GrantSelector{UserID: "u2"}, "later", first.Add(time.Hour))
	must(t, "RevokeGrants", err)
	equal(t, "refs", refs, []oauth.GrantRef{{ID: "d", UserID: "u2", ClientID: "c2"}})
	must(t, "RevokeGrant", st.RevokeGrant(ctx, "a", first.Add(time.Hour)))

	g, err := st.Grant(ctx, "a")
	must(t, "Grant", err)
	equal(t, "first time", g.RevokedAt, first)
	equal(t, "first reason", g.RevokeReason, "fields are ANDed")

	// Concurrent revocations report each grant once.
	for i := range 8 {
		putGrants(t, st, s.numbered(fmt.Sprint("many", i), "u3", "c1", base))
	}
	var returned atomic.Int32
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			refs, err := gs.RevokeGrants(ctx, oauth.GrantSelector{UserID: "u3"}, "race", first)
			if err != nil {
				t.Errorf("RevokeGrants: %v", err)
			}
			returned.Add(int32(len(refs)))
		})
	}
	wg.Wait()
	equal(t, "grants returned by concurrent revocations", returned.Load(), int32(8))
}

func (s suite[S]) touchGrant(t *testing.T) {
	t.Helper()
	st, gs := s.grantStore(t)
	ctx := t.Context()
	g := s.numbered("g", "u", "c", base)
	putGrants(t, st, g)
	at := base.Add(time.Minute)
	must(t, "TouchGrant", gs.TouchGrant(ctx, g.ID, at))
	got, err := st.Grant(ctx, g.ID)
	must(t, "Grant", err)
	g.LastUsedAt = at
	equal(t, "touched grant", got, g)
	notFound(t, "TouchGrant", gs.TouchGrant(ctx, "missing", at))

	// A use recorded while the grant is revoked must not undo that.
	for i := range 8 {
		id := fmt.Sprint("race", i)
		putGrants(t, st, s.numbered(id, "u", "c", base))
		var wg sync.WaitGroup
		wg.Go(func() {
			if err := gs.TouchGrant(ctx, id, at); err != nil {
				t.Errorf("TouchGrant: %v", err)
			}
		})
		wg.Go(func() {
			if _, err := gs.RevokeGrants(ctx, oauth.GrantSelector{GrantID: id}, "race", at); err != nil {
				t.Errorf("RevokeGrants: %v", err)
			}
		})
		wg.Wait()
		got, err := st.Grant(ctx, id)
		must(t, "Grant", err)
		if got.RevokedAt.IsZero() || got.LastUsedAt.IsZero() {
			t.Fatalf("after a concurrent use and revocation: %+v", got)
		}
	}
}

func (s suite[S]) purgeEndless(t *testing.T) {
	t.Helper()
	st, _ := s.grantStore(t)
	ctx := t.Context()
	endless, revoked := s.numbered("a", "u", "c", base), s.numbered("b", "u", "c", base)
	endless.ExpiresAt, revoked.ExpiresAt = time.Time{}, time.Time{}
	putGrants(t, st, endless, revoked)
	must(t, "RevokeGrant", st.RevokeGrant(ctx, revoked.ID, base))
	must(t, "Purge", st.Purge(ctx, base.Add(1000*time.Hour)))
	if _, err := st.Grant(ctx, endless.ID); err != nil {
		t.Fatalf("grant without an end date purged: %v", err)
	}
	_, err := st.Grant(ctx, revoked.ID)
	notFound(t, "long revoked grant without an end date", err)
}

func (s suite[S]) grantTxUnsupported(t *testing.T) {
	t.Helper()
	st, gs := s.grantStore(t)
	if _, ok := st.(oauth.TxStore[S]); ok {
		t.Skip("store implements oauth.TxStore; see RunTx")
	}
	ctx := t.Context()
	putGrants(t, st, s.numbered("g", "u", "c", base))
	q := &FakeQuerier{}
	if _, err := gs.RevokeGrantsTx(ctx, q, oauth.GrantSelector{GrantID: "g"}, "x", base); !errors.Is(err, oauth.ErrTxUnsupported) {
		t.Errorf("RevokeGrantsTx: err = %v, want ErrTxUnsupported", err)
	}
	if err := gs.TouchGrantTx(ctx, q, "g", base); !errors.Is(err, oauth.ErrTxUnsupported) {
		t.Errorf("TouchGrantTx: err = %v, want ErrTxUnsupported", err)
	}
}

func (s txSuite[S]) grantAdminTx(t *testing.T) {
	t.Helper()
	st := s.txStore(t)
	gs, ok := st.(oauth.GrantStore[S])
	if !ok {
		t.Skip("store does not implement oauth.GrantStore")
	}
	ctx := t.Context()
	want := s.numbered("g", "u", "c", base)
	putGrants(t, st, want)
	q := s.newQuerier(t)
	at := base.Add(time.Minute)
	must(t, "TouchGrantTx", gs.TouchGrantTx(ctx, q, want.ID, at))
	notFound(t, "TouchGrantTx", gs.TouchGrantTx(ctx, q, "missing", at))
	if _, err := gs.RevokeGrantsTx(ctx, q, oauth.GrantSelector{}, "x", at); !errors.Is(err, oauth.ErrInvalidOption) {
		t.Fatalf("RevokeGrantsTx with an empty selector: err = %v, want ErrInvalidOption", err)
	}
	refs, err := gs.RevokeGrantsTx(ctx, q, oauth.GrantSelector{UserID: "u"}, "closed", at)
	must(t, "RevokeGrantsTx", err)
	equal(t, "refs", refs, []oauth.GrantRef{{ID: "g", UserID: "u", ClientID: "c"}})
	got, err := st.GrantTx(ctx, q, want.ID)
	must(t, "GrantTx", err)
	want.LastUsedAt, want.RevokedAt, want.RevokeReason = at, at, "closed"
	equal(t, "grant", got, want)
}
