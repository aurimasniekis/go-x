package webapi_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/aurimasniekis/go-x/auth/oidc"
	"github.com/aurimasniekis/go-x/auth/otp"
	"github.com/aurimasniekis/go-x/auth/webapi"
	"github.com/aurimasniekis/go-x/ratelimit"
)

var (
	errInjected = errors.New("injected store failure: SECRET-DETAIL")
	// errLost makes a compare-and-swap method report that it lost.
	errLost = errors.New("lost")
)

// faulty wraps a UserStore and fails the methods listed in fail.
type faulty struct {
	webapi.UserStore
	mu   sync.Mutex
	fail map[string]error
}

func (f *faulty) set(method string, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail == nil {
		f.fail = map[string]error{}
	}
	f.fail[method] = err
}

func (f *faulty) err(method string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.fail[method]
}

func (f *faulty) UserByUsername(ctx context.Context, n string) (webapi.User, error) {
	if err := f.err("UserByUsername"); err != nil {
		return webapi.User{}, err
	}
	return f.UserStore.UserByUsername(ctx, n)
}

func (f *faulty) UserByID(ctx context.Context, id string) (webapi.User, error) {
	if err := f.err("UserByID"); err != nil {
		return webapi.User{}, err
	}
	return f.UserStore.UserByID(ctx, id)
}

func (f *faulty) UserByIdentity(ctx context.Context, iss, sub string) (webapi.User, error) {
	if err := f.err("UserByIdentity"); err != nil {
		return webapi.User{}, err
	}
	return f.UserStore.UserByIdentity(ctx, iss, sub)
}

func (f *faulty) CreateFederated(ctx context.Context, c oidc.Claims) (webapi.User, error) {
	if err := f.err("CreateFederated"); err != nil {
		return webapi.User{}, err
	}
	return f.UserStore.CreateFederated(ctx, c)
}

func (f *faulty) ReplacePasswordHash(ctx context.Context, id, o, n string) (bool, error) {
	if err := f.err("ReplacePasswordHash"); errors.Is(err, errLost) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	return f.UserStore.ReplacePasswordHash(ctx, id, o, n)
}

func (f *faulty) BeginTOTP(ctx context.Context, id string, s []byte) error {
	if err := f.err("BeginTOTP"); err != nil {
		return err
	}
	return f.UserStore.BeginTOTP(ctx, id, s)
}

func (f *faulty) EnableTOTP(ctx context.Context, id string, s []byte, step int64, r [][]byte) (bool, error) {
	if err := f.err("EnableTOTP"); errors.Is(err, errLost) {
		return false, nil
	} else if err != nil {
		return false, err
	}
	return f.UserStore.EnableTOTP(ctx, id, s, step, r)
}

func (f *faulty) DisableTOTP(ctx context.Context, id string) error {
	if err := f.err("DisableTOTP"); err != nil {
		return err
	}
	return f.UserStore.DisableTOTP(ctx, id)
}

func (f *faulty) AdvanceTOTPStep(ctx context.Context, id string, p, n int64) (bool, error) {
	if err := f.err("AdvanceTOTPStep"); err != nil {
		return false, err
	}
	return f.UserStore.AdvanceTOTPStep(ctx, id, p, n)
}

func (f *faulty) UnusedRecoveryCodes(ctx context.Context, id string) ([]webapi.RecoveryCode, error) {
	if err := f.err("UnusedRecoveryCodes"); err != nil {
		return nil, err
	}
	return f.UserStore.UnusedRecoveryCodes(ctx, id)
}

func (f *faulty) UseRecoveryCode(ctx context.Context, id, c string, d []byte) (bool, error) {
	if err := f.err("UseRecoveryCode"); err != nil {
		return false, err
	}
	return f.UserStore.UseRecoveryCode(ctx, id, c, d)
}

func (f *faulty) ReplaceRecoveryCodes(ctx context.Context, id string, d [][]byte) error {
	if err := f.err("ReplaceRecoveryCodes"); err != nil {
		return err
	}
	return f.UserStore.ReplaceRecoveryCodes(ctx, id, d)
}

func newFaultyEnv(t *testing.T, opts ...webapi.Option) (*env, *faulty) {
	t.Helper()
	f := &faulty{}
	e := newEnv(t, func(e *env, o *[]webapi.Option) {
		e.wrapUsers = func(u webapi.UserStore) webapi.UserStore { f.UserStore = u; return f }
		*o = append(*o, opts...)
	})
	return e, f
}

// wantInternal checks r is a generic 500 that leaks nothing of the cause.
func wantInternal(t *testing.T, r resp) {
	t.Helper()
	if r.Status != http.StatusInternalServerError || r.code() != "internal_error" {
		t.Fatalf("got %d %s, want 500 internal_error", r.Status, r.Raw)
	}
	if strings.Contains(string(r.Raw), "SECRET-DETAIL") || strings.Contains(string(r.Raw), "injected") {
		t.Fatalf("the cause leaked: %s", r.Raw)
	}
}

