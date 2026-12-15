package token_test

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/token"
)

var errTest = errors.New("test failure")

// clock is a settable fake clock.
type clock struct {
	mu  sync.Mutex
	now time.Time
}

func newClock() *clock { return &clock{now: time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)} }

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// auditLog records audit events.
type auditLog struct {
	mu     sync.Mutex
	events []token.Event
}

func (a *auditLog) hook(_ context.Context, e token.Event) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.events = append(a.events, e)
}

func (a *auditLog) last(t *testing.T) token.Event {
	t.Helper()
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.events) == 0 {
		t.Fatal("no audit events")
	}
	return a.events[len(a.events)-1]
}

type env struct {
	m     *token.Manager[testScope]
	store *token.MemoryStore[testScope]
	clock *clock
	audit *auditLog
}

var testFormat = token.MustFormat("acme", "at")

func newEnv(t *testing.T, opts ...token.Option) env {
	t.Helper()
	e := env{store: token.NewMemoryStore[testScope](), clock: newClock(), audit: &auditLog{}}
	opts = append([]token.Option{token.WithClock(e.clock.Now), token.WithAudit(e.audit.hook)}, opts...)
	m, err := token.NewManager(testFormat, token.Store[testScope](e.store), opts...)
	if err != nil {
		t.Fatal(err)
	}
	e.m = m
	return e
}

func (e env) issue(t *testing.T, in token.IssueInput[testScope]) (string, token.Record[testScope]) {
	t.Helper()
	raw, rec, err := e.m.Issue(t.Context(), in)
	if err != nil {
		t.Fatalf("Issue(%+v): %v", in, err)
	}
	return raw, rec
}

func prefixes(ss ...string) []netip.Prefix {
	var out []netip.Prefix
	for _, s := range ss {
		out = append(out, netip.MustParsePrefix(s))
	}
	return out
}

func TestIssueAuthenticate(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	in := token.IssueInput[testScope]{Name: "ci", OwnerID: "alice", Scope: testScope{Role: "deploy"}, TTL: time.Hour}
	raw, rec := e.issue(t, in)
	if err := testFormat.Check(raw); err != nil {
		t.Fatalf("issued token is malformed: %v", err)
	}
	if rec.ID == "" || rec.Hint != token.Hint(raw) || rec.Name != "ci" || rec.OwnerID != "alice" || rec.Scope.Role != "deploy" {
		t.Errorf("record = %+v", rec)
	}
	if !rec.CreatedAt.Equal(e.clock.Now()) || !rec.ExpiresAt.Equal(e.clock.Now().Add(time.Hour)) {
		t.Errorf("times = %s, %s", rec.CreatedAt, rec.ExpiresAt)
	}
	if ev := e.audit.last(t); ev.Type != token.EventIssued || ev.TokenID != rec.ID || ev.OwnerID != "alice" {
		t.Errorf("audit = %+v", ev)
	}
	ip := netip.MustParseAddr("192.0.2.1")
	got, err := e.m.Authenticate(t.Context(), raw, ip)
	if err != nil {
		t.Fatalf("Authenticate: %v", err)
	}
	if got.ID != rec.ID || !got.LastUsedAt.Equal(e.clock.Now()) || got.LastUsedIP != ip {
		t.Errorf("authenticated record = %+v", got)
	}
	if ev := e.audit.last(t); ev.Type != token.EventAuthenticated || ev.TokenID != rec.ID || ev.IP != ip {
		t.Errorf("audit = %+v", ev)
	}
	stored, err := e.m.Get(t.Context(), rec.ID)
	if err != nil || !stored.LastUsedAt.Equal(e.clock.Now()) {
		t.Errorf("stored last use = %v, %v", stored.LastUsedAt, err)
	}
	if e.m.Format() != testFormat {
		t.Error("Format() differs")
	}
}

func TestIssueTTL(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		opts    []token.Option
		ttl     time.Duration
		never   bool
		want    time.Duration // 0 with !wantErr: never expires
		wantErr bool
	}{
		{"default", nil, 0, false, token.DefaultTTL, false},
		{"explicit", nil, 2 * time.Hour, false, 2 * time.Hour, false},
		{"min", nil, token.DefaultMinTTL, false, token.DefaultMinTTL, false},
		{"max", nil, token.DefaultMaxTTL, false, token.DefaultMaxTTL, false},
		{"below min", nil, token.DefaultMinTTL - 1, false, 0, true},
		{"above max", nil, token.DefaultMaxTTL + 1, false, 0, true},
		{"negative", nil, -time.Hour, false, 0, true},
		{"never not allowed", nil, 0, true, 0, true},
		{"never allowed", []token.Option{token.WithNeverExpires(true)}, 0, true, 0, false},
		{"never with ttl", []token.Option{token.WithNeverExpires(true)}, time.Hour, true, 0, true},
		{"custom bounds", []token.Option{token.WithTTLBounds(time.Second, time.Hour), token.WithDefaultTTL(time.Minute)}, 0, false, time.Minute, false},
		{"custom bounds above", []token.Option{token.WithTTLBounds(time.Second, time.Hour), token.WithDefaultTTL(time.Minute)}, 2 * time.Hour, false, 0, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, c.opts...)
			_, rec, err := e.m.Issue(t.Context(), token.IssueInput[testScope]{TTL: c.ttl, NeverExpires: c.never})
			if c.wantErr {
				if !errors.Is(err, token.ErrInvalidTTL) {
					t.Fatalf("Issue = %v, want ErrInvalidTTL", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			var want time.Time
			if c.want != 0 {
				want = e.clock.Now().Add(c.want)
			}
			if !rec.ExpiresAt.Equal(want) {
				t.Errorf("ExpiresAt = %v, want %v", rec.ExpiresAt, want)
			}
		})
	}
}

