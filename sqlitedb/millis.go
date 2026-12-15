package sqlitedb

import "time"

// Millis returns t as the number of milliseconds since the Unix epoch, the
// form go-x modules and the SQL tables convention use to persist times in
// INTEGER columns named *_at. Sub-millisecond precision is dropped (rounded
// toward the past, for times before 1970 as for after). The zero time.Time
// has no special meaning: it maps to a large negative number, so store NULL
// (sql.Null[int64]) for "no time".
func Millis(t time.Time) int64 { return t.UnixMilli() }

// FromMillis returns the UTC time ms milliseconds after the Unix epoch; it is
// the inverse of [Millis]. Every int64 is valid and Millis(FromMillis(ms)) ==
// ms.
func FromMillis(ms int64) time.Time { return time.UnixMilli(ms).UTC() }
