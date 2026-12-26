package setup_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/iotest"
	"time"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/auth/setup"
	"github.com/aurimasniekis/go-x/ratelimit"
)

var (
	errDB       = errors.New("database is down")
	errPassword = apperr.New(apperr.CodeInvalid, "password too short")
)

type admin struct{ name, password string }

type users struct {
	mu      sync.Mutex
	names   []string
	hasErr  error
	barrier *sync.WaitGroup // when set, CreateFirst waits for every caller
}

func (u *users) HasUsers(context.Context) (bool, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	return len(u.names) > 0, u.hasErr
}

func (u *users) CreateFirst(_ context.Context, in admin) error {
	if u.barrier != nil {
		u.barrier.Done()
		u.barrier.Wait()
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if len(u.names) > 0 {
		return setup.ErrDone
	}
	if len(in.password) < 8 {
		return errPassword
	}
	u.names = append(u.names, in.name)
	return nil
}

func (u *users) set(names ...string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	u.names = names
}

// store is a MemoryStore whose operations can fail.
type store struct {
	ratelimit.MemoryStore

	getErr, resetErr, updateErr error
	resolving                   bool // updateErr only once the attempt is recorded
}

func (s *store) Get(ctx context.Context, key string) (ratelimit.BackoffState, bool, error) {
	if s.getErr != nil {
		return ratelimit.BackoffState{}, false, s.getErr
	}
	return s.MemoryStore.Get(ctx, key)
}

func (s *store) Update(ctx context.Context, key string, u ratelimit.BackoffUpdate) (ratelimit.BackoffState, error) {
	if s.updateErr != nil && (!s.resolving || u.Pending < 0) {
		return ratelimit.BackoffState{}, s.updateErr
	}
	return s.MemoryStore.Update(ctx, key, u)
}

func (s *store) Reset(ctx context.Context, key string) error {
	if s.resetErr != nil {
		return s.resetErr
	}
	return s.MemoryStore.Reset(ctx, key)
}

func good() admin { return admin{name: "alice", password: "correct horse"} }

// throttle blocks a key from its second failure, on a frozen clock.
func throttle(s ratelimit.BackoffStore) *ratelimit.Backoff {
	now := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	return ratelimit.NewBackoff(s, ratelimit.WithFree(1), ratelimit.WithBaseDelay(time.Minute),
		ratelimit.WithClock(func() time.Time { return now }))
}

func newSetup(t *testing.T, u *users, s ratelimit.BackoffStore, opts ...setup.Option) (*setup.Setup[admin], string) {
	t.Helper()
	st, err := setup.New[admin](u, throttle(s), opts...)
	if err != nil {
		t.Fatal(err)
	}
	token, err := st.NewToken(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return st, token
}

func wantErr(t *testing.T, err, target error, code apperr.Code) {
	t.Helper()
	if !errors.Is(err, target) || apperr.CodeOf(err) != code {
		t.Fatalf("error = %v (code %q); want %v with code %q", err, apperr.CodeOf(err), target, code)
	}
}

func required(t *testing.T, st *setup.Setup[admin], want bool) {
	t.Helper()
	got, err := st.Required(t.Context())
	if err != nil || got != want {
		t.Fatalf("Required = %v, %v; want %v", got, err, want)
	}
}

func TestComplete(t *testing.T) {
	t.Parallel()
	st, token := newSetup(t, &users{}, &ratelimit.MemoryStore{})
	required(t, st, true)
	if err := st.Complete(t.Context(), "192.0.2.1", token, good()); err != nil {
		t.Fatal(err)
	}
	required(t, st, false)
	wantErr(t, st.Complete(t.Context(), "192.0.2.1", token, good()), setup.ErrDone, apperr.CodeConflict)
	_, err := st.NewToken(t.Context())
	wantErr(t, err, setup.ErrDone, apperr.CodeConflict)
}

func TestToken(t *testing.T) {
	t.Parallel()
	random := bytes.Repeat([]byte{7}, 32)
	_, token := newSetup(t, &users{}, &ratelimit.MemoryStore{}, setup.WithRand(bytes.NewReader(random)))
	if want := base64.RawURLEncoding.EncodeToString(random); token != want {
		t.Errorf("token = %q; want %q", token, want)
	}
}

func TestNewTokenReplaces(t *testing.T) {
	t.Parallel()
	st, old := newSetup(t, &users{}, &ratelimit.MemoryStore{})
	token, err := st.NewToken(t.Context())
	if err != nil || token == old {
		t.Fatalf("second token = %q, %v", token, err)
	}
	wantErr(t, st.Complete(t.Context(), "a", old, good()), setup.ErrToken, apperr.CodeForbidden)
	if err := st.Complete(t.Context(), "b", token, good()); err != nil {
		t.Fatal(err)
	}
}

func TestNoTokenMade(t *testing.T) {
	t.Parallel()
	st, err := setup.New[admin](&users{}, throttle(&ratelimit.MemoryStore{}))
	if err != nil {
		t.Fatal(err)
	}
	wantErr(t, st.Complete(t.Context(), "a", "", good()), setup.ErrToken, apperr.CodeForbidden)
}

func TestWrongTokenIsThrottled(t *testing.T) {
	t.Parallel()
	st, token := newSetup(t, &users{}, &ratelimit.MemoryStore{})
	for range 2 {
		wantErr(t, st.Complete(t.Context(), "192.0.2.1", "wrong", good()), setup.ErrToken, apperr.CodeForbidden)
	}
	// Blocked, even with the right token.
	err := st.Complete(t.Context(), "192.0.2.1", token, good())
	var e *apperr.Error
	if !errors.As(err, &e) || e.Code != apperr.CodeRateLimited || e.RetryAfter != time.Minute {
		t.Fatalf("error = %#v; want rate_limited for a minute", err)
	}
	if err := st.Complete(t.Context(), "198.51.100.1", token, good()); err != nil {
		t.Fatalf("another client: %v", err)
	}
}

func TestInvalidInputKeepsToken(t *testing.T) {
	t.Parallel()
	st, token := newSetup(t, &users{}, &ratelimit.MemoryStore{})
	// More refusals than the throttle allows failures: none of them counts.
	for range 5 {
		err := st.Complete(t.Context(), "a", token, admin{name: "alice", password: "short"})
		wantErr(t, err, errPassword, apperr.CodeInvalid)
		if strings.Contains(err.Error(), token) {
			t.Fatal("error contains the token")
		}
	}
	if err := st.Complete(t.Context(), "a", token, good()); err != nil {
		t.Fatal(err)
	}
}

func TestUserCreatedElsewhere(t *testing.T) {
	t.Parallel()
	u := &users{}
	st, token := newSetup(t, u, &ratelimit.MemoryStore{})
	u.set("bob")
	wantErr(t, st.Complete(t.Context(), "a", token, good()), setup.ErrDone, apperr.CodeConflict)
	// The token is gone for good, even if the users disappear again.
	u.set()
	wantErr(t, st.Complete(t.Context(), "a", token, good()), setup.ErrToken, apperr.CodeForbidden)
}

func TestParallel(t *testing.T) {
	t.Parallel()
	u := &users{barrier: &sync.WaitGroup{}}
	u.barrier.Add(2)
	st, token := newSetup(t, u, &ratelimit.MemoryStore{})
	ctx := t.Context()
	errs := make(chan error, 2)
	for _, client := range []string{"a", "b"} {
		go func() { errs <- st.Complete(ctx, client, token, good()) }()
	}
	won, lost := <-errs, <-errs
	if won != nil {
		won, lost = lost, won
	}
	if won != nil {
		t.Fatalf("no request won: %v; %v", won, lost)
	}
	wantErr(t, lost, setup.ErrDone, apperr.CodeConflict)
}

func TestStoreErrorsFailClosed(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		fault func(*users, *store)
		wrong bool // present a wrong token
	}{
		{name: "users", fault: func(u *users, _ *store) { u.hasErr = errDB }},
		{name: "throttle read", fault: func(_ *users, s *store) { s.getErr = errDB }},
		{name: "throttle record", fault: func(_ *users, s *store) { s.updateErr = errDB }},
		{name: "throttle success", fault: func(_ *users, s *store) { s.resetErr = errDB }},
		{name: "throttle failure", fault: func(_ *users, s *store) { s.updateErr, s.resolving = errDB, true }, wrong: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			u, s := &users{}, &store{}
			st, token := newSetup(t, u, s)
			tt.fault(u, s)
			presented := token
			if tt.wrong {
				presented = "wrong"
			}
			err := st.Complete(t.Context(), "a", presented, good())
			if !errors.Is(err, errDB) {
				t.Fatalf("error = %v; want the store's", err)
			}
			if tt.wrong && !errors.Is(err, setup.ErrToken) {
				t.Errorf("error = %v; want ErrToken too", err)
			}
			if strings.Contains(err.Error(), token) {
				t.Error("error contains the token")
			}
			if len(u.names) != 0 {
				t.Error("a user was created")
			}
		})
	}
}

