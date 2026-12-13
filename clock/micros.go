package clock

import "time"

// Micros returns t as microseconds since the Unix epoch, the form for
// storing instants in integer columns (for example SQLite INTEGER). It
// rounds down, dropping any sub-microsecond part, and does not depend on t's
// location. The result is undefined for times outside the int64 range of
// microseconds, roughly the years -290308 to 294247. Values outside it wrap silently.
func Micros(t time.Time) int64 { return t.UnixMicro() }

// FromMicros returns the UTC time n microseconds after the Unix epoch; it is
// the inverse of [Micros]. Every int64 is valid, and
// Micros(FromMicros(n)) == n.
func FromMicros(n int64) time.Time { return time.UnixMicro(n).UTC() }
