// Package sealstream seals and opens large streams, such as backup files,
// with authenticated encryption that detects truncation, appended data,
// reordered frames and any modification.
//
// [Seal] reads a stream, picks a fresh random data key, wraps it with a
// [keyring.KeyWrapper] and writes a header followed by frames of up to
// 64 KiB, each encrypted with ChaCha20-Poly1305 under a key derived from
// the data key with HKDF-SHA-256. The header is bound to every frame, the
// last frame carries a final flag, and the wrapped key is bound to a
// [Header] (Kind and ID), so a stream cannot be moved to another place.
// [Open] returns a reader of the plaintext.
//
// The wire format is SMBAK1, byte for byte the format go-spaceman writes
// for its backups, so streams sealed there open here (with a wrapper that
// reads that program's wrapped keys; see the format guide).
//
// A reader returned by [Open] hands out plaintext only after its frame
// authenticated, but a truncated stream looks valid until the end: read to
// io.EOF before trusting the data, and discard it on any other error.
//
// Memory use is a few frames, whatever the size of the stream. There are
// no package-level settings; [Seal] and [Open] are safe to call
// concurrently, the reader from [Open] is not safe for concurrent use.
// This format has had no external cryptographic review.
package sealstream
