package webapi_test

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aurimasniekis/go-x/auth/password"
	"github.com/aurimasniekis/go-x/auth/session"
	"github.com/aurimasniekis/go-x/auth/token"
	"github.com/aurimasniekis/go-x/auth/webapi"
	"github.com/aurimasniekis/go-x/auth/webapi/webapitest"
)

// hookStore runs hook before every UserByID.
type hookStore struct {
	*webapitest.MemoryStore
	hook atomic.Pointer[func(context.Context) error]
}

func (s *hookStore) UserByID(ctx context.Context, id string) (webapi.User, error) {
	if f := s.hook.Load(); f != nil {
		if err := (*f)(ctx); err != nil {
			return webapi.User{}, err
		}
	}
	return s.MemoryStore.UserByID(ctx, id)
}

func (s *hookStore) on(f func(context.Context) error) { s.hook.Store(&f) }

// streamEnv serves a stream without a network, so that it runs under
// synctest.
type streamEnv struct {
	t        *testing.T
	api      *webapi.API
	users    *hookStore
	sessions *session.Manager
	tokens   *token.Manager[webapi.TokenScope]
	revs     *session.Revocations
	// handling, when set, is run by the stream's handler before it waits.
	handling func(*http.Request)
}

func newStreamEnv(t *testing.T, signals bool) *streamEnv {
	t.Helper()
	e := &streamEnv{t: t, users: &hookStore{MemoryStore: &webapitest.MemoryStore{}}, revs: session.NewRevocations()}
	var opts []session.Option
	if signals {
		opts = append(opts, session.WithRevocations(e.revs))
	}
	var err error
	if e.sessions, err = session.NewManager(session.NewMemoryStore(), opts...); err != nil {
		t.Fatal(err)
	}
	if e.tokens, err = token.NewManager[webapi.TokenScope](token.MustFormat("tapp", "at"), token.NewMemoryStore[webapi.TokenScope]()); err != nil {
		t.Fatal(err)
	}
	hasher, err := password.New(password.WithParams(testParams))
	if err != nil {
		t.Fatal(err)
	}
	e.users.Add(webapi.User{ID: "u1", Username: "alice"})
	e.api = newAPI(t, webapi.Config{Users: e.users, Sessions: e.sessions, Tokens: e.tokens, Hasher: hasher})
	return e
}

// signIn returns a session and the request headers that carry it.
func (e *streamEnv) signIn() (session.Session, http.Header) {
	e.t.Helper()
	tok, s, err := e.sessions.Create(e.t.Context(), session.CreateInput{UserID: "u1", Method: "password"})
	if err != nil {
		e.t.Fatal(err)
	}
	return s, http.Header{"Cookie": {"session=" + tok}}
}

func (e *streamEnv) issue(ttl time.Duration) (token.Record[webapi.TokenScope], http.Header) {
	e.t.Helper()
	raw, rec, err := e.tokens.Issue(e.t.Context(), token.IssueInput[webapi.TokenScope]{Name: "t", OwnerID: "u1", TTL: ttl})
	if err != nil {
		e.t.Fatal(err)
	}
	return rec, http.Header{"Authorization": {"Bearer " + raw}}
}

// stream is one open request.
type stream struct {
	rec     *httptest.ResponseRecorder
	started atomic.Bool
	ended   atomic.Bool
	cause   error // set before ended
	cancel  context.CancelFunc
}

// open starts a stream and returns when it is waiting.
func (e *streamEnv) open(h http.Header, opts ...webapi.StreamOption) *stream {
	ctx, cancel := context.WithCancel(e.t.Context())
	s := &stream{rec: httptest.NewRecorder(), cancel: cancel}
	handler := e.api.Authenticate()(e.api.RequireAuth(e.api.EndWithSession(opts...)(http.HandlerFunc(
		func(_ http.ResponseWriter, r *http.Request) {
			s.started.Store(true)
			if e.handling != nil {
				e.handling(r)
			}
			<-r.Context().Done()
			s.cause = context.Cause(r.Context())
		}))))
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, "/events", http.NoBody)
	req.Header = h
	go func() {
		defer s.ended.Store(true)
		handler.ServeHTTP(s.rec, req)
	}()
	synctest.Wait()
	return s
}

func (e *streamEnv) wantOpen(s *stream) {
	e.t.Helper()
	synctest.Wait()
	if !s.started.Load() || s.ended.Load() {
		e.t.Fatalf("stream not open: %d %s %v", s.rec.Code, s.rec.Body, s.cause)
	}
}

