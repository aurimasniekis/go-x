package sqlusers_test

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/auth/rbac"
	"github.com/aurimasniekis/go-x/auth/sqlusers"
	"github.com/aurimasniekis/go-x/auth/webapi"
	"github.com/aurimasniekis/go-x/auth/webapi/webapitest"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

// seeder inserts the users of the conformance suites.
type seeder struct {
	*sqlusers.Store
	tb testing.TB
	db *sqlitedb.DB
}

func (s seeder) Add(u webapi.User) {
	err := s.db.Tx(s.tb.Context(), "seed", func(tx *sqlitedb.Tx) error {
		_, err := tx.ExecContext(s.tb.Context(), `INSERT INTO auth_users (id, username, display_name, password_hash,
			totp_secret, totp_enabled, totp_last_step, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, 1, 1)`,
			u.ID, u.Username, u.DisplayName, u.PasswordHash, u.TOTPSecret, u.TOTPEnabled, u.TOTPLastStep)
		return err
	})
	if err != nil {
		s.tb.Errorf("seed: %v", err)
	}
}

func newSeeder(t *testing.T) seeder {
	t.Helper()
	db := newDB(t)
	return seeder{sqlusers.New(db), t, db}
}

func TestUserStoreConformance(t *testing.T) {
	t.Parallel()
	webapitest.Run(t, func(t *testing.T) webapitest.Seeder {
		t.Helper()
		return newSeeder(t)
	})
}

func TestIdentityLinkerConformance(t *testing.T) {
	t.Parallel()
	webapitest.RunIdentities(t, func(t *testing.T) webapitest.IdentitySeeder {
		t.Helper()
		return newSeeder(t)
	})
}

func TestChangeRecordConformance(t *testing.T) {
	t.Parallel()
	for name, wrap := range map[string]func(seeder) webapitest.Seeder{
		"store":   func(s seeder) webapitest.Seeder { return s },
		"wrapper": func(s seeder) webapitest.Seeder { return wrappedSeeder{s} },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			webapitest.RunChangeRecord(t, func(t *testing.T) webapitest.Seeder {
				t.Helper()
				return wrap(newSeeder(t))
			})
		})
	}
}

// wrappedSeeder embeds the store, as a service's own store does.
type wrappedSeeder struct{ seeder }

func TestChangeCheckConformance(t *testing.T) {
	t.Parallel()
	for name, wrap := range map[string]func(seeder) webapitest.Seeder{
		"store":   func(s seeder) webapitest.Seeder { return s },
		"wrapper": func(s seeder) webapitest.Seeder { return wrappedSeeder{s} },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			webapitest.RunChangeCheck(t, func(t *testing.T) webapitest.Seeder {
				t.Helper()
				return wrap(newSeeder(t))
			})
		})
	}
}

func customTables() sqlusers.Tables {
	return sqlusers.Tables{
		Users: "people", UserRoles: "people_roles", Groups: "teams", GroupRoles: "team_roles",
		GroupMembers: "team_members", Identities: "people_identities", RecoveryCodes: "people_codes",
	}
}

