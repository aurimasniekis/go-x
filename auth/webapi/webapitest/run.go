package webapitest

import (
	"bytes"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/aurimasniekis/go-x/auth/oidc"
	"github.com/aurimasniekis/go-x/auth/webapi"
)

// Seeder is what Run needs besides the store itself: a way to create a user
// with a given ID and username in the store under test.
type Seeder interface {
	webapi.UserStore
	// Add stores the user. Run calls it before the user is looked up.
	Add(webapi.User)
}

// Run checks a [webapi.UserStore] implementation against its contract. The
// function makes a fresh, empty store for each subtest. The store must also
// implement Seeder (for tests, a thin wrapper that inserts rows will do).
func Run(t *testing.T, newStore func(t *testing.T) Seeder) {
	t.Helper()
	ctx := t.Context()
	seed := func(t *testing.T) (Seeder, webapi.User) {
		t.Helper()
		s := newStore(t)
		u := webapi.User{ID: "u1", Username: "alice", PasswordHash: "hash-1"}
		s.Add(u)
		return s, u
	}

	t.Run("lookups", func(t *testing.T) {
		t.Parallel()
		s, u := seed(t)
		for name, fn := range map[string]func() (webapi.User, error){
			"by username": func() (webapi.User, error) { return s.UserByUsername(ctx, "alice") },
			"by id":       func() (webapi.User, error) { return s.UserByID(ctx, "u1") },
		} {
			got, err := fn()
			if err != nil || got.ID != u.ID || got.PasswordHash != "hash-1" {
				t.Errorf("%s: got %v, %v", name, got, err)
			}
		}
		if _, err := s.UserByUsername(ctx, "nobody"); !errors.Is(err, webapi.ErrNotFound) {
			t.Errorf("unknown username: %v, want ErrNotFound", err)
		}
		if _, err := s.UserByID(ctx, "nobody"); !errors.Is(err, webapi.ErrNotFound) {
			t.Errorf("unknown id: %v, want ErrNotFound", err)
		}
		if _, err := s.UserByIdentity(ctx, "https://idp.example", "sub-1"); !errors.Is(err, webapi.ErrNotFound) {
			t.Errorf("unknown identity: %v, want ErrNotFound", err)
		}
	})

	t.Run("federated", func(t *testing.T) {
		t.Parallel()
		s, _ := seed(t)
		c := oidc.Claims{Issuer: "https://idp.example", Subject: "sub-1", PreferredUsername: "bob", Name: "Bob"}
		u, err := s.CreateFederated(ctx, c)
		if err != nil || u.ID == "" {
			t.Fatalf("CreateFederated: %v, %v", u, err)
		}
		got, err := s.UserByIdentity(ctx, c.Issuer, c.Subject)
		if err != nil || got.ID != u.ID {
			t.Errorf("UserByIdentity: %v, %v", got, err)
		}
		if got.PasswordHash != "" {
			t.Error("federated user has a password hash")
		}
	})

	t.Run("password CAS", func(t *testing.T) {
		t.Parallel()
		s, _ := seed(t)
		if ok, err := s.ReplacePasswordHash(ctx, "u1", "wrong", "hash-2"); ok || err != nil {
			t.Errorf("stale replace: %v, %v, want false, nil", ok, err)
		}
		if ok, err := s.ReplacePasswordHash(ctx, "u1", "hash-1", "hash-2"); !ok || err != nil {
			t.Errorf("replace: %v, %v, want true, nil", ok, err)
		}
		if got, _ := s.UserByID(ctx, "u1"); got.PasswordHash != "hash-2" {
			t.Errorf("hash = %q", got.PasswordHash)
		}
	})

	t.Run("totp lifecycle", func(t *testing.T) {
		t.Parallel()
		s, _ := seed(t)
		if err := s.BeginTOTP(ctx, "u1", []byte("secret-1")); err != nil {
			t.Fatal(err)
		}
		if err := s.BeginTOTP(ctx, "u1", []byte("secret-2")); err != nil {
			t.Fatalf("a pending secret is replaceable: %v", err)
		}
		if ok, _ := s.EnableTOTP(ctx, "u1", []byte("secret-1"), 7, [][]byte{{1}}); ok {
			t.Error("EnableTOTP with a stale secret succeeded")
		}
		if ok, err := s.EnableTOTP(ctx, "u1", []byte("secret-2"), 7, [][]byte{{1}, {2}}); !ok || err != nil {
			t.Fatalf("EnableTOTP: %v, %v", ok, err)
		}
		got, _ := s.UserByID(ctx, "u1")
		if !got.TOTPEnabled || got.TOTPLastStep != 7 || !bytes.Equal(got.TOTPSecret, []byte("secret-2")) {
			t.Errorf("after enable: %+v", got)
		}
		if err := s.BeginTOTP(ctx, "u1", []byte("x")); !errors.Is(err, webapi.ErrTOTPEnabled) {
			t.Errorf("BeginTOTP while enabled: %v, want ErrTOTPEnabled", err)
		}
		if ok, _ := s.EnableTOTP(ctx, "u1", []byte("secret-2"), 8, nil); ok {
			t.Error("EnableTOTP twice succeeded")
		}
		if err := s.DisableTOTP(ctx, "u1"); err != nil {
			t.Fatal(err)
		}
		got, _ = s.UserByID(ctx, "u1")
		if got.TOTPEnabled || len(got.TOTPSecret) != 0 || got.TOTPLastStep != 0 {
			t.Errorf("after disable: %+v", got)
		}
		if codes, _ := s.UnusedRecoveryCodes(ctx, "u1"); len(codes) != 0 {
			t.Errorf("recovery codes survive disable: %d", len(codes))
		}
	})

	t.Run("step is single-use", func(t *testing.T) {
		t.Parallel()
		s, _ := seed(t)
		var wins atomic.Int32
		var wg sync.WaitGroup
		for range 16 {
			wg.Go(func() {
				if ok, err := s.AdvanceTOTPStep(ctx, "u1", 0, 5); ok && err == nil {
					wins.Add(1)
				}
			})
		}
		wg.Wait()
		if wins.Load() != 1 {
			t.Errorf("%d racing AdvanceTOTPStep calls won, want exactly 1", wins.Load())
		}
	})

	t.Run("recovery codes", func(t *testing.T) {
		t.Parallel()
		s, _ := seed(t)
		if err := s.ReplaceRecoveryCodes(ctx, "u1", [][]byte{{1}, {2}, {3}}); err != nil {
			t.Fatal(err)
		}
		codes, err := s.UnusedRecoveryCodes(ctx, "u1")
		if err != nil || len(codes) != 3 {
			t.Fatalf("unused: %d, %v", len(codes), err)
		}
		var wins atomic.Int32
		var wg sync.WaitGroup
		for range 16 {
			wg.Go(func() {
				if ok, err := s.UseRecoveryCode(ctx, "u1", codes[0].ID); ok && err == nil {
					wins.Add(1)
				}
			})
		}
		wg.Wait()
		if wins.Load() != 1 {
			t.Errorf("%d racing UseRecoveryCode calls won, want exactly 1", wins.Load())
		}
		if left, _ := s.UnusedRecoveryCodes(ctx, "u1"); len(left) != 2 {
			t.Errorf("unused after use: %d, want 2", len(left))
		}
		if err := s.ReplaceRecoveryCodes(ctx, "u1", [][]byte{{9}}); err != nil {
			t.Fatal(err)
		}
		if left, _ := s.UnusedRecoveryCodes(ctx, "u1"); len(left) != 1 || !bytes.Equal(left[0].Digest, []byte{9}) {
			t.Errorf("replace did not discard the old codes: %v", left)
		}
	})
}
