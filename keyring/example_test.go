package keyring_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"

	"github.com/aurimasniekis/go-x/keyring"
)

// exampleKEK stands in for a key-encryption key loaded from a key file or
// a secret store. Never put a real KEK in source code.
func exampleKEK() []byte { return bytes.Repeat([]byte{0x5c}, keyring.KEKSize) }

// Load a keyring with two purposes, then seal a secret bound to the row
// and column it is stored in, and open it again.
func Example() {
	ctx := context.Background()
	kek, err := keyring.NewLocalWrapper(exampleKEK())
	if err != nil {
		log.Fatal(err)
	}
	// In an application the store is a KeyStore over its database.
	store := keyring.NewMemoryStore()
	kr, err := keyring.Load(ctx, store, kek, []keyring.Purpose{"field", "token"})
	if err != nil {
		log.Fatal(err)
	}

	aad := keyring.AAD("users", "totp_secret", "user-42")
	plaintext := []byte("JBSWY3DPEHPK3PXP")
	sealed, err := kr.Seal("field", aad, plaintext)
	if err != nil {
		log.Fatal(err)
	}
	version, _ := keyring.SealedVersion(sealed)
	fmt.Println("sealed with version", version, "adding", len(sealed)-len(plaintext), "bytes")

	secret, err := kr.Open("field", aad, sealed)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(string(secret))

	// Copied to another user's row, the value no longer opens.
	_, err = kr.Open("field", keyring.AAD("users", "totp_secret", "user-7"), sealed)
	fmt.Println(err)
	// Output:
	// sealed with version 1 adding 33 bytes
	// JBSWY3DPEHPK3PXP
	// keyring: decryption failed: "field" version 1
}

// Rotate a purpose, reseal old values in the background, then retire the
// old version once nothing needs it.
func ExampleKeyring_Rotate() {
	ctx := context.Background()
	kek, _ := keyring.NewLocalWrapper(exampleKEK())
	kr, err := keyring.Load(ctx, keyring.NewMemoryStore(), kek, []keyring.Purpose{"field"})
	if err != nil {
		log.Fatal(err)
	}
	aad := keyring.AAD("clients", "secret", "client-1")
	stored, _ := kr.Seal("field", aad, []byte("client secret"))

	version, err := kr.Rotate(ctx, "field")
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("active version:", version)

	// The background job: reseal every value that needs it, writing it back
	// only if the row still holds the old value (compare-and-swap).
	if kr.NeedsReseal("field", stored) {
		stored, err = kr.Reseal("field", aad, stored)
		if err != nil {
			log.Fatal(err)
		}
	}
	v, _ := keyring.SealedVersion(stored)
	fmt.Println("value now sealed with version", v)

	// No value uses version 1 any more: retire it.
	if err := kr.Retire(ctx, "field", 1); err != nil {
		log.Fatal(err)
	}
	fmt.Println(kr.Status())
	// Output:
	// active version: 2
	// value now sealed with version 2
	// [{field 2 [2]}]
}

// Store only keyed digests of bearer tokens, and find them again after the
// MAC key was rotated by trying every loaded version.
func ExampleKeyring_Hasher() {
	ctx := context.Background()
	kek, _ := keyring.NewLocalWrapper(exampleKEK())
	kr, err := keyring.Load(ctx, keyring.NewMemoryStore(), kek, []keyring.Purpose{"api-token"})
	if err != nil {
		log.Fatal(err)
	}
	hasher := kr.Hasher("api-token") // plugs into a token manager's Hasher option

	const issued = "app_at_9fK2mQ7xL0pR4vT8yB3nC6hJ1wE5sD2gA0zX7uV4iO" // shown to the user once
	digest, _ := hasher.Digest(issued)
	table := map[string]string{string(digest): "token-1"} // the token table, by digest

	if _, err := kr.Rotate(ctx, "api-token"); err != nil {
		log.Fatal(err)
	}
	digests, _ := hasher.Digests(issued)
	for _, d := range digests {
		v, _ := keyring.TagVersion(d)
		id, ok := table[string(d)]
		fmt.Printf("version %d: found=%v id=%q\n", v, ok, id)
	}
	// Output:
	// version 2: found=false id=""
	// version 1: found=true id="token-1"
}

