package webapi_test

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/aurimasniekis/go-x/auth/webapi"
	"github.com/aurimasniekis/go-x/auth/webapi/webapitest"
)

// P1: concurrent redemption of one TOTP code from many limited sessions.
func TestRegressionConcurrentTOTP(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	e.addUser("alice", "member")
	c := e.newClient()
	c.login("alice")
	secret, _ := c.enableTOTP()
	e.advance(90e9)
	const n = 16
	cs := make([]*client, n)
	for i := range cs {
		cs[i] = e.newClient()
		r := cs[i].post("/auth/login", map[string]string{"username": "alice", "password": goodPassword})
		if r.json()["mfa_required"] != true {
			t.Fatalf("not limited: %s", r.Raw)
		}
	}
	code := e.totpCode(secret, 0)
	var wins atomic.Int32
	var wg sync.WaitGroup
	for i := range cs {
		wg.Go(func() {
			r := cs[i].do(http.MethodPost, "/auth/login/2fa", map[string]string{"code": code})
			if r.Status == 200 {
				wins.Add(1)
			}
		})
	}
	wg.Wait()
	t.Logf("TOTP: %d of %d racing redemptions won", wins.Load(), n)
	if wins.Load() != 1 {
		t.Errorf("wins = %d", wins.Load())
	}
}

// P2: concurrent redemption of one recovery code.
func TestRegressionConcurrentRecovery(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	e.addUser("alice", "member")
	c := e.newClient()
	c.login("alice")
	_, codes := c.enableTOTP()
	const n = 16
	cs := make([]*client, n)
	for i := range cs {
		cs[i] = e.newClient()
		cs[i].post("/auth/login", map[string]string{"username": "alice", "password": goodPassword})
	}
	var wins atomic.Int32
	var wg sync.WaitGroup
	for i := range cs {
		wg.Go(func() {
			if cs[i].do(http.MethodPost, "/auth/login/2fa", map[string]string{"recovery_code": codes[0]}).Status == 200 {
				wins.Add(1)
			}
		})
	}
	wg.Wait()
	t.Logf("recovery: %d of %d racing uses won", wins.Load(), n)
	if wins.Load() != 1 {
		t.Errorf("wins = %d", wins.Load())
	}
}

// idxStore is a UserStore that names recovery codes by position, which the
// UserStore contract allows (IDs only identify a code "within the user's codes").
type idxStore struct {
	*webapitest.MemoryStore
	mu    sync.Mutex
	codes map[string][]idxCode
	hook  func()
}
type idxCode struct {
	d    []byte
	used bool
}

func newIdx() *idxStore {
	return &idxStore{MemoryStore: &webapitest.MemoryStore{}, codes: map[string][]idxCode{}}
}

func (s *idxStore) set(uid string, ds [][]byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	l := make([]idxCode, len(ds))
	for i, d := range ds {
		l[i] = idxCode{d: append([]byte(nil), d...)}
	}
	s.codes[uid] = l
}

func (s *idxStore) EnableTOTP(ctx context.Context, uid string, sec []byte, step int64, rec [][]byte) (bool, error) {
	ok, err := s.MemoryStore.EnableTOTP(ctx, uid, sec, step, rec)
	if ok {
		s.set(uid, rec)
	}
	return ok, err
}

func (s *idxStore) ReplaceRecoveryCodes(ctx context.Context, uid string, ds [][]byte) error {
	if err := s.MemoryStore.ReplaceRecoveryCodes(ctx, uid, ds); err != nil {
		return err
	}
	s.set(uid, ds)
	return nil
}

func (s *idxStore) DisableTOTP(ctx context.Context, uid string) error {
	s.mu.Lock()
	delete(s.codes, uid)
	s.mu.Unlock()
	return s.MemoryStore.DisableTOTP(ctx, uid)
}

