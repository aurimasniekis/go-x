// Package keyring keeps versioned data keys separated by purpose and
// uses them to seal values with AES-256-GCM and to compute HMAC-SHA-256
// tags, for secrets at rest such as TOTP secrets, OAuth client secrets
// and lookup digests of tokens.
//
// # Keys
//
// Each [Purpose] ("field", "totp", "api-token", ...) has its own numbered
// key versions; the newest version that is not retired is active. A data
// key is 32 random bytes; HKDF-SHA-256 derives a sealing key and a MAC
// key from it per purpose. Data keys are stored only wrapped (encrypted)
// by a key-encryption key behind the [KeyWrapper] interface:
// [LocalWrapper] holds a 32-byte KEK in memory, and a KMS can implement
// the same interface. The [KeyStore] interface persists the wrapped keys
// and a canary that detects a wrong KEK or lost keys; implement it over
// the application's database ([MemoryStore] is for tests, and package
// keyringtest checks an implementation).
//
// # Entry points
//
//   - [Load] reads and unwraps the keys, creating missing purposes.
//   - [Keyring.Seal] and [Keyring.Open] encrypt and decrypt, binding
//     additional data built with [AAD] to the stored location.
//   - [Keyring.MAC], [Keyring.MACAll] and [Keyring.VerifyMAC] make and
//     check versioned tags.
//   - [Keyring.Rotate], [Keyring.NeedsReseal], [Keyring.Reseal] and
//     [Keyring.Retire] rotate a purpose's key; [RotateWrapper] moves all
//     keys to a new KEK.
//   - [Keyring.Sealer] and [Keyring.Hasher] adapt a purpose to the
//     Sealer and Hasher interfaces that consumer modules define, so they
//     need not import this module.
//
// # Loading the KEK
//
//   - [LoadKEK] reads it from a file that group and others cannot access and
//     that only the current user or root owns (Unix; elsewhere the
//     file's access control is not checked),
//     [LoadKEKEnv] from an environment variable, and [WriteKEKFile]
//     creates the file (never overwriting one).
//   - [DevKEKFile] generates a KEK next to the data on first use. It is
//     for development only: it protects nothing against someone who can
//     read the data directory.
//
// None of them logs, and their errors never contain the key.
//
// Sealed values are 1 format byte, the key version (4 bytes), a random
// 12-byte nonce, the ciphertext and a 16-byte tag; tags are 1 format byte,
// the version and a 32-byte HMAC. [SealedVersion] and [TagVersion] read
// the version without keys.
//
// # Concurrency and zero values
//
// A [Keyring] is safe for concurrent use; sealing, opening and MACs run
// from memory under a read lock. The zero Keyring holds no keys and fails
// with [ErrUnknownPurpose] or [ErrNotLoaded]. [MemoryStore] and
// [LocalWrapper] are safe for concurrent use; the zero MemoryStore is an
// empty store, the zero LocalWrapper is not usable.
//
// Errors never contain key material or plaintext. See the threat model in
// the module's documentation for what the keyring protects against.
package keyring