// Move every data key to a new key-encryption key. Sealed values stay as
// they are, because the data keys do not change.
func ExampleRotateWrapper() {
	ctx := context.Background()
	store := keyring.NewMemoryStore()
	oldKEK, _ := keyring.NewLocalWrapper(exampleKEK())
	kr, err := keyring.Load(ctx, store, oldKEK, []keyring.Purpose{"field", "token"})
	if err != nil {
		log.Fatal(err)
	}
	sealed, _ := kr.Seal("field", nil, []byte("kept"))

	newKEK, _ := keyring.NewLocalWrapper(bytes.Repeat([]byte{0x7e}, keyring.KEKSize))
	n, err := keyring.RotateWrapper(ctx, store, oldKEK, newKEK)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("rewrapped keys:", n)

	_, err = keyring.Load(ctx, store, oldKEK, nil)
	fmt.Println("old KEK:", err != nil)
	kr, err = keyring.Load(ctx, store, newKEK, nil)
	if err != nil {
		log.Fatal(err)
	}
	pt, _ := kr.Open("field", nil, sealed)
	fmt.Println(string(pt))
	// Output:
	// rewrapped keys: 2
	// old KEK: true
	// kept
}

// Parse a key-encryption key from the contents of a key file, as written
// by EncodeKEK.
func ExampleParseKEK() {
	file := keyring.EncodeKEK(exampleKEK()) + "\n" // generate with GenerateKEK
	kek, err := keyring.ParseKEK(file)
	if err != nil {
		log.Fatal(err)
	}
	w, err := keyring.NewLocalWrapper(kek)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(len(kek), w.ID()[:6])

	_, err = keyring.ParseKEK("not a key")
	fmt.Println(err)
	// Output:
	// 32 local:
	// keyring: invalid key-encryption key: want base64 of 32 bytes
}

// Pass a keyring to a module that defines its own Sealer interface, such
// as a session or OIDC manager, without that module importing keyring.
func ExampleKeyring_Sealer() {
	ctx := context.Background()
	kek, _ := keyring.NewLocalWrapper(exampleKEK())
	kr, err := keyring.Load(ctx, keyring.NewMemoryStore(), kek, []keyring.Purpose{"oidc"})
	if err != nil {
		log.Fatal(err)
	}
	// Defined by the consuming module.
	type sealer interface {
		Seal(aad, plaintext []byte) ([]byte, error)
		Open(aad, sealed []byte) ([]byte, error)
	}
	var s sealer = kr.Sealer("oidc")

	sealed, _ := s.Seal([]byte("state"), []byte("nonce-and-verifier"))
	pt, err := s.Open([]byte("state"), sealed)
	fmt.Println(string(pt), err)
	// Output: nonce-and-verifier <nil>
}

// AAD length-prefixes its parts, so different splits never collide.
func ExampleAAD() {
	fmt.Println(bytes.Equal(keyring.AAD("ab", "c"), keyring.AAD("a", "bc")))
	fmt.Printf("%q\n", keyring.AAD("users", "42"))
	// Output:
	// false
	// "\x05users\x0242"
}

// withTempDir runs f in a fresh directory that is removed afterwards.
func withTempDir(f func(dir string)) {
	dir, err := os.MkdirTemp("", "kek-example")
	if err != nil {
		panic(err)
	}
	f(dir)
	_ = os.RemoveAll(dir)
}

// Create a key file once, with WriteKEKFile, and load it at every start
// with LoadKEK. The file is private to its owner (mode 0600); LoadKEK
// refuses one that group or others can read.
func ExampleLoadKEK() {
	withTempDir(func(dir string) {
		path := filepath.Join(dir, "kek")
		if err := keyring.WriteKEKFile(path, keyring.GenerateKEK()); err != nil {
			log.Fatal(err)
		}
		kek, err := keyring.LoadKEK(path)
		if err != nil {
			log.Fatal(err)
		}
		w, err := keyring.NewLocalWrapper(kek)
		if err != nil {
			log.Fatal(err)
		}
		fmt.Println(len(kek), "byte key, wrapper", len(w.ID()), "characters")

		// Opening up the permissions makes the file unusable.
		if err := os.Chmod(path, 0o640); err != nil { //nolint:gosec // G302: group access on purpose, to show the refusal
			log.Fatal(err)
		}
		_, err = keyring.LoadKEK(path)
		fmt.Println(errors.Is(err, keyring.ErrKEKFile))
	})
	// Output:
	// 32 byte key, wrapper 22 characters
	// true
}

// Read the KEK from an environment variable. A missing variable is
// ErrKEKNotSet, which a program can tell from a malformed value.
func ExampleLoadKEKEnv() {
	_, err := keyring.LoadKEKEnv("EXAMPLE_APP_KEK_UNSET")
	fmt.Println(errors.Is(err, keyring.ErrKEKNotSet))
	// Output: true
}

// DevKEKFile creates a random KEK on first use and returns the same one
// afterwards. Use it only for development: the key sits beside the data.
func ExampleDevKEKFile() {
	withTempDir(func(dir string) {
		path := filepath.Join(dir, "data", "dev-kek")
		first, err := keyring.DevKEKFile(path)
		if err != nil {
			log.Fatal(err)
		}
		second, err := keyring.DevKEKFile(path)
		if err != nil {
			log.Fatal(err)
		}
		fmt.Println(bytes.Equal(first, second))
	})
	// Output: true
}