// Every query follows the configured names: the default tables do not exist.
func TestCustomTables(t *testing.T) {
	t.Parallel()
	custom := sqlusers.WithTables(customTables())
	db := newDB(t, custom)
	must(t, sqlusers.Install(t.Context(), db, custom))
	must(t, sqlusers.Verify(t.Context(), db, custom))
	if err := sqlusers.Verify(t.Context(), db); !errors.Is(err, sqlusers.ErrTableMissing) {
		t.Errorf("Verify of the default names: %v", err)
	}
	e := newEnvOn(t, db, policy(), append(storeOptions(), custom)...)
	ctx := t.Context()
	root, err := e.svc.CreateFirst(ctx, sqlusers.NewAccount{Username: "root", Password: "secret"})
	must(t, err)
	a := e.user("alice", "viewer")
	g := e.group("g", []rbac.Role{"editor"}, a)
	as1 := as(ctx, root.ID)
	must(t, e.update(as1, a.ID, sqlusers.Change{Groups: ids(), Roles: roles("member"), Username: new("al")}))
	must(t, e.members(as1, g.ID, sqlusers.MemberChange{Add: []string{a.ID}}))
	must(t, e.members(as1, g.ID, sqlusers.MemberChange{Remove: []string{a.ID}}))
	must(t, e.updateGroup(as1, g.ID, sqlusers.GroupChange{Roles: roles("viewer")}))
	_, err = e.svc.List(ctx, sqlusers.Filter{GroupID: g.ID})
	must(t, err)
	_, err = e.svc.Groups(ctx)
	must(t, err)
	must(t, e.deleteGroup(as1, g.ID))
	_, err = e.store.CreateFederated(ctx, claimsFor("s1"))
	must(t, err)
	must(t, e.store.LinkIdentity(ctx, a.ID, "https://idp.example", "s2"))
	_, err = e.store.Identities(ctx, a.ID)
	must(t, err)
	must(t, e.store.UnlinkIdentity(ctx, a.ID, "https://idp.example", "s2"))
	must(t, e.store.BeginTOTP(ctx, a.ID, []byte("s")))
	_, err = e.store.EnableTOTP(ctx, a.ID, []byte("s"), 1, [][]byte{{1}})
	must(t, err)
	codes, err := e.store.UnusedRecoveryCodes(ctx, a.ID)
	must(t, err)
	_, err = e.store.UseRecoveryCode(ctx, a.ID, codes[0].ID, codes[0].Digest)
	must(t, err)
	if !strings.HasPrefix(codes[0].ID, "urc_") || !strings.HasPrefix(a.ID, "usr_") || !strings.HasPrefix(g.ID, "grp_") {
		t.Errorf("IDs: %s %s %s", codes[0].ID, a.ID, g.ID)
	}
	_, err = e.svc.ResetTwoFactor(as1, a.ID)
	must(t, err)
	must(t, e.store.DisableTOTP(ctx, a.ID))
	must(t, e.deleteUser(as1, a.ID))
}

func TestSchema(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	script, err := sqlusers.SchemaFor(sqlusers.WithTables(customTables()))
	must(t, err)
	if strings.Contains(script, "auth_") || !strings.Contains(script, "team_members_user ON team_members") {
		t.Errorf("SchemaFor:\n%s", script)
	}
	def, err := sqlusers.SchemaFor()
	must(t, err)
	if def != sqlusers.Schema {
		t.Error("SchemaFor() differs from Schema")
	}

	// The copied SQL passes Verify.
	db := openDB(t)
	must(t, db.Tx(ctx, "copy", func(tx *sqlitedb.Tx) error {
		_, err := tx.ExecContext(ctx, sqlusers.Schema)
		return err
	}))
	must(t, sqlusers.Verify(ctx, db))

	// Another table of the same name is refused.
	other := openDB(t)
	must(t, other.Tx(ctx, "own", func(tx *sqlitedb.Tx) error {
		_, err := tx.ExecContext(ctx, "CREATE TABLE auth_groups (id TEXT PRIMARY KEY)")
		return err
	}))
	if err := sqlusers.Install(ctx, other); !errors.Is(err, sqlusers.ErrSchemaMismatch) {
		t.Errorf("Install: %v", err)
	}
	// The install is one transaction.
	var n int
	err = other.Read().QueryRowContext(ctx, "SELECT COUNT(*) FROM sqlite_master WHERE name = 'auth_users'").Scan(&n)
	if err != nil && !errors.Is(err, sql.ErrNoRows) || n != 0 {
		t.Errorf("auth_users was left behind: %d %v", n, err)
	}
}

