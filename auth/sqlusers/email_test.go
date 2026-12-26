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
		// A later sign-in does not update it.
		c.claims.Email, c.claims.EmailVerified = "new@example.com", true
		_, err = e.store.CreateFederated(ctx, c.claims)
		must(t, err)
		if got := e.get(u.ID).Email; got != c.want {
			t.Errorf("%s: a later sign-in stored %q", name, got)
		}
	}
}
