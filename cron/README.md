# cron

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/cron.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/cron)

Cron and interval schedules in an IANA zone: parse five-field specs, preview upcoming runs and apply missed-run policies across DST.

Standard library only, with its own five-field parser (ranges, steps, lists,
month and weekday names, `@daily`-style macros).

## Install

```sh
go get github.com/aurimasniekis/go-x/cron@latest
```

## Usage

```go
s, err := cron.Parse("30 9 * * MON-FRI", "Europe/Vilnius")
if err != nil {
    return err // wraps cron.ErrInvalidSpec or cron.ErrInvalidZone
}
next := s.Next(time.Now())
preview := s.Upcoming(time.Now(), 5)

// Fixed interval from an anchor.
every, _ := cron.Every(6*time.Hour, anchor, "UTC")

// After downtime: run the two most recent missed occurrences.
runs := cron.Missed(cron.CatchUp(2), lastHandled, time.Now(), s)
```

Daylight saving: a wall-clock time that does not exist runs at the first
instant after the gap, and one that happens twice runs once, at its first
occurrence. Intervals count elapsed time and ignore DST.

## Guides

- [Cron syntax](docs/syntax.md): fields, steps, names, macros, what is rejected.
- [Daylight saving time](docs/dst.md): skipped and repeated hours.
- [Missed runs and policies](docs/missed-runs.md): `Skip`, `Once`, `CatchUp(n)`.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
