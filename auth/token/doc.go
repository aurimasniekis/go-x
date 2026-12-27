// Package token issues and checks opaque, prefixed bearer tokens such as
// API tokens and personal access tokens, and manages their records in a
// store the application provides.
//
// # Format
//
// A [Format] describes one kind of token: "<app>_<kind>_" followed by 43
// characters of base64url carrying 256 random bits, for example
// "acme_at_q3Jf0xg1lT9z8mV4nR2bKcWuY7pXeHsA5dGiLoNtB6E". The prefix makes
// leaked tokens easy to recognize for secret scanners and people. There is
// no checksum in the token. [Format.New] creates a token,
// [Format.Check] rejects text of the wrong shape before any lookup, and
// [Hint] gives the last characters to show in lists, and [Format.Redact]
// masks the secrets in a text.
//
// # Public identifiers
//
// A format from [NewPublicIDFormat] puts a random public identifier before
// the secret: "acme_at_k3j7qz2a_..." or, without a kind,
// "acme_k3j7qz2a_...". The identifier is kept in [Record.PublicID], survives
// redaction and finds the record with [Manager.FindByPublicID]. It needs a
// store that implements [PublicIDStore], or [NewManager] returns
// [ErrPublicIDUnsupported]. Tokens issued in an earlier format stay valid
// with [WithPreviousFormat].
//
// # Digests
//
// Stores keep a digest of each token, never the token. A [Hasher] makes
// the digests: [NewSHA256] (the default, unkeyed) or [NewHMAC] (keyed,
// with versioned keys so that keys can be rotated without invalidating
// tokens). Tokens are 256-bit random values, so no slow password hash is
// needed.
//
// # Manager
//
// A [Manager] issues tokens ([Manager.Issue]), authenticates them
// ([Manager.Authenticate]), lists and revokes them. It enforces lifetime
// bounds, an optional "never expires" mode, source CIDR restrictions,
// parent tokens (a child cannot outlive or exceed its parent and is
// revoked with it), and writes the last use at most once a minute.
// Authenticate returns the single error [ErrInvalid] for every refused
// token and reports the reason to an audit hook ([WithAudit]).
// [Manager.ValidateID] makes the same checks on a token ID without
// recording a use, to recheck a long-lived connection. Scope
// rules ([WithScopeCheck]) and owner status ([WithOwnerCheck]) are
// application callbacks.
//
// # Existing tokens
//
// An application that already issued tokens of its own format keeps
// accepting them with [WithLegacyFormat]: a [LegacyFormat] recognizes an old
// token and computes the digest its record is stored under. New tokens are
// always of the manager's Format. For an earlier [Format] of this module
// use [WithPreviousFormat] instead.
//
// # Storage
//
// Applications implement [Store] over their database. [MemoryStore] is an
// in-memory implementation for tests and small tools, and package
// tokentest checks any Store against the contract.
//
// # Transactions and purpose tokens
//
// [Manager.IssueTx], [Manager.IssuePurposeTx], [Manager.FindPurposeTx] and
// [Manager.RevokeTx] (and [Manager.RevokeReportTx], [Manager.RevokeOwnerTx]
// and [Manager.ValidateIDTx]) run in the caller's SQL transaction: they take a
// [Querier] and need a store that implements [TxStore], or return
// [ErrTxUnsupported]. [Manager.IssuePurpose] creates a secretless token: a
// record with a [Record.Purpose], no raw value and no digest, which
// [Manager.FindPurpose] looks up and which can never authenticate.
//
// # Revocation
//
// [Manager.Revoke] ends a token and its descendants and is not an error for a
// revoked one. [Manager.RevokeReport] and [Manager.RevokeReportTx] also
// report whether the call ended anything. They need a store that implements
// the optional [RevokeReporter] ([TxRevokeReporter] for the Tx variant), or
// return [ErrRevokeReportUnsupported].
//
// [Manager.RevokeOwner] and [Manager.RevokeOwnerTx] revoke every token of one
// owner and return how many they newly revoked. They work with any [Store]
// (the Tx variant with any [TxStore]).
//
// # Rename and expiry
//
// [Manager.Rename] and [Manager.SetExpiry], and their Tx variants, change a
// token's name or expiry without re-issuing it. They need a store that
// implements the optional [Updater] ([TxUpdater] for the Tx variants), or
// return [ErrUpdateUnsupported]. Each emits an audit event
// ([EventRenamed], [EventExpiryChanged]).
//
// # Concurrency and zero values
//
// [Format], [SHA256Hasher] and [HMACHasher] are immutable values, safe
// for concurrent use. A [Manager] is safe for concurrent use when its
// store and hooks are; it has no useful zero value, use [NewManager]. The
// zero [MemoryStore] is ready to use and safe for concurrent use. The zero
// Format and zero HMACHasher are invalid and return errors.
//
// See the module's guides for issuing tokens, implementing a store, key
// rotation and the threat model.
package token
