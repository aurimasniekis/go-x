package oauth_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/oauth"
	"github.com/aurimasniekis/go-x/auth/token"
	"github.com/aurimasniekis/go-x/ratelimit"
)

// repeatDB is a txDB whose repeat methods are checked like the others and can
// fail.
type repeatDB struct {
	*txDB

	// after, when set, runs after a successful repeat method.
	after func(method string)
	// errs fails a plain repeat method, guarded by txDB.mu.
	errs  map[string]error
	calls map[string]int
	// refuseClaims makes ClaimRepeat report false.
	refuseClaims bool
	// raced makes another request win the next rotation.
	raced bool
	// readErr fails token reads, guarded by txDB.mu.
	readErr error
}

func (d *repeatDB) failReads(err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.readErr = err
}

func (d *repeatDB) readError() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.readErr
}

func (d *repeatDB) TokenByDigest(ctx context.Context, digest []byte) (oauth.TokenRecord, error) {
	if err := d.readError(); err != nil {
		return oauth.TokenRecord{}, err
	}
	return d.MemoryStore.TokenByDigest(ctx, digest)
}

func (d *repeatDB) TokenByDigestTx(ctx context.Context, q oauth.Querier, digest []byte) (oauth.TokenRecord, error) {
	if err := d.readError(); err != nil {
		return oauth.TokenRecord{}, err
	}
	return d.txDB.TokenByDigestTx(ctx, q, digest)
}

func (d *repeatDB) called(method string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.calls == nil {
		d.calls = map[string]int{}
	}
	d.calls[method]++
	return d.errs[method]
}

func (d *repeatDB) count(method string) int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.calls[method]
}

func (d *repeatDB) repeatCalls() int {
	return d.count("RotateRefresh") + d.count("ClaimRepeat") + d.count("AdoptReplacement") + d.count("MarkReplacementUsed")
}

func (d *repeatDB) failWith(method string, err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.errs == nil {
		d.errs = map[string]error{}
	}
	d.errs[method] = err
}

func (d *repeatDB) done(method string) {
	if d.after != nil {
		d.after(method)
	}
}

func (d *repeatDB) rotate(ctx context.Context, id string, at, until time.Time) (bool, error) {
	if err := d.called("RotateRefresh"); err != nil {
		return false, err
	}
	defer d.done("RotateRefresh")
	if d.raced {
		d.raced = false
		if _, err := d.MemoryStore.RotateRefresh(ctx, id, at, until); err != nil {
			return false, err
		}
	}
	return d.MemoryStore.RotateRefresh(ctx, id, at, until)
}

func (d *repeatDB) claim(ctx context.Context, id string, at, from time.Time, limit int) (bool, error) {
	if err := d.called("ClaimRepeat"); err != nil {
		return false, err
	}
	defer d.done("ClaimRepeat")
	if d.refuseClaims {
		return false, nil
	}
	return d.MemoryStore.ClaimRepeat(ctx, id, at, from, limit)
}

func (d *repeatDB) adopt(ctx context.Context, parent, id string, at time.Time) (bool, error) {
	if err := d.called("AdoptReplacement"); err != nil {
		return false, err
	}
	defer d.done("AdoptReplacement")
	return d.MemoryStore.AdoptReplacement(ctx, parent, id, at)
}

func (d *repeatDB) RotateRefresh(ctx context.Context, id string, at, until time.Time) (bool, error) {
	d.outside("RotateRefresh")
	return d.rotate(ctx, id, at, until)
}

func (d *repeatDB) ClaimRepeat(ctx context.Context, id string, at, from time.Time, limit int) (bool, error) {
	d.outside("ClaimRepeat")
	return d.claim(ctx, id, at, from, limit)
}

func (d *repeatDB) AdoptReplacement(ctx context.Context, parent, id string, at time.Time) (bool, error) {
	d.outside("AdoptReplacement")
	return d.adopt(ctx, parent, id, at)
}

func (d *repeatDB) MarkReplacementUsed(ctx context.Context, parent, id string, at time.Time) error {
	d.outside("MarkReplacementUsed")
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := d.called("MarkReplacementUsed"); err != nil {
		return err
	}
	return d.MemoryStore.MarkReplacementUsed(ctx, parent, id, at)
}

func (d *repeatDB) RotateRefreshTx(ctx context.Context, q oauth.Querier, id string, at, until time.Time) (bool, error) {
	if err := d.through("RotateRefreshTx", q); err != nil {
		return false, err
	}
	return d.rotate(ctx, id, at, until)
}

func (d *repeatDB) ClaimRepeatTx(ctx context.Context, q oauth.Querier, id string, at, from time.Time, limit int) (bool, error) {
	if err := d.through("ClaimRepeatTx", q); err != nil {
		return false, err
	}
	return d.claim(ctx, id, at, from, limit)
}

func (d *repeatDB) AdoptReplacementTx(ctx context.Context, q oauth.Querier, parent, id string, at time.Time) (bool, error) {
	if err := d.through("AdoptReplacementTx", q); err != nil {
		return false, err
	}
	return d.adopt(ctx, parent, id, at)
}

// The ways a server writes.
const (
	modePlain      = "no transactor"
	modeTransactor = "WithTransactor"
	modeTokenTx    = "TokenTx"
)

var repeatModes = []string{modePlain, modeTransactor, modeTokenTx}

const repeatWindow = time.Hour

type pair = *oauth.TokenResponse

type rig struct {
	*txEnv

	t        *testing.T
	db       *repeatDB
	mode     string
	clientID string
	// run serializes transactions, like a database with one writer.
	run sync.Mutex
}

// newRig returns a server with a window of an hour; opts may override it.
func newRig(t *testing.T, mode string, opts ...oauth.Option) *rig {
	t.Helper()
	d := &repeatDB{txDB: &txDB{MemoryStore: oauth.NewMemoryStore[grantPayload](), t: t}}
	r := &rig{t: t, db: d, mode: mode}
	r.txEnv = &txEnv{env: &env{store: d.MemoryStore, clock: newClock(), events: &eventLog{}}, db: d.txDB}
	r.srv = r.server(append([]oauth.Option{oauth.WithRefreshRepeat(repeatWindow)}, opts...)...)
	r.clientID = r.register(t)
	return r
}

