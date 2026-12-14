package rbac_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/aurimasniekis/go-x/auth/rbac"
)

type loaderFunc func(context.Context) ([]rbac.Grant, error)

func (f loaderFunc) LoadGrants(ctx context.Context) ([]rbac.Grant, error) { return f(ctx) }

func static(g ...rbac.Grant) rbac.GrantLoader {
	return loaderFunc(func(context.Context) ([]rbac.Grant, error) { return g, nil })
}

func perm(o, a string) rbac.Permission { return rbac.Permission{Object: o, Action: a} }

func testPolicy() rbac.Policy {
	return rbac.Policy{
		Roles: map[rbac.Role][]rbac.Permission{
			"viewer": {perm("doc", "read")},
			"editor": {perm("doc", "read"), perm("doc", "write")},
			"admin":  {perm("*", "*")},
			"empty":  nil,
		},
		Order: []rbac.Role{"viewer", "editor", "admin"},
	}
}

func TestAllowed(t *testing.T) {
	t.Parallel()
	grants := []rbac.Grant{
		{Subject: "alice", Role: "editor", Domain: "d1"},
		{Subject: "bob", Role: "viewer", Domain: rbac.Global},
		{Subject: "root", Role: "admin", Domain: rbac.Global},
		{Subject: "tok", Role: "editor", Narrowed: true, Domain: "d1", Permissions: []rbac.Permission{perm("doc", "read")}},
		{Subject: "direct", Domain: "d2", Permissions: []rbac.Permission{perm("report", "export")}},
		{Subject: "bad-role", Role: "nope", Domain: "d1"},
		{Subject: "bad-narrow", Role: "viewer", Narrowed: true, Domain: "d1", Permissions: []rbac.Permission{perm("doc", "write")}},
		{Subject: "bad-empty", Role: "", Domain: "d1"},
		{Subject: "", Role: "admin", Domain: "d1"},
		{Subject: "bad-perm", Domain: "d1", Permissions: []rbac.Permission{perm("", "x")}},
	}
	e, err := rbac.New(t.Context(), testPolicy(), static(grants...))
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name     string
		sub, dom string
		p        rbac.Permission
		want     bool
	}{
		{"role in its domain", "alice", "d1", perm("doc", "write"), true},
		{"role other domain", "alice", "d2", perm("doc", "read"), false},
		{"role missing permission", "alice", "d1", perm("doc", "delete"), false},
		{"global grant applies everywhere", "bob", "d9", perm("doc", "read"), true},
		{"global grant in global domain", "bob", rbac.Global, perm("doc", "read"), true},
		{"global grant lacks permission", "bob", "d9", perm("doc", "write"), false},
		{"domain grant not in global", "alice", rbac.Global, perm("doc", "read"), false},
		{"wildcard role", "root", "anything", perm("x", "y"), true},
		{"narrowed allowed", "tok", "d1", perm("doc", "read"), true},
		{"narrowed excludes rest of role", "tok", "d1", perm("doc", "write"), false},
		{"direct grant", "direct", "d2", perm("report", "export"), true},
		{"direct grant other domain", "direct", "d1", perm("report", "export"), false},
		{"direct grant other permission", "direct", "d2", perm("report", "read"), false},
		{"unknown role ignored", "bad-role", "d1", perm("doc", "read"), false},
		{"over-wide narrowing ignored", "bad-narrow", "d1", perm("doc", "read"), false},
		{"empty grant ignored", "bad-empty", "d1", perm("doc", "read"), false},
		{"invalid direct permission ignored", "bad-perm", "d1", perm("", "x"), false},
		{"unknown subject", "nobody", "d1", perm("doc", "read"), false},
		{"empty subject", "", "d1", perm("doc", "read"), false},
		{"empty domain", "alice", "", perm("doc", "read"), false},
		{"invalid permission", "alice", "d1", perm("", "read"), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := e.Allowed(tt.sub, tt.dom, tt.p); got != tt.want {
				t.Errorf("Allowed(%q, %q, %v) = %v, want %v", tt.sub, tt.dom, tt.p, got, tt.want)
			}
		})
	}
}