func TestStoreFailuresAreGenericInternalErrors(t *testing.T) {
	t.Parallel()
	pw := map[string]string{"username": "alice", "password": goodPassword}
	// Each case signs in (and sets up what it needs), then makes one store
	// method fail and calls the endpoint that uses it.
	cases := []struct {
		name   string
		method string
		setup  func(c *client)
		call   func(c *client) resp
	}{
		{"login lookup", "UserByUsername", nil, func(c *client) resp { return c.post("/auth/login", pw) }},
		{"session user lookup", "UserByID", func(c *client) { c.login("alice") }, func(c *client) resp { return c.get("/auth/me") }},
		{"password change", "ReplacePasswordHash", func(c *client) { c.login("alice") }, func(c *client) resp {
			return c.post("/auth/password", map[string]string{"current_password": goodPassword, "new_password": "a long enough new passphrase"})
		}},
		{"enroll", "BeginTOTP", func(c *client) { c.login("alice") }, func(c *client) resp { return c.postEmpty("/auth/2fa/enroll") }},
		{"disable", "DisableTOTP", func(c *client) { c.login("alice"); c.enableTOTP() }, func(c *client) resp { return c.postEmpty("/auth/2fa/disable") }},
		{"regenerate", "ReplaceRecoveryCodes", func(c *client) { c.login("alice"); c.enableTOTP() }, func(c *client) resp { return c.postEmpty("/auth/2fa/recovery-codes") }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e, f := newFaultyEnv(t)
			e.addUser("alice", "member")
			c := e.newClient()
			if tc.setup != nil {
				tc.setup(c)
			}
			f.set(tc.method, errInjected)
			wantInternal(t, tc.call(c))
		})
	}
}

// A canceled or timed-out context is reported as such, not as a server fault;
// any other store error stays a generic internal error.
func TestContextErrorsKeepTheirCodes(t *testing.T) {
	t.Parallel()
	pw := map[string]string{"username": "alice", "password": goodPassword}
	cases := []struct {
		name   string
		err    error
		status int
		code   string
	}{
		{"canceled", fmt.Errorf("sqlstore: begin: %w", context.Canceled), 499, "canceled"},
		{"deadline exceeded", fmt.Errorf("sqlstore: begin: %w", context.DeadlineExceeded), http.StatusGatewayTimeout, "deadline_exceeded"},
		{"other", errInjected, http.StatusInternalServerError, "internal_error"},
	}
	for _, tc := range cases {
		for _, where := range []string{"login lookup", "session user lookup"} {
			t.Run(tc.name+"/"+where, func(t *testing.T) {
				t.Parallel()
				e, f := newFaultyEnv(t)
				e.addUser("alice", "member")
				c := e.newClient()
				var r resp
				if where == "login lookup" {
					f.set("UserByUsername", tc.err)
					r = c.post("/auth/login", pw)
				} else {
					c.login("alice")
					f.set("UserByID", tc.err)
					r = c.get("/auth/me")
				}
				if r.Status != tc.status || r.code() != tc.code {
					t.Fatalf("got %d %s, want %d %s", r.Status, r.Raw, tc.status, tc.code)
				}
			})
		}
	}
}

func TestSecondFactorStoreFailures(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		method string
		body   map[string]string
	}{
		{"AdvanceTOTPStep", nil},
		{"UnusedRecoveryCodes", map[string]string{"recovery_code": "aaaa-bbbb-cccc-dddd"}},
		{"UseRecoveryCode", nil},
	} {
		t.Run(tc.method, func(t *testing.T) {
			t.Parallel()
			e, f := newFaultyEnv(t)
			e.addUser("alice", "member")
			c := e.newClient()
			c.login("alice")
			secret, codes := c.enableTOTP()
			c.postEmpty("/auth/logout")
			c.wantStatus(c.post("/auth/login", map[string]string{"username": "alice", "password": goodPassword}), http.StatusOK, "")
			body := tc.body
			switch tc.method {
			case "AdvanceTOTPStep":
				body = map[string]string{"code": e.totpCode(secret, 1)}
			case "UseRecoveryCode":
				body = map[string]string{"recovery_code": codes[0]}
			}
			f.set(tc.method, errInjected)
			wantInternal(t, c.post("/auth/login/2fa", body))
		})
	}
}

func TestEnrollmentRaces(t *testing.T) {
	t.Parallel()
	e, f := newFaultyEnv(t)
	e.addUser("alice", "member")
	c := e.newClient()
	c.login("alice")
	// The store says two-factor turned on meanwhile.
	f.set("BeginTOTP", webapi.ErrTOTPEnabled)
	c.wantStatus(c.postEmpty("/auth/2fa/enroll"), http.StatusConflict, "conflict")
	f.set("BeginTOTP", nil)
	r := c.postEmpty("/auth/2fa/enroll")
	c.wantStatus(r, http.StatusOK, "")
	secret, err := otp.DecodeSecret(r.str("secret"))
	if err != nil {
		t.Fatal(err)
	}
	code := e.totpCode(secret, 0)
	// Another request changed the enrollment first: the swap is lost.
	f.set("EnableTOTP", errLost)
	c.wantStatus(c.post("/auth/2fa/confirm", map[string]string{"code": code}), http.StatusConflict, "conflict")
	// And the same for a concurrent two-factor failure.
	f.set("EnableTOTP", errInjected)
	wantInternal(t, c.post("/auth/2fa/confirm", map[string]string{"code": code}))
	f.set("EnableTOTP", nil)
	c.wantStatus(c.post("/auth/2fa/confirm", map[string]string{"code": code}), http.StatusOK, "")
}

