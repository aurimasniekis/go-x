package webapitest

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/session"
	"github.com/aurimasniekis/go-x/auth/webapi"
)

const changeIssuer = "https://idp.example"

// accountWrite is one write of an account that a [webapi.ChangeCheck] covers.
type accountWrite struct {
	name string
	// setup prepares the accounts for the write.
	setup func(ctx context.Context, s Seeder) error
	// do makes the write for userID and fails when it did not take effect.
	do func(ctx context.Context, s Seeder, userID string) error
	// losing, when set, is a write that the store's own comparison refuses,
	// and the user it is for.
	losing     func(ctx context.Context, s Seeder, userID string) error
	losingUser string
}

// RunChangeCheck checks that a store calls the [webapi.ChangeCheck] in its
// context inside the transaction of each account write. Run it for a store,
// and for every wrapper around one, that should support the check; [Run] does
// not include it, because the support is optional. LinkIdentity and
// UnlinkIdentity are checked when the store implements [webapi.IdentityLinker].
// The function makes a fresh, empty store for each subtest.
//
// It cannot see which Querier the store passes to the check, nor whether the
// check and the write share one transaction: a store that only holds a lock
// while the check runs passes too. Test that as well, with a real
// session.Manager on your database and the store's own transaction: end the
// session, and require that the write is refused and nothing is stored.
func RunChangeCheck(t *testing.T, newStore func(t *testing.T) Seeder) {
	t.Helper()
	writes := accountWrites()
	if _, ok := newStore(t).(webapi.IdentityLinker); ok {
		writes = append(writes, identityWrites()...)
	}
	for _, w := range writes {
		t.Run(w.name, func(t *testing.T) {
			t.Parallel()
			runAccountWrite(t, newStore, w)
		})
	}
}

func runAccountWrite(t *testing.T, newStore func(t *testing.T) Seeder, w accountWrite) {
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
	refuse := func(ctx context.Context, err error) (context.Context, *[]webapi.User) {
		seen := &[]webapi.User{}
		return webapi.ContextWithChangeCheck(ctx, func(_ context.Context, _ session.Querier, now webapi.User) error {
			*seen = append(*seen, now)
			return err
		}), seen
	}
	// refused makes a write whose check returns cause.
	refused := func(t *testing.T, userID string, cause error, do func(context.Context, Seeder, string) error) {
		t.Helper()
		s := seed(t)
		before := accountState(ctx, t, s, userID)
		checked, seen := refuse(ctx, cause)
		if err := do(checked, s, userID); !errors.Is(err, cause) {
			t.Errorf("write with a refusing check: %v, want %v", err, cause)
		}
		if len(*seen) == 0 {
			t.Error("the check was not called")
		}
		if after := accountState(ctx, t, s, userID); after != before {
			t.Errorf("a refused write changed the account:\n%s\nwas\n%s", after, before)
		}
	}

	t.Run("refused", func(t *testing.T) {
		t.Parallel()
		refused(t, "u1", webapi.ErrAccountChanged, w.do)
	})
	t.Run("another error of the check", func(t *testing.T) {
		t.Parallel()
		refused(t, "u1", errCannotTell, w.do)
	})
	if w.losing != nil {
		t.Run("checked before the comparison", func(t *testing.T) {
			t.Parallel()
			refused(t, w.losingUser, webapi.ErrAccountChanged, w.losing)
		})
	}
	t.Run("accepted", func(t *testing.T) {
		t.Parallel()
		accepting, _ := refuse(ctx, nil)
		refusing, _ := refuse(ctx, webapi.ErrAccountChanged)
		writes := func(ctx context.Context, name string) {
			if err := w.do(ctx, seed(t), "u1"); err != nil {
				t.Errorf("%s: %v", name, err)
			}
		}
		writes(accepting, "accepting check")
		writes(ctx, "no check")
		writes(webapi.ContextWithChangeCheck(refusing, nil), "nil check")
	})
	t.Run("account given to the check", func(t *testing.T) {
		t.Parallel()
		s := seed(t)
		want, err := s.UserByID(ctx, "u1")
		if err != nil {
			t.Fatal(err)
		}
		// Refused writes, so nothing changes: see "refused".
		known, seen := refuse(ctx, webapi.ErrAccountChanged)
		_ = w.do(known, s, "u1")
		unknown, seenUnknown := refuse(ctx, webapi.ErrAccountChanged)
		_ = w.do(unknown, s, "nobody")
		if len(*seen) == 0 || len(*seenUnknown) == 0 {
			t.Fatal("the check was not called, for a known or an unknown user")
		}
		if got := (*seen)[0]; got.ID != want.ID || got.PasswordHash != want.PasswordHash ||
			got.TOTPEnabled != want.TOTPEnabled || !bytes.Equal(got.TOTPSecret, want.TOTPSecret) {
			t.Errorf("now = %+v, want what UserByID returns", describe(got))
		}
		if got := (*seenUnknown)[0]; got.ID != "" || got.PasswordHash != "" || got.TOTPEnabled || len(got.TOTPSecret) != 0 {
			t.Errorf("now for an unknown user = %s, want the zero User", describe(got))
		}
	})
	t.Run("inside the transaction", func(t *testing.T) {
		t.Parallel()
		checkHoldsWriters(t, seed(t), w)
	})
}

