package revisions_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/clock"
	"github.com/aurimasniekis/go-x/policy/revisions"
)

// byHeader authorizes the follower named in the X-Follower header for every
// name that does not start with "secret".
func byHeader(r *http.Request) (string, error) {
	id := r.Header.Get("X-Follower")
	if id == "" || strings.HasPrefix(r.PathValue("name"), "secret") {
		return "", errors.New("denied: internal detail")
	}
	return id, nil
}

type asFollower struct {
	id   string
	base http.RoundTripper
}

func (a asFollower) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("X-Follower", a.id)
	return a.base.RoundTrip(r)
}

func serve(tb testing.TB, h http.Handler) string {
	tb.Helper()
	srv := httptest.NewServer(h)
	tb.Cleanup(srv.Close)
	return srv.URL
}

func newClient(tb testing.TB, url, id string, opts ...revisions.ClientOption) *revisions.Client {
	tb.Helper()
	// Its own connections: closing any httptest server closes the idle ones
	// of http.DefaultTransport, under the requests of parallel tests.
	base := &http.Transport{}
	tb.Cleanup(base.CloseIdleConnections)
	c, err := revisions.NewClient(url, &http.Client{Transport: asFollower{id, base}}, opts...)
	if err != nil {
		tb.Fatal(err)
	}
	return c
}

type loaded struct {
	r   revisions.Revision
	h   revisions.Head
	err error
}

// start runs one load that may be held by the server.
func start(ctx context.Context, load func(context.Context, revisions.Head) (revisions.Revision, revisions.Head, error), have revisions.Head) <-chan loaded {
	out := make(chan loaded, 1)
	go func() {
		r, h, err := load(ctx, have)
		out <- loaded{r, h, err}
	}()
	return out
}

func held(tb testing.TB, out <-chan loaded) {
	tb.Helper()
	select {
	case l := <-out:
		tb.Fatalf("answered early: %+v", l)
	default:
	}
}

// await blocks until a long poll waits for its deadline and its recheck.
func await(tb testing.TB, clk *clock.Fake) {
	tb.Helper()
	if err := clk.AwaitWaiters(tb.Context(), 2); err != nil {
		tb.Fatal(err)
	}
}

// awaitHeld is await that fails, and does not hang, when the request is
// answered instead of held or stops rechecking.
func awaitHeld(tb testing.TB, clk *clock.Fake, out <-chan loaded) {
	tb.Helper()
	ctx, cancel := context.WithTimeout(tb.Context(), 10*time.Second)
	defer cancel()
	waiting := make(chan error, 1)
	go func() { waiting <- clk.AwaitWaiters(ctx, 2) }()
	select {
	case err := <-waiting:
		if err != nil {
			tb.Fatalf("not held: %v", err)
		}
	case l := <-out:
		tb.Fatalf("answered, not held: %+v", l)
	}
}

func TestClientLoad(t *testing.T) {
	t.Parallel()
	s, _, _ := newFollowed(t)
	url := serve(t, revisions.Handler(s, byHeader))
	c := newClient(t, url+"/some/path", "a")
	load := c.Loader("mail/welcome:en")
	ctx := t.Context()

	if _, _, err := load(ctx, revisions.Head{}); !errors.Is(err, revisions.ErrNotActive) || errors.Is(err, revisions.ErrRegressed) {
		t.Fatalf("nothing active: %v", err)
	}
	for _, content := range []string{"v1", "", "\x00\xff"} {
		want := publish(t, s, "mail/welcome:en", content)
		r, h, err := load(ctx, revisions.Head{})
		if err != nil {
			t.Fatal(err)
		}
		if string(r.Content) != content || r.Content == nil || r.Digest != want.Digest || r.Number != want.Number ||
			r.Name != want.Name || !r.CreatedAt.Equal(epoch) || r.Author != "" || h != want {
			t.Fatalf("got %+v %+v, want %+v", r, h, want)
		}
		if _, _, err := load(ctx, h); !errors.Is(err, revisions.ErrUnchanged) {
			t.Fatalf("unchanged: %v", err)
		}
	}
}