// server returns another server on the rig's store and clock.
func (r *rig) server(opts ...oauth.Option) *oauth.Server[grantPayload] {
	r.t.Helper()
	bucket := func() *ratelimit.Bucket { return ratelimit.NewBucket(10000, 10000, ratelimit.WithClock(r.clock.Now)) }
	all := []oauth.Option{
		oauth.WithIssuer(testIssuer),
		oauth.WithResource(testResource),
		oauth.WithScopes([]oauth.ScopeInfo{{Name: "read"}, {Name: "write"}}),
		oauth.WithDCR(0),
		oauth.WithConfidentialClients(),
		oauth.WithClock(r.clock.Now),
		oauth.WithAudit(r.events.hook),
		oauth.WithLimits(oauth.Limits{Register: bucket(), Authorize: bucket(), Token: bucket(), Revoke: bucket()}),
	}
	if r.mode == modeTransactor {
		run := func(ctx context.Context, name string, fn func(q oauth.TxQuerier) error) error {
			r.run.Lock()
			defer r.run.Unlock()
			return r.db.run(ctx, name, fn)
		}
		all = append(all, oauth.WithTransactor(run), oauth.WithAuditTx(r.db.auditTx))
	}
	srv, err := oauth.New[grantPayload](r.db, append(all, opts...)...)
	if err != nil {
		r.t.Fatal(err)
	}
	return srv
}

func (r *rig) start() pair {
	r.t.Helper()
	q := r.approve(r.t, r.clientID, testRedirect)
	p, oerr := r.srv.Token(r.t.Context(), testIP, codeForm(r.clientID, q.Get("code"), testRedirect, testVerifier), nil)
	if oerr != nil {
		r.t.Fatal(oerr)
	}
	return p
}

// exchange sends a refresh request the way of the rig's mode.
func (r *rig) exchange(ctx context.Context, srv *oauth.Server[grantPayload], p pair, extra ...string) (pair, *oauth.Error) {
	form := refreshForm(r.clientID, p.RefreshToken)
	for i := 0; i+1 < len(extra); i += 2 {
		form.Set(extra[i], extra[i+1])
	}
	if r.mode != modeTokenTx {
		return srv.Token(ctx, testIP, form, nil)
	}
	req, oerr := srv.PrepareToken(ctx, testIP, form, nil)
	if oerr != nil {
		return nil, oerr
	}
	var res oauth.TokenResult
	r.run.Lock()
	defer r.run.Unlock()
	err := r.db.run(ctx, "oauth.caller", func(q oauth.TxQuerier) (err error) {
		res, err = srv.TokenTx(ctx, q, req)
		return err
	})
	if err != nil {
		return nil, &oauth.Error{Code: oauth.CodeServerError, Status: 500}
	}
	return res.Response, res.Refused
}

func (r *rig) refresh(p pair, extra ...string) (pair, *oauth.Error) {
	return r.exchange(r.t.Context(), r.srv, p, extra...)
}

func (r *rig) ok(p pair, extra ...string) pair {
	r.t.Helper()
	next, oerr := r.refresh(p, extra...)
	if oerr != nil {
		r.t.Fatalf("refresh: %v", oerr)
	}
	return next
}

func (r *rig) refused(p pair, code oauth.ErrorCode, extra ...string) {
	r.t.Helper()
	next, oerr := r.refresh(p, extra...)
	if oerr == nil || oerr.Code != code || next != nil {
		r.t.Fatalf("refresh = %v, %v; want %s", next, oerr, code)
	}
}

func (r *rig) use(p pair) {
	r.t.Helper()
	if _, err := r.srv.Authenticate(r.t.Context(), p.AccessToken); err != nil {
		r.t.Fatalf("Authenticate: %v", err)
	}
}

func (r *rig) advance(d time.Duration) { r.clock.Advance(d) }

// all returns the events, those audited in transactions included.
func (r *rig) all(typ oauth.EventType) []oauth.Event {
	r.events.mu.Lock()
	all := slices.Clone(r.events.events)
	r.events.mu.Unlock()
	r.db.mu.Lock()
	all = append(all, r.db.audits...)
	r.db.mu.Unlock()
	return slices.DeleteFunc(all, func(e oauth.Event) bool { return e.Type != typ })
}

func (r *rig) record(raw string) oauth.TokenRecord {
	r.t.Helper()
	digest, err := token.NewSHA256("oauth").Digest(raw)
	if err != nil {
		r.t.Fatal(err)
	}
	rec, err := r.store.TokenByDigest(r.t.Context(), digest)
	if err != nil {
		r.t.Fatal(err)
	}
	return rec
}

func (r *rig) grant(p pair) oauth.Grant[grantPayload] {
	r.t.Helper()
	g, err := r.store.Grant(r.t.Context(), r.record(p.AccessToken).GrantID)
	if err != nil {
		r.t.Fatal(err)
	}
	return g
}

// alive checks that nothing was noticed and p's grant lives.
func (r *rig) alive(p pair) {
	r.t.Helper()
	if n := len(r.all(oauth.EventReuseDetected)); n != 0 {
		r.t.Fatalf("%d reuse_detected events, want none", n)
	}
	if g := r.grant(p); !g.RevokedAt.IsZero() {
		r.t.Fatalf("grant revoked: %s", g.RevokeReason)
	}
}

// noticed presents the refresh token of p and checks that this is the request
// that ends the grant, for reason. live are pairs that must stop working.
func (r *rig) noticed(p pair, reason string, live ...pair) {
	r.t.Helper()
	r.alive(p)
	r.refused(p, oauth.CodeInvalidGrant)
	events := r.all(oauth.EventReuseDetected)
	if len(events) != 1 || events[0].Reason != reason || events[0].GrantID == "" {
		r.t.Fatalf("reuse events = %+v, want one with reason %s", events, reason)
	}
	if reason == "repeated_refresh" && events[0].Age != 0 {
		r.t.Fatalf("Age of a second refresh token = %s, want 0", events[0].Age)
	}
	if g := r.grant(p); g.RevokedAt.IsZero() || g.RevokeReason != oauth.RevokedTokenReuse {
		r.t.Fatalf("grant: revoked at %v, reason %q", g.RevokedAt, g.RevokeReason)
	}
	for _, l := range append(live, p) {
		if _, err := r.srv.Authenticate(r.t.Context(), l.AccessToken); !errors.Is(err, oauth.ErrInvalidToken) {
			r.t.Fatalf("access token after the revocation: %v", err)
		}
		r.refused(l, oauth.CodeInvalidGrant)
	}
}

