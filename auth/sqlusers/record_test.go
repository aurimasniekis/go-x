package sqlusers_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/aurimasniekis/go-x/auth/rbac"
	"github.com/aurimasniekis/go-x/auth/sqlusers"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

// recorder is the function of WithRecord in tests. It writes a row of its own,
// so that a rollback can be seen.
type recorder struct {
	mu    sync.Mutex
	got   []sqlusers.Recorded
	by    []string
	fail  bool
	order func()
}

func (r *recorder) record(ctx context.Context, tx *sqlitedb.Tx, c sqlusers.Recorded) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.order != nil {
		r.order()
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO app_log (action) VALUES (?)", string(c.Action)); err != nil {
		return err
	}
	if r.fail {
		return errBoom
	}
	actor, _ := callerFrom(ctx)
	r.got = append(r.got, c)
	r.by = append(r.by, actor)
	return nil
}

func (r *recorder) reset(fail bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.got, r.by, r.fail = nil, nil, fail
}

func newRecordEnv(tb testing.TB) (*env, *recorder) {
	tb.Helper()
	r := &recorder{}
	db := newDB(tb)
	err := db.Tx(tb.Context(), "app", func(tx *sqlitedb.Tx) error {
		_, err := tx.ExecContext(tb.Context(), "CREATE TABLE app_log (action TEXT NOT NULL)")
		return err
	})
	must(tb, err)
	return newEnvOn(tb, db, policy(), append(storeOptions(), sqlusers.WithRecord(r.record), sqlusers.WithRecord(nil))...), r
}

func (e *env) logged() int {
	e.tb.Helper()
	var n int
	must(e.tb, e.db.Read().QueryRowContext(e.tb.Context(), "SELECT COUNT(*) FROM app_log").Scan(&n))
	return n
}

const (
	oldHash = "$argon2id$v=19$m=64,t=1,p=1$c2FsdHNhbHQ$b2xkb2xkb2xk"
	newHash = "$argon2id$v=19$m=64,t=1,p=1$c2FsdHNhbHQ$bmV3bmV3bmV3"
	upgHash = "$argon2id$v=19$m=128,t=1,p=1$c2FsdHNhbHQ$dXBndXBndXBn"
)

var (
	secret = []byte("totp-secret-bytes")
	digest = []byte("recovery-digest-bytes")
)

// secrets are what the writes below store and a Recorded must never hold.
var secrets = []string{"pw-", "hashed:", "argon2id", string(secret), string(digest)}

type writeCase struct {
	// method is the exported method the case calls.
	method string
	name   string
	// prepare makes the state and returns the call to check.
	prepare func(e *env) func(context.Context) error
	// action is empty for a call that must record nothing.
	action   sqlusers.Action
	password bool
}

// enrolled returns an account with two-factor authentication on.
func (e *env) enrolled() sqlusers.Account {
	e.tb.Helper()
	ctx := e.tb.Context()
	a := e.user("carol", "viewer")
	must(e.tb, e.store.BeginTOTP(ctx, a.ID, secret))
	ok, err := e.store.EnableTOTP(ctx, a.ID, secret, 1, [][]byte{digest})
	must(e.tb, err)
	if !ok {
		e.tb.Fatal("not enabled")
	}
	return a
}

func (e *env) withHash(hash string) sqlusers.Account {
	e.tb.Helper()
	a := e.user("dave")
	ok, err := e.store.ReplacePasswordHash(e.tb.Context(), a.ID, "hashed:pw-dave", hash)
	must(e.tb, err)
	if !ok {
		e.tb.Fatal("not replaced")
	}
	return a
}

func errOnly[T any](_ T, err error) error { return err }

