---
title: Serve settings over HTTP
weight: 10
summary: "Use the version as an ETag, decode secret changes from request bodies, answer errors and record what changed."
---

## Read

Return the values, which secrets are set and the version as the `ETag` header.
Never return a secret: clients only write them.

```go
values, version, err := section.Get(ctx, db.Read())
if err != nil {
    return err
}
set, err := section.SecretsSet(ctx, db.Read())
if err != nil {
    return err
}
w.Header().Set("ETag", version.ETag())
return json.NewEncoder(w).Encode(response{Values: values, SecretsSet: set})
```

The two reads see separate snapshots; use `db.ReadTx` when they must agree.

A proxy that compresses responses may turn `"3"` into the weak tag `W/"3"`.
`ParseETag` refuses weak tags, so every save would answer 412: keep the proxy
from rewriting this tag.

## Update

```go
type update struct {
    Values  json.RawMessage                  `json:"values"`
    Secrets map[string]settings.SecretChange `json:"secrets"`
}

version, err := settings.ParseETag(r.Header.Get("If-Match"))
if err != nil {
    return err // 428 without the header, 412 for a tag that cannot match
}
var body update
if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
    return err
}
values, err := decodeSMTP(body.Values) // below
if err != nil {
    return err
}
var res settings.Result
err = db.Tx(ctx, "smtp.save", func(tx *sqlitedb.Tx) error {
    res, err = section.Put(ctx, tx, values, body.Secrets, version)
    if err != nil {
        return err
    }
    return recordAudit(ctx, tx, res.Changed) // same transaction
})
```

`Values` replace the stored ones as a whole, so **clients must send every
field**. A field left out decodes as zero, is stored, and overrides its default:
a browser tab opened before `limit` was added would save `limit: 0`. Refuse
missing and unknown members:

```go
func decodeSMTP(data []byte) (SMTP, error) {
    var v SMTP
    var sent map[string]json.RawMessage
    if err := json.Unmarshal(data, &sent); err != nil {
        return v, apperr.New(apperr.CodeInvalid, "values must be an object")
    }
    for _, name := range []string{"host", "port", "limit"} { // every field of SMTP
        if _, ok := sent[name]; !ok {
            return v, apperr.New(apperr.CodeInvalid, "values: %q is missing", name)
        }
    }
    dec := json.NewDecoder(bytes.NewReader(data))
    dec.DisallowUnknownFields()
    if err := dec.Decode(&v); err != nil {
        return v, apperr.New(apperr.CodeInvalid, "values cannot be decoded")
    }
    return v, nil
}
```

Do not decode over the current values instead: that merges maps and brings
removed entries back.

Each entry of `secrets` means:

| JSON | Effect |
| ---- | ------ |
| absent, `null` or `""` | keep the stored value |
| `"text"` | replace it |
| `{"clear": true}` | remove it |

The string `[REDACTED]`, which an encoded `SecretChange` carries, is refused, so
an echoed body cannot overwrite a secret with the placeholder. `Put` refuses it
too, so a `Replace` of a form value filled from a `redact.Secret` fails with
`ErrInvalid`. Request bodies
hold secrets in the clear: do not log them.

A section without a stored row has version 0, whose tag is `"0"`. A first write
with that tag succeeds only while no row exists.

## Errors

Every error wraps a sentinel inside an `apperr` code, so `errors.Is` works and
`apperr.HTTPStatus` gives the status.

| Sentinel | Status |
| -------- | ------ |
| `ErrVersion` | 412, or 428 from `ParseETag` without a tag |
| `ErrInvalid` | 400; 500 when a stored value is corrupt or no longer decodes |
| `ErrUnknownSecret` | 400 |
| `ErrSecretNotSet` | 404 |
| `ErrSecretUnreadable` | 500 |

A validator may return an `*apperr.Error` with `Fields`; they are kept on the
error of `Put`. The validator's messages are yours: keep confidential values out
of them.

## Audit

`Result` holds names only: the top-level JSON fields and the secrets that the
write changed, stored fields it dropped included. A replaced secret is always listed, since stored secrets are not
opened to compare them.