func (e *streamEnv) wantEnded(s *stream) {
	e.t.Helper()
	synctest.Wait()
	if !s.ended.Load() || !errors.Is(s.cause, webapi.ErrSessionEnded) {
		e.t.Fatalf("ended = %v, cause = %v, want ErrSessionEnded", s.ended.Load(), s.cause)
	}
	if n := e.revs.Active(); n != 0 {
		e.t.Errorf("%d watches left", n)
	}
}

// synctest itself fails a test that leaves a goroutine behind.
func TestEndWithSession(t *testing.T) {
	t.Parallel()
	signOut := func(e *streamEnv, s session.Session) {
		if err := e.sessions.RevokeID(t.Context(), "u1", s.ID, session.ReasonLogout); err != nil {
			e.t.Fatal(err)
		}
	}
	// atOnce ends with no time passing; later only after the interval.
	tests := []struct {
		name    string
		signals bool
		atOnce  bool
		end     func(*streamEnv, session.Session)
	}{
		{"sign-out", true, true, signOut},
		{"sign-out without signals", false, false, signOut},
		{"user removed", true, false, func(e *streamEnv, _ session.Session) {
			e.users.on(func(context.Context) error { return webapi.ErrNotFound })
		}},
		{"user store error", true, false, func(e *streamEnv, _ session.Session) {
			e.users.on(func(context.Context) error { return errors.New("down") })
		}},
		{"user store hangs", true, false, func(e *streamEnv, _ session.Session) {
			e.users.on(func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() })
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				e := newStreamEnv(t, tt.signals)
				sess, h := e.signIn()
				s := e.open(h, webapi.WithRecheck(time.Minute))
				e.wantOpen(s)
				tt.end(e, sess)
				if !tt.atOnce {
					e.wantOpen(s)
					time.Sleep(time.Minute + 30*time.Second)
				}
				e.wantEnded(s)
			})
		})
	}
}

func TestEndWithSessionExpiry(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newStreamEnv(t, true)
		_, h := e.signIn()
		s := e.open(h, webapi.WithRecheck(time.Minute))
		// Checks record no use, so the 30 minute idle timeout runs out, long
		// before the 12 hour absolute lifetime.
		time.Sleep(29 * time.Minute)
		e.wantOpen(s)
		time.Sleep(2 * time.Minute)
		e.wantEnded(s)
	})
}

// The handler owns the request headers: checks do not read them again.
func TestEndWithSessionHandlerChangesHeaders(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newStreamEnv(t, false)
		sess, h := e.signIn()
		e.handling = func(r *http.Request) { r.Header.Del("Cookie") }
		s := e.open(h, webapi.WithRecheck(time.Minute))
		time.Sleep(3 * time.Minute)
		e.wantOpen(s)
		if err := e.sessions.RevokeID(t.Context(), "u1", sess.ID, session.ReasonLogout); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Minute)
		e.wantEnded(s)
	})
}

func TestEndWithSessionDefaultInterval(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newStreamEnv(t, false)
		sess, h := e.signIn()
		s := e.open(h, webapi.WithRecheck(0))
		if err := e.sessions.RevokeID(t.Context(), "u1", sess.ID, session.ReasonLogout); err != nil {
			t.Fatal(err)
		}
		time.Sleep(29 * time.Second)
		e.wantOpen(s)
		time.Sleep(time.Second)
		e.wantEnded(s)
	})
}

func TestEndWithSessionStaysOpen(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newStreamEnv(t, true)
		sess, h := e.signIn()
		e.signIn()
		s := e.open(h)
		// A signal that does not end this session only makes it check.
		if _, err := e.sessions.RevokeUser(t.Context(), "u1", sess.ID, "test"); err != nil {
			t.Fatal(err)
		}
		time.Sleep(10 * time.Minute) // within the idle timeout
		e.wantOpen(s)
		// The client leaves.
		s.cancel()
		synctest.Wait()
		if !s.ended.Load() || !errors.Is(s.cause, context.Canceled) || e.revs.Active() != 0 {
			t.Fatalf("ended = %v, cause = %v, watches = %d", s.ended.Load(), s.cause, e.revs.Active())
		}
	})
}