func writeCases() []writeCase {
	update := func(c sqlusers.Change) func(*env) func(context.Context) error {
		return func(e *env) func(context.Context) error {
			a := e.user("bob", "viewer")
			return func(ctx context.Context) error { return errOnly(e.svc.Update(ctx, a.ID, c, a.Version)) }
		}
	}
	return []writeCase{
		{method: "Service.CreateFirst", action: sqlusers.ActionAccountCreated, password: true, prepare: func(e *env) func(context.Context) error {
			return func(ctx context.Context) error {
				return errOnly(e.svc.CreateFirst(ctx, sqlusers.NewAccount{Username: "alice", Password: "pw-alice"}))
			}
		}},
		{method: "Service.Create", action: sqlusers.ActionAccountCreated, password: true, prepare: func(e *env) func(context.Context) error {
			g := e.group("team", []rbac.Role{"editor"})
			return func(ctx context.Context) error {
				return errOnly(e.svc.Create(ctx, sqlusers.NewAccount{Username: "bob", Password: "pw-bob", Groups: []string{g.ID}}))
			}
		}},
		{method: "Service.Create", name: "no password", action: sqlusers.ActionAccountCreated, prepare: func(e *env) func(context.Context) error {
			return func(ctx context.Context) error {
				return errOnly(e.svc.Create(ctx, sqlusers.NewAccount{Username: "bob"}))
			}
		}},
		{method: "Service.Update", name: "profile", action: sqlusers.ActionAccountUpdated, prepare: update(sqlusers.Change{DisplayName: new("Bobby")})},
		{method: "Service.Update", name: "roles", action: sqlusers.ActionAccountUpdated, prepare: update(sqlusers.Change{Roles: roles("editor")})},
		{method: "Service.Update", name: "password", action: sqlusers.ActionAccountUpdated, password: true, prepare: update(sqlusers.Change{Password: new("pw-next")})},
		{method: "Service.Update", name: "disable", action: sqlusers.ActionAccountDisabled, prepare: update(sqlusers.Change{Disabled: new(true)})},
		{method: "Service.Update", name: "enable", action: sqlusers.ActionAccountEnabled, prepare: func(e *env) func(context.Context) error {
			a := e.user("bob")
			must(e.tb, e.update(e.tb.Context(), a.ID, sqlusers.Change{Disabled: new(true)}))
			return func(ctx context.Context) error { return e.update(ctx, a.ID, sqlusers.Change{Disabled: new(false)}) }
		}},
		{method: "Service.Update", name: "nothing", prepare: update(sqlusers.Change{Username: new("bob"), Roles: roles("viewer"), Groups: ids(), Disabled: new(false)})},
		{method: "Service.Delete", action: sqlusers.ActionAccountDeleted, prepare: func(e *env) func(context.Context) error {
			a := e.user("bob", "viewer")
			e.signIn(a.ID)
			return func(ctx context.Context) error { return e.deleteUser(ctx, a.ID) }
		}},
		{method: "Service.ResetTwoFactor", action: sqlusers.ActionTwoFactorReset, prepare: func(e *env) func(context.Context) error {
			a := e.enrolled()
			return func(ctx context.Context) error { return errOnly(e.svc.ResetTwoFactor(ctx, a.ID)) }
		}},
		{method: "Service.ResetTwoFactor", name: "nothing", action: sqlusers.ActionSessionsEnded, prepare: func(e *env) func(context.Context) error {
			a := e.user("bob")
			return func(ctx context.Context) error { return errOnly(e.svc.ResetTwoFactor(ctx, a.ID)) }
		}},
		{method: "Service.CreateGroup", action: sqlusers.ActionGroupCreated, prepare: func(e *env) func(context.Context) error {
			return func(ctx context.Context) error {
				return errOnly(e.svc.CreateGroup(ctx, sqlusers.NewGroup{Name: "team"}))
			}
		}},
		{method: "Service.UpdateGroup", action: sqlusers.ActionGroupUpdated, prepare: func(e *env) func(context.Context) error {
			g := e.group("team", nil)
			return func(ctx context.Context) error {
				return e.updateGroup(ctx, g.ID, sqlusers.GroupChange{Roles: roles("editor")})
			}
		}},
		{method: "Service.UpdateGroup", name: "nothing", prepare: func(e *env) func(context.Context) error {
			g := e.group("team", nil)
			return func(ctx context.Context) error {
				return e.updateGroup(ctx, g.ID, sqlusers.GroupChange{Name: new("team"), Description: new(""), Roles: roles()})
			}
		}},
		{method: "Service.ChangeMembers", action: sqlusers.ActionGroupMembersChanged, prepare: func(e *env) func(context.Context) error {
			a, b := e.user("bob"), e.user("carol")
			g := e.group("team", nil, a)
			return func(ctx context.Context) error {
				return e.members(ctx, g.ID, sqlusers.MemberChange{Add: []string{b.ID}, Remove: []string{a.ID}})
			}
		}},
		{method: "Service.ChangeMembers", name: "nothing", prepare: func(e *env) func(context.Context) error {
			a, b := e.user("bob"), e.user("carol")
			g := e.group("team", nil, a)
			return func(ctx context.Context) error {
				return e.members(ctx, g.ID, sqlusers.MemberChange{Add: []string{a.ID}, Remove: []string{b.ID}})
			}
		}},
		{method: "Service.DeleteGroup", action: sqlusers.ActionGroupDeleted, prepare: func(e *env) func(context.Context) error {
			g := e.group("team", nil, e.user("bob"))
			return func(ctx context.Context) error { return e.deleteGroup(ctx, g.ID) }
		}},
		{method: "Store.CreateFederated", action: sqlusers.ActionAccountCreated, prepare: func(e *env) func(context.Context) error {
			e.user("alice", "admin")
			return func(ctx context.Context) error { return errOnly(e.store.CreateFederated(ctx, claimsFor("s1"))) }
		}},
		{method: "Store.CreateFederated", name: "linked already", prepare: func(e *env) func(context.Context) error {
			e.sso("bob")
			return func(ctx context.Context) error { return errOnly(e.store.CreateFederated(ctx, claimsFor("bob"))) }
		}},
		{method: "Store.ReplacePasswordHash", name: "change", action: sqlusers.ActionPasswordChanged, password: true, prepare: func(e *env) func(context.Context) error {
			a := e.withHash(oldHash)
			return func(ctx context.Context) error {
				return errOnly(e.store.ReplacePasswordHash(ctx, a.ID, oldHash, newHash))
			}
		}},
		{method: "Store.ReplacePasswordHash", name: "rehash", action: sqlusers.ActionPasswordRehashed, prepare: func(e *env) func(context.Context) error {
			a := e.withHash(oldHash)
			return func(ctx context.Context) error {
				return errOnly(e.store.ReplacePasswordHash(ctx, a.ID, oldHash, upgHash))
			}
		}},
		{method: "Store.ReplacePasswordHash", name: "lost race", prepare: func(e *env) func(context.Context) error {
			a := e.withHash(oldHash)
			return func(ctx context.Context) error {
				return errOnly(e.store.ReplacePasswordHash(ctx, a.ID, newHash, upgHash))
			}
		}},
		{method: "Store.ReplacePasswordHash", name: "same hash", prepare: func(e *env) func(context.Context) error {
			a := e.withHash(oldHash)
			return func(ctx context.Context) error {
				return errOnly(e.store.ReplacePasswordHash(ctx, a.ID, oldHash, oldHash))
			}
		}},
		{method: "Store.BeginTOTP", action: sqlusers.ActionTwoFactorStarted, prepare: func(e *env) func(context.Context) error {
			a := e.user("bob")
			return func(ctx context.Context) error { return e.store.BeginTOTP(ctx, a.ID, secret) }
		}},
		{method: "Store.BeginTOTP", name: "same secret", prepare: func(e *env) func(context.Context) error {
			a := e.user("bob")
			must(e.tb, e.store.BeginTOTP(e.tb.Context(), a.ID, secret))
			return func(ctx context.Context) error { return e.store.BeginTOTP(ctx, a.ID, secret) }
		}},
		{method: "Store.EnableTOTP", action: sqlusers.ActionTwoFactorEnabled, prepare: func(e *env) func(context.Context) error {
			a := e.user("bob")
			must(e.tb, e.store.BeginTOTP(e.tb.Context(), a.ID, secret))
			return func(ctx context.Context) error {
				return errOnly(e.store.EnableTOTP(ctx, a.ID, secret, 1, [][]byte{digest}))
			}
		}},
		{method: "Store.EnableTOTP", name: "not pending", prepare: func(e *env) func(context.Context) error {
			a := e.user("bob")
			return func(ctx context.Context) error {
				return errOnly(e.store.EnableTOTP(ctx, a.ID, secret, 1, nil))
			}
		}},
		{method: "Store.DisableTOTP", action: sqlusers.ActionTwoFactorDisabled, prepare: func(e *env) func(context.Context) error {
			a := e.enrolled()
			return func(ctx context.Context) error { return e.store.DisableTOTP(ctx, a.ID) }
		}},
		{method: "Store.DisableTOTP", name: "nothing", prepare: func(e *env) func(context.Context) error {
			a := e.user("bob")
			return func(ctx context.Context) error { return e.store.DisableTOTP(ctx, a.ID) }
		}},
		{method: "Store.ReplaceRecoveryCodes", action: sqlusers.ActionRecoveryCodesReplaced, prepare: func(e *env) func(context.Context) error {
			a := e.enrolled()
			return func(ctx context.Context) error {
				return e.store.ReplaceRecoveryCodes(ctx, a.ID, [][]byte{digest})
			}
		}},
		{method: "Store.ReplaceRecoveryCodes", name: "remove", action: sqlusers.ActionRecoveryCodesReplaced, prepare: func(e *env) func(context.Context) error {
			a := e.enrolled()
			return func(ctx context.Context) error { return e.store.ReplaceRecoveryCodes(ctx, a.ID, nil) }
		}},
		{method: "Store.ReplaceRecoveryCodes", name: "nothing", prepare: func(e *env) func(context.Context) error {
			a := e.user("bob")
			return func(ctx context.Context) error { return e.store.ReplaceRecoveryCodes(ctx, a.ID, nil) }
		}},
		{method: "Store.UseRecoveryCode", action: sqlusers.ActionRecoveryCodeUsed, prepare: func(e *env) func(context.Context) error {
			a := e.enrolled()
			codes, err := e.store.UnusedRecoveryCodes(e.tb.Context(), a.ID)
			must(e.tb, err)
			return func(ctx context.Context) error {
				return errOnly(e.store.UseRecoveryCode(ctx, a.ID, codes[0].ID, digest))
			}
		}},
		{method: "Store.UseRecoveryCode", name: "unknown", prepare: func(e *env) func(context.Context) error {
			a := e.enrolled()
			return func(ctx context.Context) error {
				return errOnly(e.store.UseRecoveryCode(ctx, a.ID, "urc_none", digest))
			}
		}},
		{method: "Store.LinkIdentity", action: sqlusers.ActionIdentityLinked, prepare: func(e *env) func(context.Context) error {
			a := e.user("bob")
			return func(ctx context.Context) error { return e.store.LinkIdentity(ctx, a.ID, "https://idp.example", "bob") }
		}},
		{method: "Store.LinkIdentity", name: "again", prepare: func(e *env) func(context.Context) error {
			a := e.sso("bob")
			return func(ctx context.Context) error { return e.store.LinkIdentity(ctx, a.ID, "https://idp.example", "bob") }
		}},
		{method: "Store.UnlinkIdentity", action: sqlusers.ActionIdentityUnlinked, prepare: func(e *env) func(context.Context) error {
			a := e.user("bob")
			must(e.tb, e.store.LinkIdentity(e.tb.Context(), a.ID, "https://idp.example", "bob"))
			return func(ctx context.Context) error {
				return e.store.UnlinkIdentity(ctx, a.ID, "https://idp.example", "bob")
			}
		}},
		{method: "Store.UnlinkIdentity", name: "not linked", prepare: func(e *env) func(context.Context) error {
			a := e.user("bob")
			return func(ctx context.Context) error {
				return e.store.UnlinkIdentity(ctx, a.ID, "https://idp.example", "bob")
			}
		}},
		{method: "Store.MarkEmailVerified", action: sqlusers.ActionEmailVerified, prepare: func(e *env) func(context.Context) error {
			a := e.user("bob")
			must(e.tb, e.update(e.tb.Context(), a.ID, sqlusers.Change{Email: new("bob@example.com")}))
			return func(ctx context.Context) error { return e.store.MarkEmailVerified(ctx, a.ID, "bob@example.com") }
		}},
		{method: "Store.MarkEmailVerified", name: "again", prepare: func(e *env) func(context.Context) error {
			a := e.user("bob")
			must(e.tb, e.update(e.tb.Context(), a.ID, sqlusers.Change{Email: new("bob@example.com")}))
			must(e.tb, e.store.MarkEmailVerified(e.tb.Context(), a.ID, "bob@example.com"))
			return func(ctx context.Context) error { return e.store.MarkEmailVerified(ctx, a.ID, "bob@example.com") }
		}},
		{method: "Store.AdvanceTOTPStep", name: "not recorded", prepare: func(e *env) func(context.Context) error {
			a := e.enrolled()
			return func(ctx context.Context) error { return errOnly(e.store.AdvanceTOTPStep(ctx, a.ID, 1, 2)) }
		}},
	}
}