func TestStoreErrorsInNewTokenAndRequired(t *testing.T) {
	t.Parallel()
	u := &users{}
	st, _ := newSetup(t, u, &ratelimit.MemoryStore{})
	u.hasErr = errDB
	if got, err := st.Required(t.Context()); got || !errors.Is(err, errDB) {
		t.Errorf("Required = %v, %v", got, err)
	}
	if token, err := st.NewToken(t.Context()); token != "" || !errors.Is(err, errDB) {
		t.Errorf("NewToken = %q, %v", token, err)
	}
}

func TestRandomError(t *testing.T) {
	t.Parallel()
	st, err := setup.New[admin](&users{}, throttle(&ratelimit.MemoryStore{}), setup.WithRand(iotest.ErrReader(errDB)))
	if err != nil {
		t.Fatal(err)
	}
	if token, err := st.NewToken(t.Context()); token != "" || !errors.Is(err, errDB) {
		t.Errorf("NewToken = %q, %v", token, err)
	}
}

func TestRandomErrorKeepsToken(t *testing.T) {
	t.Parallel()
	random := bytes.NewReader(bytes.Repeat([]byte{7}, 32)) // enough for one token
	st, token := newSetup(t, &users{}, &ratelimit.MemoryStore{}, setup.WithRand(random))
	if _, err := st.NewToken(t.Context()); err == nil {
		t.Fatal("no error from an exhausted random source")
	}
	if err := st.Complete(t.Context(), "a", token, good()); err != nil {
		t.Fatal(err)
	}
}