// checkHoldsWriters starts another write of the account from inside the check:
// it must not take effect before the checked write is over. It may wait for
// the lock or fail.
func checkHoldsWriters(t *testing.T, s Seeder, w accountWrite) {
	t.Helper()
	ctx := t.Context()
	called, early, err := holdsWriters(func(inside func()) error {
		checked := webapi.ContextWithChangeCheck(ctx, func(context.Context, session.Querier, webapi.User) error {
			inside()
			return nil
		})
		return w.do(checked, s, "u1")
	}, func() bool {
		ok, err := s.ReplacePasswordHash(ctx, "u1", "hash-1", "hash-other")
		return ok && err == nil
	})
	if !called {
		t.Fatalf("the check was not called: %v", err)
	}
	if early {
		t.Error("another write of the account took effect while the check ran: call the check inside the transaction, after locking the account")
	}
}

// holdsWriters runs write, which calls inside from within its transaction.
// The first call starts other, a second write that reports whether it took
// effect: it must not do so before write is over. It may wait for the lock or
// fail. called says whether inside ran, early whether other took effect too
// soon, and err is write's: other may win once write is over, so the caller
// need not expect it to be nil.
func holdsWriters(write func(inside func()) error, other func() bool) (called, early bool, err error) {
	var once sync.Once
	done := make(chan struct{})
	returned, tookEffect := false, false
	err = write(func() {
		called = true
		once.Do(func() {
			go func() {
				defer close(done)
				tookEffect = other()
			}()
			// A write that is still waiting is held back. One that returned
			// is judged by its result, below.
			select {
			case <-done:
				returned = true
			case <-time.After(50 * time.Millisecond):
			}
		})
	})
	if called {
		<-done
	}
	return called, returned && tookEffect, err
}

var (
	errNotStored  = errors.New("webapitest: the write reported that it did not take effect")
	errCannotTell = errors.New("webapitest: the check cannot tell")
)

func stored(ok bool, err error) error {
	if err == nil && !ok {
		return errNotStored
	}
	return err
}

func enableTOTP(ctx context.Context, s Seeder) error {
	if err := s.BeginTOTP(ctx, "u1", []byte("secret-1")); err != nil {
		return err
	}
	return stored(s.EnableTOTP(ctx, "u1", []byte("secret-1"), 7, [][]byte{{1}, {2}}))
}

