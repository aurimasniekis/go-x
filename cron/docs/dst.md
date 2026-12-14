---
title: Daylight saving time
weight: 20
summary: "What a cron schedule does when its wall-clock time is skipped or repeated, and why interval schedules ignore DST."
---

A cron schedule is evaluated on the **wall clock of its zone**. Two nights
a year the wall clock and the instants disagree. The rules are fixed and
simple:

| Situation | Rule |
| --------- | ---- |
| A matching wall-clock minute **does not exist** (spring forward) | The run happens at the first instant after the gap. |
| A matching wall-clock minute **happens twice** (fall back) | The run happens once, at its first occurrence. |
| Anything else | The run happens at that wall-clock time. |

## Skipped hour

`America/New_York` jumps from 02:00 EST to 03:00 EDT on 2024-03-10.

| Schedule | Runs around the gap |
| -------- | ------------------- |
| `30 2 * * *` | 03-09 02:30 EST, **03-10 03:00 EDT**, 03-11 02:30 EDT |
| `0 * * * *` | 01:00 EST, **03:00 EDT**, 04:00 EDT |
| `*/30 * * * *` | 01:30 EST, **03:00 EDT**, 03:30 EDT |

A daily job is never lost, it only runs late. Several wall-clock times in
the gap (`*/30`) collapse into one run at the end of the gap.

## Repeated hour

On 2024-11-03 the clock goes from 02:00 EDT back to 01:00 EST, so 01:00 to
02:00 happens twice.

| Schedule | Runs around the overlap |
| -------- | ----------------------- |
| `30 1 * * *` | **11-03 01:30 EDT**, 11-04 01:30 EST (the second 01:30 is skipped) |
| `0 * * * *` | 01:00 EDT, 02:00 EST, 03:00 EST (the second 01:00 is skipped) |

Each wall-clock time fires at most once per day, so a minutely or hourly
cron schedule has a longer gap that night. If you need a run every real
hour across the change, use an interval schedule.

Half-hour changes (such as `Australia/Lord_Howe`) follow the same rules
with a 30 minute gap or overlap.

## Intervals

[`Every`](../cron.go) counts elapsed time from an anchor and never looks at
the zone's offsets: `Every(24*time.Hour, anchor, tz)` fires 24 real hours
apart, so a 09:00 anchor becomes 10:00 local after spring forward. The zone
only sets the location of the returned times. For "every day at 09:00 local"
use a cron expression.

## Missed runs

[`Missed`](../missed.go) uses the same occurrences, so a gap or overlap
night counts as one run, never two.

## Time zone data

Zones are loaded with `time.LoadLocation`. On hosts or containers without a
tz database, import `time/tzdata` somewhere in your program.
