---
title: The SMBAK1 format
weight: 20
summary: "The wire format byte by byte, the data key wrapping, the frame nonce and authentication, and what opens go-spaceman backups."
---

SMBAK1 is the format go-spaceman uses to seal backup files; this module
writes and reads it unchanged. Integers are big-endian.

## Layout

```text
magic        8 bytes   "SMBAK1\n\x00"  (53 4d 42 41 4b 31 0a 00)
header_len   4 bytes   BE32, 1 to 4096
header       header_len bytes of JSON
frame*       one or more
```

A frame is:

```text
ct_len       4 bytes   BE32, 16 to 65552
ct           ct_len bytes: ChaCha20-Poly1305 ciphertext and 16-byte tag
```

Every frame holds up to 65536 bytes of plaintext. All frames but the last
are full; the last holds the remainder, which can be empty (the only frame
of an empty stream) or full (a stream whose length is a multiple of 65536
ends with a full final frame, never with an empty one).

## Header

JSON with these fields, in this order, no others (an unknown field is
rejected on reading):

| Field | JSON type | Content |
| ----- | --------- | ------- |
| `v` | number | `1` |
| `kind` | string | the stream's Kind, not empty |
| `backup_id` | string | the stream's ID, not empty |
| `kek_id` | string | `KeyWrapper.ID()` of the wrapper that wrapped the key |
| `salt` | base64 string | 16 random bytes (standard alphabet, padded) |
| `wrapped_dek` | base64 string | the data key wrapped by the wrapper |

The JSON is compact (no white space). A reader accepts any white space
and field order, because the bytes of the header are authenticated as
they are on disk.

## Keys

- **Data key (DEK):** 32 random bytes per stream.
- **Wrapped key:** `wrapper.Wrap(DEK, aad)` with
  `aad = "spaceman/bak/dek/v1|" + kind + "|" + backup_id` (the text
  concatenated; Kind and ID may contain `|`). The result is opaque to the
  format; its layout belongs to the wrapper.
- **Stream key:** `K = HKDF-SHA-256(secret = DEK, salt = salt, info =
  "spaceman/bak/payload/v1")`, 32 bytes (RFC 5869, with the salt from the
  header).

The labels say `spaceman` for every magic; a different `Header.Magic`
changes the bytes of the stream and the header hash, not these labels.

## Frames

Frame `i` (counting from 0) is
`ChaCha20-Poly1305(K, nonce, plaintext, aad = H)` with:

- **Nonce**, 12 bytes: three zero bytes, `i` as a BE64, and one byte that
  is `1` for the final frame and `0` for the others.
- **H** = SHA-256(`magic` || `header_len` as 4 bytes || `header`), the same
  for every frame.

These give the guarantees:

| Attack | Why it fails |
| ------ | ------------ |
| Edit a frame, the header, the magic or the frame length | The tag or H does not match |
| Reorder, repeat or drop a frame | The counter in the nonce is wrong |
| Cut the stream | The last frame present lacks the final flag |
| Append frames or bytes | The final frame must be last; extra bytes after it are an error |
| Make a non-final frame short | Rejected: non-final frames must be full |
| Splice frames from another stream | Different K and H |
| Move the stream to another Kind or ID | H no longer matches, so the first frame fails (the key aad `label\|kind\|id` is ambiguous when Kind or ID contain `\|`, so the wrapped key alone is not relied on) |

A reader tries the non-final nonce first and the final one second. A frame
that authenticates as final ends the stream; any byte after it is
`ErrInvalid`.

## Reading go-spaceman backups

The format is the same, but the data key is wrapped by that program's key
wrapper, not by [`keyring.LocalWrapper`](../../keyring/wrapper.go), whose wrapped
keys start with a format byte. The program's wrapper writes:

- wrapped key: 12-byte random nonce, then AES-256-GCM(KEK, nonce, DEK,
  aad) with its 16-byte tag (60 bytes in all);
- ID: the first 8 bytes of SHA-256("spaceman-kek-id" || KEK) as 16 lower-case
  hex digits.

To open its backups, implement a `keyring.KeyWrapper` with that behaviour
(ID, Wrap and Unwrap above; Unwrap returns `keyring.ErrDecrypt` when
authentication fails). The module's tests contain one in about thirty lines
and two streams written by go-spaceman with the documented test key
`00 01 02 ... 1f`, which must keep opening. A new wrapper (such as
`keyring.LocalWrapper`) works for new streams, but cannot read the old
ones and the other way round, because the wrapped key differs.

## Review status

The format has had no external cryptographic review. Its design is
conventional (a fresh key per stream, HKDF, a counter nonce with a final
flag, all header bytes in the additional data), and the tests cover
truncation, extension, reordering, repetition and modification at
every frame boundary, but nobody outside the project has checked it.
