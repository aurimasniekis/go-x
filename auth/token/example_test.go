package token_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/netip"
	"time"

	"github.com/aurimasniekis/go-x/auth/token"
)

// Scope is what a token grants in this example application.
type Scope struct {
	Perms []string
}

// This example issues an API token, shows it to its owner once, and
// authenticates a request with it. The store keeps only the token's
// digest; a real application implements [token.Store] over its database.
func Example() {
	ctx := context.Background()
	apiTokens := token.MustFormat("acme", "at")
	m, err := token.NewManager(apiTokens, token.Store[Scope](token.NewMemoryStore[Scope]()))
	if err != nil {
		fmt.Println("error:", err)
		return
	}

	raw, rec, err := m.Issue(ctx, token.IssueInput[Scope]{
		Name:    "ci deploy",
		OwnerID: "user-1",
		Scope:   Scope{Perms: []string{"deploy"}},
		TTL:     90 * 24 * time.Hour,
	})
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	fmt.Println("prefix ok:", raw[:len(apiTokens.Prefix())] == "acme_at_", "length:", len(raw))
	fmt.Println("hint matches:", rec.Hint == token.Hint(raw))

	// Later, on a request carrying "Authorization: Bearer <raw>":
	got, err := m.Authenticate(ctx, raw, netip.MustParseAddr("192.0.2.10"))
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	fmt.Println(got.OwnerID, got.Scope.Perms, got.Name)

	_, err = m.Authenticate(ctx, "acme_at_not-a-real-token", netip.Addr{})
	fmt.Println(err)
	// Output:
	// prefix ok: true length: 51
	// hint matches: true
	// user-1 [deploy] ci deploy
	// token: invalid token
}

// Check rejects text that cannot be a token of the format before any
// lookup. Errors name the problem but never contain the token.
func ExampleFormat_Check() {
	f := token.MustFormat("acme", "at")
	raw, err := f.New(bytes.NewReader(make([]byte, token.SecretLen))) // fixed bytes: tests only
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	fmt.Println(raw)
	fmt.Println(f.Check(raw))
	fmt.Println(f.Check("acme_rt_" + raw[8:]))
	fmt.Println(f.Check("acme_at_short"))
	// Output:
	// acme_at_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA
	// <nil>
	// token: malformed token: want prefix "acme_at_"
	// token: malformed token: length 13, want 51
}

// NewFormat builds the "<app>_<kind>_" prefix. Use one kind per kind of
// token (API tokens, refresh tokens, ...) so that a leaked token says
// what it is and secret scanners can match it.
func ExampleNewFormat() {
	for _, kind := range []string{"at", "rt", "Bad"} {
		f, err := token.NewFormat("acme", kind)
		if err != nil {
			fmt.Println(errors.Is(err, token.ErrInvalidFormat))
			continue
		}
		fmt.Println(f.Prefix(), f.Len())
	}
	// Output:
	// acme_at_ 51
	// acme_rt_ 51
	// true
}

// A keyed hasher makes a leaked digest table useless without the key.
// To rotate, put the new key first and keep the old one until no stored
// digest starts with its version byte: tokens issued before keep working.
func ExampleNewHMAC() {
	oldKey := token.HMACKey{Version: 1, Secret: bytes.Repeat([]byte{1}, 32)} // load real keys from a secret store
	newKey := token.HMACKey{Version: 2, Secret: bytes.Repeat([]byte{2}, 32)}
	f := token.MustFormat("acme", "at")
	st := token.Store[Scope](token.NewMemoryStore[Scope]())
	ctx := context.Background()

	before, _ := token.NewHMAC(f.Prefix(), oldKey)
	m1, _ := token.NewManager(f, st, token.WithHasher(before))
	raw, _, err := m1.Issue(ctx, token.IssueInput[Scope]{OwnerID: "user-1"})
	if err != nil {
		fmt.Println("error:", err)
		return
	}

	after, _ := token.NewHMAC(f.Prefix(), newKey, oldKey)
	m2, _ := token.NewManager(f, st, token.WithHasher(after))
	_, err = m2.Authenticate(ctx, raw, netip.Addr{})
	fmt.Println("old token after rotation:", err)

	d, _ := after.Digest(raw)
	fmt.Println("new digests start with version", d[0], "and are", len(d), "bytes")
	// Output:
	// old token after rotation: <nil>
	// new digests start with version 2 and are 33 bytes
}

