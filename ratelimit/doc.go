// Package ratelimit limits how often a key (a client address, an account,
// an API client) may do something, using the standard library only. It
// offers in-memory limiters for flooding and a persistent backoff for
// guessing credentials.
//
// # Endpoint limits
//
// A [Bucket] is a token bucket per key: rate requests per second with
// bursts of up to burst. [Bucket.Allow] and [Bucket.AllowN] take tokens and
// return how long to wait when there are too few, for a Retry-After header.
// [Bucket.Reserve] takes a token that can be refunded, to count only some
// outcomes. [WithCeiling] adds a limit shared by all keys.
//
// A [Window] counts requests per key in fixed periods ("5 per 15
// minutes"), which is easier to explain to users but allows bursts at
// window boundaries.
//
// Both keep their state in memory, bounded by [WithMaxKeys]: under a flood
// of new keys they first drop entries that hold no information, then let
// new keys share one overflow entry, so tracked keys are never reset by a
// flood.
//
// # Credential throttling
//
// A [Backoff] keeps failure counts in a [BackoffStore] (the application's
// database, or a [MemoryStore]) so that they survive restarts and are
// shared between instances. After a few free failures each failure doubles
// the time the key is blocked, up to a maximum; [Backoff.Delay] gives the
// schedule. Check [Backoff.Blocked] before the credential, call
// [Backoff.Fail] on failure and [Backoff.Reset] on success. Package
// ratelimittest checks a BackoffStore implementation.
//
// # Keys and locks
//
// [IPKey] turns a client address into a key: IPv4 addresses as is, IPv6
// addresses by /64, since one client usually controls a whole /64.
// [IPKeyMask] chooses other prefix lengths. [Locks] is a mutex per key, to
// make check, attempt and record one step per account.
//
// # Concurrency and zero values
//
// Every type is safe for concurrent use and must not be copied after first
// use. The zero [Bucket] and [Window] refuse every request and the zero
// [Backoff] returns [ErrNoStore]: create them with [NewBucket],
// [NewWindow] and [NewBackoff]. The zero [MemoryStore] and [Locks] are
// ready to use. Every type accepts [WithClock], so tests need no sleeps.
//
// The guides on the module's documentation site cover endpoint limits,
// login throttling, implementing a store and the threat model.
package ratelimit