// A database restored from a backup holds lower sequences than a follower has
// seen, and reaches them again with other content. The client reports both, and
// the follower's report shows in Converged.
func TestRestoredDatabaseIsReported(t *testing.T) {
	t.Parallel()
	before, _, _ := newFollowed(t)
	after, _, _ := newFollowed(t)
	var (
		mu      sync.Mutex
		current = revisions.Handler(before, byHeader)
	)
	url := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		h := current
		mu.Unlock()
		h.ServeHTTP(w, r)
	}))
	c := newClient(t, url, "a")
	load := c.Loader("rules")
	ctx := t.Context()
	publish(t, before, "rules", "v1")
	publish(t, before, "rules", "v2")
	_, have, err := load(ctx, revisions.Head{})
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	current = revisions.Handler(after, byHeader)
	mu.Unlock()

	regressed := func(step string) {
		t.Helper()
		r, h, err := load(ctx, have)
		if !errors.Is(err, revisions.ErrRegressed) || r.Content != nil || h != (revisions.Head{}) {
			t.Fatalf("%s: %q, %v", step, r.Content, err)
		}
	}
	regressed("nothing active")
	publish(t, after, "rules", "v1")
	regressed("lower sequence")
	stored := publish(t, after, "rules", "restored") // sequence 2 again
	regressed("same sequence, other digest")

	f := serving("", have)
	f.Error = "revisions: source went back"
	if err := c.Report(ctx, f); err != nil {
		t.Fatal(err)
	}
	conv := wantGroups(t, after, "rules", stored.Sequence, groups{behind: "a", diverged: "a"})
	if conv.Diverged[0].Error != f.Error {
		t.Fatalf("error %q", conv.Diverged[0].Error)
	}

	// A higher sequence is taken again.
	next := publish(t, after, "rules", "v3")
	if _, h, err := load(ctx, have); err != nil || h.Sequence != next.Sequence {
		t.Fatalf("after: %+v, %v", h, err)
	}
}

func TestOneFollowerCannotReportForAnother(t *testing.T) {
	t.Parallel()
	s, _, _ := newFollowed(t)
	url := serve(t, revisions.Handler(s, byHeader))
	head := publish(t, s, "rules", "v1")
	ctx := t.Context()
	a := newClient(t, url, "a")

	if err := a.Report(ctx, serving("b", head)); !errors.Is(err, revisions.ErrForbidden) {
		t.Fatalf("for another: %v", err)
	}
	wantGroups(t, s, "rules", head.Sequence, groups{})
	for _, id := range []string{"a", ""} {
		if err := a.Report(ctx, serving(id, head)); err != nil {
			t.Fatal(err)
		}
	}
	wantGroups(t, s, "rules", head.Sequence, groups{applied: "a"})

	// A name the caller may not read it may not report about either, and the
	// reason stays on the server.
	secret := serving("a", head)
	secret.Name = "secret"
	publish(t, s, "secret", "x")
	_, _, err := a.Loader("secret")(ctx, revisions.Head{})
	if !errors.Is(err, revisions.ErrForbidden) || strings.Contains(err.Error(), "detail") {
		t.Fatalf("read: %v", err)
	}
	if err := a.Report(ctx, secret); !errors.Is(err, revisions.ErrForbidden) {
		t.Fatalf("report: %v", err)
	}
	wantGroups(t, s, "secret", 1, groups{})

	// No identity, or an empty one without an error, is refused.
	if err := newClient(t, url, "").Report(ctx, serving("", head)); !errors.Is(err, revisions.ErrForbidden) {
		t.Fatalf("anonymous: %v", err)
	}
	anon := serve(t, revisions.Handler(s, func(*http.Request) (string, error) { return "", nil }))
	if _, _, err := newClient(t, anon, "a").Loader("rules")(ctx, revisions.Head{}); !errors.Is(err, revisions.ErrForbidden) {
		t.Fatalf("empty ID: %v", err)
	}
}

