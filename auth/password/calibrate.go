package password

import (
	"context"
	"fmt"
	"math"
	"time"
)

// calibrationRuns is how many times Calibrate measures the base
// parameters; it keeps the fastest run to filter out scheduling noise.
const calibrationRuns = 3

// Calibrate measures how long one Argon2id hash with base takes on this
// machine and returns base with Time (the number of passes) raised so
// that a hash takes about target. Memory, Threads, KeyLen and SaltLen are
// kept: choose Memory for the host's memory budget first (see
// [DefaultParams]), then let Calibrate spend the time budget.
//
// The result's Time is never below base.Time nor above [MaxTime], so base
// is a floor. Calibrate runs three hashes with base without a concurrency
// cap and blocks meanwhile; run it at startup or from a command, not per
// request, and store the result in configuration rather than
// recalibrating on every start, because different parameters on different
// machines make every login rehash.
//
// It returns an error wrapping [ErrInvalidConfig] when base fails
// [Params.Validate] or target is not positive, or wrapping ctx.Err() when
// ctx ends between measurements.
func Calibrate(ctx context.Context, target time.Duration, base Params) (Params, error) {
	return calibrate(ctx, target, base, time.Now, argon2Derive)
}

func calibrate(ctx context.Context, target time.Duration, base Params, now func() time.Time, derive deriveFunc) (Params, error) {
	if err := base.Validate(); err != nil {
		return Params{}, err
	}
	if target <= 0 {
		return Params{}, fmt.Errorf("%w: target %v is not positive", ErrInvalidConfig, target)
	}
	pw := []byte("calibration password")
	salt := make([]byte, base.SaltLen)
	best := time.Duration(math.MaxInt64)
	for range calibrationRuns {
		if err := ctx.Err(); err != nil {
			return Params{}, fmt.Errorf("password: calibrate: %w", err)
		}
		start := now()
		derive(pw, salt, base)
		if d := now().Sub(start); d < best {
			best = d
		}
	}
	perPass := max(best/time.Duration(base.Time), 1)
	// Ceiling division written so that target+perPass-1 cannot overflow.
	passes := int64(target / perPass)
	if target%perPass != 0 {
		passes++
	}
	passes = min(max(passes, int64(base.Time)), MaxTime)
	out := base
	out.Time = uint32(passes) // clamped to base.Time..MaxTime above
	return out, nil
}
