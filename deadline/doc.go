// Package deadline runs several named deadlines from one timer, so nothing
// polls.
//
// A [Loop] takes [Task]s. Each task says when it next has work (Next) and
// does the work that is due (Due). The loop sleeps until the earliest of the
// Next times, runs a round, and sleeps again. [Loop.Kick] ends the sleep
// early, for example after a write that may have moved a deadline; a round in
// which a task failed is retried after an exponential backoff from the
// backoff module instead of at the next deadline. Panics in a task are
// recovered and count as failures.
//
// [Kicker] is the wake-up signal on its own: a non-blocking, coalescing
// channel that can carry keys saying what changed, for loops that do not fit
// [Loop].
//
// The zero [Loop] and the zero [Kicker] are ready to use. Both are safe for
// concurrent use; a Loop runs one [Loop.Run] at a time. Time comes from a
// [clock.Clock], so tests drive the loop with a clock.Fake and no sleeps.
package deadline