// Every write records exactly once, and a failing record function leaves
// nothing changed.
func TestRecordEveryWrite(t *testing.T) {
	t.Parallel()
	for _, c := range writeCases() {
		t.Run(c.method+" "+c.name, func(t *testing.T) {
			t.Parallel()
			t.Run("records", func(t *testing.T) {
				t.Parallel()
				e, r := newRecordEnv(t)
				call := c.prepare(e)
				r.reset(false)
				must(t, call(t.Context()))
				if c.action == "" {
					if len(r.got) != 0 {
						t.Fatalf("recorded %+v, want nothing", r.got)
					}
					return
				}
				if len(r.got) != 1 {
					t.Fatalf("recorded %d times, want once: %+v", len(r.got), r.got)
				}
				got := r.got[0]
				if got.Action != c.action || got.PasswordChanged != c.password {
					t.Errorf("recorded %s password %t, want %s password %t", got.Action, got.PasswordChanged, c.action, c.password)
				}
				if (got.Account == nil) == (got.Group == nil) {
					t.Errorf("want one of Account and Group: %+v", got)
				}
				assertNoSecrets(t, got)
			})
			if c.action == "" {
				return
			}
			t.Run("rollback", func(t *testing.T) {
				t.Parallel()
				e, r := newRecordEnv(t)
				call := c.prepare(e)
				r.reset(true)
				before, rows := e.dump(), e.logged()
				if err := call(t.Context()); !errors.Is(err, errBoom) {
					t.Fatalf("error = %v, want the record function's", err)
				}
				if after := e.dump(); after != before {
					t.Errorf("database changed:\n%s\nwas:\n%s", after, before)
				}
				if n := e.logged(); n != rows {
					t.Errorf("record function's rows = %d, want %d", n, rows)
				}
			})
		})
	}
}