// ParseCIDRs turns user input into source restrictions and refuses ranges
// that are too broad to mean anything.
func ExampleParseCIDRs() {
	ps, err := token.ParseCIDRs([]string{"198.51.100.0/24", "2001:db8:5::/48", "192.0.2.7"}, token.DefaultMinPrefixV4, token.DefaultMinPrefixV6)
	fmt.Println(ps, err)
	_, err = token.ParseCIDRs([]string{"10.0.0.0/8"}, token.DefaultMinPrefixV4, token.DefaultMinPrefixV6)
	fmt.Println(err)
	// Output:
	// [192.0.2.7/32 198.51.100.0/24 2001:db8:5::/48] <nil>
	// token: invalid CIDR: "10.0.0.0/8": broader than /16
}

// A child token is issued under a parent: it inherits the owner and
// source restrictions, cannot outlive the parent, and is revoked with it.
func ExampleManager_Revoke() {
	ctx := context.Background()
	m, err := token.NewManager(token.MustFormat("acme", "at"), token.Store[Scope](token.NewMemoryStore[Scope]()))
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	parentRaw, parent, _ := m.Issue(ctx, token.IssueInput[Scope]{
		OwnerID: "user-1",
		CIDRs:   []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24")},
	})
	childRaw, child, err := m.Issue(ctx, token.IssueInput[Scope]{ParentID: parent.ID, TTL: time.Hour})
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	fmt.Println(child.OwnerID, child.CIDRs)

	if err := m.Revoke(ctx, parent.ID); err != nil {
		fmt.Println("error:", err)
		return
	}
	for _, raw := range []string{parentRaw, childRaw} {
		_, err := m.Authenticate(ctx, raw, netip.MustParseAddr("192.0.2.1"))
		fmt.Println(err)
	}
	// Output:
	// user-1 [192.0.2.0/24]
	// token: invalid token
	// token: invalid token
}

// RevokeReport tells whether the call ended anything, for example to answer
// "already revoked" or to notify only once.
func ExampleManager_RevokeReport() {
	ctx := context.Background()
	m, err := token.NewManager(token.MustFormat("acme", "at"), token.Store[Scope](token.NewMemoryStore[Scope]()))
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	_, rec, err := m.Issue(ctx, token.IssueInput[Scope]{OwnerID: "user-1"})
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	for range 2 {
		ended, err := m.RevokeReport(ctx, rec.ID)
		if err != nil {
			fmt.Println("error:", err)
			return
		}
		fmt.Println(ended)
	}
	// Output:
	// true
	// false
}

// IssueInput.ExpiresAt sets the expiry itself instead of a lifetime, such as
// the date a user picked. It is held to the same bounds as a TTL.
func ExampleManager_Issue_expiresAt() {
	ctx := context.Background()
	m, err := token.NewManager(token.MustFormat("acme", "at"), token.Store[Scope](token.NewMemoryStore[Scope]()),
		// A fixed clock keeps the example's output stable.
		token.WithClock(func() time.Time { return time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC) }))
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	_, rec, err := m.Issue(ctx, token.IssueInput[Scope]{
		OwnerID:   "user-1",
		ExpiresAt: time.Date(2030, 6, 30, 0, 0, 0, 0, time.UTC),
	})
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	fmt.Println(rec.ExpiresAt.Format(time.DateOnly))

	_, _, err = m.Issue(ctx, token.IssueInput[Scope]{
		OwnerID:   "user-1",
		ExpiresAt: time.Date(2029, 1, 1, 0, 0, 0, 0, time.UTC), // in the past
	})
	fmt.Println(errors.Is(err, token.ErrInvalidTTL))
	// Output:
	// 2030-06-30
	// true
}

