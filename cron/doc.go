// Package cron computes when cron and fixed-interval schedules fire in an
// IANA time zone, previews the next runs and decides which runs were missed.
//
// It uses only the standard library and has its own five-field parser.
//
// # Entry points
//
//   - [Parse] reads a five-field cron expression (or a macro such as
//     @daily) and a zone name into a [Schedule].
//   - [Every] builds a [Schedule] that fires every fixed duration from an
//     anchor instant.
//   - [Schedule.Next] and [Schedule.Upcoming] answer "when next?".
//   - [Missed] applies a [Policy] ([Skip], [Once], [CatchUp]) to the runs
//     that fell between the last handled run and now.
//
// # Daylight saving time
//
// Cron expressions are evaluated on the wall clock of the schedule's zone.
// A wall-clock time that does not exist (spring forward) fires at the first
// instant after the gap; a wall-clock time that happens twice (fall back)
// fires once, at its first occurrence. Interval schedules count elapsed
// time and ignore the zone's offset changes. The guide docs/dst.md has the
// full rules with examples.
//
// # Zero values and concurrency
//
// The zero [Schedule] never fires: Next returns the zero time and Upcoming
// returns an empty slice. The zero [Policy] is [Skip]. Schedule and Policy
// are immutable values and safe for concurrent use by multiple goroutines.
//
// Zones are loaded with [time.LoadLocation], so the host needs a tz
// database (or the program imports time/tzdata).
package cron
