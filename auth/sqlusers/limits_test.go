package sqlusers_test

import (
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/auth/oidc"
	"github.com/aurimasniekis/go-x/auth/rbac"
	"github.com/aurimasniekis/go-x/auth/sqlusers"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

func TestLengthLimits(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	// Two bytes each: the limits count characters.
	name, desc := strings.Repeat("é", 200), strings.Repeat("é", 1000)
	a, err := e.svc.Create(ctx, sqlusers.NewAccount{Username: "alice", DisplayName: " " + name + " "})
	must(t, err)
	g, err := e.svc.CreateGroup(ctx, sqlusers.NewGroup{Name: "g", Description: desc})
	must(t, err)
	if a.DisplayName != name || g.Description != desc {
		t.Error("a value at the limit changed")
	}

	_, err = e.svc.Create(ctx, sqlusers.NewAccount{Username: "bob", DisplayName: name + "x"})
	wantErr(t, err, sqlusers.ErrInvalidDisplayName, apperr.CodeInvalid)
	wantErr(t, e.update(ctx, a.ID, sqlusers.Change{DisplayName: new(name + "x")}),
		sqlusers.ErrInvalidDisplayName, apperr.CodeInvalid)
	_, err = e.svc.CreateGroup(ctx, sqlusers.NewGroup{Name: "h", Description: desc + "x"})
	wantErr(t, err, sqlusers.ErrInvalidDescription, apperr.CodeInvalid)
	wantErr(t, e.updateGroup(ctx, g.ID, sqlusers.GroupChange{Description: new(desc + "x")}),
		sqlusers.ErrInvalidDescription, apperr.CodeInvalid)

	e.user("root", "admin")
	u, err := e.store.CreateFederated(ctx, oidc.Claims{
		Issuer: "https://idp.example", Subject: "long", Name: strings.Repeat("é", 199) + " tail",
	})
	must(t, err)
	if u.DisplayName != strings.Repeat("é", 199) || !utf8.ValidString(u.DisplayName) {
		t.Errorf("SSO name of %d characters", utf8.RuneCountInString(u.DisplayName))
	}
}

// Values that arrived another way, such as by a migration, can be saved again
// with the rest of a form.
func TestUnchangedValuesAreKept(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	a := e.user("alice")
	long := strings.Repeat("n", 300)
	must(t, e.db.Tx(ctx, "old", func(tx *sqlitedb.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE auth_users SET username = ?, display_name = ?, email = ? WHERE id = ?",
			"Old Name", long, "Old <o@example.com>", a.ID)
		return err
	}))
	must(t, e.update(ctx, a.ID, sqlusers.Change{
		Username: new("Old Name"), DisplayName: new(long), Email: new("Old <o@example.com>"), Roles: roles("viewer"),
	}))
	got := e.get(a.ID)
	if got.Username != "Old Name" || got.DisplayName != long || got.Email != "Old <o@example.com>" {
		t.Errorf("account: %+v", got)
	}
}

func TestGroupNameInvisibleCharacters(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for name, r := range map[string]rune{
		"zero width space": 0x200b, "right-to-left override": 0x202e, "byte order mark": 0xfeff, "line separator": 0x2028,
	} {
		_, err := e.svc.CreateGroup(t.Context(), sqlusers.NewGroup{Name: "ad" + string(r) + "min", Roles: []rbac.Role{}})
		if err == nil {
			t.Errorf("%s was accepted", name)
			continue
		}
		wantErr(t, err, sqlusers.ErrInvalidGroupName, apperr.CodeInvalid)
	}
}

func TestKeywordTableNames(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"group", "Order", "SELECT", "groups"} {
		_, err := sqlusers.SchemaFor(sqlusers.WithTables(sqlusers.Tables{Groups: name}))
		if !errors.Is(err, sqlusers.ErrInvalidOption) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
