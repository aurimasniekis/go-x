package config

import (
	"math"
	"strconv"
	"strings"
	"time"
)

// Duration is a [time.Duration] that reads and writes the text form used in
// configuration files: a number with a unit, like "30s", "5m", "1h30m" or
// "7d". It implements [encoding.TextMarshaler] and
// [encoding.TextUnmarshaler], so it also works in JSON and YAML outside this
// package. Convert with time.Duration(d).
//
// Load accepts plain time.Duration fields with the same syntax; Duration is
// for types that are also marshaled elsewhere.
type Duration time.Duration

// ParseDuration parses a duration: an optional sign, an optional whole
// number of days with the unit "d", then anything [time.ParseDuration]
// accepts ("1d12h", "90m", "1.5s", "0"). A bare number other than 0 has no
// unit and is an error. It returns an error wrapping [ErrInvalidValue].
func ParseDuration(s string) (Duration, error) {
	t := strings.TrimSpace(s)
	bad := func() (Duration, error) {
		return 0, invalidf("invalid duration %s: use a number with a unit, like 30s, 5m, 2h or 7d", quote(s))
	}
	if t == "" {
		return bad()
	}
	neg := t[0] == '-'
	if t[0] == '-' || t[0] == '+' {
		t = t[1:]
		if t == "" || t[0] == '-' || t[0] == '+' {
			return bad()
		}
	}
	var total time.Duration
	if days, rest, ok := strings.Cut(t, "d"); ok {
		if !allDigits(days) {
			return bad()
		}
		n, err := strconv.ParseInt(days, 10, 64)
		if err != nil || n > int64(math.MaxInt64/(24*time.Hour)) {
			return 0, invalidf("duration %s out of range", quote(s))
		}
		total = time.Duration(n) * 24 * time.Hour
		t = rest
		if t == "" {
			return sign(total, neg), nil
		}
		if t[0] == '-' || t[0] == '+' {
			return bad()
		}
	}
	d, err := time.ParseDuration(t)
	if err != nil {
		return bad()
	}
	if total > time.Duration(math.MaxInt64)-d {
		return 0, invalidf("duration %s out of range", quote(s))
	}
	return sign(total+d, neg), nil
}

func sign(d time.Duration, neg bool) Duration {
	if neg {
		return Duration(-d)
	}
	return Duration(d)
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// String returns the duration like [time.Duration.String] without trailing
// zero units: "1h30m" instead of "1h30m0s", "5m" instead of "5m0s". Whole
// days are written in hours ("48h"). [ParseDuration] reads it back.
func (d Duration) String() string {
	s := time.Duration(d).String()
	if strings.HasSuffix(s, "m0s") {
		s = s[:len(s)-2]
	}
	if strings.HasSuffix(s, "h0m") {
		s = s[:len(s)-2]
	}
	return s
}

// MarshalText returns d.String().
func (d Duration) MarshalText() ([]byte, error) { return []byte(d.String()), nil }

// UnmarshalText parses text with [ParseDuration].
func (d *Duration) UnmarshalText(text []byte) error {
	v, err := ParseDuration(string(text))
	if err != nil {
		return err
	}
	*d = v
	return nil
}
