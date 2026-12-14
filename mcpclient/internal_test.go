package mcpclient

import (
	"context"
	"errors"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestLimitFlagExplainsOneFailure(t *testing.T) {
	t.Parallel()
	lt := &limitTransport{}
	s := &session{tr: &httpTransport{lt: lt}}
	boom := errors.New("boom")
	lt.hit.Store(true)
	if err := s.classify(boom); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("first failure = %v, want ErrTooLarge", err)
	}
	if err := s.classify(boom); errors.Is(err, ErrTooLarge) {
		t.Fatalf("later failure = %v, must not be ErrTooLarge", err)
	}
}

func TestSlotsAreForgottenWhenIdle(t *testing.T) {
	t.Parallel()
	p, err := NewPool(func(context.Context, Server) (mcp.Transport, error) { return nil, errors.New("unused") })
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"a", "b", "c"} {
		release, err := p.slot(t.Context(), Server{ID: id})
		if err != nil {
			t.Fatal(err)
		}
		release()
	}
	p.mu.Lock()
	n := len(p.slots)
	p.mu.Unlock()
	if n != 0 {
		t.Fatalf("slots = %d, want 0", n)
	}
}
