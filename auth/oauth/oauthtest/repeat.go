package oauthtest

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/oauth"
)

// repeatStore returns a new store that implements
// [oauth.RefreshRepeatStore], or skips the subtest.
func (s suite[S]) repeatStore(t *testing.T) (oauth.Store[S], oauth.RefreshRepeatStore) {
	t.Helper()
	st := s.store(t)
	rs, ok := st.(oauth.RefreshRepeatStore)
	if !ok {
		t.Skip("store does not implement oauth.RefreshRepeatStore")
	}
	return st, rs
}

// repeatOps are the calls the token endpoint makes for repeats, either on
// the store or through its Tx forms.
type repeatOps struct {
	put    func(digest []byte, rec oauth.TokenRecord) error
	get    func(digest []byte) (oauth.TokenRecord, error)
	mark   func(id string, at time.Time) (bool, error)
	rotate func(id string, at, repeatUntil time.Time) (bool, error)
	claim  func(id string, at, overlapFrom time.Time, limit int) (bool, error)
	adopt  func(parentID, id string, at time.Time) (bool, error)
	// each calls fn(0) to fn(n-1): at once on the store, one after the
	// other on a querier, which is one transaction.
	each func(n int, fn func(i int))
	// concurrent says that each calls them at once.
	concurrent bool
}

func (s suite[S]) plainRepeatOps(t *testing.T) repeatOps {
	t.Helper()
	st, rs := s.repeatStore(t)
	ctx := t.Context()
	return repeatOps{
		put:    func(d []byte, rec oauth.TokenRecord) error { return st.PutToken(ctx, d, rec) },
		get:    func(d []byte) (oauth.TokenRecord, error) { return st.TokenByDigest(ctx, d) },
		mark:   func(id string, at time.Time) (bool, error) { return st.MarkRefreshUsed(ctx, id, at) },
		rotate: func(id string, at, until time.Time) (bool, error) { return rs.RotateRefresh(ctx, id, at, until) },
		claim: func(id string, at, from time.Time, limit int) (bool, error) {
			return rs.ClaimRepeat(ctx, id, at, from, limit)
		},
		adopt: func(parent, id string, at time.Time) (bool, error) { return rs.AdoptReplacement(ctx, parent, id, at) },
		each: func(n int, fn func(i int)) {
			var wg sync.WaitGroup
			for i := range n {
				wg.Go(func() { fn(i) })
			}
			wg.Wait()
		},
		concurrent: true,
	}
}

func (s txSuite[S]) txRepeatOps(t *testing.T) repeatOps {
	t.Helper()
	st := s.txStore(t)
	rs, ok := st.(oauth.RefreshRepeatStore)
	if !ok {
		t.Skip("store does not implement oauth.RefreshRepeatStore")
	}
	ctx, q := t.Context(), s.newQuerier(t)
	return repeatOps{
		put:    func(d []byte, rec oauth.TokenRecord) error { return st.PutTokenTx(ctx, q, d, rec) },
		get:    func(d []byte) (oauth.TokenRecord, error) { return st.TokenByDigestTx(ctx, q, d) },
		mark:   func(id string, at time.Time) (bool, error) { return st.MarkRefreshUsedTx(ctx, q, id, at) },
		rotate: func(id string, at, until time.Time) (bool, error) { return rs.RotateRefreshTx(ctx, q, id, at, until) },
		claim: func(id string, at, from time.Time, limit int) (bool, error) {
			return rs.ClaimRepeatTx(ctx, q, id, at, from, limit)
		},
		adopt: func(parent, id string, at time.Time) (bool, error) {
			return rs.AdoptReplacementTx(ctx, q, parent, id, at)
		},
		each: func(n int, fn func(i int)) {
			for i := range n {
				fn(i)
			}
		},
	}
}

// putToken stores rec under its ID as the digest.
func (o repeatOps) putToken(t *testing.T, rec oauth.TokenRecord) {
	t.Helper()
	must(t, "put "+rec.ID, o.put([]byte(rec.ID), rec))
}