func TestPasswordChangeLostRace(t *testing.T) {
	t.Parallel()
	e, f := newFaultyEnv(t)
	e.addUser("alice", "member")
	c := e.newClient()
	c.login("alice")
	f.set("ReplacePasswordHash", errLost)
	c.wantStatus(c.post("/auth/password", map[string]string{"current_password": goodPassword, "new_password": "a long enough new passphrase"}), http.StatusConflict, "conflict")
}

func TestPasswordChangeWithWrongStoredHash(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	u := e.addUser("alice", "member")
	c := e.newClient()
	c.login("alice")
	// The hash changes between the request's user load and its swap: the
	// swap loses and the client is told to retry.
	if ok, _ := e.users.ReplacePasswordHash(t.Context(), u.ID, u.PasswordHash, u.PasswordHash+"x"); !ok {
		t.Fatal("setup")
	}
	r := c.post("/auth/password", map[string]string{"current_password": goodPassword, "new_password": "a long enough new passphrase"})
	// The stored hash no longer verifies, so the current password is refused.
	c.wantStatus(r, http.StatusUnauthorized, string(webapi.CodeInvalidCredentials))
}

func TestSealerFailures(t *testing.T) {
	t.Parallel()
	t.Run("seal", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, func(_ *env, o *[]webapi.Option) { *o = append(*o, webapi.WithSealer(brokenSealer{seal: true})) })
		e.addUser("alice", "member")
		c := e.newClient()
		c.login("alice")
		wantInternal(t, c.postEmpty("/auth/2fa/enroll"))
	})
	t.Run("open", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, func(_ *env, o *[]webapi.Option) { *o = append(*o, webapi.WithSealer(brokenSealer{open: true})) })
		e.addUser("alice", "member")
		c := e.newClient()
		c.login("alice")
		c.postEmpty("/auth/2fa/enroll")
		wantInternal(t, c.post("/auth/2fa/confirm", map[string]string{"code": "123456"}))
	})
}

type brokenSealer struct{ seal, open bool }

func (b brokenSealer) Seal(aad, p []byte) ([]byte, error) {
	if b.seal {
		return nil, errInjected
	}
	return xorSealer{}.Seal(aad, p)
}

func (b brokenSealer) Open(aad, s []byte) ([]byte, error) {
	if b.open {
		return nil, errInjected
	}
	return xorSealer{}.Open(aad, s)
}

// failingBackoffStore fails every operation.
type failingBackoffStore struct{}

func (failingBackoffStore) Get(context.Context, string) (ratelimit.BackoffState, bool, error) {
	return ratelimit.BackoffState{}, false, errInjected
}

func (failingBackoffStore) Update(context.Context, string, ratelimit.BackoffUpdate) (ratelimit.BackoffState, error) {
	return ratelimit.BackoffState{}, errInjected
}

func (failingBackoffStore) Reset(context.Context, string) error { return errInjected }

func TestThrottleFailureFailsClosed(t *testing.T) {
	t.Parallel()
	e := newEnv(t, func(_ *env, o *[]webapi.Option) {
		*o = append(*o, webapi.WithThrottle(ratelimit.NewBackoff(failingBackoffStore{})))
	})
	e.addUser("alice", "member")
	c := e.newClient()
	// Guessing is never allowed unthrottled: the right password is refused too.
	r := c.post("/auth/login", map[string]string{"username": "alice", "password": goodPassword})
	c.wantStatus(r, http.StatusServiceUnavailable, "unavailable")
	if c.cookieValue("session") != "" {
		t.Error("a session was created")
	}
}

func TestSSOStoreFailures(t *testing.T) {
	t.Parallel()
	for _, method := range []string{"UserByIdentity", "CreateFederated"} {
		t.Run(method, func(t *testing.T) {
			t.Parallel()
			f := &faulty{}
			idp := newIDP(t)
			e := newSSOEnvWith(t, idp, &oidc.JITRules{}, func(e *env) {
				e.wrapUsers = func(u webapi.UserStore) webapi.UserStore { f.UserStore = u; return f }
			})
			f.set(method, errInjected)
			c := e.newClient()
			r := e.flow(c, "/auth/sso/idp/start")
			if r.Status != http.StatusSeeOther || r.Header.Get("Location") != "/login?sso_error=failed" {
				t.Fatalf("callback: %d %q %s", r.Status, r.Header.Get("Location"), r.Raw)
			}
			if c.cookieValue("session") != "" {
				t.Error("a session was created")
			}
		})
	}
}