func TestAllowedAll(t *testing.T) {
	t.Parallel()
	e, err := rbac.New(t.Context(), testPolicy(), static(
		rbac.Grant{Subject: "user", Role: "editor", Domain: "d"},
		rbac.Grant{Subject: "token", Role: "viewer", Domain: "d"},
	))
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name string
		subs []string
		p    rbac.Permission
		want bool
	}{
		{"both allow", []string{"user", "token"}, perm("doc", "read"), true},
		{"token limits user", []string{"user", "token"}, perm("doc", "write"), false},
		{"user alone", []string{"user"}, perm("doc", "write"), true},
		{"none", nil, perm("doc", "read"), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := e.AllowedAll(tt.subs, "d", tt.p); got != tt.want {
				t.Errorf("got %v, want %v", got, tt.want)
			}
		})
	}
}

func TestRolesAndDomains(t *testing.T) {
	t.Parallel()
	e, err := rbac.New(t.Context(), testPolicy(), static(
		rbac.Grant{Subject: "s", Role: "viewer", Domain: "b"},
		rbac.Grant{Subject: "s", Role: "editor", Domain: "a"},
		rbac.Grant{Subject: "s", Role: "empty", Domain: rbac.Global},
		rbac.Grant{Subject: "s", Role: "viewer", Narrowed: true, Domain: "c", Permissions: []rbac.Permission{perm("doc", "read")}},
		rbac.Grant{Subject: "s", Domain: "z", Permissions: []rbac.Permission{perm("a", "b")}},
		rbac.Grant{Subject: "t", Role: "admin", Domain: "a"},
	))
	if err != nil {
		t.Fatal(err)
	}
	if diff := cmp.Diff([]string{rbac.Global, "a", "b", "c", "z"}, e.Domains("s")); diff != "" {
		t.Errorf("Domains (-want +got):\n%s", diff)
	}
	if got := e.Domains("nobody"); len(got) != 0 {
		t.Errorf("Domains(nobody) = %v", got)
	}
	rolesTests := []struct {
		dom  string
		want []rbac.Role
	}{
		{"a", []rbac.Role{"editor", "empty"}},
		{"b", []rbac.Role{"empty", "viewer"}},
		{"c", []rbac.Role{"empty"}}, // narrowed grant is not a role
		{"z", []rbac.Role{"empty"}}, // direct grant is not a role
	}
	for _, tt := range rolesTests {
		if diff := cmp.Diff(tt.want, e.RolesIn("s", tt.dom)); diff != "" {
			t.Errorf("RolesIn(s, %s) (-want +got):\n%s", tt.dom, diff)
		}
	}
	holds := []struct {
		name string
		subs []string
		dom  string
		role rbac.Role
		want bool
	}{
		{"exact", []string{"s"}, "b", "viewer", true},
		{"stronger holds weaker", []string{"s"}, "a", "viewer", true},
		{"weaker does not hold stronger", []string{"s"}, "b", "editor", false},
		{"unordered role matches itself", []string{"s"}, "b", "empty", true},
		{"unordered role holds nothing else", []string{"s"}, "b", "admin", false},
		{"every subject", []string{"s", "t"}, "a", "editor", true},
		{"one subject lacks it", []string{"s", "t"}, "b", "viewer", false},
		{"narrowed is not a role", []string{"s"}, "c", "viewer", false},
		{"unknown role", []string{"s"}, "a", "nope", false},
		{"no subjects", nil, "a", "viewer", false},
		{"empty domain", []string{"s"}, "", "viewer", false},
		{"empty subject", []string{""}, "a", "viewer", false},
	}
	for _, tt := range holds {
		if got := e.HoldsRole(tt.subs, tt.dom, tt.role); got != tt.want {
			t.Errorf("%s: HoldsRole = %v, want %v", tt.name, got, tt.want)
		}
	}
}

