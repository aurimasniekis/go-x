package sqlitetest

import "time"

// DefaultLimit exposes the limit computation.
func DefaultLimit(env string) time.Duration { return defaultLimit(env) }

// RaceEnabled reports whether the race detector is on.
const RaceEnabled = raceEnabled