// With every wake-up lost, as when another process activates, a long poll
// answers at its next recheck.
func TestLongPollLostWakeups(t *testing.T) {
	t.Parallel()
	s, db, clk := newFollowed(t)
	other, err := revisions.New(db) // its wake-ups do not reach the handler of s
	if err != nil {
		t.Fatal(err)
	}
	url := serve(t, revisions.Handler(s, byHeader, revisions.WithWaitClock(clk)))
	load := newClient(t, url, "a", revisions.WithWait(time.Minute)).Loader("rules")
	var have revisions.Head
	for _, content := range []string{"first", "next"} { // from nothing, then from a held one
		out := start(t.Context(), load, have)
		await(t, clk) // the deadline and the recheck
		publish(t, other, "rules", content)
		held(t, out)
		clk.Advance(revisions.DefaultRecheckInterval)
		l := <-out
		if l.err != nil || string(l.r.Content) != content {
			t.Fatalf("got %+v", l)
		}
		have = l.h
		clk.Advance(time.Hour) // fire the timers that the answer left behind
	}
}

// A wake-up is only a hint: repeated ones without a change answer nothing, and
// the wait ends as it would have without them.
func TestLongPollRepeatedWakeups(t *testing.T) {
	t.Parallel()
	s, _, clk := newFollowed(t)
	head := publish(t, s, "rules", "v1")
	url := serve(t, revisions.Handler(s, byHeader, revisions.WithWaitClock(clk), revisions.WithRecheckInterval(time.Hour)))
	load := newClient(t, url, "a", revisions.WithWait(time.Hour)).Loader("rules")
	out := start(t.Context(), load, head)
	await(t, clk)
	for range 100 {
		s.Wake("rules")
		s.Wake("another")
	}
	held(t, out)
	clk.Advance(revisions.DefaultMaxWait) // the server's limit, not the client's hour
	if l := <-out; !errors.Is(l.err, revisions.ErrUnchanged) {
		t.Fatalf("got %+v", l)
	}
	for range 3 {
		s.Wake("rules") // nobody waits
	}
	wantActive(t, s, "rules", 1, head.Sequence)
}

// An activation through the handler's store wakes the long poll: the clock does
// not move.
func TestLongPollWokenByActivate(t *testing.T) {
	t.Parallel()
	s, _, clk := newFollowed(t)
	head := publish(t, s, "rules", "v1")
	url := serve(t, revisions.Handler(s, byHeader, revisions.WithWaitClock(clk)))
	load := newClient(t, url, "a", revisions.WithWait(time.Minute)).Loader("rules")
	out := start(t.Context(), load, head)
	await(t, clk)
	next := publish(t, s, "rules", "v2")
	if l := <-out; l.err != nil || l.h != next {
		t.Fatalf("got %+v", l)
	}
}

// The right to read is asked again before any answer to a request that was
// held, whether or not there is something new.
func TestLongPollRevoked(t *testing.T) {
	t.Parallel()
	denied := errors.New("revoked")
	tests := []struct {
		name  string
		id    string
		err   error
		quiet bool // the wait ends with nothing new
	}{
		{name: "refused", err: denied},
		{name: "error with the ID", id: "a", err: denied},
		{name: "another ID", id: "b"},
		{name: "nothing new", err: denied, quiet: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s, _, clk := newFollowed(t)
			head := publish(t, s, "rules", "v1")
			var (
				mu    sync.Mutex
				calls int
			)
			url := serve(t, revisions.Handler(s, func(*http.Request) (string, error) {
				mu.Lock()
				defer mu.Unlock()
				if calls++; calls > 1 {
					return tt.id, tt.err
				}
				return "a", nil
			}, revisions.WithWaitClock(clk)))
			out := start(t.Context(), newClient(t, url, "a", revisions.WithWait(time.Minute)).Loader("rules"), head)
			await(t, clk)
			if tt.quiet {
				clk.Advance(revisions.DefaultMaxWait)
			} else {
				publish(t, s, "rules", "v2")
			}
			if l := <-out; !errors.Is(l.err, revisions.ErrForbidden) || l.r.Content != nil {
				t.Fatalf("got %+v", l)
			}
		})
	}
}