// A new exported method of Store or Service fails this test until it is a case
// of writeCases or is listed here as one that writes nothing.
func TestRecordCoversEveryMethod(t *testing.T) {
	t.Parallel()
	reads := []string{
		"Service.Get", "Service.GetTx", "Service.List", "Service.HasUsers", "Service.Group", "Service.Groups",
		"Store.Identities", "Store.LoadGrants", "Store.UnusedRecoveryCodes",
		"Store.UserByID", "Store.UserByIdentity", "Store.UserByUsername",
	}
	covered := map[string]bool{}
	for _, c := range writeCases() {
		covered[c.method] = true
	}
	for _, m := range reads {
		covered[m] = true
	}
	var all []string
	for prefix, typ := range map[string]reflect.Type{
		"Store.": reflect.TypeFor[*sqlusers.Store](), "Service.": reflect.TypeFor[*sqlusers.Service](),
	} {
		for m := range typ.Methods() {
			all = append(all, prefix+m.Name)
		}
	}
	slices.Sort(all)
	if want := slices.Sorted(maps.Keys(covered)); !slices.Equal(all, want) {
		t.Errorf("methods = %v\ncovered = %v", all, want)
	}
}

func assertNoSecrets(t *testing.T, c sqlusers.Recorded) {
	t.Helper()
	encoded, err := json.Marshal(c)
	must(t, err)
	var logged strings.Builder
	slog.New(slog.NewJSONHandler(&logged, nil)).Info("x", "change", c)
	slog.New(slog.NewTextHandler(&logged, nil)).Info("x", "change", c)
	out := string(encoded) + logged.String() + fmt.Sprintf("%+v %#v", c, c)
	if c.Account != nil {
		out += fmt.Sprintf("%+v %#v", *c.Account, *c.Account)
	}
	if c.Group != nil {
		out += fmt.Sprintf("%+v %#v", *c.Group, *c.Group)
	}
	for _, s := range secrets {
		if strings.Contains(out, s) {
			t.Errorf("%s holds %q: %s", c.Action, s, out)
		}
	}
}