func (r *rig) repeated(ages ...time.Duration) {
	r.t.Helper()
	var got []time.Duration
	events := r.all(oauth.EventRefreshRepeated)
	for i := range events {
		got = append(got, events[i].Age)
	}
	slices.Sort(got)
	if !slices.Equal(got, ages) {
		r.t.Fatalf("ages of refresh_repeated = %v, want %v", got, ages)
	}
}

// TestRefreshRepeatSequences runs each sequence of a repeated refresh token.
// R is the refresh token of the code exchange; v is the honest client's pair,
// th the thief's.
func TestRefreshRepeatSequences(t *testing.T) {
	t.Parallel()
	const m, s = time.Minute, time.Second
	// order refreshes the two pairs, the first one first: the second is
	// noticed.
	order := func(r *rig, first, second pair) {
		r.t.Helper()
		next := r.ok(first)
		r.noticed(second, "repeated_refresh", next)
	}
	// forked is sequence 12 and 13: both parties hold and use a pair.
	forked := func(r *rig) (v, th pair) {
		r.t.Helper()
		R := r.start()
		v, th = r.ok(R), r.ok(R)
		r.use(v)
		r.use(th)
		return v, th
	}
	sequences := []struct {
		name string
		run  func(r *rig)
	}{
		{"01 response lost, repeated after 30 minutes", func(r *rig) {
			R := r.start()
			r.ok(R)
			r.advance(30 * m)
			v := r.ok(R)
			r.use(v)
			r.alive(r.ok(v))
			r.repeated(30 * m)
		}},
		{"02 lost twice", func(r *rig) {
			R := r.start()
			r.ok(R)
			r.advance(30 * m)
			r.ok(R)
			r.advance(20 * m)
			v := r.ok(R)
			r.use(v)
			r.alive(r.ok(v))
			r.repeated(30*m, 50*m)
		}},
		{"03 twice at once, both used, first kept", func(r *rig) {
			v, th := forked(r)
			next := r.ok(v)
			r.use(th)
			r.alive(r.ok(next))
		}},
		{"03 twice at once, both used, second kept", func(r *rig) {
			_, th := forked(r)
			r.alive(r.ok(r.ok(th)))
		}},
		{"04 first pair used before the repeat, first kept", func(r *rig) {
			R := r.start()
			one := r.ok(R)
			r.use(one)
			r.advance(5 * s)
			two := r.ok(R)
			r.use(two)
			r.alive(r.ok(one))
		}},
		{"04 first pair used before the repeat, second kept", func(r *rig) {
			R := r.start()
			r.use(r.ok(R))
			r.advance(5 * s)
			two := r.ok(R)
			r.use(two)
			r.alive(r.ok(two))
		}},
		{"05 chain", func(r *rig) {
			R := r.start()
			r.ok(R)
			r.advance(50 * m)
			mid := r.ok(R)
			r.ok(mid)
			r.advance(50 * m)
			last := r.ok(mid)
			r.use(last)
			r.alive(r.ok(last))
			r.repeated(50*m, 50*m)
		}},
		{"06 after the replacement was used", func(r *rig) {
			R := r.start()
			v := r.ok(R)
			r.use(v)
			r.advance(oauth.RefreshRepeatOverlap)
			r.noticed(R, "refresh", v)
			if age := r.all(oauth.EventReuseDetected)[0].Age; age != oauth.RefreshRepeatOverlap {
				r.t.Fatalf("Age = %s", age)
			}
		}},
		{"07 after the window, never used", func(r *rig) {
			R := r.start()
			v := r.ok(R)
			r.advance(repeatWindow)
			r.noticed(R, "refresh", v)
		}},
		{"08 after a replacement was exchanged, at once", func(r *rig) {
			R := r.start()
			next := r.ok(r.ok(R))
			r.noticed(R, "refresh", next)
		}},
		{"09 forty requests with one token", func(r *rig) {
			R := r.start()
			v := r.ok(R)
			for range oauth.RefreshRepeatLimit {
				r.ok(R)
			}
			for range 19 {
				r.refused(R, oauth.CodeInvalidGrant)
			}
			r.alive(v)
			if n := len(r.all(oauth.EventRefreshRepeated)); n != oauth.RefreshRepeatLimit {
				r.t.Fatalf("%d repeats", n)
			}
			if n := r.record(R.RefreshToken).Repeats; n != oauth.RefreshRepeatLimit {
				r.t.Fatalf("Repeats = %d", n)
			}
			r.advance(repeatWindow)
			r.noticed(R, "refresh", v)
		}},
		{"10 thief repeats and uses, victim repeats later", func(r *rig) {
			R := r.start()
			r.ok(R)
			th := r.ok(R)
			r.use(th)
			r.advance(oauth.RefreshRepeatOverlap)
			r.noticed(R, "refresh", th)
		}},
		{"11 victim repeats too, thief refreshes first", func(r *rig) {
			R := r.start()
			r.ok(R)
			th := r.ok(R)
			r.advance(m)
			v := r.ok(R)
			r.use(v)
			order(r, th, v)
		}},
		{"11 victim repeats too, victim refreshes first", func(r *rig) {
			R := r.start()
			r.ok(R)
			th := r.ok(R)
			r.advance(m)
			v := r.ok(R)
			r.use(v)
			order(r, v, th)
		}},
		{"12 victim refreshes first", func(r *rig) {
			v, th := forked(r)
			order(r, v, th)
		}},
		{"13 thief refreshes first", func(r *rig) {
			v, th := forked(r)
			order(r, th, v)
		}},
		{"14 thief after the overlap", func(r *rig) {
			R := r.start()
			v := r.ok(R)
			r.use(v)
			r.advance(oauth.RefreshRepeatOverlap)
			r.noticed(R, "refresh", v)
		}},
		{"15 thief within the overlap, victim refreshes first", func(r *rig) {
			R := r.start()
			v := r.ok(R)
			r.use(v)
			r.advance(5 * s)
			th := r.ok(R)
			r.alive(v)
			order(r, v, th)
		}},
		{"15 thief within the overlap, thief refreshes first", func(r *rig) {
			R := r.start()
			v := r.ok(R)
			r.use(v)
			r.advance(5 * s)
			th := r.ok(R)
			order(r, th, v)
		}},
		{"16 thief first and active, victim later", func(r *rig) {
			R := r.start()
			th := r.ok(R)
			r.use(th)
			r.advance(oauth.RefreshRepeatOverlap)
			r.noticed(R, "refresh", th)
		}},
		{"17 thief first and idle, thief refreshes first", func(r *rig) {
			R := r.start()
			th := r.ok(R)
			r.advance(m)
			v := r.ok(R)
			r.use(v)
			order(r, th, v)
		}},
		{"17 thief first and idle, victim refreshes first", func(r *rig) {
			R := r.start()
			th := r.ok(R)
			r.advance(m)
			v := r.ok(R)
			r.use(v)
			order(r, v, th)
		}},
		{"18 thief never refreshes", func(r *rig) {
			v, th := forked(r)
			v = r.ok(v)
			r.use(v)
			v = r.ok(v)
			r.use(th)
			r.alive(v)
			r.advance(oauth.DefaultAccessTTL)
			if _, err := r.srv.Authenticate(r.t.Context(), th.AccessToken); !errors.Is(err, oauth.ErrInvalidToken) {
				r.t.Fatalf("thief's access token past its life: %v", err)
			}
			r.noticed(th, "repeated_refresh", v)
		}},
		{"19 victim never comes back", func(r *rig) {
			R := r.start()
			r.ok(R)
			th := r.ok(R)
			for range 7 {
				r.advance(25 * 24 * time.Hour)
				th = r.ok(th)
				r.use(th)
			}
			r.alive(th)
			r.advance(oauth.DefaultGrantTTL - 7*25*24*time.Hour)
			r.refused(th, oauth.CodeInvalidGrant)
			r.alive(th)
		}},
	}
	for _, mode := range repeatModes {
		for _, seq := range sequences {
			t.Run(mode+"/"+seq.name, func(t *testing.T) {
				t.Parallel()
				seq.run(newRig(t, mode))
			})
		}
	}
}