// A token can be renamed and its expiry changed without re-issuing it.
func ExampleManager_SetExpiry() {
	ctx := context.Background()
	m, err := token.NewManager(token.MustFormat("acme", "at"), token.Store[Scope](token.NewMemoryStore[Scope]()))
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	_, rec, err := m.Issue(ctx, token.IssueInput[Scope]{Name: "ci", OwnerID: "user-1", TTL: time.Hour})
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	if err := m.Rename(ctx, rec.ID, "ci deploy"); err != nil {
		fmt.Println("error:", err)
		return
	}
	if err := m.SetExpiry(ctx, rec.ID, time.Now().Add(24*time.Hour)); err != nil {
		fmt.Println("error:", err)
		return
	}
	got, _ := m.Get(ctx, rec.ID)
	fmt.Println(got.Name, got.ExpiresAt.After(rec.ExpiresAt))

	// The zero time means "never", which the manager must allow.
	fmt.Println(errors.Is(m.SetExpiry(ctx, rec.ID, time.Time{}), token.ErrInvalidTTL))
	// Output:
	// ci deploy true
	// true
}

// Authenticate returns the same error for every refusal, so responses
// cannot tell an attacker which check failed. The audit hook gets the
// reason for logs and metrics.
func ExampleWithAudit() {
	ctx := context.Background()
	audit := func(_ context.Context, e token.Event) {
		if e.Type == token.EventRejected {
			fmt.Println("rejected:", e.Reason)
		}
	}
	m, err := token.NewManager(token.MustFormat("acme", "at"), token.Store[Scope](token.NewMemoryStore[Scope]()), token.WithAudit(audit))
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	raw, _, _ := m.Issue(ctx, token.IssueInput[Scope]{CIDRs: []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24")}})

	_, err = m.Authenticate(ctx, raw, netip.MustParseAddr("203.0.113.9"))
	fmt.Println(err)
	_, err = m.Authenticate(ctx, "garbage", netip.Addr{})
	fmt.Println(err)
	// Output:
	// rejected: address
	// token: invalid token
	// rejected: malformed
	// token: invalid token
}

// This example issues a secretless purpose token and looks it up later.
// The record has no raw value and no digest, so it can never authenticate.
func ExampleManager_IssuePurpose() {
	ctx := context.Background()
	m, err := token.NewManager(token.MustFormat("acme", "at"), token.Store[Scope](token.NewMemoryStore[Scope]()))
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	rec, err := m.IssuePurpose(ctx, token.IssueInput[Scope]{
		OwnerID: "user-1",
		Purpose: "email-verify",
		TTL:     time.Hour,
	})
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	got, err := m.FindPurpose(ctx, "user-1", "email-verify")
	fmt.Println(got.ID == rec.ID, got.Hint == "", err)

	_, err = m.FindPurpose(ctx, "user-2", "email-verify")
	fmt.Println(errors.Is(err, token.ErrNotFound))
	// Output:
	// true true <nil>
	// true
}

// ValidateID rechecks, by ID, a token that was authenticated earlier, for
// example while a long-lived stream stays open. It records no use.
func ExampleManager_ValidateID() {
	ctx := context.Background()
	disabled := map[string]bool{}
	m, err := token.NewManager(token.MustFormat("acme", "at"), token.Store[Scope](token.NewMemoryStore[Scope]()),
		token.WithOwnerCheck(func(_ context.Context, ownerID string) error {
			if disabled[ownerID] {
				return errors.New("account disabled")
			}
			return nil
		}))
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	raw, _, _ := m.Issue(ctx, token.IssueInput[Scope]{OwnerID: "user-1"})

	// Opening the stream: authenticate once and keep the record's ID.
	rec, err := m.Authenticate(ctx, raw, netip.Addr{})
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	// Later, before sending more.
	_, err = m.ValidateID(ctx, rec.ID)
	fmt.Println(err)
	disabled["user-1"] = true
	_, err = m.ValidateID(ctx, rec.ID)
	fmt.Println(errors.Is(err, token.ErrInvalid))
	// Output:
	// <nil>
	// true
}

// ValidateIDTx makes a change only while the token that asks for it works:
// the check reads through the transaction that stores the change.
func ExampleManager_ValidateIDTx() {
	ctx := context.Background()
	m, err := token.NewManager(token.MustFormat("acme", "at"), token.Store[Scope](token.NewMemoryStore[Scope]()))
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	_, rec, _ := m.Issue(ctx, token.IssueInput[Scope]{OwnerID: "user-1"})

	change := func(tx token.Querier) error {
		if _, err := m.ValidateIDTx(ctx, tx, rec.ID); err != nil {
			return err // roll back
		}
		// Write the change through tx and commit.
		return nil
	}
	// tx is the application's *sql.Tx; MemoryStore ignores it, so nil does here.
	fmt.Println(change(nil))
	if err := m.Revoke(ctx, rec.ID); err != nil {
		fmt.Println("error:", err)
		return
	}
	fmt.Println(errors.Is(change(nil), token.ErrInvalid))
	// Output:
	// <nil>
	// true
}

// RevokeOwner ends every token of one owner, child tokens included, for
// example after a password reset.
func ExampleManager_RevokeOwner() {
	ctx := context.Background()
	m, err := token.NewManager(token.MustFormat("acme", "at"), token.Store[Scope](token.NewMemoryStore[Scope]()))
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	_, parent, _ := m.Issue(ctx, token.IssueInput[Scope]{OwnerID: "user-1"})
	_, _, _ = m.Issue(ctx, token.IssueInput[Scope]{ParentID: parent.ID, TTL: time.Hour})
	_, _, _ = m.Issue(ctx, token.IssueInput[Scope]{OwnerID: "user-2"})

	for range 2 {
		n, err := m.RevokeOwner(ctx, "user-1")
		if err != nil {
			fmt.Println("error:", err)
			return
		}
		fmt.Println(n)
	}
	left, _ := m.List(ctx, token.Filter{})
	fmt.Println(len(left), left[0].OwnerID)
	// Output:
	// 2
	// 0
	// 1 user-2
}

// RevokeOwnerTx revokes in the caller's transaction. The memory store has no
// transaction, so the querier is nil here; with an SQL store pass the
// caller's *sql.Tx.
func ExampleManager_RevokeOwnerTx() {
	ctx := context.Background()
	m, err := token.NewManager(token.MustFormat("acme", "at"), token.Store[Scope](token.NewMemoryStore[Scope]()))
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	_, _, _ = m.Issue(ctx, token.IssueInput[Scope]{OwnerID: "user-1"})
	fmt.Println(m.RevokeOwnerTx(ctx, nil, "user-1"))
	// Output:
	// 1 <nil>
}

// This example issues and revokes tokens through the Tx methods. Here the
// querier is nil because the memory store has no transaction; with an SQL
// store pass the caller's *sql.Tx, and the token commits or rolls back with
// it.
func ExampleManager_IssueTx() {
	ctx := context.Background()
	m, err := token.NewManager(token.MustFormat("acme", "at"), token.Store[Scope](token.NewMemoryStore[Scope]()))
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	_, rec, err := m.IssueTx(ctx, nil, token.IssueInput[Scope]{OwnerID: "user-1"})
	if err != nil {
		fmt.Println("error:", err)
		return
	}
	fmt.Println(m.RevokeTx(ctx, nil, rec.ID))
	got, _ := m.Get(ctx, rec.ID)
	fmt.Println(got.Revoked())

	// A store without token.TxStore is refused, not written without the transaction.
	plain := struct{ token.Store[Scope] }{token.NewMemoryStore[Scope]()}
	m2, _ := token.NewManager(token.MustFormat("acme", "at"), token.Store[Scope](plain))
	_, _, err = m2.IssueTx(ctx, nil, token.IssueInput[Scope]{OwnerID: "user-1"})
	fmt.Println(err)
	// Output:
	// <nil>
	// true
	// token: store does not support transactions
}