// An error of authorize refuses the request, whatever ID comes with it.
func TestHandlerAuthorizeError(t *testing.T) {
	t.Parallel()
	s, _, _ := newFollowed(t)
	head := publish(t, s, "rules", "v1")
	url := serve(t, revisions.Handler(s, func(*http.Request) (string, error) { return "a", errors.New("denied") }))
	c := newClient(t, url, "a")
	if _, _, err := c.Loader("rules")(t.Context(), revisions.Head{}); !errors.Is(err, revisions.ErrForbidden) {
		t.Fatalf("load: %v", err)
	}
	if err := c.Report(t.Context(), serving("", head)); !errors.Is(err, revisions.ErrForbidden) {
		t.Fatalf("report: %v", err)
	}
	wantGroups(t, s, "rules", head.Sequence, groups{})
}

// A long poll that has been answered gives its place to the next one.
func TestLongPollGivesBackItsPlace(t *testing.T) {
	t.Parallel()
	s, _, clk := newFollowed(t)
	head := publish(t, s, "rules", "v1")
	url := serve(t, revisions.Handler(s, byHeader, revisions.WithWaitClock(clk), revisions.WithMaxWaiting(1)))
	load := newClient(t, url, "a", revisions.WithWait(time.Minute)).Loader("rules")
	for _, content := range []string{"v2", "v3"} {
		out := start(t.Context(), load, head)
		awaitHeld(t, clk, out)
		publish(t, s, "rules", content)
		l := <-out
		if l.err != nil || string(l.r.Content) != content {
			t.Fatalf("got %+v", l)
		}
		head = l.h
		clk.Advance(time.Hour) // fire the timers that the answer left behind
	}
}

// Rechecks go on for as long as a request is held.
func TestLongPollKeepsRechecking(t *testing.T) {
	t.Parallel()
	s, db, clk := newFollowed(t)
	other, err := revisions.New(db) // its wake-ups do not reach the handler of s
	if err != nil {
		t.Fatal(err)
	}
	head := publish(t, s, "rules", "v1")
	url := serve(t, revisions.Handler(s, byHeader, revisions.WithWaitClock(clk)))
	load := newClient(t, url, "a", revisions.WithWait(time.Minute)).Loader("rules")
	out := start(t.Context(), load, head)
	for range 3 {
		awaitHeld(t, clk, out)
		clk.Advance(revisions.DefaultRecheckInterval)
	}
	awaitHeld(t, clk, out)
	publish(t, other, "rules", "v2")
	clk.Advance(revisions.DefaultRecheckInterval)
	if l := <-out; l.err != nil || string(l.r.Content) != "v2" {
		t.Fatalf("got %+v", l)
	}
}

// A process that remembers a sequence across restarts can refuse older ones.
func TestClientMinimumSequence(t *testing.T) {
	t.Parallel()
	s, _, _ := newFollowed(t)
	url := serve(t, revisions.Handler(s, byHeader))
	load := newClient(t, url, "a").Loader("rules")
	const remembered = 2
	floor := revisions.Head{Sequence: remembered - 1}
	// Before each load, the sequence of the server: none, 1, 2 and 3.
	for server := range uint64(4) {
		if server > 0 {
			publish(t, s, "rules", "next")
		}
		r, h, err := load(t.Context(), floor)
		if server < remembered {
			if !errors.Is(err, revisions.ErrRegressed) || r.Content != nil {
				t.Fatalf("server at %d: %+v, %v", server, r, err)
			}
		} else if err != nil || h.Sequence != server {
			t.Fatalf("server at %d: %+v, %v", server, h, err)
		}
	}
}

