package webapitest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"

	"github.com/aurimasniekis/go-x/auth/oidc"
	"github.com/aurimasniekis/go-x/auth/session"
	"github.com/aurimasniekis/go-x/auth/webapi"
)

// RunChangeRecord checks that a store calls the [webapi.ChangeRecord] in its
// context as documented there, for each account write, for CreateFederated and
// UseRecoveryCode, and for LinkIdentity and UnlinkIdentity when the store
// implements [webapi.IdentityLinker]. Run it for a store, and for every wrapper
// around one, that should support it; [Run] does not include it, because the
// support is optional. The function makes a fresh, empty store for each
// subtest.
//
// A store that also supports the [webapi.ChangeCheck] must not call the record
// of a write the check refuses. For a store that does not call the check, that
// subtest is skipped.
//
// It cannot see that q is the transaction of the write, nor make a transaction
// retry. Test that as well, with your database and a real sink: fail one commit
// as busy, and require one event; fail the sink, and require that nothing is
// stored. It does not cover a token store.
func RunChangeRecord(t *testing.T, newStore func(t *testing.T) Seeder) {
	t.Helper()
	_, linker := newStore(t).(webapi.IdentityLinker)
	for _, w := range recordWrites(linker) {
		t.Run(w.name, func(t *testing.T) {
			t.Parallel()
			runRecordWrite(t, newStore, w)
		})
	}
}

// recordWrite is one write that a [webapi.ChangeRecord] covers.
type recordWrite struct {
	accountWrite
	// noCheck means that the API gives the write no [webapi.ChangeCheck].
	noCheck bool
	// nothing are writes that are refused or change nothing.
	nothing []unchanged
	// state is what the write can change.
	state func(ctx context.Context, t *testing.T, s Seeder) string
	// other is the second write of the "inside the transaction" subtest. It
	// reports whether it took effect, and must conflict with the write on the
	// same rows in any correct store. Default: another password hash of u1.
	other func(ctx context.Context, s Seeder) bool
	// created returns what the write is to report as [webapi.Stored].
	created func(ctx context.Context, s Seeder) (webapi.Stored, error)
}

// unchanged is a write that stores nothing.
type unchanged struct {
	name, userID string
	do           func(ctx context.Context, s Seeder, userID string) error
}

// recorded is the [webapi.ChangeRecord] of the suite. Like the API's, it does
// nothing once the event is stored.
type recorded struct {
	mu      sync.Mutex
	err     error
	inside  func()
	calls   int
	commits int
	got     webapi.Stored
}

func (r *recorded) record(_ context.Context, q session.TxQuerier, s webapi.Stored) error {
	r.mu.Lock()
	if r.commits > 0 {
		r.mu.Unlock()
		return nil
	}
	r.calls++
	r.got = s
	r.mu.Unlock()
	if r.inside != nil {
		r.inside()
	}
	if r.err != nil {
		return r.err
	}
	commit := func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.commits++
	}
	if q == nil {
		commit()
		return nil
	}
	q.AfterCommit(commit)
	return nil
}

func (r *recorded) counts() (calls, commits int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls, r.commits
}

var errRecord = errors.New("webapitest: the event cannot be stored")

