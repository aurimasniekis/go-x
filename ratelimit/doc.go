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
// outcomes. [WithCeiling] adds a limit shared by all keys. [Bucket.ReadyAt]
// tells when the next token is ready, and [Bucket.Pause] blocks a key for a
// duration the other side announced (a Retry-After).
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
// schedule. Start each credential check with [Backoff.Attempt], which
// records the attempt before the check so that parallel guesses cannot
// slip past the schedule, then resolve it with [BackoffAttempt.Fail] or
// [BackoffAttempt.Succeed]. Every change is one atomic
// [BackoffStore.Update], so instances sharing a store never lose a count.
// Package ratelimittest checks a BackoffStore implementation.
//
// A store that writes SQL can also implement [TxStore] and take part in the
// caller's transaction: [Backoff.FailTx], [Backoff.ResetTx],
// [Backoff.BlockedTx], [BackoffAttempt.FailTx] and [BackoffAttempt.SucceedTx]
// pass a [Querier] (a *sql.Tx, say) to the store, and return
// [ErrTxUnsupported] if it is not a TxStore.
//
// # Keys and locks
//
// [IPKey] turns a client address into a key: IPv4 addresses as is, IPv6
// addresses by /64, since one client usually controls a whole /64.
// [IPKeyMask] chooses other prefix lengths. [Locks] is a mutex per key,
// to run work on one key (such as logins for one account) one at a time
// within a process.
//
// # Concurrency and zero values
//
// Every type is safe for concurrent use and must not be copied after first
// use. The zero [Bucket] and [Window] refuse every request and the zero
// [Backoff] returns [ErrNoStore] (and [Backoff.Attempt] with no keys returns
// [ErrNoKeys]): create them with [NewBucket],
// [NewWindow] and [NewBackoff]. The zero [MemoryStore] and [Locks] are
// ready to use. Every type accepts [WithClock], so tests need no sleeps.
//
// The guides on the module's documentation site cover endpoint limits,
// login throttling, implementing a store and the threat model.
package ratelimit
