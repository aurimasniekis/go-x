// Package live holds the current version of a value that is loaded from
// somewhere else, such as a set of rules, feature flags or a price table. It
// swaps new versions in atomically, refreshes on an interval and on a hint,
// and refuses to serve a value that has not been confirmed recently enough.
//
// # Entry points
//
// [New] builds a [Value] around a [Loader]. [Value.Run] keeps it fresh,
// [Value.Get] returns the current [Snapshot], [Value.GetFresh] demands a
// stricter age for one operation and asks the source if it has to,
// [Value.Kick] passes on a hint that something changed, [Value.OnChange]
// reports swaps, [Value.Status] reports how current the value is and
// [Value.MaxAge] how old it may get.
//
// # Freshness
//
// The age of a value is the time since the start of the last load that
// confirmed it: one that returned a newer snapshot, the same snapshot, or
// [ErrUnchanged]. A value older than the maximum age ([WithMaxAge],
// [DefaultMaxAge]) is not served. The maximum age bounds how long a value is
// used without confirmation; it never delays an update that has arrived.
// A negative age, which means the clock went backwards, is stale too.
//
// A value that was found too old, by [Value.Get], [Value.Status] or a failed
// load, stays stale until the next confirmation, whatever the clock does.
//
// A failed load never replaces or removes the current value. It is still
// served until it is older than the maximum age.
//
// # Zero value
//
// A zero [Value] has no loader and is never loaded: [Value.Get] and
// [Value.GetFresh] return [ErrNotLoaded] and [Value.Run] returns
// [ErrInvalidOption].
//
// # Concurrency
//
// All methods of [Value] are safe for concurrent use. Get takes no lock. A
// Value never calls its loader concurrently with itself.
package live