func runRecordWrite(t *testing.T, newStore func(t *testing.T) Seeder, w recordWrite) {
	t.Helper()
	ctx := t.Context()
	seed := func(t *testing.T) Seeder {
		t.Helper()
		s := newStore(t)
		s.Add(webapi.User{ID: "u1", Username: "alice", PasswordHash: "hash-1"})
		s.Add(webapi.User{ID: "u2", Username: "bob", PasswordHash: "hash-2"})
		s.Add(webapi.User{ID: "u3", Username: "carol"}) // signs in by SSO only
		if w.setup != nil {
			if err := w.setup(ctx, s); err != nil {
				t.Fatalf("setup: %v", err)
			}
		}
		return s
	}
	with := func(ctx context.Context, r *recorded) context.Context {
		return webapi.ContextWithChangeRecord(ctx, r.record)
	}

	t.Run("stored", func(t *testing.T) {
		t.Parallel()
		s, r := seed(t), &recorded{}
		if err := w.do(with(ctx, r), s, "u1"); err != nil {
			t.Fatalf("write: %v", err)
		}
		if _, commits := r.counts(); commits != 1 {
			t.Errorf("the event was committed %d times when the write returned, want once: call the record, and run the functions given to AfterCommit after the commit", commits)
		}
		var want webapi.Stored
		if w.created != nil {
			var err error
			if want, err = w.created(ctx, s); err != nil {
				t.Fatalf("read what was created: %v", err)
			}
		}
		if r.got != want {
			t.Errorf("Stored = %+v, want %+v", r.got, want)
		}
	})
	t.Run("failing record", func(t *testing.T) {
		t.Parallel()
		s, r := seed(t), &recorded{err: errRecord}
		before := w.state(ctx, t, s)
		if err := w.do(with(ctx, r), s, "u1"); !errors.Is(err, errRecord) {
			t.Errorf("write with a failing record: %v, want %v", err, errRecord)
		}
		if after := w.state(ctx, t, s); after != before {
			t.Errorf("a write whose event failed changed the account:\n%s\nwas\n%s", after, before)
		}
	})
	for _, n := range w.nothing {
		t.Run(n.name, func(t *testing.T) {
			t.Parallel()
			s, r := seed(t), &recorded{}
			// The write may or may not report an error for it.
			_ = n.do(with(ctx, r), s, n.userID)
			if _, commits := r.counts(); commits != 0 {
				t.Error("the event of a write that changed nothing was committed")
			}
		})
	}
	if !w.noCheck {
		t.Run("refused by the check", func(t *testing.T) {
			t.Parallel()
			s, r := seed(t), &recorded{}
			checked := false
			refusing := webapi.ContextWithChangeCheck(with(ctx, r), func(context.Context, session.Querier, webapi.User) error {
				checked = true
				return webapi.ErrAccountChanged
			})
			_ = w.do(refusing, s, "u1")
			if !checked {
				t.Skip("the store does not call the ChangeCheck")
			}
			if calls, _ := r.counts(); calls != 0 {
				t.Error("the record of a write the check refuses was called: call it after the check")
			}
		})
	}
	t.Run("no record", func(t *testing.T) {
		t.Parallel()
		if err := w.do(ctx, seed(t), "u1"); err != nil {
			t.Errorf("no record: %v", err)
		}
		removed := webapi.ContextWithChangeRecord(with(ctx, &recorded{err: errRecord}), nil)
		if err := w.do(removed, seed(t), "u1"); err != nil {
			t.Errorf("nil record: %v", err)
		}
	})
	t.Run("inside the transaction", func(t *testing.T) {
		t.Parallel()
		s := seed(t)
		other := w.other
		if other == nil {
			other = func(ctx context.Context, s Seeder) bool {
				ok, err := s.ReplacePasswordHash(ctx, "u1", "hash-1", "hash-other")
				return ok && err == nil
			}
		}
		called, early, err := holdsWriters(func(inside func()) error {
			return w.do(with(ctx, &recorded{inside: inside}), s, "u1")
		}, func() bool { return other(ctx, s) })
		if !called {
			t.Fatalf("the record was not called: %v", err)
		}
		if early {
			t.Error("another write took effect while the record ran: call the record inside the transaction of the write, last")
		}
	})
}

func recordWrites(linker bool) []recordWrite {
	account := accountWrites()
	if linker {
		account = append(account, identityWrites()...)
	}
	state := func(ctx context.Context, t *testing.T, s Seeder) string {
		t.Helper()
		return accountState(ctx, t, s, "u1")
	}
	out := make([]recordWrite, 0, len(account)+2)
	for _, a := range account {
		w := recordWrite{accountWrite: a, state: state}
		if a.losing != nil {
			w.nothing = []unchanged{{name: "refused by the comparison", userID: a.losingUser, do: a.losing}}
		}
		switch a.name {
		case "ReplaceRecoveryCodes":
			// A store need not lock the account for its recovery codes.
			w.other = func(ctx context.Context, s Seeder) bool {
				return s.ReplaceRecoveryCodes(ctx, "u1", [][]byte{{8}}) == nil
			}
		case "LinkIdentity":
			// Nor for its identities: another account takes the same one.
			w.other = func(ctx context.Context, s Seeder) bool { return link(ctx, s, "u2", "new") == nil }
			w.nothing = append(w.nothing, unchanged{name: "a link the user has", userID: "u2", do: func(ctx context.Context, s Seeder, id string) error {
				return link(ctx, s, id, "taken")
			}})
		case "UnlinkIdentity":
			w.nothing = append(w.nothing, unchanged{name: "an identity the user does not hold", userID: "u1", do: func(ctx context.Context, s Seeder, id string) error {
				l, _ := s.(webapi.IdentityLinker) // RunChangeRecord asked first
				return l.UnlinkIdentity(ctx, id, changeIssuer, "nobody's")
			}})
		}
		out = append(out, w)
	}
	return append(out, useRecoveryCode(state), createFederated())
}