// The limit spares the grant only when nothing else stands against the
// repeat.
func TestRefreshRepeatReuseAtLimit(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		before []oauth.Option
		then   func(r *rig, v pair) pair
	}{
		{"a replacement was exchanged", nil, func(r *rig, v pair) pair { return r.ok(v) }},
		{"a replacement was used", nil, func(r *rig, v pair) pair {
			r.use(v)
			r.advance(oauth.RefreshRepeatOverlap)
			return v
		}},
		{"the overlap is over", nil, func(r *rig, v pair) pair {
			r.advance(oauth.RefreshRepeatOverlap)
			return v
		}},
		{"the stored window is over", []oauth.Option{oauth.WithRefreshRepeat(5 * time.Second)}, func(r *rig, v pair) pair {
			r.srv = r.server(oauth.WithRefreshRepeat(repeatWindow))
			r.advance(5 * time.Second)
			return v
		}},
	}
	for _, mode := range repeatModes {
		for _, tc := range tests {
			t.Run(mode+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				r := newRig(t, mode, tc.before...)
				R := r.start()
				v := r.ok(R)
				for range oauth.RefreshRepeatLimit {
					r.ok(R)
				}
				r.refused(R, oauth.CodeInvalidGrant)
				r.alive(v)
				live := tc.then(r, v)
				r.noticed(R, "refresh", live)
			})
		}
	}
}

// The thief rotates R first and spends the limit, so that the honest client's
// only request with R is refused. Past the overlap that request must be
// noticed; within it the grant is spared.
func TestRefreshRepeatLimitDoesNotHideTheft(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		after   time.Duration
		noticed bool
	}{
		{"within the overlap", oauth.RefreshRepeatOverlap - time.Millisecond, false},
		{"at the end of the overlap", oauth.RefreshRepeatOverlap, true},
		{"half an hour later", 30 * time.Minute, true},
	}
	for _, mode := range repeatModes {
		for _, tc := range tests {
			t.Run(mode+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				r := newRig(t, mode)
				R := r.start()
				thief := r.ok(R)
				for range oauth.RefreshRepeatLimit {
					r.ok(R)
				}
				r.advance(tc.after)
				if tc.noticed {
					r.noticed(R, "refresh", thief)
					return
				}
				r.refused(R, oauth.CodeInvalidGrant)
				r.alive(thief)
				r.alive(r.ok(thief))
			})
		}
	}
}

func TestRefreshRepeatWindowEdges(t *testing.T) {
	t.Parallel()
	// The documented length, not the constant: a change to it must show.
	const overlap = 10 * time.Second
	tests := []struct {
		name   string
		window time.Duration
		used   bool
		after  time.Duration
		ok     bool
	}{
		{"just before the end", repeatWindow, false, repeatWindow - time.Nanosecond, true},
		{"at the end", repeatWindow, false, repeatWindow, false},
		{"used, just before the overlap ends", repeatWindow, true, overlap - time.Nanosecond, true},
		{"used, at the end of the overlap", repeatWindow, true, overlap, false},
		{"window shorter than the overlap", 5 * time.Second, true, 4 * time.Second, true},
		{"end of a window shorter than the overlap", 5 * time.Second, true, 5 * time.Second, false},
		{"the longest window", oauth.MaxRefreshRepeatWindow, false, oauth.MaxRefreshRepeatWindow - time.Second, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, modePlain, oauth.WithRefreshRepeat(tc.window))
			R := r.start()
			v := r.ok(R)
			if tc.used {
				r.use(v)
			}
			r.advance(tc.after)
			if tc.ok {
				r.ok(R)
				r.alive(v)
				return
			}
			r.noticed(R, "refresh", v)
		})
	}
}

// The window a server applies is the shortest of the one stored at the
// rotation, its own and its refresh TTL.
func TestRefreshRepeatChangedSettings(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name          string
		before, after []oauth.Option
	}{
		{"shorter window", nil, []oauth.Option{oauth.WithRefreshRepeat(time.Minute)}},
		{"longer window", []oauth.Option{oauth.WithRefreshRepeat(time.Minute)}, nil},
		{"shorter refresh TTL", nil, []oauth.Option{oauth.WithTTLs(oauth.TTLs{Refresh: time.Minute})}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, modePlain, tc.before...)
			R := r.start()
			v := r.ok(R)
			r.advance(2 * time.Minute)
			r.srv = r.server(append([]oauth.Option{oauth.WithRefreshRepeat(repeatWindow)}, tc.after...)...)
			r.noticed(R, "refresh", v)
		})
	}
}