func TestPermissions(t *testing.T) {
	t.Parallel()
	e, err := rbac.New(t.Context(), testPolicy(), static(
		rbac.Grant{Subject: "s", Role: "editor", Domain: "d"},
		rbac.Grant{Subject: "s", Role: "viewer", Domain: rbac.Global},
		rbac.Grant{Subject: "s", Domain: "d", Permissions: []rbac.Permission{perm("x", "y")}},
		rbac.Grant{Subject: "s", Domain: "other", Permissions: []rbac.Permission{perm("q", "q")}},
	))
	if err != nil {
		t.Fatal(err)
	}
	want := []rbac.Permission{perm("doc", "read"), perm("doc", "write"), perm("x", "y")}
	if diff := cmp.Diff(want, e.Permissions("s", "d")); diff != "" {
		t.Errorf("Permissions (-want +got):\n%s", diff)
	}
	if got := e.Permissions("nobody", "d"); len(got) != 0 {
		t.Errorf("Permissions(nobody) = %v", got)
	}
	rp := e.RolePermissions("editor")
	if diff := cmp.Diff([]rbac.Permission{perm("doc", "read"), perm("doc", "write")}, rp); diff != "" {
		t.Errorf("RolePermissions (-want +got):\n%s", diff)
	}
	rp[0] = perm("mutated", "x") // a copy: must not leak into the engine
	if e.RolePermissions("editor")[0].Object != "doc" {
		t.Error("RolePermissions returned the engine's own slice")
	}
	if e.RolePermissions("nope") != nil {
		t.Error("unknown role has permissions")
	}
}

func TestNewErrors(t *testing.T) {
	t.Parallel()
	loadErr := errors.New("db down")
	tests := []struct {
		name   string
		policy rbac.Policy
		loader rbac.GrantLoader
		want   error
	}{
		{"empty role name", rbac.Policy{Roles: map[rbac.Role][]rbac.Permission{"": nil}}, nil, rbac.ErrInvalidPolicy},
		{"reserved role name", rbac.Policy{Roles: map[rbac.Role][]rbac.Permission{"#x": nil}}, nil, rbac.ErrInvalidPolicy},
		{"empty permission", rbac.Policy{Roles: map[rbac.Role][]rbac.Permission{"r": {perm("", "a")}}}, nil, rbac.ErrInvalidPolicy},
		{"unknown order entry", rbac.Policy{Roles: map[rbac.Role][]rbac.Permission{"r": nil}, Order: []rbac.Role{"x"}}, nil, rbac.ErrInvalidPolicy},
		{"repeated order entry", rbac.Policy{Roles: map[rbac.Role][]rbac.Permission{"r": nil}, Order: []rbac.Role{"r", "r"}}, nil, rbac.ErrInvalidPolicy},
		{"loader error", testPolicy(), loaderFunc(func(context.Context) ([]rbac.Grant, error) { return nil, loadErr }), rbac.ErrLoad},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := rbac.New(t.Context(), tt.policy, tt.loader)
			if !errors.Is(err, tt.want) {
				t.Fatalf("err = %v, want %v", err, tt.want)
			}
			if errors.Is(err, rbac.ErrLoad) && !errors.Is(err, loadErr) {
				t.Errorf("loader error not wrapped: %v", err)
			}
		})
	}
}

func TestZeroPolicyAndNilLoader(t *testing.T) {
	t.Parallel()
	e, err := rbac.New(t.Context(), rbac.Policy{}, nil, rbac.WithLogger(nil))
	if err != nil {
		t.Fatal(err)
	}
	if e.Allowed("a", "d", perm("x", "y")) {
		t.Error("empty engine allowed something")
	}
	if err := e.Reload(t.Context()); err != nil {
		t.Errorf("Reload = %v", err)
	}
}

func TestReload(t *testing.T) {
	t.Parallel()
	var phase atomic.Int32
	loader := loaderFunc(func(context.Context) ([]rbac.Grant, error) {
		switch phase.Load() {
		case 0:
			return []rbac.Grant{{Subject: "a", Role: "viewer", Domain: "d"}}, nil
		case 1:
			return []rbac.Grant{{Subject: "b", Role: "viewer", Domain: "d"}}, nil
		}
		return nil, errors.New("down")
	})
	e, err := rbac.New(t.Context(), testPolicy(), loader)
	if err != nil {
		t.Fatal(err)
	}
	read := perm("doc", "read")
	if !e.Allowed("a", "d", read) || e.Allowed("b", "d", read) {
		t.Fatal("initial grants wrong")
	}
	phase.Store(1)
	if err := e.Reload(t.Context()); err != nil {
		t.Fatal(err)
	}
	if e.Allowed("a", "d", read) || !e.Allowed("b", "d", read) {
		t.Fatal("grants not replaced")
	}
	phase.Store(2)
	if err := e.Reload(t.Context()); !errors.Is(err, rbac.ErrLoad) {
		t.Fatalf("Reload err = %v", err)
	}
	if !e.Allowed("b", "d", read) {
		t.Fatal("failed reload dropped the previous grants")
	}
}

