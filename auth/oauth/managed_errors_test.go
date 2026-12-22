package oauth_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/oauth"
)

// failingManaged is a memory store whose named method fails from its n-th
// call on.
type failingManaged struct {
	*oauth.MemoryStore[grantPayload]

	method string
	n      int
}

func (s *failingManaged) fail(method string) error {
	if s.method != method {
		return nil
	}
	if s.n > 0 {
		s.n--
		return nil
	}
	return errStore
}

func (s *failingManaged) Client(ctx context.Context, id string) (oauth.Client, error) {
	if err := s.fail("Client"); err != nil {
		return oauth.Client{}, err
	}
	return s.MemoryStore.Client(ctx, id)
}

func (s *failingManaged) InsertClient(ctx context.Context, c oauth.Client) error {
	if err := s.fail("InsertClient"); err != nil {
		return err
	}
	return s.MemoryStore.InsertClient(ctx, c)
}

func (s *failingManaged) UpdateClient(ctx context.Context, c oauth.Client) error {
	if err := s.fail("UpdateClient"); err != nil {
		return err
	}
	return s.MemoryStore.UpdateClient(ctx, c)
}

func (s *failingManaged) DeleteClient(ctx context.Context, id string) error {
	if err := s.fail("DeleteClient"); err != nil {
		return err
	}
	return s.MemoryStore.DeleteClient(ctx, id)
}

func (s *failingManaged) FindClients(ctx context.Context, f oauth.ClientFilter) ([]oauth.Client, error) {
	if err := s.fail("FindClients"); err != nil {
		return nil, err
	}
	return s.MemoryStore.FindClients(ctx, f)
}

func (s *failingManaged) RevokeGrants(ctx context.Context, sel oauth.GrantSelector, reason string, at time.Time) ([]oauth.GrantRef, error) {
	if err := s.fail("RevokeGrants"); err != nil {
		return nil, err
	}
	return s.MemoryStore.RevokeGrants(ctx, sel, reason, at)
}

func TestManagedStoreFailures(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		method string
		n      int
		call   func(ctx context.Context, srv *oauth.Server[grantPayload], id string) error
		// left is true when the client must survive the failure.
		left bool
	}{
		"insert": {"InsertClient", 0, func(ctx context.Context, srv *oauth.Server[grantPayload], _ string) error {
			c, secret, err := srv.CreateClient(ctx, managedInput(), true)
			if c.ID != "" || secret != "" {
				return nil
			}
			return err
		}, true},
		"read for update": {"Client", 0, updateClient, true},
		"update":          {"UpdateClient", 0, updateClient, true},
		"find": {"Client", 0, func(ctx context.Context, srv *oauth.Server[grantPayload], id string) error {
			_, err := srv.FindClient(ctx, id)
			return err
		}, true},
		"list": {"FindClients", 0, func(ctx context.Context, srv *oauth.Server[grantPayload], _ string) error {
			_, err := srv.FindClients(ctx, oauth.ClientFilter{})
			return err
		}, true},
		"revoke before delete": {"RevokeGrants", 0, deleteClient, true},
		"delete":               {"DeleteClient", 0, deleteClient, true},
		"revoke after delete":  {"RevokeGrants", 1, deleteClient, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			st := &failingManaged{MemoryStore: oauth.NewMemoryStore[grantPayload]()}
			srv, _ := newManagedEnv(t, st)
			c, _ := create(t, srv, managedInput(), false)
			st.method, st.n = tc.method, tc.n
			if err := tc.call(ctx, srv, c.ID); !errors.Is(err, errStore) {
				t.Fatalf("err = %v, want the store's", err)
			}
			st.method = ""
			if _, err := srv.FindClient(ctx, c.ID); (err == nil) != tc.left {
				t.Fatalf("client after the failure: %v", err)
			}
		})
	}
}

func updateClient(ctx context.Context, srv *oauth.Server[grantPayload], id string) error {
	_, err := srv.UpdateClient(ctx, id, managedInput())
	return err
}

func deleteClient(ctx context.Context, srv *oauth.Server[grantPayload], id string) error {
	return srv.DeleteClient(ctx, id)
}

// A decision fails closed when the client cannot be read, before or after the
// grant is stored.
func TestDecideClientReadFailure(t *testing.T) {
	t.Parallel()
	for name, n := range map[string]int{"before the grant": 0, "after the grant": 1} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			st := &failingManaged{MemoryStore: oauth.NewMemoryStore[grantPayload]()}
			srv, _ := newManagedEnv(t, st)
			c, _ := create(t, srv, managedInput(), false)
			handle, oerr := srv.Authorize(ctx, testIP, authParams(c.ID, managedRedirect))
			if oerr != nil {
				t.Fatal(oerr)
			}
			st.method, st.n = "Client", n
			if loc, err := srv.Decide(ctx, handle, "user-1", true, grantPayload{}); !errors.Is(err, errStore) || loc != "" {
				t.Fatalf("Decide = %q, %v", loc, err)
			}
			st.method = ""
			grants, err := srv.FindGrants(ctx, oauth.GrantFilter{})
			if err != nil || len(grants) != n {
				t.Fatalf("grants = %+v, %v", grants, err)
			}
			// The client is still there, so it is not recorded as deleted.
			for _, g := range grants {
				if g.RevokedAt.IsZero() || g.RevokeReason != "" {
					t.Fatalf("grant = %+v", g)
				}
			}
		})
	}
}

func TestMemoryStoreManagedCanceled(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	st := oauth.NewMemoryStore[grantPayload]()
	_, errFind := st.FindClients(ctx, oauth.ClientFilter{})
	for name, err := range map[string]error{
		"InsertClient": st.InsertClient(ctx, oauth.Client{ID: "a"}),
		"UpdateClient": st.UpdateClient(ctx, oauth.Client{ID: "a"}),
		"DeleteClient": st.DeleteClient(ctx, "a"),
		"FindClients":  errFind,
	} {
		if !errors.Is(err, context.Canceled) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
