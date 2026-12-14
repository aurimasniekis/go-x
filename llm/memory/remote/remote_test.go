package remote_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/llm/memory"
	"github.com/aurimasniekis/go-x/llm/memory/remote"
)

// inProcess sends requests straight to a handler: no sockets.
type inProcess struct{ h http.Handler }

func (t inProcess) RoundTrip(r *http.Request) (*http.Response, error) {
	rec := httptest.NewRecorder()
	t.h.ServeHTTP(rec, r)
	return rec.Result(), nil
}

func allowAll(*http.Request, memory.Scope, remote.Access) error { return nil }

func newHandler(tb testing.TB, repo memory.Repository, auth remote.Authorizer, opts ...remote.HandlerOption) http.Handler {
	tb.Helper()
	h, err := remote.NewHandler(repo, auth, opts...)
	if err != nil {
		tb.Fatal(err)
	}
	return h
}

func setup(tb testing.TB, auth remote.Authorizer, opts ...remote.HandlerOption) (*memory.Store, *remote.Client) {
	tb.Helper()
	return setupStore(tb, nil, auth, opts...)
}

// setupStore is setup with options for the store.
func setupStore(tb testing.TB, storeOpts []memory.Option, auth remote.Authorizer, opts ...remote.HandlerOption) (*memory.Store, *remote.Client) {
	tb.Helper()
	m := memory.NewMemory()
	st, err := memory.New(m, m, storeOpts...)
	if err != nil {
		tb.Fatal(err)
	}
	h := newHandler(tb, st, auth, opts...)
	c, err := remote.NewClient("http://memory.example/api", remote.WithHTTPClient(&http.Client{
		Transport: inProcess{http.StripPrefix("/api", h)},
	}))
	if err != nil {
		tb.Fatal(err)
	}
	return st, c
}