// TestReloadConcurrent alternates between two grant sets that each give "u" a different single role, while
// readers check that they only ever see one complete set (run with -race).
func TestReloadConcurrent(t *testing.T) {
	t.Parallel()
	var flip atomic.Bool
	loader := loaderFunc(func(context.Context) ([]rbac.Grant, error) {
		if flip.Load() {
			return []rbac.Grant{
				{Subject: "u", Role: "editor", Domain: "d"},
				{Subject: "v", Role: "editor", Domain: "d"},
			}, nil
		}
		return []rbac.Grant{
			{Subject: "u", Role: "viewer", Domain: "d"},
			{Subject: "v", Role: "viewer", Domain: "d"},
		}, nil
	})
	e, err := rbac.New(t.Context(), testPolicy(), loader)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	stop := make(chan struct{})
	var bad atomic.Int32
	for range 4 {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				if !e.Allowed("u", "d", perm("doc", "read")) || !e.Allowed("v", "d", perm("doc", "read")) {
					bad.Add(1) // read is held in both sets: a half-loaded policy would deny it
				}
				_ = e.RolesIn("u", "d")
				_ = e.Domains("v")
			}
		})
	}
	for i := range 200 {
		flip.Store(i%2 == 0)
		if err := e.Reload(t.Context()); err != nil {
			t.Error(err)
		}
	}
	close(stop)
	wg.Wait()
	if n := bad.Load(); n != 0 {
		t.Errorf("%d reads saw a half-loaded policy", n)
	}
}

func TestCovers(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		have, want []rbac.Permission
		covered    bool
	}{
		{"subset", []rbac.Permission{perm("a", "r"), perm("a", "w")}, []rbac.Permission{perm("a", "r")}, true},
		{"missing", []rbac.Permission{perm("a", "r")}, []rbac.Permission{perm("a", "r"), perm("a", "w")}, false},
		{"empty want", nil, nil, true},
		{"empty have", nil, []rbac.Permission{perm("a", "r")}, false},
		{"wildcard have", []rbac.Permission{perm("*", "*")}, []rbac.Permission{perm("a", "r")}, true},
		{"wildcard action", []rbac.Permission{perm("a", "*")}, []rbac.Permission{perm("a", "w"), perm("a", "r")}, true},
		{"wildcard action other object", []rbac.Permission{perm("a", "*")}, []rbac.Permission{perm("b", "r")}, false},
		{"wildcard want needs wildcard have", []rbac.Permission{perm("a", "r")}, []rbac.Permission{perm("a", "*")}, false},
		{"wildcard want covered", []rbac.Permission{perm("a", "*")}, []rbac.Permission{perm("a", "*")}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := rbac.Covers(tt.have, tt.want); got != tt.covered {
				t.Errorf("Covers = %v, want %v", got, tt.covered)
			}
		})
	}
}

