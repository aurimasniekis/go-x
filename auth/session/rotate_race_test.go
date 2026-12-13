package session_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/aurimasniekis/go-x/auth/session"
)

// barrierStore holds the first n ByDigest calls until all n have
// arrived, so that n callers all see the session as valid.
type barrierStore struct {
	session.Store
	n       int32
	arrived atomic.Int32
	release chan struct{}
}

func (b *barrierStore) ByDigest(ctx context.Context, d []byte) (session.Session, []byte, error) {
	s, sec, err := b.Store.ByDigest(ctx, d)
	if b.arrived.Add(1) <= b.n {
		if b.arrived.Load() == b.n {
			close(b.release)
		}
		<-b.release
	}
	return s, sec, err
}

func TestRotateConcurrentOneWinner(t *testing.T) {
	t.Parallel()
	const n = 8
	mem := session.NewMemoryStore()
	bs := &barrierStore{Store: mem, n: n, release: make(chan struct{})}
	e := newEnv(t)
	m, err := session.NewManager(bs, session.WithClock(e.clock.Now))
	if err != nil {
		t.Fatal(err)
	}
	tok, _, err := m.Create(t.Context(), session.CreateInput{UserID: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	bs.arrived.Store(0) // Create does not call ByDigest, but be explicit.

	type result struct {
		tok string
		err error
	}
	res := make([]result, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			res[i].tok, _, res[i].err = m.Rotate(context.Background(), tok, session.RotateInput{})
		})
	}
	wg.Wait()

	winners := 0
	for _, r := range res {
		switch {
		case r.err == nil:
			winners++
		case !errors.Is(r.err, session.ErrUnauthorized):
			t.Errorf("losing Rotate = %v, want ErrUnauthorized", r.err)
		}
	}
	if winners != 1 {
		t.Fatalf("%d Rotate calls succeeded, want exactly 1", winners)
	}
	list, err := m.List(t.Context(), "alice")
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 {
		t.Errorf("%d active sessions after concurrent Rotate, want 1", len(list))
	}
}
