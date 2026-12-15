package sqlitedb

import "time"

// Micros returns t as the number of microseconds since the Unix epoch, the
// form this package uses to persist times in INTEGER columns. Sub-microsecond
// precision is dropped (rounded toward the past for times before 1970 as for
// after). The zero time.Time has no special meaning: it maps to a large
// negative number, so store NULL (sql.Null[int64]) for "no time".
//
// Deprecated: go-x stores times as INTEGER milliseconds; use [Millis].
func Micros(t time.Time) int64 { return t.UnixMicro() }

// FromMicros returns the UTC time us microseconds after the Unix epoch; it is
// the inverse of [Micros]. Every int64 is valid and Micros(FromMicros(us)) ==
// us.
//
// Deprecated: go-x stores times as INTEGER milliseconds; use [FromMillis].
func FromMicros(us int64) time.Time { return time.UnixMicro(us).UTC() }
