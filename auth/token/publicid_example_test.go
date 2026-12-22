package token_test

import (
	"context"
	"fmt"
	"net/netip"
	"strings"

	"github.com/aurimasniekis/go-x/auth/token"
)

// Tokens with a public identifier can be named without their secret: it is
// stored in the clear, finds the record and survives redaction.
func ExampleNewPublicIDFormat() {
	ctx := context.Background()
	format, err := token.NewPublicIDFormat("acme", "") // acme_<id>_<secret>
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	m, err := token.NewManager(format, token.Store[Scope](token.NewMemoryStore[Scope]()))
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	raw, rec, err := m.Issue(ctx, token.IssueInput[Scope]{OwnerID: "user-1"})
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	fmt.Println(len(rec.PublicID), strings.HasPrefix(raw, "acme_"+rec.PublicID+"_"))

	// An operator who only saw the identifier revokes the token.
	found, err := m.FindByPublicID(ctx, rec.PublicID)
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	fmt.Println(found.OwnerID, m.Revoke(ctx, found.ID))
	// Output:
	// 8 true
	// user-1 <nil>
}

// Redact masks the secret of every token in a text and keeps the rest.
func ExampleFormat_Redact() {
	format := token.MustPublicIDFormat("acme", "at")
	line := "request with acme_at_k3j7qz2a_" + strings.Repeat("A", 43) + " failed"
	fmt.Println(format.Redact(line))
	// Output: request with acme_at_k3j7qz2a_[REDACTED] failed
}

// An application that moves to tokens with a public identifier keeps
// accepting the ones it issued before.
func ExampleWithPreviousFormat() {
	ctx := context.Background()
	store := token.Store[Scope](token.NewMemoryStore[Scope]())
	oldFormat := token.MustFormat("acme", "at")

	before, err := token.NewManager(oldFormat, store)
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	old, _, err := before.Issue(ctx, token.IssueInput[Scope]{OwnerID: "user-1"})
	if err != nil {
		fmt.Println("error:", err)
		return
	}

	m, err := token.NewManager(token.MustPublicIDFormat("acme", "at"), store,
		token.WithPreviousFormat(oldFormat, nil)) // nil: the default hasher
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	rec, err := m.Authenticate(ctx, old, netip.Addr{})
	fmt.Println(rec.OwnerID, rec.PublicID == "", err)
	// Output: user-1 true <nil>
}