func TestInvalidOptions(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := newDB(t, storeOptions()...)
	for name, c := range map[string]struct {
		db   *sqlitedb.DB
		opts []sqlusers.Option
	}{
		"nil database": {nil, nil},
		"bad name":     {db, []sqlusers.Option{sqlusers.WithTables(sqlusers.Tables{Users: "a b"})}},
		"same names":   {db, []sqlusers.Option{sqlusers.WithTables(sqlusers.Tables{Users: "x", Groups: "X"})}},
	} {
		_, schemaErr := sqlusers.SchemaFor(c.opts...)
		store := sqlusers.New(c.db, c.opts...)
		errs := map[string]error{
			"Install":    sqlusers.Install(ctx, c.db, c.opts...),
			"Verify":     sqlusers.Verify(ctx, c.db, c.opts...),
			"UserByID":   second(store.UserByID(ctx, "x")),
			"LoadGrants": second(store.LoadGrants(ctx)),
			"Identities": second(store.Identities(ctx, "x")),
			"codes":      second(store.UnusedRecoveryCodes(ctx, "x")),
			"rehash":     second(store.ReplacePasswordHash(ctx, "x", "a", "b")),
			"federated":  second(store.CreateFederated(ctx, claimsFor("s"))),
		}
		if c.db != nil {
			errs["SchemaFor"] = schemaErr
			errs["NewService"] = second(sqlusers.NewService(store, policy()))
		}
		for what, err := range errs {
			if !errors.Is(err, sqlusers.ErrInvalidOption) {
				t.Errorf("%s: %s: %v", name, what, err)
			}
		}
	}

	e := newEnvOn(t, db, policy(), storeOptions()...)
	good := []sqlusers.ServiceOption{sqlusers.WithSessions(e.sessions), sqlusers.WithRBAC(e.engine)}
	_, err := sqlusers.NewService(e.store, policy(), good...)
	must(t, err)
	for name, change := range map[string]func(*sqlusers.Policy){
		"default is admin":    func(p *sqlusers.Policy) { p.Default = "admin" },
		"default is manager":  func(p *sqlusers.Policy) { p.Managers = []rbac.Role{"editor", "member"} },
		"no admin":            func(p *sqlusers.Policy) { p.Admin = "" },
		"empty role":          func(p *sqlusers.Policy) { p.Roles = append(p.Roles, "") },
		"admin not listed":    func(p *sqlusers.Policy) { p.Admin = "root" },
		"default not listed":  func(p *sqlusers.Policy) { p.Roles = []rbac.Role{"admin"} },
		"default differs":     func(p *sqlusers.Policy) { p.Default = "viewer" },
		"no default":          func(p *sqlusers.Policy) { p.Default = "" },
		"domain differs":      func(p *sqlusers.Policy) { p.Domain = "other" },
		"domain left default": func(p *sqlusers.Policy) { p.Domain = "" },
	} {
		p := policy()
		change(&p)
		if _, err := sqlusers.NewService(e.store, p, good...); !errors.Is(err, sqlusers.ErrInvalidOption) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, err := range map[string]error{
		"nil store":   second(sqlusers.NewService(nil, policy(), good...)),
		"no sessions": second(sqlusers.NewService(e.store, policy(), sqlusers.WithRBAC(e.engine))),
		"no rbac":     second(sqlusers.NewService(e.store, policy(), sqlusers.WithSessions(e.sessions))),
	} {
		if !errors.Is(err, sqlusers.ErrInvalidOption) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// Every SSO visitor would become an administrator, even when the Store and the
// Policy agree on it.
func TestDefaultRoleCannotBeAdmin(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	store := sqlusers.New(e.db, sqlusers.WithDefaultRole("admin"))
	_, err := sqlusers.NewService(store, sqlusers.Policy{Admin: "admin", Default: "admin", Roles: []rbac.Role{"admin"}},
		sqlusers.WithSessions(e.sessions), sqlusers.WithRBAC(e.engine))
	if !errors.Is(err, sqlusers.ErrInvalidOption) {
		t.Errorf("error = %v", err)
	}
}

// Without WithDomain the grants apply in every domain, and without
// WithDefaultRole an SSO sign-up has no role.
func TestDefaults(t *testing.T) {
	t.Parallel()
	e := newEnvOn(t, newDB(t), sqlusers.Policy{Admin: "admin", Roles: []rbac.Role{"admin"}}, sqlusers.WithDomain(""))
	ctx := t.Context()
	a := e.user("alice", "admin")
	if !e.engine.HoldsRole([]string{a.ID}, "anything", "admin") {
		t.Error("a global grant does not apply")
	}
	u, err := e.store.CreateFederated(ctx, claimsFor("s"))
	must(t, err)
	if got := e.get(u.ID); len(got.EffectiveRoles) != 0 {
		t.Errorf("roles = %v", got.EffectiveRoles)
	}
}

func TestDoneContext(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	for name, err := range map[string]error{
		"Create": second(e.svc.Create(ctx, sqlusers.NewAccount{Username: "alice"})),
		"Get":    second(e.svc.Get(ctx, "x")),
		"List":   second(e.svc.List(ctx, sqlusers.Filter{})),
		"Groups": second(e.svc.Groups(ctx)),
		"Has":    second(e.svc.HasUsers(ctx)),
	} {
		if !errors.Is(err, context.Canceled) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
