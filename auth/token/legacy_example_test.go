package token_test

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/netip"
	"regexp"
	"strings"

	"github.com/aurimasniekis/go-x/auth/token"
)

// oldFormat is what an application used before: "acme_", 8 lowercase
// base32 characters, "_" and 43 base64url characters, stored as SHA-256 of
// the whole string.
type oldFormat struct{ re *regexp.Regexp }

func (f oldFormat) Check(raw string) error {
	const length = len("acme_") + 8 + len("_") + 43
	if len(raw) != length || !f.re.MatchString(raw) {
		return token.ErrMalformed
	}
	return nil
}

func (oldFormat) Digest(raw string) ([]byte, error) {
	sum := sha256.Sum256([]byte(raw))
	return sum[:], nil
}

// An application moving to this module keeps its existing API tokens
// working: it copies their records into its store and describes the old
// format. New tokens are issued in the new format.
func ExampleWithLegacyFormat() {
	ctx := context.Background()
	store := token.NewMemoryStore[Scope]()

	// A token issued by the old code. A migration copies its stored digest
	// and metadata into the store; the token itself is not needed for that.
	old := "acme_abcd2345_" + strings.Repeat("A", 43)
	digest := sha256.Sum256([]byte(old))
	err := store.Insert(ctx, token.Record[Scope]{ID: "41", OwnerID: "user-1", Hint: token.Hint(old)}, digest[:])
	if err != nil {
		fmt.Println("error:", err)
		return
	}

	m, err := token.NewManager(token.MustFormat("acme", "at"), token.Store[Scope](store),
		token.WithLegacyFormat(oldFormat{re: regexp.MustCompile(`^acme_[a-z2-7]{8}_[A-Za-z0-9_-]{43}$`)}))
	if err != nil {
		fmt.Println("error:", err)
		return
	}

	rec, err := m.Authenticate(ctx, old, netip.Addr{})
	fmt.Println(rec.ID, rec.OwnerID, err)

	raw, _, err := m.Issue(ctx, token.IssueInput[Scope]{OwnerID: "user-1"})
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	fmt.Println(strings.HasPrefix(raw, "acme_at_"))
	_, err = m.Authenticate(ctx, raw, netip.Addr{})
	fmt.Println(err)

	_, err = m.Authenticate(ctx, "acme_abcd2345_"+strings.Repeat("B", 43), netip.Addr{})
	fmt.Println(err)
	// Output:
	// 41 user-1 <nil>
	// true
	// <nil>
	// token: invalid token
}