func TestRefreshRepeatOff(t *testing.T) {
	t.Parallel()
	for _, mode := range repeatModes {
		t.Run(mode+"/no new calls", func(t *testing.T) {
			t.Parallel()
			r := newRig(t, mode, oauth.WithRefreshRepeat(0))
			R := r.start()
			v := r.ok(R)
			r.use(v)
			next := r.ok(v)
			r.use(next)
			r.advance(time.Minute)
			r.noticed(R, "refresh", next)
			if age := r.all(oauth.EventReuseDetected)[0].Age; age != time.Minute {
				t.Fatalf("Age = %s", age)
			}
			if n := r.db.repeatCalls(); n != 0 {
				t.Fatalf("%d repeat calls with the option off: %v", n, r.db.calls)
			}
			if rec := r.record(next.RefreshToken); rec.ParentID != "" || !rec.RepeatUntil.IsZero() {
				t.Fatalf("record = %+v", rec)
			}
		})
		t.Run(mode+"/a token used before the switch", func(t *testing.T) {
			t.Parallel()
			r := newRig(t, mode, oauth.WithRefreshRepeat(0))
			R := r.start()
			v := r.ok(R)
			r.srv = r.server(oauth.WithRefreshRepeat(repeatWindow))
			r.noticed(R, "refresh", v)
		})
		t.Run(mode+"/switched off after a repeat", func(t *testing.T) {
			t.Parallel()
			r := newRig(t, mode)
			R := r.start()
			one, two := r.ok(R), r.ok(R)
			r.srv = r.server()
			next := r.ok(one)
			next = r.ok(next)
			r.noticed(two, "repeated_refresh", next)
		})
	}
	t.Run("no repeat once switched off", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, modePlain)
		R := r.start()
		v := r.ok(R)
		r.srv = r.server()
		r.noticed(R, "refresh", v)
	})
}

func TestNewRefreshRepeat(t *testing.T) {
	t.Parallel()
	memory := oauth.NewMemoryStore[grantPayload]()
	plain := struct{ oauth.Store[grantPayload] }{memory}
	tests := []struct {
		name   string
		store  oauth.Store[grantPayload]
		window time.Duration
		ok     bool
	}{
		{"off", memory, 0, true},
		{"negative", memory, -1, false},
		{"above the maximum", memory, oauth.MaxRefreshRepeatWindow + 1, false},
		{"the maximum", memory, oauth.MaxRefreshRepeatWindow, true},
		{"store without the interface", plain, time.Second, false},
		{"store without the interface, off", plain, 0, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := oauth.New(tc.store, oauth.WithIssuer(testIssuer), oauth.WithRefreshRepeat(tc.window))
			if (err == nil) != tc.ok || (err != nil && !errors.Is(err, oauth.ErrInvalidOption)) {
				t.Fatalf("New = %v, want ok=%v", err, tc.ok)
			}
		})
	}
}

// A repeat passes the same checks as a first use, and one they refuse counts
// nothing.
func TestRefreshRepeatBindings(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		code  oauth.ErrorCode
		extra []string
		setup func(r *rig, v pair)
	}{
		{name: "other client", code: oauth.CodeInvalidGrant, setup: func(r *rig, _ pair) { r.clientID = r.register(r.t) }},
		{name: "unknown secret", code: oauth.CodeInvalidClient, extra: []string{"client_secret", "wrong"}},
		{name: "other resource", code: oauth.CodeInvalidTarget, extra: []string{"resource", "https://other.example"}},
		{name: "wider scope", code: oauth.CodeInvalidScope, extra: []string{"scope", "read admin"}},
		{name: "revoked grant", code: oauth.CodeInvalidGrant, setup: func(r *rig, v pair) {
			g := r.grant(v)
			if err := r.srv.RevokeGrant(r.t.Context(), g.UserID, g.ID); err != nil {
				r.t.Fatal(err)
			}
		}},
		{name: "ended grant", code: oauth.CodeInvalidGrant, setup: func(r *rig, v pair) {
			g := r.grant(v)
			g.ExpiresAt = r.clock.Now()
			if err := r.store.PutGrant(r.t.Context(), g); err != nil {
				r.t.Fatal(err)
			}
		}},
	}
	for _, mode := range repeatModes {
		for _, tc := range tests {
			t.Run(mode+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				r := newRig(t, mode)
				R := r.start()
				v := r.ok(R)
				if tc.setup != nil {
					tc.setup(r, v)
				}
				r.refused(R, tc.code, tc.extra...)
				if n := r.record(R.RefreshToken).Repeats; n != 0 {
					t.Fatalf("Repeats = %d", n)
				}
				if n := len(r.all(oauth.EventReuseDetected)); n != 0 {
					t.Fatalf("%d reuse events", n)
				}
			})
		}
		t.Run(mode+"/expired token", func(t *testing.T) {
			t.Parallel()
			r := newRig(t, mode)
			R := r.start()
			r.advance(oauth.DefaultRefreshTTL - time.Minute)
			v := r.ok(R)
			r.advance(time.Minute)
			r.refused(R, oauth.CodeInvalidGrant)
			if n := r.record(R.RefreshToken).Repeats; n != 0 {
				t.Fatalf("Repeats = %d", n)
			}
			r.alive(v)
		})
		t.Run(mode+"/narrowed scope", func(t *testing.T) {
			t.Parallel()
			r := newRig(t, mode)
			R := r.start()
			r.ok(R)
			v := r.ok(R, "scope", "read")
			g, err := r.srv.Authenticate(t.Context(), v.AccessToken)
			if err != nil || v.Scope != "read" || !slices.Equal(g.Scopes, []string{"read"}) {
				t.Fatalf("scope %q, grant %+v, %v", v.Scope, g, err)
			}
			if all := r.ok(v); all.Scope != "read write" {
				t.Fatalf("scope of the next refresh = %q", all.Scope)
			}
		})
	}
}