func (o repeatOps) token(t *testing.T, id string) oauth.TokenRecord {
	t.Helper()
	rec, err := o.get([]byte(id))
	must(t, "get "+id, err)
	return rec
}

func (o repeatOps) claims(t *testing.T, what, id string, at, overlapFrom time.Time, limit int, want bool) {
	t.Helper()
	before := o.token(t, id)
	got, err := o.claim(id, at, overlapFrom, limit)
	must(t, what, err)
	if got != want {
		t.Fatalf("%s: claim = %v, want %v", what, got, want)
	}
	if want {
		before.Repeats++
	}
	equal(t, what+": record", o.token(t, id), before)
}

// rotated is a refresh token rotated at base with a window of an hour.
func rotated(id string) oauth.TokenRecord {
	rec := token(id, oauth.KindRefresh)
	rec.UsedAt, rec.RepeatUntil = base, base.Add(time.Hour)
	return rec
}

func (s suite[S]) repeatRoundTrip(t *testing.T) {
	t.Helper()
	repeatRoundTrip(t, s.plainRepeatOps(t))
}

func repeatRoundTrip(t *testing.T, o repeatOps) {
	t.Helper()
	full := token("full", oauth.KindRefresh)
	full.UsedAt, full.Scope, full.ParentID = base.Add(time.Second), "read", "parent"
	full.RepeatUntil, full.Repeats = base.Add(time.Hour), 7
	full.ReplacementUsedAt, full.ReplacementID = base.Add(time.Minute), "child"
	o.putToken(t, full)
	equal(t, "every field", o.token(t, full.ID), full)
	zero := token("zero", oauth.KindAccess)
	o.putToken(t, zero)
	equal(t, "zero fields", o.token(t, zero.ID), zero)
}

func (s suite[S]) rotateRefreshOnce(t *testing.T) {
	t.Helper()
	rotateRefreshOnce(t, s.plainRepeatOps(t))
}

func rotateRefreshOnce(t *testing.T, o repeatOps) {
	t.Helper()
	rec := token("r", oauth.KindRefresh)
	o.putToken(t, rec)
	_, err := o.rotate("missing", base, base.Add(time.Hour))
	notFound(t, "RotateRefresh", err)
	var firsts atomic.Int32
	o.each(8, func(i int) {
		at := base.Add(time.Duration(i+1) * time.Second)
		first, err := o.rotate(rec.ID, at, at.Add(time.Hour))
		if err != nil {
			t.Errorf("RotateRefresh: %v", err)
		}
		if first {
			firsts.Add(1)
		}
	})
	if firsts.Load() != 1 {
		t.Fatalf("%d calls reported the first use, want exactly 1", firsts.Load())
	}
	got := o.token(t, rec.ID)
	if got.UsedAt.IsZero() || !got.RepeatUntil.Equal(got.UsedAt.Add(time.Hour)) {
		t.Fatalf("UsedAt %v and RepeatUntil %v must be those of the one call", got.UsedAt, got.RepeatUntil)
	}
	first, err := o.rotate(rec.ID, base.Add(time.Minute), base.Add(2*time.Hour))
	must(t, "RotateRefresh again", err)
	equal(t, "second use", first, false)
	equal(t, "unchanged by a second use", o.token(t, rec.ID), got)
}

func (s suite[S]) claimRepeat(t *testing.T) {
	t.Helper()
	claimRepeat(t, s.plainRepeatOps(t))
}