func TestCap(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		have, limit []rbac.Permission
		want        []rbac.Permission
	}{
		{"intersection", []rbac.Permission{perm("a", "r"), perm("a", "w")}, []rbac.Permission{perm("a", "r"), perm("b", "r")}, []rbac.Permission{perm("a", "r")}},
		{"disjoint", []rbac.Permission{perm("a", "r")}, []rbac.Permission{perm("a", "w")}, nil},
		{"wildcard have is limited", []rbac.Permission{perm("*", "*")}, []rbac.Permission{perm("a", "r")}, []rbac.Permission{perm("a", "r")}},
		{"wildcard limit keeps have", []rbac.Permission{perm("a", "r")}, []rbac.Permission{perm("*", "*")}, []rbac.Permission{perm("a", "r")}},
		{"mixed wildcards", []rbac.Permission{perm("a", "*")}, []rbac.Permission{perm("*", "w")}, []rbac.Permission{perm("a", "w")}},
		{"duplicates removed and sorted", []rbac.Permission{perm("b", "r"), perm("a", "r"), perm("a", "r")}, []rbac.Permission{perm("*", "r")}, []rbac.Permission{perm("a", "r"), perm("b", "r")}},
		{"empty", nil, []rbac.Permission{perm("a", "r")}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := rbac.Cap(tt.have, tt.limit)
			if diff := cmp.Diff(tt.want, got); diff != "" {
				t.Errorf("Cap (-want +got):\n%s", diff)
			}
			if !rbac.Covers(tt.have, got) || !rbac.Covers(tt.limit, got) {
				t.Errorf("result %v not covered by both inputs", got)
			}
		})
	}
}

func TestNarrowedEmptyGrantsNothing(t *testing.T) {
	t.Parallel()
	owner := []rbac.Permission{perm("doc", "read")}
	capped := rbac.Cap(owner, []rbac.Permission{perm("user", "delete")})
	if len(capped) != 0 {
		t.Fatalf("Cap = %v, want empty", capped)
	}
	tests := []struct {
		name  string
		grant rbac.Grant
		want  bool
	}{
		{"narrowed with Cap result", rbac.Grant{Subject: "tok", Role: "admin", Narrowed: true, Domain: "d", Permissions: capped}, false},
		{"narrowed with nil", rbac.Grant{Subject: "tok", Role: "admin", Narrowed: true, Domain: "d"}, false},
		{"narrowed with empty slice", rbac.Grant{Subject: "tok", Role: "admin", Narrowed: true, Domain: "d", Permissions: []rbac.Permission{}}, false},
		{"permissions without Narrowed", rbac.Grant{Subject: "tok", Role: "admin", Domain: "d", Permissions: owner}, false},
		{"narrowed without role", rbac.Grant{Subject: "tok", Narrowed: true, Domain: "d", Permissions: owner}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e, err := rbac.New(t.Context(), testPolicy(), static(tc.grant))
			if err != nil {
				t.Fatal(err)
			}
			if got := e.Allowed("tok", "d", perm("x", "delete")); got != tc.want {
				t.Errorf("Allowed = %v, want %v", got, tc.want)
			}
			if got := e.RolesIn("tok", "d"); len(got) != 0 {
				t.Errorf("RolesIn = %v, want none", got)
			}
		})
	}
}

func TestCanonicalOrderWithColons(t *testing.T) {
	t.Parallel()
	e, err := rbac.New(t.Context(), testPolicy(), static(
		rbac.Grant{Subject: "s", Domain: "d", Permissions: []rbac.Permission{perm("doc:1", "read"), perm("doc", "1:read"), perm("doc:1", "read")}},
		rbac.Grant{Subject: "s", Domain: "d", Permissions: []rbac.Permission{perm("doc:1", "read")}},
	))
	if err != nil {
		t.Fatal(err)
	}
	want := []rbac.Permission{perm("doc", "1:read"), perm("doc:1", "read")}
	if diff := cmp.Diff(want, e.Permissions("s", "d")); diff != "" {
		t.Errorf("Permissions mismatch (-want +got):\n%s", diff)
	}
	if diff := cmp.Diff(want, rbac.Cap([]rbac.Permission{perm("doc:1", "read"), perm("doc", "1:read"), perm("doc:1", "read")}, []rbac.Permission{perm("*", "*")})); diff != "" {
		t.Errorf("Cap mismatch (-want +got):\n%s", diff)
	}
}

func TestPermissionString(t *testing.T) {
	t.Parallel()
	if got := perm("doc", "read").String(); got != "doc:read" {
		t.Errorf("String = %q", got)
	}
}

func TestSubjectNamedLikeRoleHoldsNothing(t *testing.T) {
	t.Parallel()
	e, err := rbac.New(t.Context(), testPolicy(), static(rbac.Grant{Subject: "alice", Role: "viewer", Domain: "d"}))
	if err != nil {
		t.Fatal(err)
	}
	for _, sub := range []string{"admin", "viewer", "editor"} {
		if e.Allowed(sub, "d", perm("doc", "write")) || e.Allowed(sub, "d", perm("doc", "read")) {
			t.Errorf("subject %q holds a role without a grant", sub)
		}
		if got := e.RolesIn(sub, "d"); len(got) != 0 {
			t.Errorf("RolesIn(%q) = %v, want none", sub, got)
		}
	}
}

