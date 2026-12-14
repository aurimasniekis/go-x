# sealstream

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/sealstream.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/sealstream)

Streaming authenticated encryption for large files such as backups: framed ChaCha20-Poly1305 (SMBAK1) with per-stream HKDF keys, a wrapped data key and truncation, append and reorder detection.

Each stream gets a fresh random data key, wrapped by a
[`keyring.KeyWrapper`](../keyring) and stored in the stream's header, so
opening needs only the key-encryption key. The header is authenticated
with every frame of up to 64 KiB, and the last frame carries a final
flag: a stream that is cut short, extended, reordered, edited or moved to
another kind or ID fails to open. Memory use stays at a few frames for
streams of any size.

The wire format is SMBAK1 as written by go-spaceman, documented byte by
byte in [the format guide](docs/format.md), and the tests include streams
written by go-spaceman.

> **Security notice.** The SMBAK1 format has had no external
> cryptographic review (go-spaceman records this in its ADR-0031). It uses
> standard primitives in a conventional way (HKDF-SHA-256, ChaCha20-Poly1305,
> a counter nonce, a header hash as additional data), but treat it as
> unreviewed before you depend on it for data you cannot afford to lose or
> leak.

## Install

```sh
go get github.com/aurimasniekis/go-x/sealstream@latest
```

## Usage

```go
kekBytes, err := keyring.LoadKEK("/etc/app/kek")
if err != nil {
    return err
}
w, err := keyring.NewLocalWrapper(kekBytes)
if err != nil {
    return err
}
h := sealstream.Header{Kind: "file:db/main.sqlite", ID: backupID}

// Seal: src is read to the end, dst gets the sealed stream.
if err := sealstream.Seal(ctx, dst, src, w, h); err != nil {
    return err
}

// Open: read to io.EOF before trusting the data.
r, info, err := sealstream.Open(ctx, sealed, w, h)
if err != nil {
    return err // ErrWrongKey, ErrInvalid, ErrTruncated, ...
}
_, err = io.Copy(out, r)
if err != nil {
    // errors.Is(err, sealstream.ErrTruncated) or ErrInvalid: discard out
}
```

Plaintext is released frame by frame after each frame authenticates, so
write it somewhere you can discard if the final read returns an error.

## Guides

- [Seal and open streams](docs/usage.md): headers, kinds and IDs, errors,
  atomic output, key rotation and what the reader guarantees.
- [The SMBAK1 format](docs/format.md): every byte of the wire format, the
  key derivation, and how to read go-spaceman backups.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