func TestLongPollCanceled(t *testing.T) {
	t.Parallel()
	s, _, clk := newFollowed(t)
	head := publish(t, s, "rules", "v1")
	done := make(chan struct{})
	h := revisions.Handler(s, byHeader, revisions.WithWaitClock(clk))
	url := serve(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(done)
		h.ServeHTTP(w, r)
	}))
	ctx, cancel := context.WithCancel(t.Context())
	out := start(ctx, newClient(t, url, "a", revisions.WithWait(time.Minute)).Loader("rules"), head)
	await(t, clk)
	cancel()
	if l := <-out; !errors.Is(l.err, context.Canceled) {
		t.Fatalf("got %+v", l)
	}
	<-done // the handler has let go without the clock moving
}

// Past the limit of waiting requests, and with long polling off, the answer
// comes at once.
func TestLongPollLimits(t *testing.T) {
	t.Parallel()
	s, _, clk := newFollowed(t)
	head := publish(t, s, "rules", "v1")
	for name, opt := range map[string]revisions.HandlerOption{
		"no slot": revisions.WithMaxWaiting(0),
		"no wait": revisions.WithMaxWait(0),
	} {
		url := serve(t, revisions.Handler(s, byHeader, revisions.WithWaitClock(clk), opt))
		_, _, err := newClient(t, url, "a", revisions.WithWait(time.Hour)).Loader("rules")(t.Context(), head)
		if !errors.Is(err, revisions.ErrUnchanged) {
			t.Errorf("%s: %v", name, err)
		}
	}
	url := serve(t, revisions.Handler(s, byHeader, revisions.WithWaitClock(clk), revisions.WithMaxWaiting(1)))
	load := newClient(t, url, "a", revisions.WithWait(time.Hour)).Loader("rules")
	first := start(t.Context(), load, head)
	await(t, clk)
	if _, _, err := load(t.Context(), head); !errors.Is(err, revisions.ErrUnchanged) {
		t.Fatalf("second: %v", err)
	}
	held(t, first)
	next := publish(t, s, "rules", "v2")
	if l := <-first; l.h != next {
		t.Fatalf("got %+v", l)
	}
}