// No type reachable from Recorded can hold a secret: there are no byte slices
// or interfaces, and no field is named after one.
func TestRecordedHasNoSecretFields(t *testing.T) {
	t.Parallel()
	allowed := map[string]bool{"PasswordChanged": true, "HasPassword": true}
	seen := map[reflect.Type]bool{}
	var walk func(reflect.Type, string)
	walk = func(typ reflect.Type, path string) {
		switch typ.Kind() {
		case reflect.Pointer:
			walk(typ.Elem(), path)
		case reflect.Slice, reflect.Array:
			if typ.Elem().Kind() == reflect.Uint8 {
				t.Errorf("%s holds bytes", path)
			}
			walk(typ.Elem(), path)
		case reflect.Struct:
			if seen[typ] || typ.PkgPath() == "time" {
				return
			}
			seen[typ] = true
			for f := range typ.Fields() {
				name := strings.ToLower(f.Name)
				for _, bad := range []string{"password", "hash", "secret", "totp", "recovery", "digest", "code", "key"} {
					if strings.Contains(name, bad) && !allowed[f.Name] {
						t.Errorf("%s.%s is named like a secret", path, f.Name)
					}
				}
				walk(f.Type, path+"."+f.Name)
			}
		case reflect.Interface, reflect.Map, reflect.Func, reflect.Chan, reflect.UnsafePointer:
			t.Errorf("%s is a %s, which could hold anything", path, typ.Kind())
		default: // the other kinds cannot hold text of their own
		}
	}
	walk(reflect.TypeFor[sqlusers.Recorded](), "Recorded")
}