func TestIssueInputErrors(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		in   token.IssueInput[testScope]
		want error
	}{
		{"long name", token.IssueInput[testScope]{Name: strings.Repeat("x", token.MaxNameLen+1)}, token.ErrInvalidName},
		{"invalid UTF-8", token.IssueInput[testScope]{Name: "\xff"}, token.ErrInvalidName},
		{"broad CIDR", token.IssueInput[testScope]{CIDRs: prefixes("10.0.0.0/8")}, token.ErrInvalidCIDR},
		{"host bits", token.IssueInput[testScope]{CIDRs: prefixes("10.0.0.1/16")}, token.ErrInvalidCIDR},
		{"zero prefix", token.IssueInput[testScope]{CIDRs: []netip.Prefix{{}}}, token.ErrInvalidCIDR},
		{"unknown parent", token.IssueInput[testScope]{ParentID: "nope"}, token.ErrInvalidParent},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			if _, _, err := e.m.Issue(t.Context(), c.in); !errors.Is(err, c.want) {
				t.Errorf("Issue = %v, want %v", err, c.want)
			}
			if recs, _ := e.store.List(t.Context(), token.Filter{IncludeRevoked: true}); len(recs) != 0 {
				t.Errorf("a refused Issue stored %d records", len(recs))
			}
		})
	}
}

func TestIssueCIDRsNormalized(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	in := prefixes("2001:db8::/48", "::ffff:192.0.2.0/120", "192.0.2.0/24")
	_, rec := e.issue(t, token.IssueInput[testScope]{CIDRs: in})
	if want := prefixes("192.0.2.0/24", "2001:db8::/48"); !slices.Equal(rec.CIDRs, want) {
		t.Errorf("CIDRs = %v, want %v", rec.CIDRs, want)
	}
	in[0] = netip.MustParsePrefix("2001:db9::/48")
	if got, _ := e.m.Get(t.Context(), rec.ID); got.CIDRs[1] != netip.MustParsePrefix("2001:db8::/48") {
		t.Error("the caller's slice is shared with the record")
	}
}

func TestIssueChild(t *testing.T) {
	t.Parallel()
	e := newEnv(t, token.WithNeverExpires(true))
	ctx := t.Context()
	_, parent := e.issue(t, token.IssueInput[testScope]{OwnerID: "alice", TTL: 24 * time.Hour, CIDRs: prefixes("192.0.2.0/24", "2001:db8::/48")})
	_, forever := e.issue(t, token.IssueInput[testScope]{OwnerID: "alice", NeverExpires: true})
	_, revoked := e.issue(t, token.IssueInput[testScope]{OwnerID: "alice"})
	if err := e.m.Revoke(ctx, revoked.ID); err != nil {
		t.Fatal(err)
	}
	_, short := e.issue(t, token.IssueInput[testScope]{OwnerID: "alice", TTL: time.Hour})

	cases := []struct {
		name      string
		in        token.IssueInput[testScope]
		advance   time.Duration
		wantErr   bool
		wantOwner string
		wantCIDRs []netip.Prefix
	}{
		{"inherits owner and CIDRs", token.IssueInput[testScope]{ParentID: parent.ID, TTL: time.Hour}, 0, false, "alice", parent.CIDRs},
		{"narrower CIDR", token.IssueInput[testScope]{ParentID: parent.ID, TTL: time.Hour, CIDRs: prefixes("192.0.2.128/25")}, 0, false, "alice", prefixes("192.0.2.128/25")},
		{"same lifetime", token.IssueInput[testScope]{ParentID: parent.ID, TTL: 24 * time.Hour}, 0, false, "alice", parent.CIDRs},
		{"never-expiring parent", token.IssueInput[testScope]{ParentID: forever.ID, NeverExpires: true}, 0, false, "alice", nil},
		{"same owner given", token.IssueInput[testScope]{ParentID: forever.ID, OwnerID: "alice"}, 0, false, "alice", nil},
		{"other owner", token.IssueInput[testScope]{ParentID: forever.ID, OwnerID: "bob"}, 0, true, "", nil},
		{"outlives parent", token.IssueInput[testScope]{ParentID: parent.ID, TTL: 25 * time.Hour}, 0, true, "", nil},
		{"never under expiring", token.IssueInput[testScope]{ParentID: parent.ID, NeverExpires: true}, 0, true, "", nil},
		{"broader CIDR", token.IssueInput[testScope]{ParentID: parent.ID, TTL: time.Hour, CIDRs: prefixes("192.0.0.0/16")}, 0, true, "", nil},
		{"CIDR outside", token.IssueInput[testScope]{ParentID: parent.ID, TTL: time.Hour, CIDRs: prefixes("198.51.100.0/24")}, 0, true, "", nil},
		{"revoked parent", token.IssueInput[testScope]{ParentID: revoked.ID, TTL: time.Minute}, 0, true, "", nil},
		{"expired parent", token.IssueInput[testScope]{ParentID: short.ID, TTL: time.Minute}, time.Hour, true, "", nil},
	}
	for _, c := range cases {
		e.clock.Advance(c.advance)
		_, rec, err := e.m.Issue(ctx, c.in)
		e.clock.Advance(-c.advance)
		if c.wantErr {
			if !errors.Is(err, token.ErrInvalidParent) {
				t.Errorf("%s: Issue = %v, want ErrInvalidParent", c.name, err)
			}
			continue
		}
		if err != nil {
			t.Errorf("%s: Issue: %v", c.name, err)
			continue
		}
		if rec.ParentID != c.in.ParentID || rec.OwnerID != c.wantOwner || !slices.Equal(rec.CIDRs, c.wantCIDRs) {
			t.Errorf("%s: record = %+v", c.name, rec)
		}
	}
}

