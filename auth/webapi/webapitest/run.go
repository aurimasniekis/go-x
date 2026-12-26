package webapitest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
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
		// A sign-in compares the two lookups: they must agree.
		named, err := s.UserByUsername(ctx, "alice")
		if err != nil || named.TOTPEnabled != got.TOTPEnabled || !bytes.Equal(named.TOTPSecret, got.TOTPSecret) {
			t.Errorf("UserByUsername after enable: %+v, %v, want the two-factor state of UserByID", named, err)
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
				if ok, err := s.UseRecoveryCode(ctx, "u1", codes[0].ID, codes[0].Digest); ok && err == nil {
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

	t.Run("replaced recovery code cannot be used", func(t *testing.T) {
		t.Parallel()
		// A code looked up, then replaced by a regeneration, must not be
		// redeemable by its old ID and digest, even if the store names
		// codes by position and the new code now holds that position.
		s, _ := seed(t)
		if err := s.ReplaceRecoveryCodes(ctx, "u1", [][]byte{{1}, {2}}); err != nil {
			t.Fatal(err)
		}
		old, _ := s.UnusedRecoveryCodes(ctx, "u1")
		if err := s.ReplaceRecoveryCodes(ctx, "u1", [][]byte{{7}, {8}}); err != nil {
			t.Fatal(err)
		}
		for _, c := range old {
			if ok, err := s.UseRecoveryCode(ctx, "u1", c.ID, c.Digest); ok || err != nil {
				t.Errorf("replaced code %q: %v, %v, want false, nil", c.ID, ok, err)
			}
		}
		if left, _ := s.UnusedRecoveryCodes(ctx, "u1"); len(left) != 2 {
			t.Errorf("a stale use consumed a new code: %d left, want 2", len(left))
		}
		// The digest must match too: the right ID with another digest fails.
		cur, _ := s.UnusedRecoveryCodes(ctx, "u1")
		if ok, _ := s.UseRecoveryCode(ctx, "u1", cur[0].ID, []byte{99}); ok {
			t.Error("UseRecoveryCode ignored the digest")
		}
		if ok, err := s.UseRecoveryCode(ctx, "u1", cur[0].ID, cur[0].Digest); !ok || err != nil {
			t.Errorf("current code: %v, %v, want true, nil", ok, err)
		}
	})

	t.Run("recovery codes are per user", func(t *testing.T) {
		t.Parallel()
		s, _ := seed(t)
		s.Add(webapi.User{ID: "u2", Username: "bob", PasswordHash: "hash-2"})
		if err := s.ReplaceRecoveryCodes(ctx, "u1", [][]byte{{1}}); err != nil {
			t.Fatal(err)
		}
		if err := s.ReplaceRecoveryCodes(ctx, "u2", [][]byte{{2}}); err != nil {
			t.Fatal(err)
		}
		c1, _ := s.UnusedRecoveryCodes(ctx, "u1")
		if ok, err := s.UseRecoveryCode(ctx, "u2", c1[0].ID, c1[0].Digest); ok || err != nil {
			t.Errorf("user 2 used user 1's code: %v, %v, want false, nil", ok, err)
		}
		if left, _ := s.UnusedRecoveryCodes(ctx, "u1"); len(left) != 1 {
			t.Errorf("user 1 lost a code to user 2's call: %d left", len(left))
		}
	})

	t.Run("done context changes nothing", func(t *testing.T) {
		t.Parallel()
		s, _ := seed(t)
		if err := s.ReplaceRecoveryCodes(ctx, "u1", [][]byte{{1}}); err != nil {
			t.Fatal(err)
		}
		codes, _ := s.UnusedRecoveryCodes(ctx, "u1")
		done, cancel := context.WithCancel(ctx)
		cancel()
		if ok, err := s.AdvanceTOTPStep(done, "u1", 0, 5); ok || err == nil {
			t.Errorf("AdvanceTOTPStep: %v, %v, want false and an error", ok, err)
		}
		if ok, err := s.UseRecoveryCode(done, "u1", codes[0].ID, codes[0].Digest); ok || err == nil {
			t.Errorf("UseRecoveryCode: %v, %v, want false and an error", ok, err)
		}
		if ok, err := s.ReplacePasswordHash(done, "u1", "hash-1", "hash-2"); ok || err == nil {
			t.Errorf("ReplacePasswordHash: %v, %v, want false and an error", ok, err)
		}
		// Nothing moved: the same calls still succeed with a live context.
		if ok, _ := s.AdvanceTOTPStep(ctx, "u1", 0, 5); !ok {
			t.Error("a canceled AdvanceTOTPStep changed the step")
		}
		if ok, _ := s.UseRecoveryCode(ctx, "u1", codes[0].ID, codes[0].Digest); !ok {
			t.Error("a canceled UseRecoveryCode used the code")
		}
		if ok, _ := s.ReplacePasswordHash(ctx, "u1", "hash-1", "hash-2"); !ok {
			t.Error("a canceled ReplacePasswordHash changed the hash")
		}
	})

	t.Run("federated identity is created once", func(t *testing.T) {
		t.Parallel()
		s, _ := seed(t)
		c := oidc.Claims{Issuer: "https://idp.example", Subject: "sub-1", PreferredUsername: "bob"}
		first, err := s.CreateFederated(ctx, c)
		if err != nil {
			t.Fatal(err)
		}
		second, err := s.CreateFederated(ctx, c)
		if err != nil || second.ID != first.ID {
			t.Errorf("second CreateFederated: %v, %v, want the linked user %q", second, err, first.ID)
		}
		var wg sync.WaitGroup
		ids := make(chan string, 8)
		c2 := oidc.Claims{Issuer: "https://idp.example", Subject: "sub-2", PreferredUsername: "carol"}
		for range 8 {
			wg.Go(func() {
				if u, err := s.CreateFederated(ctx, c2); err == nil {
					ids <- u.ID
				}
			})
		}
		wg.Wait()
		close(ids)
		seen := map[string]bool{}
		for id := range ids {
			seen[id] = true
		}
		if len(seen) != 1 {
			t.Errorf("racing first sign-ins made %d users, want 1", len(seen))
		}
	})
}

// IdentitySeeder is what RunIdentities needs: a [Seeder] whose store also
// links identities.
type IdentitySeeder interface {
	Seeder
	webapi.IdentityLinker
}

// RunIdentities checks the [webapi.IdentityLinker] part of a store against
// its contract. The function makes a fresh, empty store for each subtest.
func RunIdentities(t *testing.T, newStore func(t *testing.T) IdentitySeeder) {
	t.Helper()
	ctx := t.Context()
	const iss = "https://idp.example"
	seed := func(t *testing.T) IdentitySeeder {
		t.Helper()
		s := newStore(t)
		s.Add(webapi.User{ID: "u1", Username: "alice", PasswordHash: "hash-1"})
		s.Add(webapi.User{ID: "u2", Username: "bob", PasswordHash: "hash-2"})
		return s
	}
	must := func(t *testing.T, err error, what string) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	subjects := func(t *testing.T, s IdentitySeeder, user string) []string {
		t.Helper()
		list, err := s.Identities(ctx, user)
		if err != nil {
			t.Fatalf("Identities(%s): %v", user, err)
		}
		out := []string{}
		for _, i := range list {
			if i.Issuer != iss || i.LinkedAt.IsZero() {
				t.Errorf("identity %+v: want issuer %s and a link time", i, iss)
			}
			out = append(out, i.Subject)
		}
		return out
	}

	t.Run("link, look up and list", func(t *testing.T) {
		t.Parallel()
		s := seed(t)
		if got := subjects(t, s, "u1"); len(got) != 0 {
			t.Fatalf("new user has identities %v", got)
		}
		for _, sub := range []string{"s1", "s2"} {
			if err := s.LinkIdentity(ctx, "u1", iss, sub); err != nil {
				t.Fatalf("LinkIdentity %s: %v", sub, err)
			}
		}
		if got := subjects(t, s, "u1"); len(got) != 2 || got[0] != "s1" || got[1] != "s2" {
			t.Errorf("identities = %v, want [s1 s2] oldest first", got)
		}
		if u, err := s.UserByIdentity(ctx, iss, "s2"); err != nil || u.ID != "u1" {
			t.Errorf("UserByIdentity: %v, %v", u, err)
		}
		if got := subjects(t, s, "u2"); len(got) != 0 {
			t.Errorf("another user lists %v", got)
		}
	})

	t.Run("linking is idempotent for the same user", func(t *testing.T) {
		t.Parallel()
		s := seed(t)
		for range 2 {
			must(t, s.LinkIdentity(ctx, "u1", iss, "s1"), "LinkIdentity")
		}
		if got := subjects(t, s, "u1"); len(got) != 1 {
			t.Errorf("identities = %v, want one", got)
		}
	})

	t.Run("an identity of another user is refused and unchanged", func(t *testing.T) {
		t.Parallel()
		s := seed(t)
		must(t, s.LinkIdentity(ctx, "u1", iss, "s1"), "setup")
		if err := s.LinkIdentity(ctx, "u2", iss, "s1"); !errors.Is(err, webapi.ErrIdentityLinked) {
			t.Fatalf("LinkIdentity of another user's identity: %v, want ErrIdentityLinked", err)
		}
		if u, err := s.UserByIdentity(ctx, iss, "s1"); err != nil || u.ID != "u1" {
			t.Errorf("owner after refusal: %v, %v", u, err)
		}
		if got := subjects(t, s, "u2"); len(got) != 0 {
			t.Errorf("refused user lists %v", got)
		}
	})

	t.Run("a federated identity cannot be taken", func(t *testing.T) {
		t.Parallel()
		s := seed(t)
		u, err := s.CreateFederated(ctx, oidc.Claims{Issuer: iss, Subject: "fed", PreferredUsername: "carol"})
		if err != nil {
			t.Fatal(err)
		}
		if err := s.LinkIdentity(ctx, "u1", iss, "fed"); !errors.Is(err, webapi.ErrIdentityLinked) {
			t.Errorf("LinkIdentity of a federated identity: %v, want ErrIdentityLinked", err)
		}
		if got := subjects(t, s, u.ID); len(got) != 1 || got[0] != "fed" {
			t.Errorf("federated user identities = %v", got)
		}
	})

	t.Run("unknown user", func(t *testing.T) {
		t.Parallel()
		s := seed(t)
		if err := s.LinkIdentity(ctx, "nobody", iss, "s1"); !errors.Is(err, webapi.ErrNotFound) {
			t.Errorf("LinkIdentity for an unknown user: %v, want ErrNotFound", err)
		}
		if _, err := s.UserByIdentity(ctx, iss, "s1"); !errors.Is(err, webapi.ErrNotFound) {
			t.Errorf("identity of an unknown user was stored: %v", err)
		}
	})

	t.Run("unlink keeps the last way to sign in", func(t *testing.T) {
		t.Parallel()
		s := seed(t)
		// Racing unlinks of a passwordless user's last two identities: exactly
		// one succeeds and one identity stays. Repeated on fresh users, because
		// a store without a proper lock fails only some of the rounds. The
		// last round is u3.
		var left []string
		for round := range 20 {
			uid := fmt.Sprintf("race%d", round)
			if round == 19 {
				uid = "u3"
			}
			s.Add(webapi.User{ID: uid, Username: "user-" + uid}) // no password
			for _, sub := range []string{uid + "-a", uid + "-b"} {
				must(t, s.LinkIdentity(ctx, uid, iss, sub), "setup")
			}
			errs := make(chan error, 2)
			for _, sub := range []string{uid + "-a", uid + "-b"} {
				go func() { errs <- s.UnlinkIdentity(ctx, uid, iss, sub) }()
			}
			var ok, last int
			for range 2 {
				switch err := <-errs; {
				case err == nil:
					ok++
				case errors.Is(err, webapi.ErrLastSignInMethod):
					last++
				default:
					t.Fatalf("round %d: UnlinkIdentity: %v", round, err)
				}
			}
			if ok != 1 || last != 1 {
				t.Fatalf("round %d: racing unlinks: %d succeeded, %d refused; want 1 and 1", round, ok, last)
			}
			if left = subjects(t, s, uid); len(left) != 1 {
				t.Fatalf("round %d: identities left = %v, want exactly one", round, left)
			}
		}
		if err := s.UnlinkIdentity(ctx, "u3", iss, left[0]); !errors.Is(err, webapi.ErrLastSignInMethod) {
			t.Errorf("unlinking the only identity of a passwordless user: %v, want ErrLastSignInMethod", err)
		}
		// A user with a password may drop every identity.
		must(t, s.LinkIdentity(ctx, "u1", iss, "p1"), "setup")
		must(t, s.UnlinkIdentity(ctx, "u1", iss, "p1"), "unlink for a user with a password")
		// An identity the user does not hold is a no-op, not a refusal.
		must(t, s.UnlinkIdentity(ctx, "u3", iss, "never"), "unlink of an identity not held")
	})

	t.Run("unlink", func(t *testing.T) {
		t.Parallel()
		s := seed(t)
		for _, sub := range []string{"s1", "s2"} {
			must(t, s.LinkIdentity(ctx, "u1", iss, sub), "setup")
		}
		// Another user cannot unlink it; nothing changes.
		must(t, s.UnlinkIdentity(ctx, "u2", iss, "s1"), "UnlinkIdentity by a non-owner")
		if got := subjects(t, s, "u1"); len(got) != 2 {
			t.Fatalf("a non-owner unlinked: %v", got)
		}
		must(t, s.UnlinkIdentity(ctx, "u1", iss, "s1"), "UnlinkIdentity")
		if _, err := s.UserByIdentity(ctx, iss, "s1"); !errors.Is(err, webapi.ErrNotFound) {
			t.Errorf("unlinked identity still signs in: %v", err)
		}
		if got := subjects(t, s, "u1"); len(got) != 1 || got[0] != "s2" {
			t.Errorf("identities = %v, want [s2]", got)
		}
		// Idempotent, and the identity is free to link again, to anyone.
		must(t, s.UnlinkIdentity(ctx, "u1", iss, "s1"), "second UnlinkIdentity")
		must(t, s.LinkIdentity(ctx, "u2", iss, "s1"), "relink to another user")
	})

	t.Run("done context changes nothing", func(t *testing.T) {
		t.Parallel()
		s := seed(t)
		must(t, s.LinkIdentity(ctx, "u1", iss, "s2"), "setup")
		done, cancel := context.WithCancel(ctx)
		cancel()
		if err := s.LinkIdentity(done, "u1", iss, "s1"); !errors.Is(err, context.Canceled) {
			t.Errorf("LinkIdentity: %v, want context.Canceled", err)
		}
		if err := s.UnlinkIdentity(done, "u1", iss, "s2"); !errors.Is(err, context.Canceled) {
			t.Errorf("UnlinkIdentity: %v, want context.Canceled", err)
		}
		if _, err := s.Identities(done, "u1"); !errors.Is(err, context.Canceled) {
			t.Errorf("Identities: %v, want context.Canceled", err)
		}
		if got := subjects(t, s, "u1"); len(got) != 1 || got[0] != "s2" {
			t.Errorf("identities = %v, want [s2]", got)
		}
	})

	t.Run("racing links of one identity: one winner", func(t *testing.T) {
		t.Parallel()
		s := seed(t)
		var wins, refused atomic.Int32
		var wg sync.WaitGroup
		for _, u := range []string{"u1", "u2"} {
			wg.Go(func() {
				switch err := s.LinkIdentity(ctx, u, iss, "race"); {
				case err == nil:
					wins.Add(1)
				case errors.Is(err, webapi.ErrIdentityLinked):
					refused.Add(1)
				default:
					t.Errorf("LinkIdentity: %v", err)
				}
			})
		}
		wg.Wait()
		if wins.Load() != 1 || refused.Load() != 1 {
			t.Errorf("wins = %d, refused = %d, want 1 and 1", wins.Load(), refused.Load())
		}
		n := len(subjects(t, s, "u1")) + len(subjects(t, s, "u2"))
		if n != 1 {
			t.Errorf("%d users hold the identity, want 1", n)
		}
	})
}