func TestRecordedContent(t *testing.T) {
	t.Parallel()
	e, r := newRecordEnv(t)
	ctx := t.Context()
	admin := e.user("alice", "admin")
	bob, carol := e.user("bob", "viewer"), e.user("carol")
	g := e.group("team", []rbac.Role{"editor"}, bob)
	as := as(ctx, admin.ID)

	// Revocations are done by the time the change is recorded.
	var revoked int
	r.order = func() { revoked = len(e.revoked) }
	r.reset(false)
	must(t, e.update(as, carol.ID, sqlusers.Change{Disabled: new(true)}))
	if revoked != 1 {
		t.Errorf("WithRevoke ran %d times before the record, want 1", revoked)
	}
	r.order = nil
	if got := r.got[0]; !got.Account.Disabled || got.Account.Version != carol.Version+1 || r.by[0] != admin.ID {
		t.Errorf("recorded %+v by %q", got.Account, r.by[0])
	}

	r.reset(false)
	must(t, e.members(as, g.ID, sqlusers.MemberChange{Add: []string{carol.ID}, Remove: []string{bob.ID}}))
	got := r.got[0]
	if !slices.Equal(got.Added, []string{carol.ID}) || !slices.Equal(got.Removed, []string{bob.ID}) || got.Group.Members != 1 {
		t.Errorf("members: %+v", got)
	}

	r.reset(false)
	must(t, e.deleteGroup(as, g.ID))
	if got := r.got[0]; got.Group.Name != "team" || got.Group.Members != 1 || !slices.Equal(got.Removed, []string{carol.ID}) {
		t.Errorf("deleted group: %+v %+v", got, got.Group)
	}

	r.reset(false)
	must(t, e.store.LinkIdentity(ctx, bob.ID, "https://idp.example", "b"))
	if got := r.got[0].Identity; got == nil || *got != (sqlusers.IdentityRef{Issuer: "https://idp.example", Subject: "b"}) {
		t.Errorf("identity = %+v", got)
	}

	r.reset(false)
	must(t, e.deleteUser(as, bob.ID))
	if got := r.got[0].Account; got.Username != "bob" || !slices.Equal(got.Roles, []rbac.Role{"viewer"}) {
		t.Errorf("deleted account: %+v", got)
	}

	// A refused write records nothing.
	r.reset(false)
	wantCode := e.deleteUser(as, admin.ID)
	if !errors.Is(wantCode, sqlusers.ErrLastAdmin) || len(r.got) != 0 {
		t.Errorf("refused delete: %v, recorded %+v", wantCode, r.got)
	}
}

// Several record functions run in order, each with values of its own, and a
// later one's error undoes the earlier one's writes.
func TestRecordSeveral(t *testing.T) {
	t.Parallel()
	var calls []string
	var fail bool
	first := func(_ context.Context, _ *sqlitedb.Tx, c sqlusers.Recorded) error {
		calls = append(calls, "first "+c.Account.Username)
		c.Account.Username = "changed"
		return nil
	}
	second := func(_ context.Context, _ *sqlitedb.Tx, c sqlusers.Recorded) error {
		calls = append(calls, "second "+c.Account.Username)
		if fail {
			return errBoom
		}
		return nil
	}
	e := newEnvOn(t, newDB(t), policy(), append(storeOptions(), sqlusers.WithRecord(first), sqlusers.WithRecord(second))...)
	if a := e.user("bob"); a.Username != "bob" {
		t.Errorf("result = %q", a.Username)
	}
	if !slices.Equal(calls, []string{"first bob", "second bob"}) {
		t.Errorf("calls = %v", calls)
	}
	fail = true
	_, err := e.svc.Create(t.Context(), sqlusers.NewAccount{Username: "carol"})
	if !errors.Is(err, errBoom) {
		t.Fatalf("error = %v", err)
	}
}