// racingStore revokes a token right after the manager first reads it.
type racingStore struct {
	token.Store[testScope]
	victim string
	once   sync.Once
}

func (r *racingStore) Get(ctx context.Context, id string) (token.Record[testScope], error) {
	rec, err := r.Store.Get(ctx, id)
	if id == r.victim {
		r.once.Do(func() { _ = r.Revoke(ctx, id, rec.CreatedAt.Add(time.Second)) })
	}
	return rec, err
}

func TestIssueChildRacesParentRevoke(t *testing.T) {
	t.Parallel()
	mem := token.NewMemoryStore[testScope]()
	clk := newClock()
	seed, err := token.NewManager(testFormat, token.Store[testScope](mem), token.WithClock(clk.Now))
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	_, parent, err := seed.Issue(ctx, token.IssueInput[testScope]{OwnerID: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	// The parent is revoked after the manager's first read of it, so the
	// pre-insert check passes and only the post-insert check can catch it.
	m, err := token.NewManager(testFormat, token.Store[testScope](&racingStore{Store: mem, victim: parent.ID}), token.WithClock(clk.Now))
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = m.Issue(ctx, token.IssueInput[testScope]{ParentID: parent.ID, TTL: time.Hour})
	if !errors.Is(err, token.ErrInvalidParent) {
		t.Fatalf("Issue = %v, want ErrInvalidParent", err)
	}
	kids, err := mem.List(ctx, token.Filter{ParentID: parent.ID, IncludeRevoked: true})
	if err != nil || len(kids) != 1 || !kids[0].Revoked() {
		t.Errorf("children after the race = %+v, %v; want one revoked", kids, err)
	}
}

func TestAuthenticateRefusesRevokedAncestor(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	// Store a revoked root and an unrevoked child directly, the state a
	// racing Issue and Revoke could leave behind.
	at := e.clock.Now()
	root := token.Record[testScope]{ID: "root", OwnerID: "alice", CreatedAt: at, RevokedAt: at}
	if err := e.store.Insert(ctx, root, []byte("root-digest")); err != nil {
		t.Fatal(err)
	}
	raw, err := testFormat.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	digest, err := token.NewSHA256(testFormat.Prefix()).Digest(raw)
	if err != nil {
		t.Fatal(err)
	}
	child := token.Record[testScope]{ID: "child", OwnerID: "alice", ParentID: "root", CreatedAt: at}
	if err := e.store.Insert(ctx, child, digest); err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.Authenticate(ctx, raw, netip.Addr{}); !errors.Is(err, token.ErrInvalid) {
		t.Errorf("Authenticate = %v, want ErrInvalid", err)
	}
	if ev := e.audit.last(t); ev.Reason != token.ReasonRevoked {
		t.Errorf("reason = %q, want revoked", ev.Reason)
	}
	// Revoking the root again cleans the child up.
	if err := e.m.Revoke(ctx, "root"); err != nil {
		t.Fatal(err)
	}
	if got, err := e.m.Get(ctx, "child"); err != nil || !got.Revoked() {
		t.Errorf("child after re-revoking root = %+v, %v", got, err)
	}
}

func TestIssueChildDefaultTTLClamped(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	_, parent := e.issue(t, token.IssueInput[testScope]{OwnerID: "alice", TTL: 24 * time.Hour})
	_, child := e.issue(t, token.IssueInput[testScope]{ParentID: parent.ID})
	if !child.ExpiresAt.Equal(parent.ExpiresAt) {
		t.Errorf("child expires %s, want the parent's %s", child.ExpiresAt, parent.ExpiresAt)
	}
	// A parent with a long expiry leaves the default alone.
	_, long := e.issue(t, token.IssueInput[testScope]{OwnerID: "alice", TTL: 300 * 24 * time.Hour})
	_, c2 := e.issue(t, token.IssueInput[testScope]{ParentID: long.ID})
	if want := c2.CreatedAt.Add(token.DefaultTTL); !c2.ExpiresAt.Equal(want) {
		t.Errorf("child expires %s, want %s", c2.ExpiresAt, want)
	}
}

func TestIssueChildSubSecondParent(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.clock.Advance(500 * time.Millisecond)
	// A store that truncates the parent's expiry to whole seconds must not
	// make a same-lifetime child look longer-lived.
	_, parent := e.issue(t, token.IssueInput[testScope]{OwnerID: "alice", TTL: time.Hour})
	e.clock.Advance(200 * time.Millisecond)
	if _, _, err := e.m.Issue(t.Context(), token.IssueInput[testScope]{ParentID: parent.ID, TTL: time.Hour - time.Millisecond}); err != nil {
		t.Errorf("child in the parent's second: %v", err)
	}
}

func TestScopeCheck(t *testing.T) {
	t.Parallel()
	narrow := func(_ context.Context, parent token.Record[testScope], s testScope) error {
		for _, p := range s.Perms {
			if !slices.Contains(parent.Scope.Perms, p) {
				return fmt.Errorf("permission %q: %w", p, errTest)
			}
		}
		return nil
	}
	e := newEnv(t, token.WithScopeCheck(narrow))
	_, parent := e.issue(t, token.IssueInput[testScope]{Scope: testScope{Perms: []string{"read", "write"}}})
	if _, _, err := e.m.Issue(t.Context(), token.IssueInput[testScope]{ParentID: parent.ID, TTL: time.Hour, Scope: testScope{Perms: []string{"read"}}}); err != nil {
		t.Errorf("narrower scope refused: %v", err)
	}
	_, _, err := e.m.Issue(t.Context(), token.IssueInput[testScope]{ParentID: parent.ID, TTL: time.Hour, Scope: testScope{Perms: []string{"admin"}}})
	if !errors.Is(err, token.ErrInvalidParent) || !errors.Is(err, errTest) {
		t.Errorf("broader scope = %v, want ErrInvalidParent wrapping the check's error", err)
	}
	// Tokens without a parent are not checked.
	e.issue(t, token.IssueInput[testScope]{Scope: testScope{Perms: []string{"admin"}}})
}

func TestScopeFailsClosedWithoutCheck(t *testing.T) {
	t.Parallel()
	parentScope := testScope{Perms: []string{"read"}}
	t.Run("default refuses a different scope", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		_, parent := e.issue(t, token.IssueInput[testScope]{Scope: parentScope})
		_, _, err := e.m.Issue(t.Context(), token.IssueInput[testScope]{ParentID: parent.ID, TTL: time.Hour, Scope: testScope{Perms: []string{"admin"}}})
		if !errors.Is(err, token.ErrInvalidParent) {
			t.Errorf("widened scope = %v, want ErrInvalidParent", err)
		}
	})
	t.Run("default allows the same scope", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		_, parent := e.issue(t, token.IssueInput[testScope]{Scope: parentScope})
		if _, _, err := e.m.Issue(t.Context(), token.IssueInput[testScope]{ParentID: parent.ID, TTL: time.Hour, Scope: testScope{Perms: []string{"read"}}}); err != nil {
			t.Errorf("same scope refused: %v", err)
		}
	})
	t.Run("opt-out allows any scope", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, token.WithAnyChildScope())
		_, parent := e.issue(t, token.IssueInput[testScope]{Scope: parentScope})
		if _, _, err := e.m.Issue(t.Context(), token.IssueInput[testScope]{ParentID: parent.ID, TTL: time.Hour, Scope: testScope{Perms: []string{"admin"}}}); err != nil {
			t.Errorf("opt-out refused: %v", err)
		}
	})
	t.Run("check wins over opt-out", func(t *testing.T) {
		t.Parallel()
		deny := func(context.Context, token.Record[testScope], testScope) error { return errTest }
		e := newEnv(t, token.WithAnyChildScope(), token.WithScopeCheck(deny))
		_, parent := e.issue(t, token.IssueInput[testScope]{Scope: parentScope})
		_, _, err := e.m.Issue(t.Context(), token.IssueInput[testScope]{ParentID: parent.ID, TTL: time.Hour})
		if !errors.Is(err, errTest) {
			t.Errorf("err = %v, want the check's error", err)
		}
	})
}