func TestRefreshRepeatWrongSecret(t *testing.T) {
	t.Parallel()
	e := newEnv(t, oauth.WithConfidentialClients(), oauth.WithRefreshRepeat(repeatWindow))
	reg, oerr := e.srv.Register(t.Context(), testIP, oauth.Registration{
		RedirectURIs: []string{testRedirect}, TokenEndpointAuthMethod: "client_secret_basic",
	})
	if oerr != nil {
		t.Fatal(oerr)
	}
	auth := &oauth.ClientAuth{ID: reg.ClientID, Secret: reg.ClientSecret}
	q := e.approve(t, reg.ClientID, testRedirect)
	first, oerr := e.srv.Token(t.Context(), testIP, codeForm(reg.ClientID, q.Get("code"), testRedirect, testVerifier), auth)
	if oerr != nil {
		t.Fatal(oerr)
	}
	form := refreshForm(reg.ClientID, first.RefreshToken)
	if _, oerr := e.srv.Token(t.Context(), testIP, form, auth); oerr != nil {
		t.Fatal(oerr)
	}
	wrong := &oauth.ClientAuth{ID: reg.ClientID, Secret: "wrong"}
	if _, oerr := e.srv.Token(t.Context(), testIP, form, wrong); oerr == nil || oerr.Code != oauth.CodeInvalidClient {
		t.Fatalf("wrong secret: %v", oerr)
	}
	digest, err := token.NewSHA256("oauth").Digest(first.RefreshToken)
	if err != nil {
		t.Fatal(err)
	}
	if rec, err := e.store.TokenByDigest(t.Context(), digest); err != nil || rec.Repeats != 0 {
		t.Fatalf("Repeats = %d, %v", rec.Repeats, err)
	}
	if _, oerr := e.srv.Token(t.Context(), testIP, form, auth); oerr != nil {
		t.Fatal(oerr)
	}
}

func TestRefreshRepeatLifetimes(t *testing.T) {
	t.Parallel()
	for _, mode := range repeatModes {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, mode)
			R := r.start()
			first := r.ok(R)
			r.advance(30 * time.Minute)
			again := r.ok(R)
			one, two := r.record(first.RefreshToken), r.record(again.RefreshToken)
			if !one.ExpiresAt.Equal(two.ExpiresAt) || !two.ExpiresAt.Equal(r.record(R.RefreshToken).UsedAt.Add(oauth.DefaultRefreshTTL)) {
				t.Fatalf("refresh tokens end %v and %v", one.ExpiresAt, two.ExpiresAt)
			}
			if got := r.record(again.AccessToken).ExpiresAt; !got.Equal(r.clock.Now().Add(oauth.DefaultAccessTTL)) {
				t.Fatalf("access token ends %v", got)
			}
		})
		t.Run(mode+"/capped by the grant", func(t *testing.T) {
			t.Parallel()
			r := newRig(t, mode, oauth.WithTTLs(oauth.TTLs{Grant: 40 * time.Minute}))
			R := r.start()
			r.ok(R)
			r.advance(30 * time.Minute)
			again := r.ok(R)
			end := r.grant(again).ExpiresAt
			if a, rt := r.record(again.AccessToken).ExpiresAt, r.record(again.RefreshToken).ExpiresAt; !a.Equal(end) || !rt.Equal(end) {
				t.Fatalf("tokens end %v and %v, grant %v", a, rt, end)
			}
		})
	}
}

// parallel sends n refresh requests with R at once and returns the pairs.
func parallel(r *rig, token pair, n int) []pair {
	var mu sync.Mutex
	var pairs []pair
	var wg sync.WaitGroup
	for range n {
		wg.Go(func() {
			p, oerr := r.refresh(token)
			switch {
			case oerr == nil:
				mu.Lock()
				pairs = append(pairs, p)
				mu.Unlock()
			case oerr.Code != oauth.CodeInvalidGrant:
				r.t.Errorf("refresh: %v", oerr)
			}
		})
	}
	wg.Wait()
	return pairs
}

func TestRefreshRepeatParallel(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{modePlain, modeTransactor} {
		for _, n := range []int{16, 40} {
			t.Run(mode+"/"+map[int]string{16: "all accepted", 40: "past the limit"}[n], func(t *testing.T) {
				t.Parallel()
				r := newRig(t, mode)
				R := r.start()
				pairs := parallel(r, R, n)
				want := min(n, oauth.RefreshRepeatLimit+1)
				if len(pairs) != want {
					t.Fatalf("%d pairs, want %d", len(pairs), want)
				}
				if got := len(r.all(oauth.EventRefreshRepeated)); got != want-1 {
					t.Fatalf("%d refresh_repeated, want %d", got, want-1)
				}
				if got := len(r.all(oauth.EventTokenRefreshed)); got != 1 {
					t.Fatalf("%d token_refreshed, want 1", got)
				}
				r.alive(pairs[0])
				next := r.ok(pairs[len(pairs)-1])
				r.noticed(pairs[0], "repeated_refresh", next)
			})
		}
	}
}

func TestRefreshRepeatAuditFails(t *testing.T) {
	t.Parallel()
	t.Run("on a repeat", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, modeTransactor)
		R := r.start()
		v := r.ok(R)
		tokens := len(r.all(oauth.EventRefreshRepeated))
		r.db.set(func() { r.db.fail = "audit" })
		r.refused(R, oauth.CodeServerError)
		r.db.set(func() { r.db.fail = "" })
		if n := r.record(R.RefreshToken).Repeats; n != 0 || tokens != 0 || len(r.all(oauth.EventRefreshRepeated)) != 0 {
			t.Fatalf("Repeats = %d after a rolled back repeat", n)
		}
		r.ok(R)
		r.alive(v)
		r.repeated(0)
	})
	t.Run("on a second refresh token", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, modeTransactor)
		R := r.start()
		one, two := r.ok(R), r.ok(R)
		r.ok(one)
		r.db.set(func() { r.db.fail = "audit reuse" })
		r.refused(two, oauth.CodeServerError)
		if g := r.grant(two); g.RevokedAt.IsZero() {
			t.Fatal("the revocation was rolled back")
		}
	})
}

// A client that hangs up does not undo the revocation of a second refresh
// token.
func TestRefreshRepeatCanceled(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{modePlain, modeTransactor} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, mode)
			R := r.start()
			one, two := r.ok(R), r.ok(R)
			r.ok(one)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			r.db.after = func(method string) {
				if method == "AdoptReplacement" {
					cancel()
				}
			}
			if _, oerr := r.exchange(ctx, r.srv, two); oerr == nil {
				t.Fatal("accepted")
			}
			if g := r.grant(two); g.RevokedAt.IsZero() {
				t.Fatal("the grant lives")
			}
		})
	}
}

func TestRefreshRepeatStoreFails(t *testing.T) {
	t.Parallel()
	boom := errors.New("boom")
	for _, mode := range repeatModes {
		for _, method := range []string{"RotateRefresh", "ClaimRepeat", "AdoptReplacement"} {
			t.Run(mode+"/"+method, func(t *testing.T) {
				t.Parallel()
				r := newRig(t, mode)
				R := r.start()
				v := r.ok(R)
				present := R
				switch method {
				case "RotateRefresh":
					present = v
				case "AdoptReplacement":
					present = v
				}
				r.db.failWith(method, boom)
				r.refused(present, oauth.CodeServerError)
				r.alive(v)
				r.db.failWith(method, nil)
				r.ok(present)
				r.alive(v)
			})
		}
	}
}

