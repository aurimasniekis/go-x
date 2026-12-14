---
title: Seal and open streams
weight: 10
summary: "Choose a kind and ID, seal and open with a keyring wrapper, handle the errors, write output atomically and rotate the key-encryption key."
---

## Seal

```go
h := sealstream.Header{Kind: "file:" + path, ID: backupID}
err := sealstream.Seal(ctx, dst, src, w, h)
```

`w` is any [`keyring.KeyWrapper`](../../keyring/): a
`keyring.LocalWrapper` over a key file, or a wrapper around a key service.
Seal wraps a fresh data key with it, so the same wrapper can seal any
number of streams, and two seals of the same data differ.

- **Kind** says what the stream is ("manifest", "file:" and the path inside
  the backup). **ID** says which object it belongs to (the backup ID).
  Both are required, both are written in the clear in the header, and
  both are bound to the wrapped key and every frame. Do not put secrets in
  them.
- **Magic** is optional. Leave it empty for SMBAK1. A different value
  (4 to 32 bytes) writes a stream with that magic that only opens with
  the same magic; everything else in the format stays the same.
- The header, with its wrapped key, must fit 4096 bytes; that leaves
  room for kinds and IDs of a few hundred bytes.
- Seal reads `src` until it ends. If it fails, `dst` holds a partial
  stream. Write to a temporary file and rename it once Seal returned nil,
  or delete the object.

## Open

```go
r, info, err := sealstream.Open(ctx, src, w, sealstream.Header{Kind: kind, ID: id})
```

Pass the Kind and ID you expect: that is what stops a stream from being
swapped for another one sealed with the same key. An empty Kind or ID
accepts any, and `info` says what the stream turned out to be; use that
for tools that list or inspect, not for restores. `info` comes from the
header, which is authenticated only once the first frame has been read.

| Error | Meaning |
| ----- | ------- |
| `ErrWrongKey` | The header names another KEK than the wrapper's (the header is not yet authenticated, so the stream is not known to be damaged). Try another wrapper |
| `ErrInvalid` | Not a sealed stream, edited, reordered, extended, a different kind or ID than wanted, or the data key does not unwrap |
| `ErrTruncated` | The stream ended early. It also matches `ErrInvalid` |
| `ErrInvalidHeader` | `Header.Magic` is not 4 to 32 bytes, or Seal got an empty Kind or ID, one that is not valid UTF-8 (the header is JSON), or they are too long |
| the source's own error | A read error of the source other than `io.EOF` (for example a network failure), wrapped and neither `ErrTruncated` nor `ErrInvalid`: retry it |
| the wrapper's own error | For example an unreachable key service while unwrapping, wrapped and not `ErrInvalid` |

Unwrap errors count as `ErrInvalid` only when they match
`keyring.ErrDecrypt` or `keyring.ErrMalformed`; make a custom wrapper
return those for a bad key.

## Read to the end

The reader decrypts one frame at a time and returns its bytes once the
frame authenticated. That is what allows streams larger than memory, and
it has a consequence: when the data was cut at a frame boundary, you
only learn it from the read that would have returned the next frame.

- Read until `io.EOF`. A `nil` error from Open, or from reads that
  returned data, does not mean the stream is complete.
- Write the plaintext to a temporary destination and commit it when the
  read ended with `io.EOF`; discard it on any other error.
- After an error the reader keeps returning that error.

```go
tmp, err := os.CreateTemp(dir, "restore-*")
// ...
if _, err := io.Copy(tmp, r); err != nil {
    tmp.Close()
    os.Remove(tmp.Name())
    return err
}
```

The reader does not take a context: cancel by closing the source.

## Rotate the key-encryption key

The wrapped data key sits in every stream's header, so changing the KEK
means rewriting streams: open each with the old wrapper and seal it with the
new one. The wrapper's ID is stored too, so [`Open`](../open.go) fails fast with
`ErrWrongKey` when you pass the wrong generation, which lets a restore try
the available wrappers in turn.

## What is not covered

- The format hides the content, not its length: frame sizes reveal the
  stream length to within a frame, and Kind, ID and the wrapper's ID are
  public.
- It protects one stream. It cannot tell you that a whole stream is
  missing, or that an older, valid stream was put back; keep a list of
  expected objects (a sealed manifest) for that.
- The format has had no external cryptographic review.
