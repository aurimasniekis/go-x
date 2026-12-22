package oauthtest

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/oauth"
)

// hookStore is a minimal client store with the update hook. With atomic false
// it releases its lock between reading and writing.
type hookStore struct {
	// atomic holds a lock across read and write; optimistic instead checks
	// that nothing changed and starts over.
	atomic, optimistic, noHook bool

	update  sync.Mutex // held across read and write when atomic
	mu      sync.Mutex
	version int
	clients map[string]oauth.Client
	hook    func()
}

func (s *hookStore) SetClientUpdateHook(hook func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.hook = hook
}

func (s *hookStore) PutClient(_ context.Context, c oauth.Client) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.clients == nil {
		s.clients = map[string]oauth.Client{}
	}
	s.clients[c.ID] = c
	s.version++
	return nil
}

func (s *hookStore) Client(_ context.Context, id string) (oauth.Client, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.clients[id]
	if !ok {
		return c, oauth.ErrNotFound
	}
	return c, nil
}

func (s *hookStore) change(ctx context.Context, id string, f func(*oauth.Client)) error {
	if s.atomic {
		s.update.Lock()
		defer s.update.Unlock()
	}
	for {
		s.mu.Lock()
		c, ok := s.clients[id]
		version, hook := s.version, s.hook
		s.mu.Unlock()
		if !ok {
			return oauth.ErrNotFound
		}
		if hook != nil && !s.noHook {
			hook()
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		f(&c)
		s.mu.Lock()
		if s.optimistic && s.version != version {
			s.mu.Unlock()
			continue
		}
		s.clients[id] = c
		s.version++
		s.mu.Unlock()
		return nil
	}
}

func (s *hookStore) RotateClientSecret(ctx context.Context, id string, digest []byte, until time.Time) error {
	return s.change(ctx, id, func(c *oauth.Client) {
		c.OldSecretDigest, c.SecretDigest, c.OldSecretExpiresAt = c.SecretDigest, slices.Clone(digest), until
	})
}

func (s *hookStore) MarkClientUsed(ctx context.Context, id string, at time.Time) error {
	return s.change(ctx, id, func(c *oauth.Client) { c.LastUsedAt = at })
}

func TestCheckInterleaved(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		store *hookStore
		want  error
	}{
		"atomic":       {&hookStore{atomic: true}, nil},
		"optimistic":   {&hookStore{optimistic: true}, nil},
		"not atomic":   {&hookStore{}, errLostUpdate},
		"never hooked": {&hookStore{atomic: true, noHook: true}, errNotHooked},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := checkInterleaved(t.Context(), tc.store)
			if !errors.Is(err, tc.want) {
				t.Fatalf("checkInterleaved = %v, want %v", err, tc.want)
			}
		})
	}
}

func TestInterruptFailingUpdate(t *testing.T) {
	t.Parallel()
	st := &hookStore{}
	err := checkInterleaved(t.Context(), failingStore{st})
	if !errors.Is(err, oauth.ErrNotFound) {
		t.Fatalf("checkInterleaved = %v", err)
	}
}

// managedHookStore adds the managed client methods the interleave check uses.
// With writeBack, UpdateClient reads the client and writes the whole record.
type managedHookStore struct {
	*hookStore
	oauth.ManagedClientStore

	writeBack bool
}

func (s managedHookStore) InsertClient(ctx context.Context, c oauth.Client) error {
	return s.PutClient(ctx, c)
}

func (s managedHookStore) UpdateClient(ctx context.Context, in oauth.Client) error {
	if s.writeBack {
		return s.change(ctx, in.ID, func(c *oauth.Client) { c.Name = in.Name })
	}
	// One step, with no point to call the hook at.
	if s.atomic {
		s.update.Lock()
		defer s.update.Unlock()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.clients[in.ID]
	c.Name = in.Name
	s.clients[in.ID] = c
	s.version++
	return nil
}

func TestCheckManagedInterleaved(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		store managedHookStore
		want  error
	}{
		"atomic read and write": {managedHookStore{hookStore: &hookStore{atomic: true}, writeBack: true}, nil},
		"one statement":         {managedHookStore{hookStore: &hookStore{atomic: true}}, nil},
		"writes a stale record": {managedHookStore{hookStore: &hookStore{}, writeBack: true}, errLostUpdate},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := checkManagedInterleaved(t.Context(), tc.store)
			if !errors.Is(err, tc.want) {
				t.Fatalf("checkManagedInterleaved = %v, want %v", err, tc.want)
			}
		})
	}
}

// failingStore loses every client before it can be updated.
type failingStore struct{ *hookStore }

func (failingStore) PutClient(context.Context, oauth.Client) error { return nil }
