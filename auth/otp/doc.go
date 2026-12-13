// Package otp implements one-time second-factor codes: RFC 6238 TOTP
// (the six-digit codes of authenticator apps) and recovery codes. It
// covers the cryptographic primitives only; enrollment state, storage,
// sealing of secrets and the rules for when a second factor is required
// belong to the application, and the guides describe how to build them.
//
// # TOTP
//
// A [TOTP] value holds the settings; its zero value is the common
// configuration (6 digits, 30-second period, HMAC-SHA-1, one step of
// clock-drift tolerance on each side). To enroll a user:
//
//	secret, err := totp.NewSecret(nil)                         // 20 random bytes
//	uri, err := totp.URI(secret, "Example", "alice@example.com") // show as a QR code
//	manual := otp.EncodeSecret(secret)                          // or for manual entry
//
// then confirm a first code with [TOTP.Verify] before turning the factor
// on. To sign in, call Verify with the stored secret and the last step the
// user redeemed, and store the returned step atomically: it is the replay
// guard that makes every code single-use.
//
// [EncodeSecret] and [DecodeSecret] convert secrets to and from the base32
// text authenticator apps use.
//
// # Recovery codes
//
// [RecoveryCodes.Generate] returns single-use codes with 80 bits of
// randomness each, such as "7k3m-q9xd-2fha-8wzn". Store only their
// digests, computed over [NormalizeRecovery] of each code by a keyed
// digest such as [RecoveryHMAC], and check a typed code with
// [MatchRecovery], or [MatchRecoveryAny] when stored digests may sit under
// several rotated keys.
//
// # Security properties
//
// Verify and MatchRecovery compare in constant time and check every
// candidate without stopping at the first match. Errors never contain
// secrets or codes. Randomness comes from crypto/rand unless a reader is
// passed, which is meant for tests. Secrets returned by [TOTP.NewSecret]
// and [DecodeSecret] are credentials: seal them at rest.
//
// # Concurrency and zero values
//
// The package has no state. TOTP and RecoveryCodes are plain values whose
// zero values are ready to use, and every function is safe for concurrent
// use. Invalid settings (for example Digits: 5) are programming errors
// and make the methods panic, as each method documents.
package otp
