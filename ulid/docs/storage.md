---
title: JSON and SQL
weight: 20
summary: "How ULIDs and typed IDs are encoded in JSON and databases: text and binary columns, NULL and the zero value, sorting and the errors decoding returns."
---

`ULID` and `ID` implement the standard encoding interfaces, so
`encoding/json`, `database/sql` and anything else built on
`encoding.TextMarshaler` handle them without adapters. This guide covers
what each type writes, what it accepts back, and the choices you make when
designing columns and APIs.

## Text forms

| Value | Text form | Notes |
| ----- | --------- | ----- |
| `ULID` | `01HF7YAT0004HMASW9NF6YY093` | canonical: 26 characters, upper case |
| zero `ULID` | `00000000000000000000000000` | a valid ULID, not empty |
| `ID` with a prefix | `usr_01hf7yat0004hmasw9nf6yy093` | prefix, `_`, ULID in lower case |
| `ID` without a prefix | `01hf7yat0004hmasw9nf6yy093` | lower case |
| zero `ID` | empty | the "no ID" value |

Every decoder accepts the ULID part in either case, so text that went
through a case-insensitive system still parses. The prefix must match
exactly. Writers always produce the forms above, which matters for
sorting: compare text forms only when they were all written by this
package.

`String`, `MarshalText` and `AppendText` produce the same text.
`AppendText` appends to a buffer you own, which avoids an allocation when
building keys or log lines in a hot path:

```go
buf := make([]byte, 0, 64)
buf = append(buf, "order:"...)
buf, _ = id.AppendText(buf) // never fails
```

## JSON

Both types encode as JSON strings, and as map keys:

```go
type OrderRecord struct {
    ID         OrderID              `json:"id"`
    Customer   UserID               `json:"customer"`
    ReplacedBy OrderID              `json:"replaced_by,omitzero"`
    Lines      map[OrderID]LineItem `json:"lines,omitempty"`
}
```

- **Optional references.** Use the zero `ID` with `omitzero` for an
  optional field; no pointer is needed. Without `omitzero`, the zero ID
  encodes as `""`. `omitempty` does not leave out a struct type such as
  `ID`; `omitzero` does, because `ID` has an `IsZero` method.
- **Decoding.** A string is parsed as `ParseID` would, so a wrong prefix
  fails the whole `json.Unmarshal` call with an error that wraps
  `ErrPrefixMismatch` (see [Parsing and errors](parsing.md)). An empty
  string decodes to the zero ID. JSON `null` leaves the field unchanged,
  as `encoding/json` does for every type.
- **Plain ULIDs.** The zero `ULID` encodes as 26 zeros, not as `""`. It
  has an `IsZero` method too, so `omitzero` leaves it out. Decoding `""`
  into a `ULID` fails with `ErrInvalidLength`: there is no empty ULID.

## SQL: what is written

`Value` decides what `database/sql` sends to the driver:

| Value | Stored as |
| ----- | --------- |
| `ULID` | its canonical text form, `01HF7YAT0004HMASW9NF6YY093` |
| zero `ULID` | `00000000000000000000000000`, not `NULL` |
| `ID` | its text form, `usr_01hf7yat0004hmasw9nf6yy093` |
| zero `ID` | `NULL` |

So typed IDs map to nullable text columns directly:

```sql
CREATE TABLE orders (
    id          text PRIMARY KEY,   -- ord_...
    customer    text NOT NULL,      -- usr_...
    replaced_by text                -- NULL when the zero OrderID
);
```

```go
_, err := db.ExecContext(ctx,
    `INSERT INTO orders (id, customer, replaced_by) VALUES ($1, $2, $3)`,
    o.ID, o.Customer, o.ReplacedBy)
```

A column holding one kind is `len(prefix) + 27` characters wide, so a
`varchar(30)` fits a three-letter prefix; plain ULIDs fit in `char(26)`.

**Sorting in the database.** Text forms of one kind sort in creation
order byte by byte. If you rely on `ORDER BY id`, use a byte-wise
collation, such as `COLLATE "C"` in PostgreSQL, so locale rules cannot
reorder them.

## SQL: what is read back

`Scan` accepts:

| Source | `ULID.Scan` | `ID.Scan` |
| ------ | ----------- | --------- |
| `string` or `[]byte` with the text form | yes | yes, prefix checked |
| `[]byte` with 16 raw bytes | yes | no: `ErrInvalidLength`, saying the value is binary |
| `NULL` | zero `ULID` | zero `ID` |
| anything else | `ErrScanType` | `ErrScanType` |

Text that fails to parse returns the same errors as `Parse` and `ParseID`.
A row whose ID has the wrong prefix therefore fails to scan, which catches
a query that joins the wrong table.

### Telling NULL apart for plain ULIDs

`ULID.Scan` turns `NULL` into the zero ULID, and `ULID.Value` never writes
`NULL`. For a nullable column of plain ULIDs, wrap the value in
`sql.Null`, which handles `NULL` in both directions and calls the ULID's
own `Scan` and `Value` otherwise:

```go
var parent sql.Null[ulid.ULID]
if err := row.Scan(&parent); err != nil {
    return err
}
if parent.Valid {
    use(parent.V)
}
```

Typed IDs need no wrapper: the zero ID is `NULL` both ways.

### Binary columns

A ULID fits in 16 bytes (`BINARY(16)` in MySQL, `bytea` in PostgreSQL),
which halves the index size compared with text. `Value` always writes
text, so pass the raw bytes yourself, and let `Scan` read them back:

```go
// Write: a ULID is a [16]byte, so u[:] is the raw form.
_, err := db.ExecContext(ctx, `INSERT INTO events (id) VALUES ($1)`, u[:])

// Read: Scan recognises 16-byte values as binary.
var got ulid.ULID
err = db.QueryRowContext(ctx, `SELECT id FROM events LIMIT 1`).Scan(&got)
```

Binary ULIDs sort in creation order byte by byte, like the text form.

Typed IDs do not scan from binary, because the column does not carry the
prefix, so the kind check that catches a wrong join could not happen.
`ID.Scan` of 16 raw bytes fails with an error that wraps
`ErrInvalidLength` and says the value is the binary form. Store
`id.ULID()` and add the kind back after scanning:

```go
id := order.ID.ULID()
_, err := db.ExecContext(ctx, `INSERT INTO orders (id) VALUES ($1)`, id[:])

var u ulid.ULID
if err := row.Scan(&u); err != nil {
    return err
}
order.ID = ulid.IDFrom[Order](u)
```

A PostgreSQL `uuid` column is not a good fit: most drivers return it in its
36-character hyphenated form, which `Scan` rejects with `ErrInvalidLength`
(a driver that returns the 16 raw bytes works for a `ULID`, but not for an
`ID`). Use `bytea` or text.

## Other encodings

`ULID` also implements `encoding.BinaryMarshaler` and
`encoding.BinaryUnmarshaler` (16 bytes; any other length fails with
`ErrInvalidLength`), so `encoding/gob` and binary formats can use the
compact form. `ID` implements only the text interfaces: its text form is
what carries the kind.

The [examples](examples.md) show these round trips running: see
`ID.MarshalText`, `ID.UnmarshalText`, `ID.Value` and `ULID.Scan`.