func (s *idxStore) UnusedRecoveryCodes(_ context.Context, uid string) ([]webapi.RecoveryCode, error) {
	s.mu.Lock()
	var out []webapi.RecoveryCode
	for i, c := range s.codes[uid] {
		if !c.used {
			out = append(out, webapi.RecoveryCode{ID: strconv.Itoa(i), Digest: c.d})
		}
	}
	h := s.hook
	s.hook = nil
	s.mu.Unlock()
	if h != nil {
		h()
	}
	return out, nil
}

func (s *idxStore) UseRecoveryCode(ctx context.Context, uid, id string, digest []byte) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	i, _ := strconv.Atoi(id)
	l := s.codes[uid]
	if i < 0 || i >= len(l) || l[i].used || !bytes.Equal(l[i].d, digest) {
		return false, nil
	}
	l[i].used = true
	return true, nil
}

// P3a: the conformance suite accepts the positional-ID store.
func TestRegressionIdxStorePassesRun(t *testing.T) {
	t.Parallel()
	webapitest.Run(t, func(*testing.T) webapitest.Seeder { return newIdx() })
}

// P3b: an old recovery code, replaced by a regeneration that lands between
// UnusedRecoveryCodes and UseRecoveryCode, still signs in.
func TestRegressionStaleRecoveryCodeAfterRegen(t *testing.T) {
	t.Parallel()
	st := newIdx()
	e := newEnv(t, func(e *env, _ *[]webapi.Option) {
		e.users = st.MemoryStore
		e.wrapUsers = func(webapi.UserStore) webapi.UserStore { return st }
	})
	e.addUser("alice", "member")
	c := e.newClient()
	c.login("alice")
	_, oldCodes := c.enableTOTP()
	att := e.newClient()
	att.post("/auth/login", map[string]string{"username": "alice", "password": goodPassword})
	// The victim regenerates codes right after the attacker's lookup.
	st.hook = func() {
		_ = st.ReplaceRecoveryCodes(context.Background(), "id-alice", [][]byte{[]byte("n0"), []byte("n1"), []byte("n2"), []byte("n3"), []byte("n4"), []byte("n5"), []byte("n6"), []byte("n7"), []byte("n8"), []byte("n9")})
	}
	r := att.post("/auth/login/2fa", map[string]string{"recovery_code": oldCodes[0]})
	t.Logf("old (replaced) recovery code: %d %s", r.Status, r.Raw)
	if r.Status == 200 {
		t.Error("a recovery code replaced before it was marked used signed in")
	}
}

// SSO starts are throttled per network, so one client cannot fill the flow
// store and refuse SSO to everyone.
func TestRegressionSSOStartFlood(t *testing.T) {
	t.Parallel()
	ipOf := func(r *http.Request) netip.Addr {
		a, _ := netip.ParseAddr(r.Header.Get("X-Test-IP"))
		return a
	}
	se := newSSOEnvWith(t, newIDP(t), nil, nil, webapi.WithClientIP(ipOf), webapi.WithSSOStartLimit(1, 5))
	attacker := se.newClient()
	limited := 0
	for range 200 {
		r := attacker.do(http.MethodGet, "/auth/sso/idp/start", nil, withHeader("X-Test-IP", "203.0.113.9"))
		if strings.Contains(r.Header.Get("Location"), "sso_error=rate_limited") {
			limited++
			if r.Status != http.StatusSeeOther || r.Header.Get("Retry-After") == "" {
				t.Fatalf("limited start: %d, Retry-After %q", r.Status, r.Header.Get("Retry-After"))
			}
		}
	}
	if limited < 190 {
		t.Errorf("only %d of 200 starts from one network were limited", limited)
	}
	// Another network is not affected.
	victim := se.newClient()
	r := victim.do(http.MethodGet, "/auth/sso/idp/start", nil, withHeader("X-Test-IP", "198.51.100.7"))
	if strings.Contains(r.Header.Get("Location"), "sso_error") || r.Status != http.StatusSeeOther {
		t.Errorf("another network's start: %d %q", r.Status, r.Header.Get("Location"))
	}
}

