package password_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/aurimasniekis/go-x/auth/password"
)

// userTable stands in for the application's user table: one PHC string per
// user name. The login examples use it; a real application keeps the
// hashes in its database.
type userTable struct {
	mu     sync.Mutex
	hashes map[string]string
}

func (u *userTable) hash(name string) (string, bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	h, ok := u.hashes[name]
	return h, ok
}

// replaceHash stores fresh only if the stored hash is still old, like
// "UPDATE users SET pw = $fresh WHERE name = $name AND pw = $old". A
// concurrent password change in between wins.
func (u *userTable) replaceHash(name, old, fresh string) bool {
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.hashes[name] != old {
		return false
	}
	u.hashes[name] = fresh
	return true
}

// login is the whole login check: a dummy verification for unknown users,
// constant-time verification, and a compare-and-swap rehash when the
// stored hash uses older parameters.
func login(ctx context.Context, h *password.Hasher, users *userTable, name, pw string) bool {
	stored, found := users.hash(name)
	if !found {
		h.VerifyDummy(ctx, pw) // same cost as a wrong password
		return false
	}
	ok, needsRehash, err := h.Verify(ctx, stored, pw)
	if err != nil || !ok {
		return false // every error is a failed login
	}
	if needsRehash {
		if fresh, err := h.Hash(ctx, pw); err == nil {
			users.replaceHash(name, stored, fresh)
		}
	}
	return true
}

// Hash a new password once, store the PHC string, and verify passwords
// against it at login. The zero Hasher uses the default parameters
// (64 MiB, 3 passes, 2 lanes), a 12-character minimum and a 1024-byte
// maximum.
func Example() {
	var h password.Hasher
	ctx := context.Background()

	stored, err := h.Hash(ctx, "correct horse battery staple")
	if err != nil {
		panic(err)
	}
	fmt.Println(stored[:31]) // the rest is the random salt and the key

	ok, needsRehash, err := h.Verify(ctx, stored, "correct horse battery staple")
	fmt.Println(ok, needsRehash, err)

	ok, _, err = h.Verify(ctx, stored, "Correct horse battery staple")
	fmt.Println(ok, err)
	// Output:
	// $argon2id$v=19$m=65536,t=3,p=2$
	// true false <nil>
	// false <nil>
}

// A login that hides whether the account exists and upgrades hashes made
// with older parameters. Here the stored hash was made with the cheaper
// OWASP minimum; the first login with the default parameters replaces it.
// See the userTable and login helpers at the top of
// https://github.com/aurimasniekis/go-x/blob/main/auth/password/example_test.go.
func Example_login() {
	ctx := context.Background()
	old, err := password.New(password.WithParams(password.OWASPMinimumParams()))
	if err != nil {
		panic(err)
	}
	stored, err := old.Hash(ctx, "tr0ub4dor and 3 more words")
	if err != nil {
		panic(err)
	}
	users := &userTable{hashes: map[string]string{"alice": stored}}

	var h password.Hasher // current parameters: DefaultParams
	fmt.Println(login(ctx, &h, users, "bob", "tr0ub4dor and 3 more words"))
	fmt.Println(login(ctx, &h, users, "alice", "wrong password"))
	fmt.Println(login(ctx, &h, users, "alice", "tr0ub4dor and 3 more words"))

	upgraded, _ := users.hash("alice")
	fmt.Println(upgraded[:31])
	// Output:
	// false
	// false
	// true
	// $argon2id$v=19$m=65536,t=3,p=2$
}

// Normalize applies the password policy alone, for example to reject a
// new password in a sign-up form before anything else happens. The typed
// errors carry the limit for the message shown to the user.
func ExampleHasher_Normalize() {
	var h password.Hasher

	_, err := h.Normalize("too short")
	if short, ok := errors.AsType[*password.TooShortError](err); ok {
		fmt.Printf("use at least %d characters\n", short.Min)
	}

	_, err = h.Normalize("nul\x00byte in the middle")
	fmt.Println(errors.Is(err, password.ErrInvalidCharacters))

	// Full-width and other compatibility characters fold to their plain
	// forms (NFKC), so both spellings are the same password.
	b, err := h.Normalize("\uff50\uff41\uff53\uff53\uff50\uff48\uff52\uff41\uff53\uff45 \uff11")
	fmt.Println(string(b), err)
	// Output:
	// use at least 12 characters
	// true
	// passphrase 1 <nil>
}

// New configures a Hasher. Here a host with little memory uses the OWASP
// minimum preset, a single hash at a time and a 15-character minimum.
func ExampleNew() {
	h, err := password.New(
		password.WithParams(password.OWASPMinimumParams()),
		password.WithConcurrency(1),
		password.WithMinLength(15),
	)
	if err != nil {
		panic(err)
	}
	fmt.Printf("%+v\n", h.Params())

	_, err = password.New(password.WithConcurrency(0))
	fmt.Println(errors.Is(err, password.ErrInvalidConfig))
	// Output:
	// {Memory:47104 Time:1 Threads:1 KeyLen:32 SaltLen:16}
	// true
}

// Verify reports an unknown or corrupt stored value as an error; treat
// it as a failed login. ErrUnsupportedHash lets an application that is
// migrating from another scheme fall back to its old verifier.
func ExampleHasher_Verify() {
	var h password.Hasher
	ctx := context.Background()

	_, _, err := h.Verify(ctx, "$2a$10$abcdefghijklmnopqrstuv", "password")
	fmt.Println(errors.Is(err, password.ErrMalformedHash))

	_, _, err = h.Verify(ctx, "$argon2i$v=19$m=65536,t=3,p=2$c29tZXNhbHQ$c29tZXNhbHQ", "password")
	fmt.Println(errors.Is(err, password.ErrUnsupportedHash))
	// Output:
	// true
	// true
}

// Calibrate raises the number of passes until one hash takes about the
// target time on this machine. Run it once, for example from a setup
// command, and store the result in configuration.
func ExampleCalibrate() {
	base := password.Params{Memory: 1024, Time: 1, Threads: 1, KeyLen: 32, SaltLen: 16} // small, to keep the example fast
	p, err := password.Calibrate(context.Background(), 5*time.Millisecond, base)
	if err != nil {
		panic(err)
	}
	fmt.Println(p.Memory, p.Time >= base.Time)
	// Output: 1024 true
}