func TestEndWithSessionToken(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		ttl  time.Duration
		end  func(*streamEnv, token.Record[webapi.TokenScope])
	}{
		{"revoked", 24 * time.Hour, func(e *streamEnv, r token.Record[webapi.TokenScope]) {
			if err := e.tokens.Revoke(e.t.Context(), r.ID); err != nil {
				e.t.Fatal(err)
			}
		}},
		{"expired", 90 * time.Second, func(*streamEnv, token.Record[webapi.TokenScope]) {}},
		{"user removed", 24 * time.Hour, func(e *streamEnv, _ token.Record[webapi.TokenScope]) {
			e.users.on(func(context.Context) error { return webapi.ErrNotFound })
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				e := newStreamEnv(t, true)
				rec, h := e.issue(tt.ttl)
				s := e.open(h, webapi.WithRecheck(time.Minute))
				used, err := e.tokens.Get(t.Context(), rec.ID)
				if err != nil {
					t.Fatal(err)
				}
				time.Sleep(61 * time.Second)
				e.wantOpen(s)
				// Checking records no use.
				if now, err := e.tokens.Get(t.Context(), rec.ID); err != nil || !now.LastUsedAt.Equal(used.LastUsedAt) {
					t.Errorf("last used moved from %v to %v (%v)", used.LastUsedAt, now.LastUsedAt, err)
				}
				tt.end(e, rec)
				time.Sleep(2 * time.Minute)
				e.wantEnded(s)
			})
		})
	}
}

// The first check refuses before the handler runs.
func TestEndWithSessionDuringSetup(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		// second is what happens at the second user lookup, the one of the
		// first check.
		second func(*streamEnv, session.Session) error
		status int
	}{
		{"signed out", func(e *streamEnv, s session.Session) error {
			return e.sessions.RevokeID(e.t.Context(), "u1", s.ID, session.ReasonLogout)
		}, http.StatusUnauthorized},
		{"user removed", func(*streamEnv, session.Session) error { return webapi.ErrNotFound }, http.StatusUnauthorized},
		{"store down", func(*streamEnv, session.Session) error { return errors.New("down") }, http.StatusInternalServerError},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				e := newStreamEnv(t, true)
				sess, h := e.signIn()
				var calls atomic.Int32
				e.users.on(func(context.Context) error {
					// The first lookup is the authentication's. Signing out
					// there is between it and the watch.
					n := calls.Add(1)
					if (tt.name == "signed out" && n == 1) || (tt.name != "signed out" && n == 2) {
						return tt.second(e, sess)
					}
					return nil
				})
				s := e.open(h)
				if !s.ended.Load() || s.started.Load() || s.rec.Code != tt.status || e.revs.Active() != 0 {
					t.Fatalf("ended %v, started %v, status %d, watches %d", s.ended.Load(), s.started.Load(), s.rec.Code, e.revs.Active())
				}
			})
		})
	}
}

func TestEndWithSessionTokenStoreError(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newStreamEnv(t, true)
		_, h := e.issue(time.Hour)
		var calls atomic.Int32
		e.users.on(func(context.Context) error {
			if calls.Add(1) > 2 {
				return errors.New("down")
			}
			return nil
		})
		s := e.open(h, webapi.WithRecheck(time.Second))
		time.Sleep(time.Second)
		e.wantEnded(s)
	})
}

func TestEndWithSessionWithoutPrincipal(t *testing.T) {
	t.Parallel()
	api := newAPI(t, webapi.Config{Users: &webapitest.MemoryStore{}})
	ran := false
	h := api.EndWithSession()(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { ran = true }))
	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", http.NoBody))
	if !ran {
		t.Error("handler did not run")
	}
}

// Over loopback: a signed-out browser's event stream closes.
func TestSignOutClosesEventStream(t *testing.T) {
	t.Parallel()
	e := newEnv(t, func(e *env, _ *[]webapi.Option) {
		var err error
		e.sessions, err = session.NewManager(session.NewMemoryStore(), session.WithClock(e.now), session.WithRevocations(session.NewRevocations()))
		if err != nil {
			e.t.Fatal(err)
		}
	})
	e.addUser("alice", "member")
	c := e.newClient()
	c.login("alice")
	events := httptest.NewServer(e.api.Authenticate()(e.api.RequireAuth(e.api.EndWithSession(webapi.WithRecheck(time.Hour))(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.WriteString(w, "data: hello\n\n")
			_ = http.NewResponseController(w).Flush()
			<-r.Context().Done()
		})))))
	t.Cleanup(events.Close)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, events.URL, http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Cookie", "session="+c.cookieValue("session"))
	res, err := events.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	body := bufio.NewReader(res.Body)
	if line, err := body.ReadString('\n'); err != nil || !strings.HasPrefix(line, "data: hello") {
		t.Fatalf("first event: %q %v", line, err)
	}
	c.wantStatus(c.postEmpty("/auth/logout"), http.StatusNoContent, "")
	if _, err := io.ReadAll(body); err != nil {
		t.Fatalf("stream: %v", err)
	}
}