func claimRepeat(t *testing.T, o repeatOps) {
	t.Helper()
	at, from := base.Add(time.Minute), base.Add(50*time.Second)
	_, err := o.claim("missing", at, from, 3)
	notFound(t, "ClaimRepeat", err)
	put := func(id string, change func(r *oauth.TokenRecord)) {
		t.Helper()
		rec := rotated(id)
		change(&rec)
		o.putToken(t, rec)
	}
	put("open", func(*oauth.TokenRecord) {})
	o.claims(t, "at the end of the window", "open", base.Add(time.Hour), base, 3, false)
	o.claims(t, "after the window", "open", base.Add(2*time.Hour), base, 3, false)
	o.claims(t, "before the end", "open", base.Add(time.Hour-time.Second), base.Add(time.Hour), 3, true)
	put("limit", func(r *oauth.TokenRecord) { r.Repeats = 3 })
	o.claims(t, "at the limit", "limit", at, from, 3, false)
	o.claims(t, "below a higher limit", "limit", at, from, 4, true)
	put("exchanged", func(r *oauth.TokenRecord) { r.ReplacementID = "child" })
	o.claims(t, "replacement exchanged", "exchanged", at, base.Add(-time.Second), 3, false)
	put("used", func(r *oauth.TokenRecord) { r.ReplacementUsedAt = base.Add(time.Second) })
	o.claims(t, "replacement used, overlap ends at UsedAt", "used", at, base, 3, false)
	o.claims(t, "replacement used, overlap over", "used", at, from, 3, false)
	o.claims(t, "replacement used, within the overlap", "used", at, base.Add(-time.Second), 3, true)
	put("unused", func(r *oauth.TokenRecord) { r.UsedAt, r.RepeatUntil = time.Time{}, time.Time{} })
	o.claims(t, "never used", "unused", at, from, 3, false)
	first, err := o.mark("unused", base)
	must(t, "MarkRefreshUsed", err)
	equal(t, "first use", first, true)
	o.claims(t, "used without a window", "unused", base, base.Add(-time.Hour), 3, false)
}

func (s suite[S]) claimRepeatLimit(t *testing.T) {
	t.Helper()
	claimRepeatLimit(t, s.plainRepeatOps(t))
}

func claimRepeatLimit(t *testing.T, o repeatOps) {
	t.Helper()
	o.putToken(t, rotated("r"))
	var claimed atomic.Int32
	o.each(8, func(int) {
		ok, err := o.claim("r", base.Add(time.Minute), base, 3)
		if err != nil {
			t.Errorf("ClaimRepeat: %v", err)
		}
		if ok {
			claimed.Add(1)
		}
	})
	if claimed.Load() != 3 {
		t.Fatalf("%d claims succeeded, want exactly the limit 3", claimed.Load())
	}
	equal(t, "Repeats", o.token(t, "r").Repeats, 3)
}

func (s suite[S]) adoptReplacement(t *testing.T) {
	t.Helper()
	adoptReplacement(t, s.plainRepeatOps(t))
}

func adoptReplacement(t *testing.T, o repeatOps) {
	t.Helper()
	at := base.Add(time.Minute)
	_, err := o.adopt("missing", "a", at)
	notFound(t, "AdoptReplacement", err)
	// Several parents, each raced by several callers that are all released at
	// once: a store that reads and then updates is likelier to be caught.
	const parents, callers = 20, 8
	parentIDs := []string{"parent"}
	for i := 1; i < parents; i++ {
		parentIDs = append(parentIDs, fmt.Sprint("parent-", i))
	}
	for _, id := range parentIDs {
		o.putToken(t, rotated(id))
	}
	var winner, loser string
	for _, parentID := range parentIDs {
		var won [callers]bool
		var ready sync.WaitGroup
		start := make(chan struct{})
		// In a transaction the calls run one after the other, and the gate
		// is opened before they do.
		if o.concurrent {
			ready.Add(callers)
			go func() {
				ready.Wait()
				close(start)
			}()
		} else {
			close(start)
		}
		o.each(callers, func(i int) {
			if o.concurrent {
				ready.Done()
			}
			<-start
			ok, err := o.adopt(parentID, fmt.Sprint("child-", i), at)
			if err != nil {
				t.Errorf("AdoptReplacement: %v", err)
			}
			won[i] = ok
		})
		var winners []int
		for i, ok := range won {
			if ok {
				winners = append(winners, i)
			}
		}
		if len(winners) != 1 {
			t.Fatalf("%s: adopted by callers %v, want exactly one of %d", parentID, winners, callers)
		}
		if parentID == "parent" {
			winner, loser = fmt.Sprint("child-", winners[0]), fmt.Sprint("child-", (winners[0]+1)%callers)
		}
	}
	want := rotated("parent")
	want.ReplacementID, want.ReplacementUsedAt = winner, at
	equal(t, "adopted", o.token(t, "parent"), want)
	ok, err := o.adopt("parent", winner, at.Add(time.Second))
	must(t, "adopt again", err)
	equal(t, "the winner again", ok, true)
	ok, err = o.adopt("parent", loser, at.Add(time.Second))
	must(t, "adopt the other", err)
	equal(t, "the other", ok, false)
	equal(t, "unchanged", o.token(t, "parent"), want)
	o.claims(t, "after an exchange", "parent", at, base.Add(-time.Second), 3, false)

	seen := rotated("seen")
	seen.ReplacementUsedAt = base.Add(time.Second)
	o.putToken(t, seen)
	ok, err = o.adopt(seen.ID, "c", at)
	must(t, "AdoptReplacement", err)
	equal(t, "adopted", ok, true)
	seen.ReplacementID = "c"
	equal(t, "the first use is kept", o.token(t, seen.ID), seen)
}

