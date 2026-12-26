package sqlusers_test

import (
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/auth/oidc"
	"github.com/aurimasniekis/go-x/auth/sqlusers"
)

func TestEmail(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	a := e.user("alice", "admin")
	long := strings.Repeat("a", 64)
	dom := strings.Repeat(strings.Repeat("d", 62)+".", 3) // 189 bytes
	for _, c := range []struct{ in, want string }{
		{"", ""},
		{"  ", ""},
		{"bob@example.com", "bob@example.com"},
		{" Bob.Smith+x@EXAMPLE.Com \n", "Bob.Smith+x@example.com"},
		{"root@localhost", "root@localhost"},
		{"zoë@bücher.example", "zoë@bücher.example"},
		{long + "@example.com", long + "@example.com"},
		{long + "@" + dom[:188] + "d", long + "@" + dom[:188] + "d"}, // 254 bytes
	} {
		must(t, e.update(t.Context(), a.ID, sqlusers.Change{Email: new(c.in)}))
		if got := e.get(a.ID).Email; got != c.want {
			t.Errorf("%q stored as %q, want %q", c.in, got, c.want)
		}
	}
	for name, in := range map[string]string{
		"no at":        "bob",
		"no local":     "@example.com",
		"display name": "Bob <bob@example.com>",
		"angles":       "<bob@example.com>",
		"comment":      "bob@example.com (Bob)",
		"quoted":       `"bob smith"@example.com`,
		"list":         "bob@example.com, eve@example.com",
		"line break":   "bob@exam\r\nple.com",
		"IP literal":   "bob@[192.0.2.1]",
		"long local":   long + "a@example.com",
		"too long":     long + "@" + dom[:188] + "dd",
		"not UTF-8":    "bob@\xff.example",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := e.svc.Create(t.Context(), sqlusers.NewAccount{Username: "u" + strings.ReplaceAll(name, " ", "-"), Email: in})
			wantErr(t, err, sqlusers.ErrInvalidEmail, apperr.CodeInvalid)
			if strings.Contains(err.Error(), "example") {
				t.Errorf("the error holds the address: %v", err)
			}
		})
	}
}

func TestEmailVerified(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	a, err := e.svc.Create(ctx, sqlusers.NewAccount{Username: "alice", Email: "a@example.com"})
	must(t, err)
	verified := func() bool { return !e.get(a.ID).EmailVerifiedAt.IsZero() }
	mark := func(email string) error { return e.store.MarkEmailVerified(ctx, a.ID, email) }
	if verified() {
		t.Fatal("a new account is verified")
	}
	must(t, mark("a@example.com"))
	first := e.get(a.ID)
	if !verified() || first.Version != a.Version {
		t.Fatalf("after mark: %+v", first)
	}
	must(t, mark("a@example.com"))
	if !e.get(a.ID).EmailVerifiedAt.Equal(first.EmailVerifiedAt) {
		t.Error("marking again moved the time")
	}

	// Saving the same address keeps it.
	for _, in := range []string{"a@example.com", " a@EXAMPLE.com "} {
		must(t, e.update(ctx, a.ID, sqlusers.Change{Email: new(in), DisplayName: new("Alice " + in)}))
		if !verified() {
			t.Errorf("saving %q reset it", in)
		}
	}

	// A change resets it, and a link to the old address verifies nothing.
	must(t, e.update(ctx, a.ID, sqlusers.Change{Email: new("b@example.com")}))
	if verified() {
		t.Error("verified after a change")
	}
	wantErr(t, mark("a@example.com"), sqlusers.ErrEmailChanged, apperr.CodeConflict)
	wantErr(t, mark("B@example.com"), sqlusers.ErrEmailChanged, apperr.CodeConflict)
	if verified() {
		t.Error("a stale address verified the new one")
	}

	must(t, mark("b@example.com"))
	must(t, e.update(ctx, a.ID, sqlusers.Change{Email: new("")}))
	if verified() {
		t.Error("verified without an address")
	}
	wantErr(t, mark("b@example.com"), sqlusers.ErrEmailChanged, apperr.CodeConflict)
	wantErr(t, mark(""), sqlusers.ErrInvalidEmail, apperr.CodeInvalid)

	must(t, e.update(ctx, a.ID, sqlusers.Change{Email: new("a@example.com")}))
	must(t, e.update(ctx, a.ID, sqlusers.Change{Disabled: new(true)}))
	wantErr(t, mark("a@example.com"), sqlusers.ErrNotFound, apperr.CodeNotFound)
	if verified() {
		t.Error("a disabled account was verified")
	}
	wantErr(t, e.store.MarkEmailVerified(ctx, "usr_x", "a@example.com"), sqlusers.ErrNotFound, apperr.CodeNotFound)
}

func TestEmailIsNoIdentity(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	a, err := e.svc.Create(ctx, sqlusers.NewAccount{Username: "alice", Email: "a@example.com", Password: "secret"})
	must(t, err)
	b, err := e.svc.Create(ctx, sqlusers.NewAccount{Username: "bob", Email: "a@example.com"})
	must(t, err)
	if a.Email != b.Email {
		t.Error("two accounts may share an address")
	}
	if _, err = e.store.UserByUsername(ctx, "a@example.com"); err == nil {
		t.Error("an address signed in as a username")
	}
	for name, c := range map[string]struct {
		claims oidc.Claims
		want   string
	}{
		"verified":   {oidc.Claims{Email: "a@Example.com", EmailVerified: true}, "a@example.com"},
		"unverified": {oidc.Claims{Email: "a@example.com"}, ""},
		"invalid":    {oidc.Claims{Email: "A <a@example.com>", EmailVerified: true}, ""},
	} {
		c.claims.Issuer, c.claims.Subject = "https://idp.example", name
		u, err := e.store.CreateFederated(ctx, c.claims)
		must(t, err)
		if u.ID == a.ID || u.ID == b.ID {
			t.Fatalf("%s: matched an account by address", name)
		}
		if got := e.get(u.ID).Email; got != c.want {
			t.Errorf("%s: email = %q, want %q", name, got, c.want)
		}
		if got := !e.get(u.ID).EmailVerifiedAt.IsZero(); got != (c.want != "") {
			t.Errorf("%s: verified = %v", name, got)
		}
		// A later sign-in does not update it.
		c.claims.Email, c.claims.EmailVerified = "new@example.com", true
		_, err = e.store.CreateFederated(ctx, c.claims)
		must(t, err)
		if got := e.get(u.ID).Email; got != c.want {
			t.Errorf("%s: a later sign-in stored %q", name, got)
		}
	}
}
