// Package password hashes and verifies passwords with Argon2id, stored as
// PHC strings such as "$argon2id$v=19$m=65536,t=3,p=2$<salt>$<key>".
//
// # Entry points
//
// A [Hasher] does everything; its zero value uses [DefaultParams] (64 MiB,
// 3 passes, 2 lanes), a minimum of 12 characters, a maximum of 1024 bytes
// and at most 2 concurrent hashes. [New] configures one with options.
//
//   - [Hasher.Hash] normalizes a new password, checks its length and
//     returns a PHC string to store.
//   - [Hasher.Verify] checks a password against a stored PHC string in
//     constant time and reports whether the stored hash needs a rehash
//     because it was made with other parameters.
//   - [Hasher.VerifyDummy] spends the same time as a failed Verify, for
//     logins to accounts that do not exist.
//   - [Hasher.Normalize] applies the password policy alone.
//   - [Calibrate] tunes the number of passes to a time budget.
//
// # Normalization and policy
//
// Passwords are normalized to Unicode NFKC before hashing, so equivalent
// spellings of the same characters match. Invalid UTF-8 and NUL bytes are
// rejected. A password longer than the maximum is rejected, never
// truncated. The minimum counts characters (code points) and is enforced
// only when hashing a new password, never when verifying. There are no
// composition rules.
//
// # Parameters and rehashing
//
// Each PHC string carries its own parameters, so changing [WithParams]
// does not break stored hashes: Verify still accepts them and returns
// needsRehash. The application then stores a new hash, replacing the old
// one only if it is unchanged (compare-and-swap). Parameters read from a
// stored hash are bounded ([MaxMemory], [MaxTime], ...) so a tampered row
// cannot exhaust memory.
//
// # Concurrency
//
// A Hasher is safe for concurrent use and must not be copied after first
// use. Argon2id is memory-hard by design, so a Hasher caps how many
// computations run at once ([WithConcurrency]); callers beyond the cap
// wait for a slot or for their context to end. Peak memory is about the
// concurrency times Params.Memory.
//
// # Threat model
//
// The module protects stored passwords against offline guessing after a
// database leak, keeps password and hash out of every error, compares in
// constant time and hides whether an account exists when the application
// calls VerifyDummy. It does not throttle online guessing, check breached
// password lists or keep passwords out of process memory; see the
// threat-model guide on the docs site.
package password
