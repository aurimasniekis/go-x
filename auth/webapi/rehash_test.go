package webapi_test

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"testing"

	"github.com/aurimasniekis/go-x/auth/password"
	"github.com/aurimasniekis/go-x/auth/webapi"
)

// rehashStore wraps a UserStore and runs the next step on each
// ReplacePasswordHash. A step that returns false, or an error, answers in
// place of the store.
type rehashStore struct {
	webapi.UserStore
	mu    sync.Mutex
	steps []func() (bool, error)
}

func (s *rehashStore) ReplacePasswordHash(ctx context.Context, id, old, fresh string) (bool, error) {
	s.mu.Lock()
	var step func() (bool, error)
	if len(s.steps) > 0 {
		step, s.steps = s.steps[0], s.steps[1:]
	}
	s.mu.Unlock()
	if step != nil {
		if pass, err := step(); err != nil || !pass {
			return false, err
		}
	}
	return s.UserStore.ReplacePasswordHash(ctx, id, old, fresh)
}

// A request that checks the current password may first store it again with the
// current Argon2id parameters. What it does next works from the hash that is
// stored then, and still loses to a change by someone else.
func TestOutdatedHashParameters(t *testing.T) {
	t.Parallel()
	const newPassword = "a brand new passphrase"
	changePassword := map[string]string{"current_password": goodPassword, "new_password": newPassword}
	weak := testParams
	weak.Memory /= 2
	weakHasher, err := password.New(password.WithParams(weak))
	if err != nil {
		t.Fatal(err)
	}
	pass := func() (bool, error) { return true, nil }
	lose := func() (bool, error) { return false, nil }
	fail := func() (bool, error) { return false, errors.New("db down") }
	cases := []struct {
		name, path string
		body       map[string]string
		// steps run before the rehash and then before the change; "other"
		// replaces the stored hash with someone else's first.
		steps  []string
		status int
		code   string
		// stored is the password of the stored hash afterwards, current
		// whether that hash has the current parameters.
		stored  string
		current bool
	}{
		{"password change", "/auth/password", changePassword, nil, http.StatusOK, "", newPassword, true},
		{"password change, rehash lost", "/auth/password", changePassword, []string{"lose"}, http.StatusOK, "", newPassword, true},
		{"password change, rehash not saved", "/auth/password", changePassword, []string{"fail"}, http.StatusOK, "", newPassword, true},
		{"password change, changed before the rehash", "/auth/password", changePassword, []string{"other"}, http.StatusConflict, "conflict", "someone else's passphrase", true},
		{"password change, changed after the rehash", "/auth/password", changePassword, []string{"pass", "other"}, http.StatusConflict, "conflict", "someone else's passphrase", true},
		{"reauth", "/auth/reauth", map[string]string{"password": goodPassword}, nil, http.StatusOK, "", goodPassword, true},
		{"reauth, rehash not saved", "/auth/reauth", map[string]string{"password": goodPassword}, []string{"fail"}, http.StatusOK, "", goodPassword, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			store := &rehashStore{}
			e := newEnv(t, func(e *env, _ *[]webapi.Option) {
				e.wrapUsers = func(u webapi.UserStore) webapi.UserStore {
					store.UserStore = u
					return store
				}
			})
			u := e.addUser("alice", "member")
			c := e.newClient()
			c.login("alice")
			old, err := weakHasher.Hash(ctx, goodPassword)
			if err != nil {
				t.Fatal(err)
			}
			if ok, err := e.users.ReplacePasswordHash(ctx, u.ID, u.PasswordHash, old); !ok || err != nil {
				t.Fatal(ok, err)
			}
			other := func() (bool, error) {
				h, err := e.hasher.Hash(ctx, "someone else's passphrase")
				if err != nil {
					t.Error(err)
				}
				now, _ := e.users.User(u.ID)
				if ok, err := e.users.ReplacePasswordHash(ctx, u.ID, now.PasswordHash, h); !ok || err != nil {
					t.Error(ok, err)
				}
				return true, nil
			}
			steps := map[string]func() (bool, error){"pass": pass, "lose": lose, "fail": fail, "other": other}
			store.mu.Lock()
			for _, name := range tc.steps {
				store.steps = append(store.steps, steps[name])
			}
			store.mu.Unlock()

			c.wantStatus(c.post(tc.path, tc.body), tc.status, tc.code)

			now, _ := e.users.User(u.ID)
			ok, rehash, err := e.hasher.Verify(ctx, now.PasswordHash, tc.stored)
			if err != nil || !ok || rehash == tc.current {
				t.Errorf("stored hash: matches %v, outdated %v, error %v", ok, rehash, err)
			}
		})
	}
}
