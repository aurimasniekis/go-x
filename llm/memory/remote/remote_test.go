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

func allowAll(*http.Request, memory.Scope, bool) error { return nil }

func setup(tb testing.TB, auth remote.Authorizer, opts ...remote.HandlerOption) (*memory.Store, *remote.Client) {
	tb.Helper()
	m := memory.NewMemory()
	st, err := memory.New(m, m)
	if err != nil {
		tb.Fatal(err)
	}
	h := remote.NewHandler(st, auth, opts...)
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

func TestRemoteErrors(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	denied := errors.New("no")
	auth := func(r *http.Request, sc memory.Scope, write bool) error {
		switch {
		case r.Header.Get("Authorization") == "":
			return apperr.ErrUnauthenticated
		case write && sc.String() == "read/only":
			return denied
		}
		return nil
	}
	_, c := setup(t, auth, remote.WithMaxBodyBytes(1<<10))
	_, err := c.Checkout(ctx, memory.MustParseScope("a"), "", nil)
	if !errors.Is(err, apperr.ErrUnauthenticated) {
		t.Fatalf("no credentials: %v", err)
	}
	authed2, err := remote.NewClient("http://x.example", remote.WithHTTPClient(&http.Client{Transport: inProcess{remote.NewHandler(mustStore(t), auth, remote.WithMaxBodyBytes(1<<10))}}),
		remote.WithRequestEditor(func(r *http.Request) error { r.Header.Set("Authorization", "Bearer test"); return nil }))
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name  string
		scope string
		ch    memory.Change
		want  error
	}{
		{"forbidden", "read/only", memory.Change{Op: memory.OpPut, Path: "a.md", Data: []byte("x")}, apperr.ErrForbidden},
		{"path", "demo", memory.Change{Op: memory.OpPut, Path: ".claude/x.md", Data: []byte("x")}, memory.ErrForbiddenPath},
		{"too large", "demo", memory.Change{Op: memory.OpPut, Path: "a.md", Data: []byte(strings.Repeat("x", 2<<10))}, memory.ErrTooLarge},
		{"invalid scope", "Bad", memory.Change{Op: memory.OpPut, Path: "a.md", Data: []byte("x")}, memory.ErrInvalidOption},
	}
	for _, tt := range tests {
		sc := memory.Scope(strings.Split(tt.scope, "/"))
		_, err := authed2.Commit(ctx, sc, "", []memory.Change{tt.ch}, memory.Meta{})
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