// A claim the store refuses below the limit, for whatever reason, is a reuse.
func TestRefreshRepeatClaimRefused(t *testing.T) {
	t.Parallel()
	for _, mode := range repeatModes {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, mode)
			R := r.start()
			v := r.ok(R)
			r.db.refuseClaims = true
			r.noticed(R, "refresh", v)
		})
	}
}

// A request that loses the rotation to another one is a repeat.
func TestRefreshRepeatLostRace(t *testing.T) {
	t.Parallel()
	for _, mode := range repeatModes {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, mode)
			R := r.start()
			r.db.raced = true
			r.alive(r.ok(R))
			r.repeated(0)
		})
	}
}

// The token is read again when the store did not do what the first read
// suggests. A token that is gone by then is a reuse; a failed read is a
// server_error.
func TestRefreshRepeatReadAgain(t *testing.T) {
	t.Parallel()
	boom := errors.New("boom")
	for _, mode := range repeatModes {
		for _, step := range []string{"RotateRefresh", "ClaimRepeat"} {
			for _, tc := range []struct {
				name string
				err  error
				code oauth.ErrorCode
			}{{"gone", oauth.ErrNotFound, oauth.CodeInvalidGrant}, {"failed", boom, oauth.CodeServerError}} {
				t.Run(mode+"/after "+step+"/"+tc.name, func(t *testing.T) {
					t.Parallel()
					r := newRig(t, mode)
					R := r.start()
					var v pair
					if step == "ClaimRepeat" {
						v = r.ok(R)
						r.db.refuseClaims = true
					} else {
						r.db.raced = true
					}
					r.db.after = func(method string) {
						if method == step {
							r.db.failReads(tc.err)
						}
					}
					r.refused(R, tc.code)
					r.db.failReads(nil)
					want := 0
					if tc.code == oauth.CodeInvalidGrant {
						want = 1
					}
					if n := len(r.all(oauth.EventReuseDetected)); n != want {
						t.Fatalf("%d reuse events, want %d", n, want)
					}
					if v != nil && r.grant(v).RevokedAt.IsZero() != (want == 0) {
						t.Fatalf("grant = %+v", r.grant(v))
					}
				})
			}
		}
	}
}

// A parent that was purged had no repeats, so its replacement is exchanged.
func TestRefreshRepeatParentGone(t *testing.T) {
	t.Parallel()
	r := newRig(t, modePlain)
	v := r.ok(r.start())
	r.db.failWith("AdoptReplacement", oauth.ErrNotFound)
	r.alive(r.ok(v))
}

func TestRefreshRepeatPurge(t *testing.T) {
	t.Parallel()
	const day = 24 * time.Hour
	for _, mode := range repeatModes {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, mode)
			R := r.start()
			r.advance(5 * day)
			one, two := r.ok(R), r.ok(R)
			// R expired more than a day ago; the pairs have not.
			r.advance(oauth.DefaultRefreshTTL - 5*day + day + time.Hour)
			if err := r.srv.Purge(t.Context()); err != nil {
				t.Fatal(err)
			}
			if r.record(R.RefreshToken).Repeats != 1 {
				t.Fatal("R was purged")
			}
			grantID := r.record(R.RefreshToken).GrantID
			r.ok(one)
			r.refused(two, oauth.CodeInvalidGrant)
			if events := r.all(oauth.EventReuseDetected); len(events) != 1 || events[0].Reason != "repeated_refresh" {
				t.Fatalf("reuse events = %+v", events)
			}
			if g, err := r.store.Grant(t.Context(), grantID); err != nil || g.RevokedAt.IsZero() {
				t.Fatalf("grant = %+v, %v", g, err)
			}
		})
		t.Run(mode+"/without repeats", func(t *testing.T) {
			t.Parallel()
			r := newRig(t, mode)
			R := r.start()
			r.advance(5 * day)
			v := r.ok(R)
			r.advance(oauth.DefaultRefreshTTL - 5*day + day + time.Hour)
			if err := r.srv.Purge(t.Context()); err != nil {
				t.Fatal(err)
			}
			digest, err := token.NewSHA256("oauth").Digest(R.RefreshToken)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := r.store.TokenByDigest(t.Context(), digest); !errors.Is(err, oauth.ErrNotFound) {
				t.Fatalf("R was kept: %v", err)
			}
			r.alive(r.ok(v))
		})
	}
}

// A second pair stays told apart after R expired and was purged, also when one
// pair of the rotation was exchanged before the purge.
func TestRefreshRepeatPurgeAfterExchange(t *testing.T) {
	t.Parallel()
	const day = 24 * time.Hour
	for _, mode := range repeatModes {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, mode)
			R := r.start()
			r.advance(5 * day)
			one, two := r.ok(R), r.ok(R)
			r.ok(one)
			r.advance(oauth.DefaultRefreshTTL - 5*day + day + time.Hour)
			if err := r.srv.Purge(t.Context()); err != nil {
				t.Fatal(err)
			}
			grantID := r.record(R.RefreshToken).GrantID
			r.refused(two, oauth.CodeInvalidGrant)
			if events := r.all(oauth.EventReuseDetected); len(events) != 1 || events[0].Reason != "repeated_refresh" {
				t.Fatalf("reuse events = %+v", events)
			}
			if g, err := r.store.Grant(t.Context(), grantID); err != nil || g.RevokedAt.IsZero() {
				t.Fatalf("grant = %+v, %v", g, err)
			}
		})
	}
}

// authHangUpStore cancels the request after Authenticate has read the grant.
type authHangUpStore struct {
	*repeatDB

	cancel context.CancelFunc
}

func (s authHangUpStore) Grant(ctx context.Context, id string) (oauth.Grant[grantPayload], error) {
	g, err := s.repeatDB.Grant(ctx, id)
	s.cancel()
	return g, err
}

