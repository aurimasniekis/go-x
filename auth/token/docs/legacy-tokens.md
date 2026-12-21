---
title: Keeping existing tokens
weight: 15
summary: "Accept the API tokens an application issued before it moved to this module: describe the old format and migrate its rows into auth_api_tokens."
---

An application that already has API tokens does not need to reissue them. It
needs two things:

1. a [`LegacyFormat`](../legacy.go) that recognizes an old token string and
   computes the digest that was stored for it, and
2. the old records in the [`Store`](../store.go) the manager reads.

The manager then authenticates old and new tokens with the same
`Authenticate` call. New tokens are always issued in the manager's
`Format`, so old ones disappear as they expire or are replaced.

The old tokens' digests can only be carried over, never recomputed: stores
never held the raw tokens. So the digest function must be exactly the old one.

## Describe the old format

Say the old code issued `acme_<8 base32>_<43 base64url>` and stored the hex
text of SHA-256 over the whole string:

```go
var oldRE = regexp.MustCompile(`^acme_[a-z2-7]{8}_[A-Za-z0-9_-]{43}$`)

type oldFormat struct{}

func (oldFormat) Check(raw string) error {
    if len(raw) != 57 || !oldRE.MatchString(raw) {
        return token.ErrMalformed
    }
    return nil
}

func (oldFormat) Digest(raw string) ([]byte, error) {
    sum := sha256.Sum256([]byte(raw))
    return sum[:], nil // the bytes, not their hex text
}

m, err := token.NewManager(token.MustFormat("acme", "at"), store,
    token.WithLegacyFormat(oldFormat{}))
```

`Check` sees whatever a client sends, so it should reject by length first and
match the whole string. If the old code used a keyed hash or a salt, do the
same in `Digest`; return an error only when the digest cannot be computed (a
missing key), which `Authenticate` passes on as a server error. The digest
has to be a function of the token alone: a random salt per row cannot be
looked up.

For several old formats give `WithLegacyFormat` once for each.

## Migrate the rows into auth_api_tokens

This is for the `auth/sqlstore` token store. Its table, its columns and the
meaning of each are listed in that module's
[documentation](https://pkg.go.dev/github.com/aurimasniekis/go-x/auth/sqlstore).
The lookup is `digest = ?` with the bytes `Digest` returns, so `digest` must
be a BLOB of exactly those bytes. Hex text is converted with `unhex` (SQLite
3.41 or newer).

Suppose the old table is:

```sql
CREATE TABLE api_tokens (
    id           TEXT PRIMARY KEY,
    name         TEXT NOT NULL,
    owner_id     TEXT NOT NULL,
    last4        TEXT NOT NULL,
    token_hash   TEXT NOT NULL UNIQUE, -- hex SHA-256
    permissions  TEXT NOT NULL,        -- JSON array
    created_at   INTEGER NOT NULL,     -- Unix milliseconds
    expires_at   INTEGER,
    last_used_at INTEGER,
    revoked_at   INTEGER
);
```

and the application's scope type is:

```go
type Scope struct {
    Perms []string `json:"perms"`
}
```

Create the new table
with `sqlstore.Install` (or your own migration from `sqlstore.Schema`), then
copy the rows, once, in one transaction:

```sql
BEGIN;
INSERT INTO auth_api_tokens (
    id, digest, name, owner_id, parent_id, purpose, hint, scope, cidrs,
    created_at, expires_at, last_used_at, last_used_ip, revoked_at
)
SELECT
    id,
    unhex(token_hash),
    name,
    owner_id,
    '',                                       -- no parent token
    '',                                       -- no purpose
    last4,                                    -- shown in token lists
    json_object('perms', json(permissions)),  -- the JSON of your Scope type
    '',                                       -- any source address
    created_at,
    coalesce(expires_at, 0),                  -- 0 means never
    coalesce(last_used_at, 0),
    '',
    coalesce(revoked_at, 0)                   -- keep revocations
FROM api_tokens;
COMMIT;
```

Then check these:

- **Every column is NOT NULL** except `digest`. "Not set" is `0` for times and
  `''` for text.
- **Times are Unix milliseconds.** Convert seconds with `* 1000`, and text
  timestamps with `CAST(unixepoch(col, 'subsec') * 1000 AS INTEGER)`.
- **Revoked rows stay revoked.** Copy `revoked_at`, or leave revoked rows out.
  A revoked flag without a time needs a non-zero value such as `created_at`.
- **`digest` is never NULL.** A NULL marks a secretless record, so a token
  with it cannot authenticate. `unhex` returns NULL for text that is not hex;
  `SELECT count(*) FROM auth_api_tokens WHERE digest IS NULL` must be 0 right
  after the copy.
- **`scope` must decode** with `encoding/json` into your scope type.
- **`owner_id`** is whatever your application and `WithOwnerCheck` expect.
- **IDs** are kept as they are: any unique string works.
- **`cidrs`** is comma-separated canonical prefixes, such as
  `192.0.2.0/24,2001:db8::/48`.

If the old table is in another database file, `ATTACH` it and select from
`old.api_tokens`. Stop the old code from issuing and revoking before the
copy, or those changes are lost.

With another store, insert each row with `Store.Insert(ctx, record, digest)`.

## Afterwards

- A migrated record behaves like any other: it can be listed, renamed,
  revoked and purged. Lifetime bounds apply when a token is issued or its
  expiry is changed, so an old token that never expires keeps working.
- Legacy digests do not go through the manager's `Hasher`. With `NewHMAC`,
  old records are therefore not protected by the server key: whoever can
  write to the table can add a token of the old format. Set expiry times on
  old rows and remove the option when the last one is gone.
- To see what is left, count the live records that your migration copied, or
  look at their `last_used_at`.
