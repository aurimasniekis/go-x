// Package ulid generates and parses ULIDs (Universally Unique
// Lexicographically Sortable Identifiers) and prefixed, typed identifiers
// built on them, such as "usr_01hf7yat0004hmasw9nf6yy093".
//
// # ULIDs
//
// A [ULID] is 128 bits: a 48-bit Unix timestamp in milliseconds followed by
// 80 random bits. Its canonical text form is 26 characters of Crockford's
// base32 (0-9 and A-Z without I, L, O and U), so ULIDs sort by creation
// time both as bytes and as strings. See https://github.com/ulid/spec.
//
// [New] returns a ULID for the current time with fresh randomness. It keeps
// no state, so two ULIDs created in the same millisecond are unordered
// relative to each other.
//
// # Monotonic generation
//
// A [Generator] issues ULIDs that strictly increase within each
// millisecond, in the order they are created, even when callers pass
// interleaved times to [Generator.NewAt]. Instead of adding one, it steps
// the random part by a random amount between 1 and 256, so the next ULID
// cannot be guessed from the previous one. The zero Generator is ready to
// use and safe for concurrent use; [NewGenerator] accepts options to inject
// a clock and an entropy source, which makes tests deterministic.
//
// # Typed identifiers
//
// An [ID] is a ULID tagged with a kind: a marker type that supplies its
// [Prefix]. It renders as prefix + "_" + the ULID in lowercase. Declare one
// kind per entity:
//
//	type User struct{}
//
//	func (User) Prefix() ulid.Prefix { return "usr" }
//
//	type UserID = ulid.ID[User]
//
//	id := ulid.NewID[User]()            // usr_01hf7yat0004hmasw9nf6yy093
//	id, err := ulid.ParseID[User](s)    // fails unless s is a valid "usr_" ID
//
// The kind is part of the type, so the compiler rejects an ID[Order] where
// an ID[User] is expected. A kind whose Prefix returns "" gives typed IDs
// without a prefix, rendered as the bare lowercase ULID. [SplitID] parses
// an ID of any kind, prefixed or not, when the kind is only known at run
// time. Plain [ULID] values remain available for untyped use.
//
// Prefixes are part of a system's public contract: never change one once
// IDs with it have been stored or published.
//
// # Run-time prefixes
//
// When the prefix is data rather than a type, [NewPrefixed] returns the
// text form of a new ID, [MustNewPrefixed] panics on an invalid prefix, and
// [Generator.NewPrefixed] does the same from a generator with an injected
// clock and entropy. [ValidPrefixed] reports whether text is an ID with
// exactly a given prefix. The text is the same as a typed ID's, so
// [ParseID] accepts it and the prefix follows the same rules.
//
// # Encoding
//
// [ULID] and [ID] implement [encoding.TextMarshaler],
// [encoding.TextUnmarshaler], [database/sql.Scanner] and
// [database/sql/driver.Valuer], so they work with encoding/json and
// database/sql without adapters. ULID also implements the binary
// marshaling interfaces for compact 16-byte storage.
package ulid