func TestOwnerCheck(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	disabled := map[string]bool{}
	check := func(_ context.Context, owner string) error {
		mu.Lock()
		defer mu.Unlock()
		if disabled[owner] {
			return errTest
		}
		return nil
	}
	e := newEnv(t, token.WithOwnerCheck(check))
	raw, rec := e.issue(t, token.IssueInput[testScope]{OwnerID: "alice"})
	rawNoOwner, _ := e.issue(t, token.IssueInput[testScope]{})
	mu.Lock()
	disabled["alice"] = true
	mu.Unlock()
	if _, _, err := e.m.Issue(t.Context(), token.IssueInput[testScope]{OwnerID: "alice"}); !errors.Is(err, errTest) {
		t.Errorf("Issue for a disabled owner = %v, want the check's error", err)
	}
	if _, err := e.m.Authenticate(t.Context(), raw, netip.Addr{}); err != token.ErrInvalid { //nolint:errorlint // ErrInvalid is returned unwrapped by contract
		t.Errorf("Authenticate for a disabled owner = %v, want ErrInvalid", err)
	}
	if ev := e.audit.last(t); ev.Reason != token.ReasonOwner || !errors.Is(ev.Err, errTest) || ev.TokenID != rec.ID {
		t.Errorf("audit = %+v", ev)
	}
	if _, err := e.m.Authenticate(t.Context(), rawNoOwner, netip.Addr{}); err != nil {
		t.Errorf("a token without owner was checked: %v", err)
	}
}