func (s suite[S]) markReplacementUsed(t *testing.T) {
	t.Helper()
	st, rs := s.repeatStore(t)
	ctx, at := t.Context(), base.Add(time.Minute)
	put := func(rec oauth.TokenRecord) {
		t.Helper()
		must(t, "PutToken", st.PutToken(ctx, []byte(rec.ID), rec))
	}
	get := func(id string) oauth.TokenRecord {
		t.Helper()
		rec, err := st.TokenByDigest(ctx, []byte(id))
		must(t, "TokenByDigest", err)
		return rec
	}
	parent, child := rotated("parent"), token("child", oauth.KindAccess)
	child.ParentID = parent.ID
	put(parent)
	put(child)
	must(t, "MarkReplacementUsed", rs.MarkReplacementUsed(ctx, parent.ID, child.ID, at))
	must(t, "MarkReplacementUsed again", rs.MarkReplacementUsed(ctx, parent.ID, child.ID, at.Add(time.Hour)))
	parent.ReplacementUsedAt, child.UsedAt = at, at
	equal(t, "parent", get(parent.ID), parent)
	equal(t, "child", get(child.ID), child)
	claimed, err := rs.ClaimRepeat(ctx, parent.ID, at, at.Add(-10*time.Second), 3)
	must(t, "ClaimRepeat", err)
	equal(t, "claim outside the overlap", claimed, false)

	orphan := token("orphan", oauth.KindAccess)
	put(orphan)
	must(t, "missing parent", rs.MarkReplacementUsed(ctx, "missing", orphan.ID, at))
	orphan.UsedAt = at
	equal(t, "token without a parent", get(orphan.ID), orphan)
	other := rotated("other")
	put(other)
	must(t, "missing token", rs.MarkReplacementUsed(ctx, other.ID, "missing", at))
	other.ReplacementUsedAt = at
	equal(t, "parent of a missing token", get(other.ID), other)
}

