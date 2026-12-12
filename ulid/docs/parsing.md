---
title: Parsing and errors
weight: 40
summary: "Which parser to use, exactly what each accepts and rejects, the sentinel errors and how to turn them into responses for untrusted input."
---

Every way into the package from text ends in the same parser, so the rules
and errors below apply to `Parse`, `ParseID`, `SplitID`, `MustParse`,
`MustParseID`, `UnmarshalText` (and so JSON) and `Scan`.

## Which function to use

| Input | Use | Result |
| ----- | --- | ------ |
| a bare ULID | `ulid.Parse(s)` | `ULID` |
| an ID of a kind known in code | `ulid.ParseID[K](s)` | `ID[K]`, prefix checked |
| an ID whose kind is known only at run time | `ulid.SplitID(s)` | `Prefix` and `ULID` |
| a constant in code or a test | `ulid.MustParse`, `ulid.MustParseID[K]` | panics on error |
| a JSON field, a database column | the field's type does it | see [JSON and SQL](storage.md) |

Use the `Must` variants only for literals, where invalid input is a
programming error. They panic with the same error the non-panicking
function returns.

## What a valid ULID looks like

The text form is exactly 26 characters of Crockford's base32:

- **Alphabet:** `0123456789ABCDEFGHJKMNPQRSTVWXYZ`, in upper or lower
  case. `I`, `L`, `O` and `U` are not part of it.
- **Strict:** Crockford's spec also suggests reading `I` and `L` as `1`
  and `O` as `0`, and allows hyphens. This parser does neither: any such
  input is rejected, so one ULID has exactly two spellings, upper and
  lower case.
- **First character at most `7`:** 26 characters hold 130 bits; a ULID
  has 128, so larger first characters would overflow.
- **No trimming:** surrounding spaces or a trailing newline make the
  length wrong. Trim input yourself if it may contain them.

The smallest ULID is `00000000000000000000000000` and the largest
`7ZZZZZZZZZZZZZZZZZZZZZZZZZ`. Both parse.

## What a valid ID looks like

An ID is a prefix, `_` and a ULID, or a bare ULID for a kind without a
prefix. `ParseID[K]` and `SplitID` check it in this order:

1. **Split** at the first `_`. Without one, the whole text is parsed as a
   bare ULID with the empty prefix; text longer than 26 characters then
   fails with `ErrInvalidLength`, and the message says no `_` was found.
2. **Validate the prefix:** a lowercase letter, then up to 62 lowercase
   letters or digits.
3. **Parse the ULID** after the separator, by the rules above.
4. `ParseID` only: **compare the prefix** with the one kind `K` requires.

The order explains some results that may surprise you:

| Input to `ParseID[User]` | Error |
| ------------------------ | ----- |
| `USR_01hf7yat0004hmasw9nf6yy093` | `ErrInvalidPrefix`: prefixes are case-sensitive |
| `usr-01hf7yat0004hmasw9nf6yy093` | `ErrInvalidLength`: no `_`, so the whole text is read as a ULID; the message names the missing separator |
| `01hf7yat0004hmasw9nf6yy093` | `ErrPrefixMismatch`: a bare ULID has the empty prefix, so got `""`, want `"usr"` |
| `_01hf7yat0004hmasw9nf6yy093` | `ErrInvalidPrefix`: there is a `_`, but the prefix before it is empty |
| `usr_` | `ErrInvalidLength` |
| `usr_01HF7YAT0004HMASW9NF6YY093` | none: the ULID part may be upper case |

## Errors

All errors wrap one of these sentinels and add details, so compare with
`errors.Is`, never with `==` or by message:

| Sentinel | Meaning | Returned by |
| -------- | ------- | ----------- |
| `ErrInvalidLength` | the ULID part is not 26 characters (or 16 bytes in binary); also `ID.Scan` of 16 raw bytes | every parser, `UnmarshalBinary`, `Scan` |
| `ErrInvalidCharacters` | a character outside the alphabet | every parser, `Scan` |
| `ErrOverflow` | the first ULID character is greater than `7` | every parser, `Scan` |
| `ErrInvalidPrefix` | a prefix that breaks the prefix rules, such as an empty one before `_`; never text without `_` | `ParseID`, `SplitID`, `Prefix.Validate`, `ValidateKind`, `ID` decoding |
| `ErrPrefixMismatch` | a well-formed ID of another kind, including a bare ULID for a kind with a prefix | `ParseID`, `ID` decoding |
| `ErrScanType` | a database value that is neither text, bytes nor `NULL` | `Scan` |

The messages name the problem, which makes them safe and useful to return
to a client:

```text
ulid: invalid length: got 25 characters, want 26
ulid: invalid length: got 30 characters with no '_' separator, want a 26-character ULID or prefix_ULID
ulid: invalid length: got 16 bytes, the binary form of a ULID; an ID scans only its text form, which carries the prefix (scan into a ULID and use IDFrom)
ulid: invalid characters: 'u' at position 25
ulid: value overflows 128 bits: first character '8' is greater than '7'
ulid: invalid prefix: "USR" must start with a lowercase letter
ulid: prefix mismatch: got "ord", want "usr"
```

## Untrusted input

Parsing never panics on bad input and checks lengths before decoding
anything, so path segments, query parameters and headers can go straight
to `ParseID`. The package fuzzes its parsers to keep it that way. A handler that loads a user by ID:

```go
func (s *Server) getUser(w http.ResponseWriter, r *http.Request) {
    id, err := ulid.ParseID[User](r.PathValue("id"))
    switch {
    case errors.Is(err, ulid.ErrPrefixMismatch):
        // A valid ID of another kind: no user can have it.
        http.NotFound(w, r)
        return
    case err != nil:
        http.Error(w, err.Error(), http.StatusBadRequest)
        return
    }

    user, err := s.users.Get(r.Context(), id)
    // ...
}
```

Answering `404` for a mismatch treats `ord_...` like any other unknown
user ID; answering `400` with the message tells the client exactly what
is wrong. Either is reasonable, but decide once for the whole API.

When you only need to know whether input is valid, discard the value:

```go
if _, err := ulid.ParseID[User](s); err != nil {
    return fmt.Errorf("customer id: %w", err)
}
```

The wrapped error still matches `errors.Is(err, ulid.ErrPrefixMismatch)`
and the others.

## Prefixes from configuration

Prefixes are normally constants in a kind's `Prefix` method; check those
in a test with `ValidateKind` (see [Typed IDs](typed-ids.md)). A prefix
that arrives at run time, for example from configuration that decides
which kinds a service accepts, is checked with `Prefix.Validate`:

```go
p := ulid.Prefix(cfg.AcceptPrefix)
if err := p.Validate(); err != nil {
    return fmt.Errorf("config accept_prefix: %w", err)
}
```

`Validate` rejects the empty prefix; an empty prefix is only meaningful as
"no prefix" in a kind. The [examples](examples.md) show `ParseID`,
`Prefix.Validate` and `ValidateKind` with their output.
