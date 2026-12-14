---
title: Cron syntax
weight: 10
summary: "The five fields, ranges, steps, lists, names, macros and day-of-month versus day-of-week, with what Parse rejects."
---

[`Parse`](../cron.go) reads the classic five-field form:

```text
┌ minute        0-59
│ ┌ hour        0-23
│ │ ┌ day of month  1-31
│ │ │ ┌ month     1-12 or JAN-DEC
│ │ │ │ ┌ day of week  0-7 or SUN-SAT (0 and 7 are Sunday; `MON-SUN` works)
* * * * *
```

## Each field

| Form | Meaning |
| ---- | ------- |
| `*` | every value (`?` is accepted as a synonym) |
| `5` | one value |
| `1-5` | an inclusive range |
| `*/15` | every 15th value of the whole field |
| `10/15` | from 10 to the field's maximum, every 15th |
| `10-40/10` | every 10th value inside a range |
| `1,15,20-25` | a list of any of the above |

Names are case-insensitive and can be used in lists and ranges
(`MON-FRI`, `JAN,JUL`). There are no seconds: the finest resolution is
one minute, and `Next` always returns a time on a minute boundary of the
zone's wall clock.

## Day of month and day of week

If both day fields are restricted (neither starts with `*`), a day matches
when **either** does: `0 0 13 * 5` fires on every 13th and on every
Friday. If one of them is a wildcard, both must match, which is the usual
single-field behaviour.

## Macros

| Macro | Same as |
| ----- | ------- |
| `@yearly`, `@annually` | `0 0 1 1 *` |
| `@monthly` | `0 0 1 * *` |
| `@weekly` | `0 0 * * 0` |
| `@daily`, `@midnight` | `0 0 * * *` |
| `@hourly` | `0 * * * *` |

## What is rejected

Every error wraps `ErrInvalidSpec` (or `ErrInvalidZone` for the zone):

- a wrong number of fields, out-of-range values, backwards ranges, a zero
  or signed step, unknown names and empty list items;
- expressions that can never fire, such as `0 0 31 2 *`;
- `TZ=` and `CRON_TZ=` prefixes: pass the zone as the second argument;
- `@every ...` and `@reboot`: use [`Every`](../cron.go) for fixed
  intervals;
- the zone name `Local`, which depends on the host. An empty zone is UTC.

```go
s, err := cron.Parse("30 9 * * MON-FRI", "Europe/Vilnius")
if errors.Is(err, cron.ErrInvalidSpec) {
    // report the message to whoever wrote the expression
}
```