func accountWrites() []accountWrite {
	return []accountWrite{
		{
			name: "ReplacePasswordHash",
			do: func(ctx context.Context, s Seeder, id string) error {
				return stored(s.ReplacePasswordHash(ctx, id, "hash-1", "hash-new"))
			},
			losing: func(ctx context.Context, s Seeder, id string) error {
				return stored(s.ReplacePasswordHash(ctx, id, "stale", "hash-new"))
			},
			losingUser: "u1",
		},
		{
			name: "BeginTOTP",
			do: func(ctx context.Context, s Seeder, id string) error {
				return s.BeginTOTP(ctx, id, []byte("secret-new"))
			},
			// u2 has two-factor on.
			setup: func(ctx context.Context, s Seeder) error {
				if err := s.BeginTOTP(ctx, "u2", []byte("secret-2")); err != nil {
					return err
				}
				return stored(s.EnableTOTP(ctx, "u2", []byte("secret-2"), 7, nil))
			},
			losing: func(ctx context.Context, s Seeder, id string) error {
				return s.BeginTOTP(ctx, id, []byte("secret-new"))
			},
			losingUser: "u2",
		},
		{
			name: "EnableTOTP",
			setup: func(ctx context.Context, s Seeder) error {
				return s.BeginTOTP(ctx, "u1", []byte("secret-1"))
			},
			do: func(ctx context.Context, s Seeder, id string) error {
				return stored(s.EnableTOTP(ctx, id, []byte("secret-1"), 7, [][]byte{{1}}))
			},
			losing: func(ctx context.Context, s Seeder, id string) error {
				return stored(s.EnableTOTP(ctx, id, []byte("stale"), 7, [][]byte{{1}}))
			},
			losingUser: "u1",
		},
		{
			name:  "DisableTOTP",
			setup: enableTOTP,
			do: func(ctx context.Context, s Seeder, id string) error {
				return s.DisableTOTP(ctx, id)
			},
		},
		{
			name:  "ReplaceRecoveryCodes",
			setup: enableTOTP,
			do: func(ctx context.Context, s Seeder, id string) error {
				return s.ReplaceRecoveryCodes(ctx, id, [][]byte{{9}})
			},
		},
	}
}

func identityWrites() []accountWrite {
	linker := func(s Seeder) webapi.IdentityLinker {
		l, _ := s.(webapi.IdentityLinker) // RunChangeCheck asked first
		return l
	}
	link := func(userID, subject string) func(context.Context, Seeder) error {
		return func(ctx context.Context, s Seeder) error {
			return linker(s).LinkIdentity(ctx, userID, changeIssuer, subject)
		}
	}
	return []accountWrite{
		{
			name:  "LinkIdentity",
			setup: link("u2", "taken"),
			do: func(ctx context.Context, s Seeder, id string) error {
				return linker(s).LinkIdentity(ctx, id, changeIssuer, "new")
			},
			losing: func(ctx context.Context, s Seeder, id string) error {
				return linker(s).LinkIdentity(ctx, id, changeIssuer, "taken")
			},
			losingUser: "u1",
		},
		{
			name: "UnlinkIdentity",
			setup: func(ctx context.Context, s Seeder) error {
				if err := link("u1", "held")(ctx, s); err != nil {
					return err
				}
				return link("u3", "only")(ctx, s)
			},
			do: func(ctx context.Context, s Seeder, id string) error {
				return linker(s).UnlinkIdentity(ctx, id, changeIssuer, "held")
			},
			// The only way u3 signs in.
			losing: func(ctx context.Context, s Seeder, id string) error {
				return linker(s).UnlinkIdentity(ctx, id, changeIssuer, "only")
			},
			losingUser: "u3",
		},
	}
}

// describe prints the fields of u that a write can change.
func describe(u webapi.User) string {
	return fmt.Sprintf("id=%q hash=%q secret=%q enabled=%t step=%d",
		u.ID, u.PasswordHash, u.TOTPSecret, u.TOTPEnabled, u.TOTPLastStep)
}

// accountState is everything a write can change of one account.
func accountState(ctx context.Context, t *testing.T, s Seeder, userID string) string {
	t.Helper()
	u, err := s.UserByID(ctx, userID)
	if err != nil {
		t.Fatalf("UserByID: %v", err)
	}
	codes, err := s.UnusedRecoveryCodes(ctx, userID)
	if err != nil {
		t.Fatalf("UnusedRecoveryCodes: %v", err)
	}
	digests := make([]string, len(codes))
	for i, c := range codes {
		digests[i] = hex.EncodeToString(c.Digest)
	}
	slices.Sort(digests)
	state := describe(u) + fmt.Sprintf(" codes=%v", digests)
	l, ok := s.(webapi.IdentityLinker)
	if !ok {
		return state
	}
	list, err := l.Identities(ctx, userID)
	if err != nil {
		t.Fatalf("Identities: %v", err)
	}
	subjects := make([]string, len(list))
	for i, id := range list {
		subjects[i] = id.Subject
	}
	return state + fmt.Sprintf(" identities=%v", subjects)
}
