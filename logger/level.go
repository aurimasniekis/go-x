package logger

import (
	"errors"
	"fmt"
	"log/slog"
	"strings"
)

// ErrInvalidLevel is returned (wrapped) by [ParseLevel] and [New] for a level
// name that is not recognized.
var ErrInvalidLevel = errors.New("logger: invalid level")

// ErrInvalidFormat is returned (wrapped) by [New] for a format other than
// "json" or "text".
var ErrInvalidFormat = errors.New("logger: invalid format")

// ParseLevelLenient parses a level name like [ParseLevel] but never fails: an
// unknown name becomes [slog.LevelInfo]. Use it for environment variables and
// flags where a typo must not stop a service from starting.
func ParseLevelLenient(s string) slog.Level {
	l, err := ParseLevel(s)
	if err != nil {
		return slog.LevelInfo
	}
	return l
}

// ParseLevel parses a level name, ignoring case and surrounding space.
//
// It accepts "debug", "info", "warn", "warning" and "error", each optionally
// followed by an offset as in [slog.Level.UnmarshalText] ("debug-2",
// "info+1"). An empty string is [slog.LevelInfo]. Anything else returns an
// error that wraps [ErrInvalidLevel].
func ParseLevel(s string) (slog.Level, error) {
	orig := s
	s = strings.TrimSpace(s)
	for i := range len(s) {
		if s[i] >= 0x80 { // ASCII folding only: no "ınfo" (dotless i)
			return slog.LevelInfo, fmt.Errorf("%w: %q", ErrInvalidLevel, orig)
		}
	}
	s = strings.ToUpper(s)
	if s == "" {
		return slog.LevelInfo, nil
	}
	if rest, ok := strings.CutPrefix(s, "WARNING"); ok {
		s = "WARN" + rest
	}
	var l slog.Level
	if err := l.UnmarshalText([]byte(s)); err != nil {
		return slog.LevelInfo, fmt.Errorf("%w: %q", ErrInvalidLevel, orig)
	}
	return l, nil
}
