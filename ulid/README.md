# ulid

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/ulid.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/ulid)

Sortable, unique identifiers ([ULIDs](https://github.com/ulid/spec)) and
typed, prefixed IDs built on them, such as `usr_01hf7yat0004hmasw9nf6yy093`.
Standard library only.

## Install

```sh
go get github.com/aurimasniekis/go-x/ulid@latest
```

## Usage

Declare one kind per entity, then create and parse typed IDs. The compiler
keeps kinds apart, and parsing checks the prefix:

```go
type User struct{}

func (User) Prefix() ulid.Prefix { return "usr" }

type UserID = ulid.ID[User]

id := ulid.NewID[User]()                  // usr_01hf7yat0004hmasw9nf6yy093
id, err := ulid.ParseID[User](r.PathValue("id"))
```

A kind whose `Prefix` returns `""` gives typed IDs without a prefix,
rendered as the bare lowercase ULID. Plain ULIDs need no kind:

```go
u := ulid.New()                           // 01HF7YAT0004HMASW9NF6YY093
u, err := ulid.Parse(s)                   // case-insensitive, strict
```

When IDs created in the same millisecond must sort in creation order, use a
`Generator`. The zero value is ready and safe for concurrent use:

```go
var gen ulid.Generator

u := gen.New()
id := ulid.NewIDWith[User](&gen)
```

When the prefix is known only at run time, use the string API, which is
wire-compatible with typed IDs:

```go
id, err := ulid.NewPrefixed("job")        // job_01hf7yat0004hmasw9nf6yy093; ErrInvalidPrefix if invalid
ok := ulid.ValidPrefixed("job", id)       // true
```

`ULID` and `ID` implement `encoding.TextMarshaler`/`TextUnmarshaler`,
`sql.Scanner` and `driver.Valuer`, so they work with `encoding/json` and
`database/sql` directly. The zero `ID` marshals to an empty string, is stored
as `NULL` and works with the `omitzero` JSON option.

## Behaviour

- **Format**: a 48-bit millisecond timestamp and 80 random bits, written as
  26 characters of Crockford's base32. `ULID.String` is uppercase (canonical);
  typed IDs are lowercase. Parsing accepts either case and rejects `I`, `L`,
  `O`, `U` and values that overflow 128 bits.
- **Ordering**: `New` is stateless, so ULIDs from the same millisecond are
  unordered. `Generator` makes them strictly increasing per millisecond, even
  for interleaved times. Instead of adding one, it steps by a random 1 to 256,
  so the next value is not guessable.
- **Determinism in tests**: `NewGenerator(WithClock(...), WithEntropy(...))`
  produces the same sequence on every run, with no sleeps.
- **Panics**: only for programming errors, and only where documented:
  `MustParse` and `MustParseID` with bad constants, a kind with an invalid
  prefix, or a time outside 1970 to year 10889.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md). See the repository's
[versioning policy](https://aurimasniekis.github.io/go-x/docs/versioning/).