// Long polls, reports, wake-ups and activations at the same time, for the race
// detector.
func TestFollowConcurrently(t *testing.T) {
	t.Parallel()
	s, _, _ := newFollowed(t)
	publish(t, s, "rules", "v1")
	url := serve(t, revisions.Handler(s, byHeader, revisions.WithRecheckInterval(time.Millisecond)))
	const last = 5
	var wg sync.WaitGroup
	for _, id := range []string{"a", "b", "c"} {
		c := newClient(t, url, id, revisions.WithWait(time.Second))
		wg.Go(func() {
			load := c.Loader("rules")
			var have revisions.Head
			for have.Sequence < last {
				_, h, err := load(t.Context(), have)
				switch {
				case errors.Is(err, revisions.ErrUnchanged):
					continue
				case err != nil:
					t.Error(err)
					return
				}
				have = h
				s.Wake("rules")
				if err := c.Report(t.Context(), serving("", have)); err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	for range last - 1 {
		publish(t, s, "rules", "next")
	}
	wg.Wait()
	wantGroups(t, s, "rules", last, groups{applied: "a,b,c"})
}

func TestHandlerRefuses(t *testing.T) {
	t.Parallel()
	s, _, _ := newFollowed(t)
	publish(t, s, "rules", "v1")
	var asked sync.Map
	h := revisions.Handler(s, func(r *http.Request) (string, error) {
		asked.Store(r.Header.Get("X-Case"), true)
		return "a", nil
	})
	valid := `{"sequence":0,"digest":"","pending":0,"max_age_ms":1000}`
	tests := []struct {
		name, method, query, contentType, body string
		status                                 int
		asks                                   bool
	}{
		{name: "method", method: http.MethodDelete, query: "name=rules", status: 405},
		{name: "no name", method: http.MethodGet, query: "", status: 400},
		{name: "bad name", method: http.MethodGet, query: "name=a+b", status: 400},
		{name: "two names", method: http.MethodGet, query: "name=rules&name=other", status: 400},
		{name: "bad escape", method: http.MethodGet, query: "name=rules&x=%zz", status: 400},
		{name: "long query", method: http.MethodGet, query: "name=rules&x=" + strings.Repeat("a", 2000), status: 400},
		{name: "bad sequence", method: http.MethodGet, query: "name=rules&sequence=-1", status: 400},
		{name: "bad digest", method: http.MethodGet, query: "name=rules&digest=x", status: 400},
		{name: "bad wait", method: http.MethodGet, query: "name=rules&wait=soon", status: 400},
		{name: "negative wait", method: http.MethodGet, query: "name=rules&wait=-1s", status: 400},
		{name: "read", method: http.MethodGet, query: "name=rules", status: 200, asks: true},
		{name: "report", method: http.MethodPost, query: "name=rules", contentType: "application/json; charset=utf-8", body: valid, status: 204, asks: true},
		{name: "form", method: http.MethodPost, query: "name=rules", contentType: "text/plain", body: valid, status: 415, asks: true},
		{name: "not JSON", method: http.MethodPost, query: "name=rules", contentType: "application/json", body: "{", status: 400, asks: true},
		{name: "null", method: http.MethodPost, query: "name=rules", contentType: "application/json", body: "null", status: 400, asks: true},
		{name: "two reports", method: http.MethodPost, query: "name=rules", contentType: "application/json", body: valid + valid, status: 400, asks: true},
		{name: "huge", method: http.MethodPost, query: "name=rules", contentType: "application/json", body: `{"error":"` + strings.Repeat("a", 10000) + `"}`, status: 400, asks: true},
		{name: "huge age", method: http.MethodPost, query: "name=rules", contentType: "application/json", body: `{"max_age_ms":9223372036854775807}`, status: 400, asks: true},
		{name: "long body", method: http.MethodPost, query: "name=rules", contentType: "application/json", body: `{"max_age_ms":1000,"x":"` + strings.Repeat("a", 10000) + `"}`, status: 400, asks: true},
		{name: "negative age", method: http.MethodPost, query: "name=rules", contentType: "application/json", body: `{"max_age_ms":-9223372036854775808}`, status: 400, asks: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := httptest.NewRequestWithContext(t.Context(), tt.method, "/?"+tt.query, strings.NewReader(tt.body))
			r.Header.Set("X-Case", tt.name)
			r.Header.Set("Content-Type", tt.contentType)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != tt.status || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("status %d, want %d: %s", w.Code, tt.status, w.Body)
			}
			if _, ok := asked.Load(tt.name); ok != tt.asks {
				t.Fatalf("authorize called: %t", ok)
			}
		})
	}
}

func TestHandlerMisconfigured(t *testing.T) {
	t.Parallel()
	s, _, _ := newFollowed(t)
	publish(t, s, "rules", "v1")
	tests := map[string]http.Handler{
		"nil authorize": revisions.Handler(s, nil),
		"nil store":     revisions.Handler(nil, byHeader),
		"wait":          revisions.Handler(s, byHeader, revisions.WithMaxWait(-1)),
		"recheck":       revisions.Handler(s, byHeader, revisions.WithRecheckInterval(0)),
		"waiting":       revisions.Handler(s, byHeader, revisions.WithMaxWaiting(-1)),
		"clock":         revisions.Handler(s, byHeader, revisions.WithWaitClock(nil)),
	}
	for name, h := range tests {
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			r := httptest.NewRequestWithContext(t.Context(), method, "/?name=rules", nil)
			r.Header.Set("X-Follower", "a")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != http.StatusInternalServerError || strings.Contains(w.Body.String(), "v1") {
				t.Errorf("%s %s: %d %s", name, method, w.Code, w.Body)
			}
		}
	}
}

func TestHandlerLogsFailures(t *testing.T) {
	t.Parallel()
	s, db, _ := newFollowed(t)
	publish(t, s, "rules", "v1")
	var log bytes.Buffer
	url := serve(t, revisions.Handler(s, byHeader, nil, revisions.WithLogger(nil),
		revisions.WithLogger(slog.New(slog.NewTextHandler(&log, nil)))))
	exec(t, db, "DELETE FROM revisions")
	exec(t, db, "DROP TABLE revision_followers")
	c := newClient(t, url, "a")
	_, _, err := c.Loader("rules")(t.Context(), revisions.Head{})
	if !errors.Is(err, revisions.ErrResponse) || strings.Contains(err.Error(), "corrupt") {
		t.Fatalf("load: %v", err)
	}
	f := revisions.Follower{Name: "rules", MaxAge: time.Second}
	if err := c.Report(t.Context(), f); !errors.Is(err, revisions.ErrResponse) {
		t.Fatalf("report: %v", err)
	}
	if got := log.String(); !strings.Contains(got, "corrupt") || !strings.Contains(got, "revision_followers") {
		t.Fatalf("log: %s", got)
	}
}

func TestClientReport(t *testing.T) {
	t.Parallel()
	s, _, _ := newFollowed(t, revisions.WithMaxFollowers(1))
	url := serve(t, revisions.Handler(s, byHeader))
	ctx := t.Context()
	head := publish(t, s, "rules", "v1")
	f := serving("", head)
	f.MaxAge, f.Error = time.Microsecond, strings.Repeat("é", 600)+"\xff"
	if err := newClient(t, url, "a").Report(ctx, f); err != nil {
		t.Fatal(err)
	}
	c := wantGroups(t, s, "rules", head.Sequence, groups{applied: "a"})
	got := c.Applied[0]
	if got.Error != strings.Repeat("é", 512) || got.MaxAge != time.Millisecond {
		t.Fatalf("stored %d bytes of error, age %s", len(got.Error), got.MaxAge)
	}
	if err := newClient(t, url, "b").Report(ctx, f); !errors.Is(err, revisions.ErrFollowerLimit) {
		t.Fatalf("limit: %v", err)
	}
	a := newClient(t, url, "a")
	f.Error, f.MaxAge = "", 0
	if err := a.Report(ctx, f); !errors.Is(err, revisions.ErrInvalidOption) {
		t.Fatalf("no age: %v", err)
	}
	f.Name = "a b"
	if err := a.Report(ctx, f); !errors.Is(err, revisions.ErrInvalidOption) {
		t.Fatalf("name: %v", err)
	}
	if _, _, err := a.Loader("a b")(ctx, revisions.Head{}); !errors.Is(err, revisions.ErrInvalidOption) {
		t.Fatalf("loader name: %v", err)
	}
}

// answer is a server that is not a Handler, or a broken one.
func answer(status int, header map[string]string, body string) http.RoundTripper {
	return roundTrip(func(*http.Request) (*http.Response, error) {
		h := http.Header{}
		for k, v := range header {
			h.Set(k, v)
		}
		return &http.Response{StatusCode: status, Header: h, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestClientRefusesAnswers(t *testing.T) {
	t.Parallel()
	const digest = "sha256:2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824" // "hello"
	snapshot := func(name string, number, sequence int, digest string) string {
		return `{"name":"` + name + `","number":` + strconv.Itoa(number) + `,"sequence":` + strconv.Itoa(sequence) +
			`,"digest":"` + digest + `","content":"aGVsbG8="}`
	}
	have := revisions.Head{Name: "rules", Number: 1, Sequence: 3, Digest: digest}
	tests := []struct {
		name   string
		status int
		header map[string]string
		body   string
		have   revisions.Head
		want   error
	}{
		{name: "bare 204", status: 204, have: have, want: revisions.ErrResponse},
		{name: "204 for another", status: 204, header: map[string]string{"Revisions-Unchanged": "2 " + digest}, have: have, want: revisions.ErrResponse},
		{name: "204 holding nothing", status: 204, header: map[string]string{"Revisions-Unchanged": "0 "}, want: revisions.ErrResponse},
		{name: "same snapshot", status: 200, body: snapshot("rules", 1, 3, digest), have: have, want: revisions.ErrUnchanged},
		{name: "older", status: 200, body: snapshot("rules", 1, 2, digest), have: have, want: revisions.ErrRegressed},
		{name: "wrong content", status: 200, body: snapshot("rules", 1, 4, "sha256:00"), have: have, want: revisions.ErrCorrupt},
		{name: "another name", status: 200, body: snapshot("other", 1, 4, digest), want: revisions.ErrResponse},
		{name: "no number", status: 200, body: snapshot("rules", 0, 4, digest), want: revisions.ErrResponse},
		{name: "no sequence", status: 200, body: snapshot("rules", 1, 0, digest), want: revisions.ErrResponse},
		{name: "not JSON", status: 200, body: "<html>", want: revisions.ErrResponse},
		{name: "sequence no store has", status: 200, body: `{"name":"rules","number":1,"sequence":9223372036854775808,"digest":"` + digest + `","content":"aGVsbG8="}`, have: have, want: revisions.ErrResponse},
		{name: "plain 404", status: 404, body: "not found", have: have, want: revisions.ErrResponse},
		{name: "redirect", status: 302, header: map[string]string{"Location": "http://elsewhere.invalid/"}, want: revisions.ErrResponse},
		{name: "unauthorized", status: 401, want: revisions.ErrForbidden},
		{name: "rate limit of a proxy", status: 429, want: revisions.ErrResponse},
		{name: "too large", status: 200, body: strings.Repeat(" ", 5000), want: revisions.ErrTooLarge},
		{name: "content too large", status: 200, body: `{"name":"rules","number":1,"sequence":4,"content":"` + strings.Repeat("A", 16) + `"}`, want: revisions.ErrTooLarge},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			hc := &http.Client{Transport: answer(tt.status, tt.header, tt.body)}
			c, err := revisions.NewClient("https://example.com", hc, nil, revisions.WithMaxDocumentSize(8))
			if err != nil {
				t.Fatal(err)
			}
			r, h, err := c.Loader("rules")(t.Context(), tt.have)
			if !errors.Is(err, tt.want) || r.Content != nil || h != (revisions.Head{}) {
				t.Fatalf("got %+v, %v; want %v", r, err, tt.want)
			}
		})
	}
	t.Run("report", func(t *testing.T) {
		t.Parallel()
		for _, status := range []int{200, 204, 500} {
			c, err := revisions.NewClient("https://example.com", &http.Client{Transport: answer(status, nil, "")})
			if err != nil {
				t.Fatal(err)
			}
			if err := c.Report(t.Context(), revisions.Follower{Name: "rules"}); !errors.Is(err, revisions.ErrResponse) {
				t.Errorf("%d: %v", status, err)
			}
		}
	})
}

func TestNewClientArguments(t *testing.T) {
	t.Parallel()
	for _, u := range []string{
		"", "example.com", "/path", "ftp://example.com", "http://", "http://user:pw@example.com",
		"http://example.com?a=1", "http://example.com?", "http://example.com#x", "http://[::1",
	} {
		_, err := revisions.NewClient(u, nil)
		if !errors.Is(err, revisions.ErrInvalidOption) || strings.Contains(err.Error(), "pw@") {
			t.Errorf("%q: %v", u, err)
		}
	}
	for name, opt := range map[string]revisions.ClientOption{
		"wait": revisions.WithWait(-1),
		"size": revisions.WithMaxDocumentSize(0),
		"huge": revisions.WithMaxDocumentSize(1<<30 + 1),
	} {
		if _, err := revisions.NewClient("http://example.com", nil, opt); !errors.Is(err, revisions.ErrInvalidOption) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestClientUnreachable(t *testing.T) {
	t.Parallel()
	errDown := errors.New("down")
	c, err := revisions.NewClient("http://example.com", &http.Client{Transport: roundTrip(func(*http.Request) (*http.Response, error) {
		return nil, errDown
	})})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.Loader("rules")(t.Context(), revisions.Head{}); !errors.Is(err, errDown) {
		t.Fatal(err)
	}
	if err := c.Report(t.Context(), revisions.Follower{Name: "rules"}); !errors.Is(err, errDown) {
		t.Fatal(err)
	}
}