func (s suite[S]) purgeKeepsRepeated(t *testing.T) {
	t.Helper()
	st, _ := s.repeatStore(t)
	ctx := t.Context()
	cutoff := base.Add(time.Hour)
	old, fresh := base.Add(time.Minute), base.Add(2*time.Hour)
	put := func(rec oauth.TokenRecord) {
		t.Helper()
		must(t, "PutToken", st.PutToken(ctx, []byte(rec.ID), rec))
	}
	// Each parent is expired; the child says whether it stays.
	cases := []struct {
		name    string
		repeats int
		child   func(c *oauth.TokenRecord)
		kept    bool
	}{
		{"open", 1, func(*oauth.TokenRecord) {}, true},
		{"open-at-cutoff", 1, func(c *oauth.TokenRecord) { c.ExpiresAt = cutoff }, true},
		{"no-repeats", 0, func(*oauth.TokenRecord) {}, false},
		{"child-used", 1, func(c *oauth.TokenRecord) { c.UsedAt = base }, false},
		{"child-expired", 1, func(c *oauth.TokenRecord) { c.ExpiresAt = old }, false},
		{"child-is-access", 1, func(c *oauth.TokenRecord) { c.Kind = oauth.KindAccess }, false},
		{"no-child", 1, nil, false},
	}
	for _, c := range cases {
		parent := rotated(c.name)
		parent.ExpiresAt, parent.Repeats = old, c.repeats
		put(parent)
		if c.child == nil {
			continue
		}
		child := token(c.name+"-child", oauth.KindRefresh)
		child.ParentID, child.ExpiresAt = parent.ID, fresh
		c.child(&child)
		put(child)
	}
	// A parent with two replacements, one exchanged and one still open, stays:
	// the open one must still be told apart.
	forked := rotated("forked")
	forked.ExpiresAt, forked.Repeats = old, 1
	forked.ReplacementID, forked.ReplacementUsedAt = "forked-won", base
	put(forked)
	won, open := token("forked-won", oauth.KindRefresh), token("forked-open", oauth.KindRefresh)
	won.ParentID, won.ExpiresAt, won.UsedAt = forked.ID, fresh, base
	open.ParentID, open.ExpiresAt = forked.ID, fresh
	put(won)
	put(open)
	must(t, "Purge", st.Purge(ctx, cutoff))
	if _, err := st.TokenByDigest(ctx, []byte(forked.ID)); err != nil {
		t.Errorf("forked: parent purged: %v", err)
	}
	for _, c := range cases {
		_, err := st.TokenByDigest(ctx, []byte(c.name))
		if c.kept && err != nil {
			t.Errorf("%s: parent purged: %v", c.name, err)
		}
		if !c.kept && !errors.Is(err, oauth.ErrNotFound) {
			t.Errorf("%s: parent kept: %v", c.name, err)
		}
	}
}

// refreshRepeatFlow runs a server on the store.
func (s suite[S]) refreshRepeatFlow(t *testing.T) {
	t.Helper()
	st, _ := s.repeatStore(t)
	ctx := t.Context()
	var mu sync.Mutex
	now := base
	advance := func(d time.Duration) {
		mu.Lock()
		defer mu.Unlock()
		now = now.Add(d)
	}
	srv, err := oauth.New(st,
		oauth.WithIssuer("https://auth.example.com"),
		oauth.WithStaticClients(oauth.StaticClient{ID: txClient, RedirectURIs: []string{txRedirect}}),
		oauth.WithRefreshRepeat(time.Hour),
		oauth.WithClock(func() time.Time {
			mu.Lock()
			defer mu.Unlock()
			return now
		}))
	must(t, "New", err)
	const ip, verifier = "192.0.2.1", "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"
	sum := sha256.Sum256([]byte(verifier))
	// first returns a pair of a new grant.
	first := func() *oauth.TokenResponse {
		t.Helper()
		handle, oerr := srv.Authorize(ctx, ip, oauth.AuthorizeParams{
			ResponseType: "code", ClientID: txClient, RedirectURI: txRedirect,
			CodeChallenge: base64.RawURLEncoding.EncodeToString(sum[:]), CodeChallengeMethod: "S256",
		})
		if oerr != nil {
			t.Fatalf("Authorize: %v", oerr)
		}
		loc, err := srv.Decide(ctx, handle, "u", true, s.scope(1))
		must(t, "Decide", err)
		u, err := url.Parse(loc)
		must(t, "parse redirect", err)
		res, oerr := srv.Token(ctx, ip, url.Values{
			"grant_type": {"authorization_code"}, "client_id": {txClient}, "redirect_uri": {txRedirect},
			"code": {u.Query().Get("code")}, "code_verifier": {verifier},
		}, nil)
		if oerr != nil {
			t.Fatalf("Token: %v", oerr)
		}
		return res
	}
	refresh := func(ctx context.Context, r *oauth.TokenResponse) (*oauth.TokenResponse, *oauth.Error) {
		return srv.Token(ctx, ip, url.Values{
			"grant_type": {"refresh_token"}, "client_id": {txClient}, "refresh_token": {r.RefreshToken},
		}, nil)
	}
	ok := func(what string, r *oauth.TokenResponse) *oauth.TokenResponse {
		t.Helper()
		res, oerr := refresh(ctx, r)
		if oerr != nil {
			t.Fatalf("%s: %v", what, oerr)
		}
		return res
	}
	use := func(what string, r *oauth.TokenResponse) {
		t.Helper()
		_, err := srv.Authenticate(ctx, r.AccessToken)
		must(t, what, err)
	}
	refused := func(what string, r, live *oauth.TokenResponse) {
		t.Helper()
		if _, oerr := refresh(ctx, r); oerr == nil || oerr.Code != oauth.CodeInvalidGrant {
			t.Fatalf("%s: err = %v, want invalid_grant", what, oerr)
		}
		if _, err := srv.Authenticate(ctx, live.AccessToken); !errors.Is(err, oauth.ErrInvalidToken) {
			t.Fatalf("%s: the grant lives: %v", what, err)
		}
	}

	// A lost response: repeated after half an hour, then refreshed.
	r := first()
	ok("rotate", r)
	advance(30 * time.Minute)
	pair := ok("repeat of a lost response", r)
	use("pair", pair)
	ok("refresh of the pair", pair)

	// Two requests with one token, both pairs used, either one kept.
	for _, keep := range []int{0, 1} {
		r = first()
		pairs := []*oauth.TokenResponse{ok("rotate", r), ok("repeat", r)}
		use("first pair", pairs[0])
		use("second pair", pairs[1])
		ok("the kept pair", pairs[keep])
	}

	// Repeated after its replacement was used.
	r = first()
	pair = ok("rotate", r)
	use("replacement", pair)
	advance(oauth.RefreshRepeatOverlap)
	refused("repeat after use", r, pair)

	// Both pairs used; the second refresh is noticed.
	r = first()
	one := ok("rotate", r)
	two := ok("repeat", r)
	use("first pair", one)
	use("second pair", two)
	next := ok("first refresh", one)
	refused("second refresh", two, next)
}

