---
title: Preconditions and pagination
weight: 20
summary: Optimistic concurrency with If-Match and ETag, and opaque cursor pages.
---


## If-Match and ETag

`ETag(v)` is a strong tag (a quoted hash of the JSON encoding of `v`). Send
it in the `ETag` header of reads and writes. Embed `humakit.IfMatchInput` in
the input of an update and check it:

```go
if err := humakit.IfMatch(in.IfMatch, humakit.ETag(current)); err != nil {
    return nil, humakit.Problem(err)
}
```

A missing header is 428 `precondition_required`; no matching tag is 412
`precondition_failed`. The header may list several tags, or be `*` for "any
existing resource". Comparison is strong, so weak tags (`W/"..."`) never
match.

### Stable tag format

The format of `ETag(v)` is stable API: a double quote, the lowercase hex of the
first 16 bytes of the SHA-256 of `json.Marshal(v)`, and a double quote. For
example `ETag(int64(3))` is `"4e07408562bedb8b60ce05c1decfe3ad"` (a test pins it).
A client can recompute it, but should echo the tag the server sent instead.

### ETags on list items

Embed `humakit.ETagField` in the item type and fill it with `TagItems`, giving
the value the single-item ETag is computed from (usually the version):

```go
type Note struct {
    humakit.ETagField
    ID      string `json:"id"`
    Version int64  `json:"version"`
}

page := humakit.Paginate(rows, size, cursorOf)
humakit.TagItems(page.Items, func(n Note) any { return n.Version })
```

Each item then carries `"etag"`, which the client sends back as `If-Match`; the
handler checks it against `humakit.ETag(version)` as above. This keeps the hash
on the server, so web clients need no copy of the algorithm.

## Cursors

Embed `humakit.PageParams` (`cursor`, `limit`: default 50, maximum 200) in a
list operation's input. Fetch `params.Size()+1` rows after the position from
`params.After()` (an invalid cursor is a 422 `validation_failed`), then:

```go
page := humakit.Paginate(rows, params.Size(), func(r Row) (key, id string) { return r.Created, r.ID })
return &Body{Body: page}, nil
```

`Page[T]` has `items` (never null) and `next_cursor` (absent on the last
page). Cursors are opaque base64 JSON, rejected when malformed or modified
(they must be canonical), but they are **not authenticated**: a client can
build a valid one, so use the decoded key and ID only as query values.