func TestOwnerCheckAppliesToChildren(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	disabled := false
	e := newEnv(t, token.WithOwnerCheck(func(context.Context, string) error {
		mu.Lock()
		defer mu.Unlock()
		if disabled {
			return errTest
		}
		return nil
	}))
	_, parent := e.issue(t, token.IssueInput[testScope]{OwnerID: "alice"})
	raw, child := e.issue(t, token.IssueInput[testScope]{ParentID: parent.ID})
	if _, err := e.m.Authenticate(t.Context(), raw, netip.Addr{}); err != nil {
		t.Fatalf("Authenticate = %v", err)
	}
	mu.Lock()
	disabled = true
	mu.Unlock()
	if _, err := e.m.Authenticate(t.Context(), raw, netip.Addr{}); err != token.ErrInvalid { //nolint:errorlint // ErrInvalid is returned unwrapped by contract
		t.Errorf("child of a refused owner = %v, want ErrInvalid", err)
	}
	if ev := e.audit.last(t); ev.Reason != token.ReasonOwner || !errors.Is(ev.Err, errTest) || ev.TokenID != child.ID {
		t.Errorf("audit = %+v", ev)
	}
	// Other refusals still apply to children.
	mu.Lock()
	disabled = false
	mu.Unlock()
	if err := e.m.Revoke(t.Context(), parent.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.Authenticate(t.Context(), raw, netip.Addr{}); err != token.ErrInvalid { //nolint:errorlint // ErrInvalid is returned unwrapped by contract
		t.Errorf("child of a revoked parent = %v, want ErrInvalid", err)
	}
}

// TestAuthenticateUniformError checks every refusal returns the same
// error value and text, with the cause only in the audit event.
func TestAuthenticateUniformError(t *testing.T) {
	t.Parallel()
	var disabled atomic.Bool
	e := newEnv(t, token.WithOwnerCheck(func(_ context.Context, owner string) error {
		if owner == "disabled" && disabled.Load() {
			return errTest
		}
		return nil
	}))
	ctx := t.Context()
	rawRevoked, revoked := e.issue(t, token.IssueInput[testScope]{})
	rawExpired, _ := e.issue(t, token.IssueInput[testScope]{TTL: time.Minute})
	rawCIDR, _ := e.issue(t, token.IssueInput[testScope]{CIDRs: prefixes("192.0.2.0/24")})
	rawOwner, _ := e.issue(t, token.IssueInput[testScope]{OwnerID: "disabled"})
	disabled.Store(true)
	if err := e.m.Revoke(ctx, revoked.ID); err != nil {
		t.Fatal(err)
	}
	e.clock.Advance(time.Minute)
	unknown, _ := testFormat.New(nil)
	other := token.MustFormat("acme", "rt")
	otherRaw, _ := other.New(nil)
	cases := []struct {
		name   string
		raw    string
		ip     string
		reason token.Reason
	}{
		{"malformed", "acme_at_short", "192.0.2.1", token.ReasonMalformed},
		{"other format", otherRaw, "192.0.2.1", token.ReasonMalformed},
		{"empty", "", "", token.ReasonMalformed},
		{"unknown", unknown, "192.0.2.1", token.ReasonUnknown},
		{"revoked", rawRevoked, "192.0.2.1", token.ReasonRevoked},
		{"expired", rawExpired, "192.0.2.1", token.ReasonExpired},
		{"outside CIDRs", rawCIDR, "198.51.100.1", token.ReasonAddress},
		{"unknown address with CIDRs", rawCIDR, "", token.ReasonAddress},
		{"owner refused", rawOwner, "192.0.2.1", token.ReasonOwner},
	}
	var texts []string
	for _, c := range cases {
		var ip netip.Addr
		if c.ip != "" {
			ip = netip.MustParseAddr(c.ip)
		}
		rec, err := e.m.Authenticate(ctx, c.raw, ip)
		if err != token.ErrInvalid { //nolint:errorlint // the contract is the identical, unwrapped value
			t.Errorf("%s: Authenticate = %v, want exactly ErrInvalid", c.name, err)
			continue
		}
		if rec.ID != "" {
			t.Errorf("%s: refused authentication returned record %q", c.name, rec.ID)
		}
		texts = append(texts, err.Error())
		ev := e.audit.last(t)
		if ev.Type != token.EventRejected || ev.Reason != c.reason {
			t.Errorf("%s: audit = %v/%s, want rejected/%s", c.name, ev.Type, ev.Reason, c.reason)
		}
		if c.raw != "" && strings.Contains(fmt.Sprintf("%+v", ev), c.raw) {
			t.Errorf("%s: audit event contains the raw token", c.name)
		}
	}
	if u := slices.Compact(texts); len(u) != 1 {
		t.Errorf("refusals have different texts: %q", u)
	}
	// The CIDR token works from inside its range.
	if _, err := e.m.Authenticate(ctx, rawCIDR, netip.MustParseAddr("::ffff:192.0.2.9")); err != nil {
		t.Errorf("mapped address inside the CIDR refused: %v", err)
	}
}

func TestExpiryBoundary(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	raw, _ := e.issue(t, token.IssueInput[testScope]{TTL: time.Hour})
	e.clock.Advance(time.Hour - time.Nanosecond)
	if _, err := e.m.Authenticate(t.Context(), raw, netip.Addr{}); err != nil {
		t.Errorf("just before expiry: %v", err)
	}
	e.clock.Advance(time.Nanosecond)
	if _, err := e.m.Authenticate(t.Context(), raw, netip.Addr{}); !errors.Is(err, token.ErrInvalid) {
		t.Errorf("at expiry: %v, want ErrInvalid", err)
	}
}

func TestRevokeCascade(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	rawRoot, root := e.issue(t, token.IssueInput[testScope]{OwnerID: "alice"})
	rawChild, child := e.issue(t, token.IssueInput[testScope]{ParentID: root.ID, TTL: time.Hour})
	rawGrand, _ := e.issue(t, token.IssueInput[testScope]{ParentID: child.ID, TTL: time.Hour})
	rawOther, _ := e.issue(t, token.IssueInput[testScope]{OwnerID: "alice"})
	if err := e.m.Revoke(ctx, child.ID); err != nil {
		t.Fatal(err)
	}
	if ev := e.audit.last(t); ev.Type != token.EventRevoked || ev.TokenID != child.ID {
		t.Errorf("audit = %+v", ev)
	}
	for name, c := range map[string]struct {
		raw  string
		want bool
	}{"root": {rawRoot, true}, "child": {rawChild, false}, "grandchild": {rawGrand, false}, "other": {rawOther, true}} {
		_, err := e.m.Authenticate(ctx, c.raw, netip.Addr{})
		if (err == nil) != c.want {
			t.Errorf("%s: Authenticate = %v, want ok=%v", name, err, c.want)
		}
	}
	if err := e.m.Revoke(ctx, child.ID); err != nil {
		t.Errorf("second Revoke = %v", err)
	}
	if err := e.m.Revoke(ctx, "missing"); !errors.Is(err, token.ErrNotFound) {
		t.Errorf("Revoke(missing) = %v, want ErrNotFound", err)
	}
	if _, err := e.m.Get(ctx, "missing"); !errors.Is(err, token.ErrNotFound) {
		t.Errorf("Get(missing) = %v, want ErrNotFound", err)
	}
	list, err := e.m.List(ctx, token.Filter{OwnerID: "alice"})
	if err != nil || len(list) != 2 {
		t.Errorf("List = %d records, %v; want root and other", len(list), err)
	}
}

func TestTouchThrottle(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	raw, rec := e.issue(t, token.IssueInput[testScope]{})
	ip1, ip2 := netip.MustParseAddr("192.0.2.1"), netip.MustParseAddr("192.0.2.2")
	first := e.clock.Now()
	if _, err := e.m.Authenticate(ctx, raw, ip1); err != nil {
		t.Fatal(err)
	}
	e.clock.Advance(30 * time.Second)
	got, err := e.m.Authenticate(ctx, raw, ip2)
	if err != nil {
		t.Fatal(err)
	}
	if !got.LastUsedAt.Equal(first) || got.LastUsedIP != ip1 {
		t.Errorf("within the interval: last use %s from %s, want unchanged", got.LastUsedAt, got.LastUsedIP)
	}
	e.clock.Advance(30 * time.Second)
	if got, _ = e.m.Authenticate(ctx, raw, ip2); !got.LastUsedAt.Equal(first) {
		t.Errorf("exactly one interval later: last use %s, want unchanged", got.LastUsedAt)
	}
	e.clock.Advance(time.Second)
	if got, _ = e.m.Authenticate(ctx, raw, ip2); !got.LastUsedAt.Equal(e.clock.Now()) || got.LastUsedIP != ip2 {
		t.Errorf("after the interval: last use %s from %s", got.LastUsedAt, got.LastUsedIP)
	}
	stored, _ := e.m.Get(ctx, rec.ID)
	if !stored.LastUsedAt.Equal(e.clock.Now()) {
		t.Errorf("stored last use = %s", stored.LastUsedAt)
	}
}

func TestTouchEveryZero(t *testing.T) {
	t.Parallel()
	e := newEnv(t, token.WithTouchEvery(0))
	raw, _ := e.issue(t, token.IssueInput[testScope]{})
	for range 3 {
		e.clock.Advance(time.Second)
		got, err := e.m.Authenticate(t.Context(), raw, netip.Addr{})
		if err != nil || !got.LastUsedAt.Equal(e.clock.Now()) {
			t.Fatalf("last use = %s, %v; want every use written", got.LastUsedAt, err)
		}
	}
}

// failingStore fails chosen methods.
type failingStore struct {
	*token.MemoryStore[testScope]
	failByDigest, failTouch, failInsert, failGet, failList, failRevoke bool
}

func (s *failingStore) ByDigest(ctx context.Context, d []byte) (token.Record[testScope], error) {
	if s.failByDigest {
		return token.Record[testScope]{}, errTest
	}
	return s.MemoryStore.ByDigest(ctx, d)
}

func (s *failingStore) Touch(ctx context.Context, id string, at time.Time, ip netip.Addr, ifBefore time.Time) error {
	if s.failTouch {
		return errTest
	}
	return s.MemoryStore.Touch(ctx, id, at, ip, ifBefore)
}

func (s *failingStore) Insert(ctx context.Context, r token.Record[testScope], d []byte) error {
	if s.failInsert {
		return errTest
	}
	return s.MemoryStore.Insert(ctx, r, d)
}

func (s *failingStore) Get(ctx context.Context, id string) (token.Record[testScope], error) {
	if s.failGet {
		return token.Record[testScope]{}, errTest
	}
	return s.MemoryStore.Get(ctx, id)
}

func (s *failingStore) List(ctx context.Context, f token.Filter) ([]token.Record[testScope], error) {
	if s.failList {
		return nil, errTest
	}
	return s.MemoryStore.List(ctx, f)
}

func (s *failingStore) Revoke(ctx context.Context, id string, at time.Time) error {
	if s.failRevoke {
		return errTest
	}
	return s.MemoryStore.Revoke(ctx, id, at)
}

func TestStoreErrors(t *testing.T) {
	t.Parallel()
	st := &failingStore{MemoryStore: token.NewMemoryStore[testScope]()}
	audit := &auditLog{}
	m, err := token.NewManager(testFormat, token.Store[testScope](st), token.WithAudit(audit.hook))
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	raw, rec, err := m.Issue(ctx, token.IssueInput[testScope]{})
	if err != nil {
		t.Fatal(err)
	}

	st.failTouch = true
	got, err := m.Authenticate(ctx, raw, netip.Addr{})
	if err != nil || got.ID != rec.ID {
		t.Fatalf("a failed touch failed authentication: %v", err)
	}
	if !got.LastUsedAt.IsZero() {
		t.Error("record reports a last use that was not written")
	}
	audit.mu.Lock()
	evs := slices.Clone(audit.events)
	audit.mu.Unlock()
	if !slices.ContainsFunc(evs, func(e token.Event) bool { return e.Type == token.EventTouchFailed && errors.Is(e.Err, errTest) }) {
		t.Errorf("no touch_failed event in %+v", evs)
	}

	st.failByDigest = true
	if _, err := m.Authenticate(ctx, raw, netip.Addr{}); !errors.Is(err, errTest) || errors.Is(err, token.ErrInvalid) {
		t.Errorf("lookup failure = %v, want the store error, not ErrInvalid", err)
	}
	st.failInsert = true
	if _, _, err := m.Issue(ctx, token.IssueInput[testScope]{}); !errors.Is(err, errTest) {
		t.Errorf("Issue with failing Insert = %v", err)
	}
	st.failGet = true
	if _, _, err := m.Issue(ctx, token.IssueInput[testScope]{ParentID: rec.ID, TTL: time.Hour}); !errors.Is(err, errTest) || errors.Is(err, token.ErrInvalidParent) {
		t.Errorf("Issue with failing parent lookup = %v", err)
	}
	st.failList = true
	if _, err := m.List(ctx, token.Filter{}); !errors.Is(err, errTest) {
		t.Errorf("List = %v", err)
	}
	st.failRevoke = true
	if err := m.Revoke(ctx, rec.ID); !errors.Is(err, errTest) {
		t.Errorf("Revoke = %v", err)
	}
}

func TestManagerWithHMACRotation(t *testing.T) {
	t.Parallel()
	st := token.NewMemoryStore[testScope]()
	h1, err := token.NewHMAC(testFormat.Prefix(), key(1, 0x11))
	if err != nil {
		t.Fatal(err)
	}
	m1, err := token.NewManager(testFormat, token.Store[testScope](st), token.WithHasher(h1))
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	oldRaw, _, err := m1.Issue(ctx, token.IssueInput[testScope]{})
	if err != nil {
		t.Fatal(err)
	}
	h2, err := token.NewHMAC(testFormat.Prefix(), key(2, 0x22), key(1, 0x11))
	if err != nil {
		t.Fatal(err)
	}
	m2, err := token.NewManager(testFormat, token.Store[testScope](st), token.WithHasher(h2))
	if err != nil {
		t.Fatal(err)
	}
	newRaw, _, err := m2.Issue(ctx, token.IssueInput[testScope]{})
	if err != nil {
		t.Fatal(err)
	}
	for name, raw := range map[string]string{"old": oldRaw, "new": newRaw} {
		if _, err := m2.Authenticate(ctx, raw, netip.Addr{}); err != nil {
			t.Errorf("%s token after rotation: %v", name, err)
		}
	}
	if _, err := m1.Authenticate(ctx, newRaw, netip.Addr{}); !errors.Is(err, token.ErrInvalid) {
		t.Errorf("new token with only the old key = %v, want ErrInvalid", err)
	}
	h3, _ := token.NewHMAC(testFormat.Prefix(), key(2, 0x22))
	m3, _ := token.NewManager(testFormat, token.Store[testScope](st), token.WithHasher(h3))
	if _, err := m3.Authenticate(ctx, oldRaw, netip.Addr{}); !errors.Is(err, token.ErrInvalid) {
		t.Errorf("old token after its key is retired = %v, want ErrInvalid", err)
	}
	zeroHasher, _ := token.NewManager(testFormat, token.Store[testScope](st), token.WithHasher(&token.HMACHasher{}))
	if _, err := zeroHasher.Authenticate(ctx, newRaw, netip.Addr{}); !errors.Is(err, token.ErrInvalidKey) {
		t.Errorf("hasher failure = %v, want ErrInvalidKey", err)
	}
	if _, _, err := zeroHasher.Issue(ctx, token.IssueInput[testScope]{}); !errors.Is(err, token.ErrInvalidKey) {
		t.Errorf("Issue with failing hasher = %v, want ErrInvalidKey", err)
	}
}

func TestNewManagerErrors(t *testing.T) {
	t.Parallel()
	st := token.Store[testScope](token.NewMemoryStore[testScope]())
	wrongScope := func(context.Context, token.Record[string], string) error { return nil }
	cases := []struct {
		name   string
		format token.Format
		store  token.Store[testScope]
		opts   []token.Option
		want   error
	}{
		{"zero format", token.Format{}, st, nil, token.ErrInvalidFormat},
		{"nil store", testFormat, nil, nil, token.ErrInvalidOption},
		{"min zero", testFormat, st, []token.Option{token.WithTTLBounds(0, time.Hour), token.WithDefaultTTL(time.Hour)}, token.ErrInvalidOption},
		{"min above max", testFormat, st, []token.Option{token.WithTTLBounds(2*time.Hour, time.Hour)}, token.ErrInvalidOption},
		{"default outside", testFormat, st, []token.Option{token.WithTTLBounds(time.Minute, time.Hour)}, token.ErrInvalidOption},
		{"v4 limit", testFormat, st, []token.Option{token.WithCIDRLimits(33, 48)}, token.ErrInvalidOption},
		{"v6 limit", testFormat, st, []token.Option{token.WithCIDRLimits(16, -1)}, token.ErrInvalidOption},
		{"scope type", testFormat, st, []token.Option{token.WithScopeCheck(wrongScope)}, token.ErrInvalidOption},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			if _, err := token.NewManager(c.format, c.store, c.opts...); !errors.Is(err, c.want) {
				t.Errorf("NewManager = %v, want %v", err, c.want)
			}
		})
	}
	// Nil options and nil values keep the defaults.
	m, err := token.NewManager(testFormat, st, nil, token.WithHasher(nil), token.WithClock(nil), token.WithIDFunc(nil), token.WithTouchEvery(-time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := m.Issue(t.Context(), token.IssueInput[testScope]{}); err != nil {
		t.Error(err)
	}
}

func TestIDs(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	var ids []string
	for range 5 {
		_, rec := e.issue(t, token.IssueInput[testScope]{})
		ids = append(ids, rec.ID)
	}
	if !slices.IsSorted(ids) || len(slices.Compact(slices.Clone(ids))) != len(ids) {
		t.Errorf("default IDs are not unique and sorted: %v", ids)
	}
	for _, id := range ids {
		if !regexp.MustCompile("^tok_[0-9a-z]{26}$").MatchString(id) {
			t.Errorf("default ID %q does not match tok_ + lowercase ULID", id)
		}
	}
	n := 0
	custom := newEnv(t, token.WithIDFunc(func() string { n++; return fmt.Sprint("tok", n) }))
	if _, rec := custom.issue(t, token.IssueInput[testScope]{}); rec.ID != "tok1" {
		t.Errorf("custom ID = %q", rec.ID)
	}
}

func TestEventTypeString(t *testing.T) {
	t.Parallel()
	want := map[token.EventType]string{
		token.EventIssued: "issued", token.EventAuthenticated: "authenticated", token.EventRejected: "rejected",
		token.EventRevoked: "revoked", token.EventTouchFailed: "touch_failed", 0: "unknown",
	}
	for ty, s := range want {
		if ty.String() != s {
			t.Errorf("%d.String() = %q, want %q", int(ty), ty.String(), s)
		}
	}
}

func TestRecordState(t *testing.T) {
	t.Parallel()
	now := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	cases := []struct {
		name                     string
		rec                      token.Record[struct{}]
		expired, revoked, active bool
	}{
		{"never expires", token.Record[struct{}]{}, false, false, true},
		{"future", token.Record[struct{}]{ExpiresAt: now.Add(time.Second)}, false, false, true},
		{"now", token.Record[struct{}]{ExpiresAt: now}, true, false, false},
		{"revoked", token.Record[struct{}]{RevokedAt: now}, false, true, false},
	}
	for _, c := range cases {
		if c.rec.Expired(now) != c.expired || c.rec.Revoked() != c.revoked || c.rec.Active(now) != c.active {
			t.Errorf("%s: expired/revoked/active = %v/%v/%v", c.name, c.rec.Expired(now), c.rec.Revoked(), c.rec.Active(now))
		}
	}
}

func TestManagerRace(t *testing.T) {
	t.Parallel()
	e := newEnv(t, token.WithTouchEvery(0))
	ctx := t.Context()
	_, parent := e.issue(t, token.IssueInput[testScope]{OwnerID: "alice"})
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			for j := range 20 {
				raw, rec, err := e.m.Issue(ctx, token.IssueInput[testScope]{ParentID: parent.ID, TTL: time.Hour})
				if err != nil {
					t.Error(err)
					return
				}
				if _, err := e.m.Authenticate(ctx, raw, netip.Addr{}); err != nil {
					t.Error(err)
				}
				if (i+j)%5 == 0 {
					if err := e.m.Revoke(ctx, rec.ID); err != nil {
						t.Error(err)
					}
				}
				if _, err := e.m.List(ctx, token.Filter{ParentID: parent.ID}); err != nil {
					t.Error(err)
				}
			}
		})
	}
	wg.Go(func() {
		for range 50 {
			e.clock.Advance(time.Millisecond)
		}
	})
	wg.Wait()
	if err := e.m.Revoke(ctx, parent.ID); err != nil {
		t.Fatal(err)
	}
	active, err := e.m.List(ctx, token.Filter{OwnerID: "alice"})
	if err != nil || len(active) != 0 {
		t.Errorf("after revoking the parent: %d active children, %v", len(active), err)
	}
}