func link(ctx context.Context, s Seeder, userID, subject string) error {
	l, _ := s.(webapi.IdentityLinker) // RunChangeRecord asked first
	return l.LinkIdentity(ctx, userID, changeIssuer, subject)
}

// firstCode returns an unused recovery code of the user.
func firstCode(ctx context.Context, s Seeder, userID string) (webapi.RecoveryCode, error) {
	codes, err := s.UnusedRecoveryCodes(ctx, userID)
	if err != nil {
		return webapi.RecoveryCode{}, fmt.Errorf("unused recovery codes: %w", err)
	}
	if len(codes) == 0 {
		return webapi.RecoveryCode{}, errNotStored
	}
	return codes[0], nil
}

func useRecoveryCode(state func(context.Context, *testing.T, Seeder) string) recordWrite {
	use := func(ctx context.Context, s Seeder, id string) error {
		c, err := firstCode(ctx, s, id)
		if err != nil {
			return err
		}
		return stored(s.UseRecoveryCode(ctx, id, c.ID, c.Digest))
	}
	return recordWrite{
		name: "UseRecoveryCode", setup: enableTOTP, do: use,
		noCheck: true,
		state:   state,
		other:   func(ctx context.Context, s Seeder) bool { return use(ctx, s, "u1") == nil },
		nothing: []unchanged{
			{name: "a used code", userID: "u1", do: func(ctx context.Context, s Seeder, id string) error {
				c, err := firstCode(ctx, s, id)
				if err != nil {
					return err
				}
				if err := stored(s.UseRecoveryCode(webapi.ContextWithChangeRecord(ctx, nil), id, c.ID, c.Digest)); err != nil {
					return err
				}
				return stored(s.UseRecoveryCode(ctx, id, c.ID, c.Digest))
			}},
			{name: "another digest", userID: "u1", do: func(ctx context.Context, s Seeder, id string) error {
				c, err := firstCode(ctx, s, id)
				if err != nil {
					return err
				}
				other := slices.Clone(c.Digest)
				other[0] ^= 0xff
				return stored(s.UseRecoveryCode(ctx, id, c.ID, other))
			}},
		},
	}
}

func createFederated() recordWrite {
	claims := oidc.Claims{Issuer: changeIssuer, Subject: "new", PreferredUsername: "dora"}
	create := func(ctx context.Context, s Seeder, _ string) error {
		_, err := s.CreateFederated(ctx, claims)
		if err != nil {
			return fmt.Errorf("create federated: %w", err)
		}
		return nil
	}
	return recordWrite{
		name: "CreateFederated", do: create,
		noCheck: true,
		state: func(ctx context.Context, t *testing.T, s Seeder) string {
			t.Helper()
			u, err := s.UserByIdentity(ctx, claims.Issuer, claims.Subject)
			if errors.Is(err, webapi.ErrNotFound) {
				return "no account"
			}
			if err != nil {
				t.Fatalf("UserByIdentity: %v", err)
			}
			return describe(u)
		},
		other: func(ctx context.Context, s Seeder) bool { return create(ctx, s, "") == nil },
		created: func(ctx context.Context, s Seeder) (webapi.Stored, error) {
			u, err := s.UserByIdentity(ctx, claims.Issuer, claims.Subject)
			if err != nil {
				return webapi.Stored{}, fmt.Errorf("user by identity: %w", err)
			}
			return webapi.Stored{ID: u.ID, Name: u.Username}, nil
		},
		nothing: []unchanged{{name: "an identity with an account", do: func(ctx context.Context, s Seeder, id string) error {
			if err := create(webapi.ContextWithChangeRecord(ctx, nil), s, id); err != nil {
				return err
			}
			return create(ctx, s, id)
		}}},
	}
}