func TestSSOStartLimitOptionValidated(t *testing.T) {
	t.Parallel()
	for _, o := range []webapi.Option{webapi.WithSSOStartLimit(0, 5), webapi.WithSSOStartLimit(1, 0)} {
		if _, err := webapi.New(webapi.Config{}, o); !errors.Is(err, webapi.ErrInvalidOption) {
			t.Errorf("err = %v, want ErrInvalidOption", err)
		}
	}
}

// P5: a limited session reaches nothing but the 2FA step.
func TestRegressionLimitedReach(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	e.addUser("alice", "member")
	c := e.newClient()
	c.login("alice")
	c.enableTOTP()
	l := e.newClient()
	l.post("/auth/login", map[string]string{"username": "alice", "password": goodPassword})
	for _, p := range []struct{ m, path string }{
		{"POST", "/auth/logout/others"},
		{"POST", "/auth/password"},
		{"POST", "/auth/2fa/enroll"},
		{"POST", "/auth/2fa/confirm"},
		{"POST", "/auth/2fa/disable"},
		{"POST", "/auth/2fa/recovery-codes"},
		{"GET", "/auth/sessions"},
		{"DELETE", "/auth/sessions/x"},
		{"POST", "/auth/tokens"},
		{"GET", "/auth/tokens"},
		{"DELETE", "/auth/tokens/x"},
		{"POST", "/app/sensitive"},
		{"GET", "/app/users"},
		{"GET", "/auth/sso/idp/start?reauth=1"},
	} {
		r := l.do(p.m, p.path, map[string]any{})
		if r.Status < 400 {
			t.Errorf("%s %s from a limited session: %d %s", p.m, p.path, r.Status, r.Raw)
		}
	}
	// password-only reauth keeps it limited
	r := l.post("/auth/reauth", map[string]string{"password": goodPassword})
	t.Logf("limited reauth with password only: %d limited=%v", r.Status, r.json()["limited"])
	if r.json()["limited"] != true {
		t.Error("password reauth lifted the limit")
	}
}

// P6: a planted (attacker's) session cookie does not survive the victim's sign-in.
func TestRegressionFixation(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	e.addUser("alice", "member")
	e.addUser("mallory", "member")
	m := e.newClient()
	m.login("mallory")
	planted := m.cookieValue("session")
	v := e.newClient()
	u := v.e.srv.URL
	_ = u
	// victim browser holds the attacker's cookie (and its CSRF token, as an attacker who set it would know)
	pu, _ := url.Parse(e.srv.URL)
	v.hc.Jar.SetCookies(pu, []*http.Cookie{{Name: "session", Value: planted, Path: "/"}}) //nolint:gosec // a test client planting a cookie
	v.csrf = m.csrf
	r := v.post("/auth/login", map[string]string{"username": "alice", "password": goodPassword})
	if r.Status != 200 || v.cookieValue("session") == planted {
		t.Fatalf("login: %d, cookie unchanged=%v", r.Status, v.cookieValue("session") == planted)
	}
	m.wantStatus(m.get("/auth/me"), 200, "")
	if m.get("/auth/me").json()["authenticated"] != false {
		t.Error("planted session survived the victim's sign-in")
	}
}

// A client address that cannot be parsed fails closed, never sharing one
// network bucket with everybody else.
func TestRegressionInvalidClientAddressFailsClosed(t *testing.T) {
	t.Parallel()
	e := newEnv(t, func(_ *env, o *[]webapi.Option) {
		*o = append(*o, webapi.WithClientIP(func(*http.Request) netip.Addr { return netip.Addr{} }))
	})
	e.addUser("alice", "member")
	c := e.newClient()
	c.wantStatus(c.post("/auth/login", map[string]string{"username": "alice", "password": goodPassword}), http.StatusServiceUnavailable, "unavailable")
	if c.cookieValue("session") != "" {
		t.Error("a session was created")
	}
}