func TestAuthenticateFirstUseSurvivesHangUp(t *testing.T) {
	t.Parallel()
	r := newRig(t, modePlain)
	R := r.start()
	v := r.ok(R)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	srv, err := oauth.New[grantPayload](authHangUpStore{r.db, cancel}, oauth.WithIssuer(testIssuer),
		oauth.WithResource(testResource), oauth.WithClock(r.clock.Now), oauth.WithRefreshRepeat(repeatWindow))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := srv.Authenticate(ctx, v.AccessToken); err != nil {
		t.Fatal(err)
	}
	if ctx.Err() == nil {
		t.Fatal("the request was not canceled")
	}
	if r.record(v.AccessToken).UsedAt.IsZero() {
		t.Fatal("the first use was lost")
	}
	r.advance(oauth.RefreshRepeatOverlap)
	r.noticed(R, "refresh", v)
}

type hookLog struct {
	mu   sync.Mutex
	ops  []string
	errs []error
}

func (h *hookLog) hook(_ context.Context, op string, err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.ops, h.errs = append(h.ops, op), append(h.errs, err)
}

func (h *hookLog) seen() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.ops)
}

func TestRefreshRepeatFirstUse(t *testing.T) {
	t.Parallel()
	t.Run("one write per rotated token", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, modePlain)
		first := r.start()
		r.use(first)
		if n := r.db.count("MarkReplacementUsed"); n != 0 {
			t.Fatalf("%d writes for the token of a code exchange", n)
		}
		v := r.ok(first)
		var wg sync.WaitGroup
		for range 8 {
			wg.Go(func() { r.use(v) })
		}
		wg.Wait()
		r.advance(time.Minute)
		r.use(v)
		if n := r.db.count("MarkReplacementUsed"); n != 1 {
			t.Fatalf("%d writes, want 1", n)
		}
		used := r.record(v.AccessToken).UsedAt
		if used.IsZero() || !r.record(first.RefreshToken).ReplacementUsedAt.Equal(used) {
			t.Fatalf("first use %v was not recorded on both", used)
		}
		// A repeat's access token is written for too.
		again := r.start()
		r.ok(again)
		r.use(r.ok(again))
		if n := r.db.count("MarkReplacementUsed"); n != 2 {
			t.Fatalf("%d writes, want 2", n)
		}
	})
	t.Run("off", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, modePlain)
		v := r.ok(r.start())
		r.srv = r.server()
		r.use(v)
		if n := r.db.count("MarkReplacementUsed"); n != 0 {
			t.Fatalf("%d writes with the option off", n)
		}
	})
	t.Run("a refused token is not written for", func(t *testing.T) {
		t.Parallel()
		r := newRig(t, modePlain)
		v := r.ok(r.start())
		r.advance(oauth.DefaultAccessTTL)
		if _, err := r.srv.Authenticate(t.Context(), v.AccessToken); !errors.Is(err, oauth.ErrInvalidToken) {
			t.Fatal(err)
		}
		if n := r.db.count("MarkReplacementUsed"); n != 0 {
			t.Fatalf("%d writes", n)
		}
	})
	t.Run("a failed write", func(t *testing.T) {
		t.Parallel()
		hook := &hookLog{}
		r := newRig(t, modePlain, oauth.WithErrorHook(hook.hook))
		R := r.start()
		v := r.ok(R)
		boom := errors.New("boom")
		r.db.failWith("MarkReplacementUsed", boom)
		r.use(v)
		r.use(v)
		if got := hook.seen(); !slices.Equal(got, []string{"mark_replacement_used"}) || !errors.Is(hook.errs[0], boom) {
			t.Fatalf("hook got %v %v", got, hook.errs)
		}
		r.db.failWith("MarkReplacementUsed", nil)
		r.advance(time.Second)
		r.use(v)
		if r.record(v.AccessToken).UsedAt.IsZero() {
			t.Fatal("not tried again")
		}
		r.advance(oauth.RefreshRepeatOverlap)
		r.noticed(R, "refresh", v)
	})
}

// failingStore fails the calls behind each endpoint.
type failingStore struct {
	*oauth.MemoryStore[grantPayload]

	err error
}

func (f failingStore) PutClient(context.Context, oauth.Client) error { return f.err }

func (f failingStore) TokenByDigest(context.Context, []byte) (oauth.TokenRecord, error) {
	return oauth.TokenRecord{}, f.err
}

func TestErrorHook(t *testing.T) {
	t.Parallel()
	boom := errors.New("boom")
	hook := &hookLog{}
	srv, err := oauth.New(failingStore{oauth.NewMemoryStore[grantPayload](), boom},
		oauth.WithIssuer(testIssuer), oauth.WithDCR(0), oauth.WithErrorHook(hook.hook))
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()
	const form = "application/x-www-form-urlencoded"
	raw, err := token.NewFormat(oauth.DefaultTokenPrefix, "rt")
	if err != nil {
		t.Fatal(err)
	}
	secret, err := raw.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	client := "oauth_cl_" + strings.Repeat("A", 43)
	requests := []struct {
		name, path, contentType, body string
		status                        int
	}{
		{"token", "/oauth/token", form, refreshForm(client, secret).Encode(), http.StatusInternalServerError},
		{"token, refused", "/oauth/token", form, "grant_type=password&client_id=" + client, http.StatusBadRequest},
		{"revoke", "/oauth/revoke", form, "client_id=" + client + "&token=" + secret, http.StatusInternalServerError},
		{"revoke, refused", "/oauth/revoke", form, "client_id=" + client, http.StatusBadRequest},
		{"register", "/oauth/register", "application/json", `{"redirect_uris":["` + testRedirect + `"]}`, http.StatusInternalServerError},
		{"register, refused", "/oauth/register", "application/json", "{", http.StatusBadRequest},
	}
	for _, q := range requests {
		if w := do(h, "POST", q.path, q.contentType, q.body); w.Code != q.status {
			t.Fatalf("%s: status %d: %s", q.name, w.Code, w.Body)
		}
	}
	if got := hook.seen(); !slices.Equal(got, []string{"token", "revoke", "register"}) {
		t.Fatalf("hook got %v", got)
	}
	for _, e := range hook.errs {
		if !errors.Is(e, boom) || strings.Contains(e.Error(), secret) {
			t.Fatalf("error %q", e)
		}
	}
	// Callers of the methods have the cause and the hook is not called.
	if _, oerr := srv.Token(t.Context(), testIP, refreshForm(client, secret), nil); oerr == nil || !errors.Is(oerr, boom) {
		t.Fatalf("Token = %v", oerr)
	}
	if n := len(hook.seen()); n != 3 {
		t.Fatalf("hook called %d times", n)
	}
}
