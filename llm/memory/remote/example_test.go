package remote_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/aurimasniekis/go-x/llm/memory"
	"github.com/aurimasniekis/go-x/llm/memory/remote"
)

// A host serves its store; an agent elsewhere opens an ordinary session over
// the client. (The example routes requests in-process instead of over a
// network.)
func Example() {
	ctx := context.Background()
	m := memory.NewMemory()
	store, _ := memory.New(m, m)

	auth := func(r *http.Request, scope memory.Scope, access remote.Access) error {
		if r.Header.Get("Authorization") != "Bearer agent-key" {
			return errors.New("unknown caller")
		}
		if access == remote.AccessPolicy {
			return errors.New("agents may not change policy files")
		}
		return nil
	}
	// The history records the authenticated caller, not what the client
	// claims.
	stampAuthor := remote.WithMeta(func(r *http.Request, scope memory.Scope, m *memory.Meta) error {
		m.Author = "agent"
		return nil
	})
	handler, err := remote.NewHandler(store, auth, stampAuthor)
	if err != nil {
		panic(err)
	}

	client, err := remote.NewClient("https://memory.example/api",
		remote.WithHTTPClient(&http.Client{Transport: inProcess{http.StripPrefix("/api", handler)}}),
		remote.WithRequestEditor(func(r *http.Request) error {
			r.Header.Set("Authorization", "Bearer agent-key")
			return nil
		}))
	if err != nil {
		panic(err)
	}
	scope := memory.MustParseScope("agent/alice")
	s, err := memory.OpenSession(ctx, client, memory.SessionSpec{ID: "remote-run", Mounts: []memory.Mount{{Scope: scope, Write: true}}})
	if err != nil {
		panic(err)
	}
	_ = s.Write(scope, &memory.Note{Path: "a.md", Body: "remembered remotely\n"})
	if _, err := s.Commit(ctx, "idle"); err != nil {
		panic(err)
	}
	data, _ := store.Collection(scope).ReadFile(ctx, "", "a.md")
	fmt.Print(string(data))
	// Output: remembered remotely
}