func (s suite[S]) refreshRepeatTxUnsupported(t *testing.T) {
	t.Helper()
	st, rs := s.repeatStore(t)
	if _, ok := st.(oauth.TxStore[S]); ok {
		t.Skip("store implements oauth.TxStore; see RunTx")
	}
	ctx, q := t.Context(), &FakeQuerier{}
	must(t, "PutToken", st.PutToken(ctx, []byte("r"), token("r", oauth.KindRefresh)))
	_, rotateErr := rs.RotateRefreshTx(ctx, q, "r", base, base.Add(time.Hour))
	_, claimErr := rs.ClaimRepeatTx(ctx, q, "r", base, base, 1)
	_, adoptErr := rs.AdoptReplacementTx(ctx, q, "r", "c", base)
	for name, err := range map[string]error{
		"RotateRefreshTx": rotateErr, "ClaimRepeatTx": claimErr, "AdoptReplacementTx": adoptErr,
	} {
		if !errors.Is(err, oauth.ErrTxUnsupported) {
			t.Errorf("%s: err = %v, want ErrTxUnsupported", name, err)
		}
	}
}

func (s txSuite[S]) repeatRoundTripTx(t *testing.T) {
	t.Helper()
	repeatRoundTrip(t, s.txRepeatOps(t))
}

func (s txSuite[S]) rotateRefreshOnceTx(t *testing.T) {
	t.Helper()
	rotateRefreshOnce(t, s.txRepeatOps(t))
}

func (s txSuite[S]) claimRepeatTx(t *testing.T) {
	t.Helper()
	claimRepeat(t, s.txRepeatOps(t))
}

func (s txSuite[S]) claimRepeatLimitTx(t *testing.T) {
	t.Helper()
	claimRepeatLimit(t, s.txRepeatOps(t))
}

func (s txSuite[S]) adoptReplacementTx(t *testing.T) {
	t.Helper()
	adoptReplacement(t, s.txRepeatOps(t))
}