// The handlers of the package example are what applications copy.
func TestExampleRoutes(t *testing.T) {
	t.Parallel()
	st, err := setup.New[account](&directory{}, throttle(&ratelimit.MemoryStore{}))
	if err != nil {
		t.Fatal(err)
	}
	h := routes(st)

	get := httptest.NewRecorder()
	h.ServeHTTP(get, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/setup", nil))
	if got := get.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q; want no-store", got)
	}

	for range 4 {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/setup",
			strings.NewReader(`{"token":"a guess"}`))
		r.Header.Set("Content-Type", "text/plain")
		r.Header.Set("Sec-Fetch-Site", "cross-site")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusForbidden {
			t.Fatalf("cross-site POST = %d; want 403", w.Code)
		}
	}
	// The refused requests did not count against the client.
	token, err := st.NewToken(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	body := `{"token":"` + token + `","name":"alice","password":"correct horse battery"}`
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/setup", strings.NewReader(body)))
	if w.Code != http.StatusCreated {
		t.Errorf("POST = %d; want 201", w.Code)
	}
}

func TestInvalid(t *testing.T) {
	t.Parallel()
	b := throttle(&ratelimit.MemoryStore{})
	tests := []struct {
		name  string
		users setup.Users[admin]
		b     *ratelimit.Backoff
		opts  []setup.Option
	}{
		{name: "nil option", users: &users{}, b: b, opts: []setup.Option{nil}},
		{name: "nil users", b: b},
		{name: "nil throttle", users: &users{}},
		{name: "nil random source", users: &users{}, b: b, opts: []setup.Option{setup.WithRand(nil)}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if _, err := setup.New(tt.users, tt.b, tt.opts...); !errors.Is(err, setup.ErrInvalidOption) {
				t.Errorf("error = %v", err)
			}
		})
	}
	var zero setup.Setup[admin]
	if _, err := zero.NewToken(t.Context()); !errors.Is(err, setup.ErrInvalidOption) {
		t.Errorf("zero NewToken: %v", err)
	}
	if err := zero.Complete(t.Context(), "a", "t", good()); !errors.Is(err, setup.ErrInvalidOption) {
		t.Errorf("zero Complete: %v", err)
	}
}