func TestGrantToRoleNameDoesNotChain(t *testing.T) {
	t.Parallel()
	e, err := rbac.New(t.Context(), testPolicy(), static(
		rbac.Grant{Subject: "alice", Role: "viewer", Domain: "d"},
		rbac.Grant{Subject: "viewer", Role: "admin", Domain: "d"},
		rbac.Grant{Subject: "tok", Role: "viewer", Narrowed: true, Domain: "d", Permissions: []rbac.Permission{perm("doc", "read")}},
		rbac.Grant{Subject: "#\"viewer\" \"doc\":\"read\"", Role: "admin", Domain: "d"},
	))
	if err != nil {
		t.Fatal(err)
	}
	if e.Allowed("alice", "d", perm("doc", "write")) {
		t.Error("alice widened through a grant whose subject is a role name")
	}
	if e.Allowed("tok", "d", perm("doc", "write")) {
		t.Error("narrowed grant widened through a grant whose subject is a synthetic name")
	}
	if !e.Allowed("alice", "d", perm("doc", "read")) || !e.Allowed("tok", "d", perm("doc", "read")) {
		t.Error("legitimate access lost")
	}
}

func TestEmptySubjectReadsNothing(t *testing.T) {
	t.Parallel()
	e, err := rbac.New(t.Context(), testPolicy(), static(rbac.Grant{Subject: "alice", Role: "admin", Domain: "d"}))
	if err != nil {
		t.Fatal(err)
	}
	if got := e.Domains(""); len(got) != 0 {
		t.Errorf("Domains(\"\") = %v", got)
	}
	if got := e.RolesIn("", "d"); len(got) != 0 {
		t.Errorf("RolesIn(\"\") = %v", got)
	}
	if got := e.Permissions("", "d"); len(got) != 0 {
		t.Errorf("Permissions(\"\") = %v", got)
	}
}

func TestSyntheticNamesDoNotCollide(t *testing.T) {
	t.Parallel()
	carol := []rbac.Permission{perm("a\x1fb|c", "d")}
	dave := []rbac.Permission{perm("a", "b"), perm("c", "d")}
	for _, order := range [][]string{{"carol", "dave"}, {"dave", "carol"}} {
		var grants []rbac.Grant
		for _, s := range order {
			p := carol
			if s == "dave" {
				p = dave
			}
			grants = append(grants, rbac.Grant{Subject: s, Domain: "d", Permissions: p})
		}
		e, err := rbac.New(t.Context(), testPolicy(), static(grants...))
		if err != nil {
			t.Fatal(err)
		}
		if e.Allowed("dave", "d", perm("a\x1fb|c", "d")) || e.Allowed("carol", "d", perm("a", "b")) {
			t.Errorf("order %v: permissions leaked between direct grants", order)
		}
		if !e.Allowed("carol", "d", perm("a\x1fb|c", "d")) || !e.Allowed("dave", "d", perm("a", "b")) {
			t.Errorf("order %v: own permissions lost", order)
		}
	}
}

func TestZeroEngineDenies(t *testing.T) {
	t.Parallel()
	var e rbac.Engine
	if e.Allowed("a", "d", perm("x", "y")) || e.AllowedAll([]string{"a"}, "d", perm("x", "y")) || e.HoldsRole([]string{"a"}, "d", "viewer") {
		t.Error("zero Engine allowed")
	}
	if len(e.Domains("a")) != 0 || len(e.RolesIn("a", "d")) != 0 || len(e.Permissions("a", "d")) != 0 {
		t.Error("zero Engine returned data")
	}
}

func TestNewHonoursContext(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := rbac.New(ctx, testPolicy(), loaderFunc(func(ctx context.Context) ([]rbac.Grant, error) { return nil, ctx.Err() }))
	if !errors.Is(err, rbac.ErrLoad) || !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
}
