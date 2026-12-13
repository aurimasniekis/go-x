# auth/rbac

Role-based access control with domains on top of [Casbin](https://casbin.org): roles and permissions are
defined in code, grants are loaded from your store, and reloading swaps them atomically.

## Install

```sh
go get github.com/aurimasniekis/go-x/auth/rbac
```

## Usage

```go
policy := rbac.Policy{
    Roles: map[rbac.Role][]rbac.Permission{
        "viewer": {{Object: "doc", Action: "read"}},
        "editor": {{Object: "doc", Action: "read"}, {Object: "doc", Action: "write"}},
        "admin":  {{Object: "*", Action: "*"}},
    },
    Order: []rbac.Role{"viewer", "editor", "admin"},
}
// ctx is passed to the loader; New and Reload honour its cancellation.
e, err := rbac.New(ctx, policy, myStore) // myStore implements LoadGrants(ctx) ([]rbac.Grant, error)
if err != nil { /* ... */ }

e.Allowed("alice", "team-a", rbac.Permission{Object: "doc", Action: "write"})

// after grants change:
err = e.Reload(ctx)
```

- A grant in the global domain `*` applies in every domain; a grant in one domain applies only there.
- `Grant.Permissions` narrows a role (or, without a role, grants permissions directly).
- `AllowedAll` requires every subject to be allowed (false for none): authorize a token as the token and its
  creator.
- `Covers` and `Cap` keep a token's scope within its owner's permissions.

See the [guides](docs/) and the package documentation for details. Casbin is Apache-2.0 licensed.
