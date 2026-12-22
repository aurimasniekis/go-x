package oauthtest

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/oauth"
)

// ClientUpdateHooker is an optional interface of a store given to [Run],
// usually a test-only method or wrapper. It lets the suite force two client
// updates to overlap, so that a store that is not atomic fails every run
// rather than now and then.
//
// SetClientUpdateHook makes RotateClientSecret and MarkClientUsed, and
// UpdateClient of an [oauth.ManagedClientStore] if it reads before it writes,
// call hook
// after they have read the client and before they write it, inside whatever
// lock or transaction protects the two. A nil hook removes it. The hook may
// block: an atomic store keeps the other update waiting until it returns. It
// is set while no update runs, but may be called concurrently.
type ClientUpdateHooker interface {
	SetClientUpdateHook(hook func())
}

// overlapWait is how long an update is held open for a second one to overtake
// it. An atomic store makes the second one wait, so this is what such a store
// costs per scenario; nothing is asserted about time.
const overlapWait = time.Second

var (
	errNotHooked  = errors.New("oauthtest: the store never called the client update hook")
	errLostUpdate = errors.New("oauthtest: an update was lost")
)

// hookedStore is a store whose client updates can be interrupted.
type hookedStore interface {
	oauth.ClientSecretStore
	ClientUpdateHooker
	PutClient(ctx context.Context, c oauth.Client) error
	Client(ctx context.Context, id string) (oauth.Client, error)
}

// interrupt runs first and, between its read and its write, starts second. It
// returns when both have finished.
func interrupt(st ClientUpdateHooker, first, second func() error) error {
	var (
		once      sync.Once
		secondErr error
		done      = make(chan struct{})
		called    bool
	)
	st.SetClientUpdateHook(func() {
		mine := false
		once.Do(func() { mine, called = true, true })
		if !mine {
			return // the second update's own call
		}
		go func() {
			defer close(done)
			secondErr = second()
		}()
		select {
		case <-done:
		case <-time.After(overlapWait):
		}
	})
	err := first()
	// No further call may start a second update after this.
	once.Do(func() {})
	if called {
		<-done
	}
	st.SetClientUpdateHook(nil)
	switch {
	case err != nil:
		return err
	case !called:
		return errNotHooked
	}
	return secondErr
}

// checkInterleaved overlaps a rotation with another rotation and a use being
// recorded, both ways round, and checks that no update is lost.
func checkInterleaved(ctx context.Context, st hookedStore) error {
	until, used := base.Add(time.Hour), base.Add(time.Minute)
	rotate := func(id, digest string) func() error {
		return func() error { return st.RotateClientSecret(ctx, id, []byte(digest), until) }
	}
	mark := func(id string) func() error {
		return func() error { return st.MarkClientUsed(ctx, id, used) }
	}
	both := func(a, b func() error) func() error {
		return func() error { return errors.Join(a(), b()) }
	}
	for i, sc := range []struct {
		name          string
		first, second func(id string) func() error
		// Either rotation may come last where the first update is a
		// rotation: a store that retries on a conflict applies it after
		// the second.
		anyOrder bool
	}{
		{
			"a rotation overtaken by another rotation and a use",
			func(id string) func() error { return rotate(id, "a") },
			func(id string) func() error { return both(rotate(id, "b"), mark(id)) },
			true,
		},
		{
			"a use overtaken by two rotations",
			mark,
			func(id string) func() error { return both(rotate(id, "a"), rotate(id, "b")) },
			false,
		},
	} {
		c := confidentialClient()
		c.ID = client(i, base).ID
		if err := st.PutClient(ctx, c); err != nil {
			return fmt.Errorf("%s: %w", sc.name, err)
		}
		if err := interrupt(st, sc.first(c.ID), sc.second(c.ID)); err != nil {
			return fmt.Errorf("%s: %w", sc.name, err)
		}
		got, err := st.Client(ctx, c.ID)
		if err != nil {
			return fmt.Errorf("%s: %w", sc.name, err)
		}
		inOrder := func(old, current string) bool {
			return string(got.OldSecretDigest) == old && string(got.SecretDigest) == current
		}
		if !inOrder("a", "b") && (!sc.anyOrder || !inOrder("b", "a")) {
			return fmt.Errorf("%w: %s: secret %q, old %q", errLostUpdate, sc.name, got.SecretDigest, got.OldSecretDigest)
		}
		if !got.LastUsedAt.Equal(used) {
			return fmt.Errorf("%w: %s: LastUsedAt = %v, want %v", errLostUpdate, sc.name, got.LastUsedAt, used)
		}
	}
	return nil
}

func (s suite[S]) clientUpdatesInterleaved(t *testing.T) {
	t.Helper()
	st, ok := s.secrets(t).(hookedStore)
	if !ok {
		t.Skip("the store does not implement oauthtest.ClientUpdateHooker")
	}
	if err := checkInterleaved(t.Context(), st); err != nil {
		t.Fatal(err)
	}
}
