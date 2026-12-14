---
title: Typed IDs for your domain
weight: 10
summary: "Declare one kind per entity, choose prefixes that last, convert between IDs and ULIDs, sort them and route IDs whose kind is known only at run time."
---

A typed ID such as `usr_01hf7yat0004hmasw9nf6yy093` carries two guarantees
that a plain string or ULID does not: the compiler will not let you pass an
order ID where a user ID is expected, and parsing rejects text that belongs
to another entity. This guide shows how to set up kinds for a whole domain
and the details that matter once IDs are stored and published.

## Declare the kinds

Put every kind of the domain in one file, so the prefixes are easy to
review together:

```go
package shop

import "github.com/aurimasniekis/go-x/ulid"

type (
    User    struct{}
    Order   struct{}
    Invoice struct{}
)

func (User) Prefix() ulid.Prefix    { return "usr" }
func (Order) Prefix() ulid.Prefix   { return "ord" }
func (Invoice) Prefix() ulid.Prefix { return "inv" }

type (
    UserID    = ulid.ID[User]
    OrderID   = ulid.ID[Order]
    InvoiceID = ulid.ID[Invoice]
)
```

Three rules keep this working:

- **The kind is an empty struct with a value receiver.** The package calls
  `Prefix` on the zero value of the kind (`var k K; k.Prefix()`), so the
  method must not depend on any state and must return the same constant
  every time.
- **Use a type alias (`=`), not a defined type.** `type UserID =
  ulid.ID[User]` is the same type as `ulid.ID[User]` and keeps all its
  methods: `String`, `MarshalText`, `Scan`, `Value` and the rest. A defined
  type (`type UserID ulid.ID[User]`) has none of them, so it would encode
  as an empty JSON object and could not be stored in a database.
- **Kinds are marker types, not your entities.** Keep the `User` struct
  with fields in your model package under another name, or name the kinds
  after the entity in a separate `ids` package (`ids.User`).

## Choose prefixes that last

A prefix is a lowercase letter followed by up to 62 lowercase letters or
digits: `usr`, `ord`, `v2key`. Upper case, a leading digit and `_` (the
[separator](../id.go) between prefix and ULID) are rejected.

The prefix is part of every ID you store, log, return from an API or
email to a customer. Treat it as a public contract:

- **Never change a prefix** once IDs with it exist. Old IDs would fail to
  parse with [`ErrPrefixMismatch`](parsing.md#errors).
- **Keep it short.** Every stored ID is `len(prefix) + 27` characters.
  Three or four letters are enough to tell entities apart in logs.
- **Keep prefixes unique** across kinds. Nothing in the package enforces
  it, but two kinds with the same prefix would parse each other's IDs.

`NewID`, `NewIDWith` and `NewIDAt` panic on an invalid prefix, because a kind is
declared in code and an invalid prefix is a programming error. `ParseID`
does not panic, but it can never succeed for such a kind. Catch both
problems, and duplicate prefixes, in one test:

```go
func TestKinds(t *testing.T) {
    t.Parallel()

    kinds := []struct {
        name     string
        prefix   ulid.Prefix
        validate func() error
    }{
        {"User", UserID{}.Prefix(), ulid.ValidateKind[User]},
        {"Order", OrderID{}.Prefix(), ulid.ValidateKind[Order]},
        {"Invoice", InvoiceID{}.Prefix(), ulid.ValidateKind[Invoice]},
    }
    seen := map[ulid.Prefix]string{}
    for _, k := range kinds {
        if err := k.validate(); err != nil {
            t.Errorf("%s: %v", k.name, err)
        }
        if other, dup := seen[k.prefix]; dup {
            t.Errorf("%s and %s share the prefix %q", k.name, other, k.prefix)
        }
        seen[k.prefix] = k.name
    }
}
```

`UserID{}.Prefix()` works on the zero ID: the prefix comes from the kind,
not from the value.

## Kinds without a prefix

A kind whose `Prefix` returns `""` gives IDs that are typed in Go but
render as a bare lowercase ULID, such as `01hf7yat0004hmasw9nf6yy093`.
Use one when the text form is already fixed, for example for IDs that were
stored as bare ULIDs before you adopted typed IDs:

```go
type Event struct{}

func (Event) Prefix() ulid.Prefix { return "" }

type EventID = ulid.ID[Event]
```

`ParseID[Event]` accepts only a bare ULID (in either case) and rejects
`usr_...` with `ErrPrefixMismatch`. In the other direction, a prefixed kind
rejects a bare ULID the same way. `ValidateKind` reports no error for an
empty prefix.

## Create IDs

| Function | Time component | Order within a millisecond |
| -------- | -------------- | -------------------------- |
| `ulid.NewID[K]()` | now | none: stateless, like `ulid.New` |
| `ulid.NewIDWith[K](g)` | the generator's clock | creation order |
| `ulid.NewIDAt[K](g, t)` | `t` | creation order |

`NewID` is enough when only the time of creation matters. When several IDs
created in the same millisecond must sort in the order they were made, for
example rows inserted in a loop or events in a log, share one
[`Generator`](generator.md) and use `NewIDWith`. `NewIDAt` takes the time
from your data, which is how you import records and keep their original
creation times.

## Convert between IDs and ULIDs

`id.ULID()` returns the underlying [`ULID`](../ulid.go), and
`ulid.IDFrom[K](u)` gives a ULID a kind. Use them at the edges where the
kind is not part of the data, such as a binary database column (see
[JSON and SQL](storage.md)) or an untyped API:

```go
u := orderID.ULID()                 // drop the kind
again := ulid.IDFrom[Order](u)      // add it back: again == orderID
```

`IDFrom` performs no check: it is how you deliberately relabel a ULID, so
keep it out of request handling, where `ParseID` should check the prefix.
The zero ULID becomes the zero ID.

## The zero ID means "no ID"

The zero `ID` (`UserID{}`) is the absence of an ID: `IsZero` reports true,
`String` returns `""`, JSON encodes it as `""` (or leaves the field out
with `omitzero`) and a database stores it as `NULL`. Use it for optional
references instead of a pointer:

```go
type OrderRecord struct {
    ID         OrderID `json:"id"`
    Customer   UserID  `json:"customer"`
    ReplacedBy OrderID `json:"replaced_by,omitzero"`
}
```

One consequence: `usr_00000000000000000000000000`, whose ULID is all
zeros, would become the zero ID and print as `""`, so `ParseID` (and
`UnmarshalText`, `UnmarshalJSON` and `Scan` for non-empty text) refuse it
with an error wrapping `ErrZeroID`. Empty text and `NULL` still yield the
zero ID. Use `SplitID` to inspect such text without the check.

## Compare and sort

IDs are comparable values, so `==` and map keys work. `Compare` orders
them by creation time, and because the ULID part is fixed-width
lowercase base32 after the same prefix, IDs of one kind also sort
correctly as strings:

```go
slices.SortFunc(ids, UserID.Compare) // oldest first
```

Strings of mixed kinds sort by prefix first, then by time.

`id.Time()` returns the creation time, in the local time zone. Anyone who
sees an ID can read it, so do not use typed IDs where the creation time is
private. IDs are not secrets either: do not use them as access tokens.

## Prefixes known only at run time

When the prefix comes from data rather than from a type, for example one
of dozens of entity names in a table, use the string API. It produces and
checks the same text as typed IDs, so the two interoperate:

```go
id, err := ulid.NewPrefixed(name)   // "job_01hf7yat0004hmasw9nf6yy093"
if err != nil {
    return err                       // wraps ulid.ErrInvalidPrefix
}
ok := ulid.ValidPrefixed("job", id)  // true; false for another prefix
```

`MustNewPrefixed` panics instead of returning an error, for constant
prefixes. `Generator.NewPrefixed` and `Generator.NewPrefixedAt` do the same
from a [generator](generator.md), so IDs stay ordered within a millisecond
and tests can inject a clock and entropy. The prefix follows the rules in
[Choose prefixes that last](#choose-prefixes-that-last). `ValidPrefixed`
is false for an invalid prefix, a bare ULID, the all-zero ULID and any
other prefix; use `SplitID` or `ParseID` when you need the error. Prefer
typed IDs when the prefix is a constant: the compiler then checks it.

## Route IDs of unknown kind

Sometimes the kind is known only at run time, for example in a generic
`/objects/{id}` endpoint or an audit log that mixes entities.
`ulid.SplitID` parses any prefixed or bare ID into its prefix and ULID;
switch on the prefix and give the ULID its kind:

```go
func (s *Server) lookup(ctx context.Context, text string) (any, error) {
    prefix, u, err := ulid.SplitID(text)
    if err != nil {
        return nil, fmt.Errorf("lookup %q: %w", text, err)
    }
    switch prefix {
    case UserID{}.Prefix():
        return s.users.Get(ctx, ulid.IDFrom[User](u))
    case OrderID{}.Prefix():
        return s.orders.Get(ctx, ulid.IDFrom[Order](u))
    default:
        return nil, fmt.Errorf("lookup %q: unknown prefix %q", text, prefix)
    }
}
```

Here `IDFrom` is safe, because the prefix has just been checked. When the
kind is known in advance, use `ParseID` instead: it does the same work and
returns a typed error on a mismatch. See [Parsing and errors](parsing.md)
for everything `SplitID` and `ParseID` reject, and the
[examples](examples.md) for runnable versions of these snippets.
