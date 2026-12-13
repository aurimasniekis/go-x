package rbac_test

import (
	"context"
	"fmt"

	"github.com/aurimasniekis/go-x/auth/rbac"
)

// exampleGrants is a stand-in for a database table.
type exampleGrants []rbac.Grant

func (g exampleGrants) LoadGrants(context.Context) ([]rbac.Grant, error) { return g, nil }

func examplePolicy() rbac.Policy {
	return rbac.Policy{
		Roles: map[rbac.Role][]rbac.Permission{
			"viewer": {{Object: "doc", Action: "read"}},
			"editor": {{Object: "doc", Action: "read"}, {Object: "doc", Action: "write"}},
			"admin":  {{Object: "*", Action: "*"}},
		},
		Order: []rbac.Role{"viewer", "editor", "admin"},
	}
}

// Roles are defined in code; grants say who holds which role in which domain. A grant in the global
// domain "*" applies in every domain.
func ExampleNew() {
	grants := exampleGrants{
		{Subject: "alice", Role: "editor", Domain: "team-a"},
		{Subject: "root", Role: "admin", Domain: rbac.Global},
	}
	e, err := rbac.New(context.Background(), examplePolicy(), grants)
	if err != nil {
		fmt.Println(err)
		return
	}
	write := rbac.Permission{Object: "doc", Action: "write"}
	fmt.Println(e.Allowed("alice", "team-a", write))
	fmt.Println(e.Allowed("alice", "team-b", write))
	fmt.Println(e.Allowed("root", "team-b", write))
	fmt.Println(e.Domains("alice"), e.RolesIn("alice", "team-a"))
	// Output:
	// true
	// false
	// true
	// [team-a] [editor]
}

// A grant that lists permissions is narrowed to them, for example an API token limited to reading.
func ExampleGrant() {
	e, _ := rbac.New(context.Background(), examplePolicy(), exampleGrants{
		{Subject: "token", Role: "editor", Narrowed: true, Domain: "team-a", Permissions: []rbac.Permission{{Object: "doc", Action: "read"}}},
	})
	fmt.Println(e.Allowed("token", "team-a", rbac.Permission{Object: "doc", Action: "read"}))
	fmt.Println(e.Allowed("token", "team-a", rbac.Permission{Object: "doc", Action: "write"}))
	// Output:
	// true
	// false
}

// Reload picks up changed grants; a concurrent Allowed sees the old or the new grants, never a mix.
func ExampleEngine_Reload() {
	var grants exampleGrants
	e, _ := rbac.New(context.Background(), examplePolicy(), loaderRef{&grants})
	read := rbac.Permission{Object: "doc", Action: "read"}
	fmt.Println(e.Allowed("bob", "d", read))
	grants = append(grants, rbac.Grant{Subject: "bob", Role: "viewer", Domain: "d"})
	_ = e.Reload(context.Background())
	fmt.Println(e.Allowed("bob", "d", read))
	// Output:
	// false
	// true
}

type loaderRef struct{ g *exampleGrants }

func (l loaderRef) LoadGrants(ctx context.Context) ([]rbac.Grant, error) { return l.g.LoadGrants(ctx) }

// Narrow a requested token scope to what its owner holds, then check the owner covers it.
func ExampleCap() {
	owner := []rbac.Permission{{Object: "doc", Action: "read"}, {Object: "doc", Action: "write"}}
	requested := []rbac.Permission{{Object: "doc", Action: "read"}, {Object: "user", Action: "delete"}}
	scope := rbac.Cap(owner, requested)
	fmt.Println(scope, rbac.Covers(owner, scope), rbac.Covers(owner, requested))
	// Output: [doc:read] true false
}
