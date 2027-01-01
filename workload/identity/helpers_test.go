package identity_test

import (
	"context"
	"errors"
	"net/netip"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/auth/token"
	"github.com/aurimasniekis/go-x/workload/identity"
)

var (
	errStore = errors.New("store down")
	errSink  = errors.New("sink down")
	start    = time.Date(2030, 1, 1, 12, 0, 0, 0, time.UTC)
	noAddr   netip.Addr
)

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// hooked is a MemoryStore with a hook before and an injected error for each
// call the tests need to interrupt. Set the fields before use, or from the
// goroutine that makes the calls.
type hooked struct {
	*token.MemoryStore[identity.Claims]
	before       map[string]func()
	after        map[string]func()
	fail         map[string]error
	ignoreFilter bool

	mu      sync.Mutex // guards revoked: parallel enrollments revoke too
	revoked []string   // IDs in the order Revoke was called
}

func newStore() *hooked {
	return &hooked{
		MemoryStore: token.NewMemoryStore[identity.Claims](),
		before:      map[string]func(){},
		after:       map[string]func(){},
		fail:        map[string]error{},
	}
}

// once runs the hook of a call and forgets it, so that a hook can call back
// into the manager.
func once(hooks map[string]func(), op string) {
	if f := hooks[op]; f != nil {
		delete(hooks, op)
		f()
	}
}

func (s *hooked) call(op string) error {
	once(s.before, op)
	return s.fail[op]
}

func (s *hooked) Insert(ctx context.Context, r token.Record[identity.Claims], d []byte) error {
	if err := s.call("insert"); err != nil {
		return err
	}
	err := s.MemoryStore.Insert(ctx, r, d)
	once(s.after, "insert")
	return err
}

func (s *hooked) Get(ctx context.Context, id string) (token.Record[identity.Claims], error) {
	if err := s.call("get"); err != nil {
		return token.Record[identity.Claims]{}, err
	}
	return s.MemoryStore.Get(ctx, id)
}

func (s *hooked) ByDigest(ctx context.Context, d []byte) (token.Record[identity.Claims], error) {
	if err := s.call("bydigest"); err != nil {
		return token.Record[identity.Claims]{}, err
	}
	return s.MemoryStore.ByDigest(ctx, d)
}

func (s *hooked) List(ctx context.Context, f token.Filter) ([]token.Record[identity.Claims], error) {
	if err := s.call("list"); err != nil {
		return nil, err
	}
	if s.ignoreFilter {
		f = token.Filter{IncludeRevoked: true}
	}
	return s.MemoryStore.List(ctx, f)
}

func (s *hooked) Revoke(ctx context.Context, id string, at time.Time) error {
	s.mu.Lock()
	s.revoked = append(s.revoked, id)
	s.mu.Unlock()
	if err := s.call("revoke"); err != nil {
		return err
	}
	if err := s.call("revoke " + id); err != nil {
		return err
	}
	return s.MemoryStore.Revoke(ctx, id, at)
}

func (s *hooked) RevokeReport(ctx context.Context, id string, at time.Time) (bool, error) {
	if err := s.call("consume"); err != nil {
		return false, err
	}
	won, err := s.MemoryStore.RevokeReport(ctx, id, at)
	once(s.after, "consume")
	return won, err
}

func (s *hooked) Update(ctx context.Context, id string, fn func(*token.Record[identity.Claims]) error) error {
	if err := s.call("update"); err != nil {
		return err
	}
	return s.MemoryStore.Update(ctx, id, fn)
}

// recorder keeps the events and fails while err is set.
type recorder struct {
	mu     sync.Mutex
	events []audit.Event
	err    error
}

func (r *recorder) Record(_ context.Context, e audit.Event) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.err != nil {
		return r.err
	}
	r.events = append(r.events, e)
	return nil
}

func (r *recorder) actions() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for i := range r.events {
		out = append(out, r.events[i].Action)
	}
	return out
}

type env struct {
	m                   *identity.Manager
	clock               *fakeClock
	enrollments, leases *hooked
}

func newEnv(tb testing.TB, opts ...identity.Option) *env {
	tb.Helper()
	e := &env{clock: &fakeClock{now: start}, enrollments: newStore(), leases: newStore()}
	e.m = e.manager(tb, opts...)
	return e
}

// manager returns another Manager over the same stores and clock.
func (e *env) manager(tb testing.TB, opts ...identity.Option) *identity.Manager {
	tb.Helper()
	m, err := identity.New(e.enrollments, e.leases, append([]identity.Option{identity.WithClock(e.clock.Now)}, opts...)...)
	if err != nil {
		tb.Fatal(err)
	}
	return m
}

func claims(tenant, id string) identity.Claims {
	return identity.Claims{WorkloadID: id, Tenant: tenant, Attributes: map[string]string{"project": "demo"}}
}

// enrollment creates an enrollment and returns its token.
func (e *env) enrollment(tb testing.TB, c identity.Claims) (string, identity.Enrollment) {
	tb.Helper()
	raw, en, err := e.m.CreateEnrollment(context.Background(), identity.EnrollmentInput{Claims: c})
	if err != nil {
		tb.Fatal(err)
	}
	return raw, en
}

// lease enrolls a workload.
func (e *env) lease(tb testing.TB, c identity.Claims) (string, identity.Lease) {
	tb.Helper()
	enroll, _ := e.enrollment(tb, c)
	raw, l, err := e.m.Enroll(context.Background(), enroll, noAddr)
	if err != nil {
		tb.Fatal(err)
	}
	return raw, l
}

func (e *env) leaseCount(tb testing.TB, tenant string) int {
	tb.Helper()
	ls, err := e.m.List(context.Background(), tenant, "")
	if err != nil {
		tb.Fatal(err)
	}
	return len(ls)
}

// allLeases includes revoked records.
func (e *env) allLeases(tb testing.TB) []token.Record[identity.Claims] {
	tb.Helper()
	rs, err := e.leases.MemoryStore.List(context.Background(), token.Filter{IncludeRevoked: true})
	if err != nil {
		tb.Fatal(err)
	}
	return rs
}

func wantErr(tb testing.TB, err, want error) {
	tb.Helper()
	if !errors.Is(err, want) {
		tb.Fatalf("error = %v, want %v", err, want)
	}
}

// wantRefused checks for the single, unwrapped refusal.
func wantRefused(tb testing.TB, err error) {
	tb.Helper()
	if err != identity.ErrInvalid { //nolint:errorlint // it must not be wrapped
		tb.Fatalf("error = %v, want exactly ErrInvalid", err)
	}
}