func TestRemoteSessions(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, c := setup(t, allowAll)
	sc := memory.MustParseScope("project/demo")
	if _, err := st.Commit(ctx, sc, "", []memory.Change{{Op: memory.OpPut, Path: "a.md", Data: []byte("a\n")}}, memory.Meta{}); err != nil {
		t.Fatal(err)
	}
	sessions := make([]*memory.Session, 6)
	for i := range sessions {
		s, err := memory.OpenSession(ctx, c, memory.SessionSpec{ID: "remote-" + string(rune('a'+i)), Mounts: []memory.Mount{{Scope: sc, Write: true}}})
		if err != nil {
			t.Fatal(err)
		}
		n, err := s.Read(sc, "a.md")
		if err != nil {
			t.Fatal(err)
		}
		n.Body += "line " + string(rune('a'+i)) + "\n"
		if err := s.Write(sc, n); err != nil {
			t.Fatal(err)
		}
		sessions[i] = s
	}
	var wg sync.WaitGroup
	for _, s := range sessions {
		wg.Go(func() {
			if _, err := s.Commit(ctx, "remote"); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	snap, err := st.Collection(sc).Snapshot(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Files) != 6 { // a.md and five siblings
		t.Fatalf("files after remote commits: %+v", snap.Files)
	}
}

func TestRemoteStrictSessions(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, c := setupStore(t, []memory.Option{memory.WithRejectStale()}, allowAll)
	sc := memory.MustParseScope("project/demo")
	if _, err := st.Commit(ctx, sc, "", []memory.Change{{Op: memory.OpPut, Path: "a.md", Data: []byte("a\n")}}, memory.Meta{}); err != nil {
		t.Fatal(err)
	}
	sessions := make([]*memory.Session, 6)
	for i := range sessions {
		s, err := memory.OpenSession(ctx, c, memory.SessionSpec{ID: "remote-" + string(rune('a'+i)), Mounts: []memory.Mount{{Scope: sc, Write: true}}})
		if err != nil {
			t.Fatal(err)
		}
		n, err := s.Read(sc, "a.md")
		if err != nil {
			t.Fatal(err)
		}
		n.Body += "line " + string(rune('a'+i)) + "\n"
		if err := s.Write(sc, n); err != nil {
			t.Fatal(err)
		}
		sessions[i] = s
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	var won, lost int
	for _, s := range sessions {
		wg.Go(func() {
			_, err := s.Commit(ctx, "remote")
			mu.Lock()
			defer mu.Unlock()
			switch ce, ok := errors.AsType[*memory.ConflictError](err); {
			case err == nil:
				won++
			case errors.Is(err, memory.ErrConflict) && ok && len(ce.Conflicts) == 1 && ce.Conflicts[0].Path == "a.md" && ce.Revision != "":
				lost++
			default:
				t.Error(err)
			}
		})
	}
	wg.Wait()
	// All six wrote from the same base: one wins, the others are rejected
	// with the conflict (and the current version) carried over the wire.
	if won != 1 || lost != 5 {
		t.Fatalf("won %d, lost %d; want 1 and 5", won, lost)
	}
	snap, err := st.Collection(sc).Snapshot(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Files) != 1 { // no sibling notes
		t.Fatalf("files after remote commits: %+v", snap.Files)
	}
}

func TestRemoteErrors(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	denied := errors.New("no")
	auth := func(r *http.Request, sc memory.Scope, a remote.Access) error {
		switch {
		case r.Header.Get("Authorization") == "":
			return apperr.ErrUnauthenticated
		case a >= remote.AccessWrite && sc.String() == "read/only", a == remote.AccessPolicy:
			return denied
		}
		return nil
	}
	_, c := setup(t, auth, remote.WithMaxBodyBytes(1<<10))
	_, err := c.Checkout(ctx, memory.MustParseScope("a"), "", nil)
	if !errors.Is(err, apperr.ErrUnauthenticated) {
		t.Fatalf("no credentials: %v", err)
	}
	authed2, err := remote.NewClient("http://x.example", remote.WithHTTPClient(&http.Client{Transport: inProcess{newHandler(t, mustStore(t), auth, remote.WithMaxBodyBytes(1<<10))}}),
		remote.WithRequestEditor(func(r *http.Request) error { r.Header.Set("Authorization", "Bearer test"); return nil }))
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name  string
		scope string
		ch    memory.Change
		meta  memory.Meta
		want  error
	}{
		{"forbidden", "read/only", memory.Change{Op: memory.OpPut, Path: "a.md", Data: []byte("x")}, memory.Meta{}, apperr.ErrForbidden},
		{"policy right", "demo", memory.Change{Op: memory.OpPut, Path: ".memory/policy.json", Data: []byte("{}")}, memory.Meta{Policy: true}, apperr.ErrForbidden},
		{"path", "demo", memory.Change{Op: memory.OpPut, Path: ".claude/x.md", Data: []byte("x")}, memory.Meta{}, memory.ErrForbiddenPath},
		{"too large", "demo", memory.Change{Op: memory.OpPut, Path: "a.md", Data: []byte(strings.Repeat("x", 2<<10))}, memory.Meta{}, memory.ErrTooLarge},
		{"invalid scope", "Bad", memory.Change{Op: memory.OpPut, Path: "a.md", Data: []byte("x")}, memory.Meta{}, memory.ErrInvalidScope},
		{"invalid content", "demo", memory.Change{Op: memory.OpPut, Path: "a.md", Data: []byte{0xff, 0xfe}}, memory.Meta{}, memory.ErrInvalidContent},
		{"invalid option", "demo", memory.Change{Op: "rename", Path: "a.md"}, memory.Meta{}, memory.ErrInvalidOption},
	}
	for _, tt := range tests {
		sc := memory.Scope(strings.Split(tt.scope, "/"))
		_, err := authed2.Commit(ctx, sc, "", []memory.Change{tt.ch}, tt.meta)
		if !errors.Is(err, tt.want) {
			t.Errorf("%s: %v, want %v", tt.name, err, tt.want)
		}
	}
	if _, err := authed2.Checkout(ctx, memory.MustParseScope("demo"), strings.Repeat("0", 64), nil); !errors.Is(err, memory.ErrNotFound) {
		t.Errorf("missing revision: %v", err)
	}
}

func mustStore(tb testing.TB) *memory.Store {
	tb.Helper()
	m := memory.NewMemory()
	st, err := memory.New(m, m)
	if err != nil {
		tb.Fatal(err)
	}
	return st
}

func TestNewClientValidates(t *testing.T) {
	t.Parallel()
	for _, u := range []string{"", "ftp://x", "http://", "::"} {
		if _, err := remote.NewClient(u); !errors.Is(err, memory.ErrInvalidOption) {
			t.Errorf("NewClient(%q) = %v", u, err)
		}
	}
}

// TestRemoteMeta checks that the policy right is asked for separately and
// that WithMeta can stamp the author.
func TestRemoteMeta(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	var asked []remote.Access
	var mu sync.Mutex
	auth := func(_ *http.Request, _ memory.Scope, a remote.Access) error {
		mu.Lock()
		defer mu.Unlock()
		asked = append(asked, a)
		return nil
	}
	stamp := remote.WithMeta(func(r *http.Request, _ memory.Scope, m *memory.Meta) error {
		m.Author = r.Header.Get("X-Caller")
		return nil
	})
	st, _ := setup(t, auth)
	c, err := remote.NewClient("http://x.example", remote.WithHTTPClient(&http.Client{Transport: inProcess{newHandler(t, st, auth, stamp)}}),
		remote.WithRequestEditor(func(r *http.Request) error { r.Header.Set("X-Caller", "alice"); return nil }))
	if err != nil {
		t.Fatal(err)
	}
	sc := memory.MustParseScope("demo")
	res, err := c.Commit(ctx, sc, "", []memory.Change{{Op: memory.OpPut, Path: ".memory/policy.json", Data: []byte("{}")}},
		memory.Meta{Policy: true, Author: "someone-else"})
	if err != nil {
		t.Fatal(err)
	}
	rev, err := st.Collection(sc).Revision(ctx, res.Revision)
	if err != nil || rev.Author != "alice" {
		t.Fatalf("author = %q, %v; want the stamped caller", rev.Author, err)
	}
	if len(asked) != 2 || asked[0] != remote.AccessWrite || asked[1] != remote.AccessPolicy {
		t.Fatalf("access asked = %v, want [write policy]", asked)
	}
	if remote.AccessRead.String() != "read" || remote.Access(9).String() != "access(9)" {
		t.Fatal("Access.String")
	}
	deny := remote.WithMeta(func(*http.Request, memory.Scope, *memory.Meta) error { return errors.New("no") })
	c2, err := remote.NewClient("http://x.example", remote.WithHTTPClient(&http.Client{Transport: inProcess{newHandler(t, st, auth, deny)}}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c2.Commit(ctx, sc, "", []memory.Change{{Op: memory.OpPut, Path: "a.md", Data: []byte("a")}}, memory.Meta{}); !errors.Is(err, apperr.ErrForbidden) {
		t.Fatalf("denied by WithMeta: %v", err)
	}
	// A MetaFunc that turns Policy on does not skip the policy check.
	writeOnly := func(_ *http.Request, _ memory.Scope, a remote.Access) error {
		if a == remote.AccessPolicy {
			return errors.New("no policy access")
		}
		return nil
	}
	setPolicy := remote.WithMeta(func(_ *http.Request, _ memory.Scope, m *memory.Meta) error {
		m.Policy = true
		return nil
	})
	c3, err := remote.NewClient("http://x.example", remote.WithHTTPClient(&http.Client{Transport: inProcess{newHandler(t, st, writeOnly, setPolicy)}}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c3.Commit(ctx, sc, "", []memory.Change{{Op: memory.OpPut, Path: ".memory/x.json", Data: []byte("{}")}}, memory.Meta{}); !errors.Is(err, apperr.ErrForbidden) {
		t.Fatalf("policy turned on by WithMeta: %v, want forbidden", err)
	}
	if _, err := st.Collection(sc).ReadFile(ctx, "", ".memory/x.json"); !errors.Is(err, memory.ErrNotFound) {
		t.Fatalf("policy file written: %v", err)
	}
}

// TestClientHardening checks that redirects are not followed (credentials
// would go to the new host) and that checkout content is verified.
func TestClientHardening(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	var leaked bool
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/checkout", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/elsewhere/checkout", http.StatusTemporaryRedirect)
	})
	mux.HandleFunc("/elsewhere/", func(w http.ResponseWriter, r *http.Request) {
		leaked = r.Header.Get("X-Api-Key") != ""
	})
	mux.HandleFunc("POST /bad/checkout", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"revision":"","files":[{"path":"a.md","blob":"` + strings.Repeat("0", 64) + `","size":1,"data":"eA=="}]}`))
	})
	hc := &http.Client{Transport: inProcess{mux}}
	c, err := remote.NewClient("http://memory.example/api", remote.WithHTTPClient(hc),
		remote.WithRequestEditor(func(r *http.Request) error { r.Header.Set("X-Api-Key", "k"); return nil }))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Checkout(ctx, memory.MustParseScope("demo"), "", nil); err == nil || leaked {
		t.Fatalf("redirect: err %v, credentials sent to the new location: %v", err, leaked)
	}
	if hc.CheckRedirect != nil {
		t.Fatal("NewClient changed the caller's http.Client")
	}
	bad, err := remote.NewClient("http://memory.example/bad", remote.WithHTTPClient(hc))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bad.Checkout(ctx, memory.MustParseScope("demo"), "", nil); !errors.Is(err, memory.ErrCorrupt) {
		t.Fatalf("content not matching its hash: %v, want ErrCorrupt", err)
	}
}

// TestClientBare409: a 409 without the conflict body (a proxy's, say) is not a
// *ConflictError, so a retry loop cannot start from an empty revision.
func TestClientBare409(t *testing.T) {
	t.Parallel()
	mux := http.NewServeMux()
	mux.HandleFunc("POST /bare/commit", func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "conflict", http.StatusConflict)
	})
	c, err := remote.NewClient("http://memory.example/bare", remote.WithHTTPClient(&http.Client{Transport: inProcess{mux}}))
	if err != nil {
		t.Fatal(err)
	}
	_, err = c.Commit(t.Context(), memory.MustParseScope("demo"), "", []memory.Change{{Op: memory.OpPut, Path: "a.md", Data: []byte("x\n")}}, memory.Meta{})
	if err == nil {
		t.Fatal("no error")
	}
	if _, ok := errors.AsType[*memory.ConflictError](err); ok || errors.Is(err, memory.ErrConflict) {
		t.Fatalf("bare 409 became a conflict error: %v", err)
	}
}

func TestNewHandlerValidates(t *testing.T) {
	t.Parallel()
	if _, err := remote.NewHandler(nil, allowAll); !errors.Is(err, memory.ErrInvalidOption) {
		t.Errorf("nil repository: %v", err)
	}
	if _, err := remote.NewHandler(mustStore(t), nil); !errors.Is(err, memory.ErrInvalidOption) {
		t.Errorf("nil authorizer: %v", err)
	}
	if _, err := remote.NewHandler(mustStore(t), allowAll, remote.WithMaxBodyBytes(0)); !errors.Is(err, memory.ErrInvalidOption) {
		t.Errorf("zero body limit: %v", err)
	}
}
