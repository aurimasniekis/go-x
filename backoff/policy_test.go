package backoff_test

import (
	"errors"
	"math"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/backoff"
)

func fixed(r float64) func() float64 { return func() float64 { return r } }

func TestDelay(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		policy  backoff.Policy
		attempt int
		rnd     func() float64
		want    time.Duration
	}{
		{"zero policy first", backoff.Policy{}, 1, nil, time.Second},
		{"zero policy third", backoff.Policy{}, 3, nil, 4 * time.Second},
		{"zero policy capped", backoff.Policy{}, 20, nil, 5 * time.Minute},
		{"attempt zero counts as one", backoff.Policy{}, 0, nil, time.Second},
		{"negative attempt counts as one", backoff.Policy{}, -5, nil, time.Second},
		{"huge attempt", backoff.Policy{}, math.MaxInt, nil, 5 * time.Minute},
		{"factor three", backoff.Policy{Base: 10 * time.Millisecond, Factor: 3}, 3, nil, 90 * time.Millisecond},
		{"factor one is constant", backoff.Policy{Base: time.Second, Factor: 1}, 7, nil, time.Second},
		{"fractional factor", backoff.Policy{Base: time.Second, Factor: 1.5}, 3, nil, 2250 * time.Millisecond},
		{"custom cap", backoff.Policy{Base: time.Second, Max: 10 * time.Second}, 5, nil, 10 * time.Second},
		{"max equals base", backoff.Policy{Base: time.Second, Max: time.Second}, 4, nil, time.Second},
		{"max below base caps", backoff.Policy{Base: time.Minute, Max: time.Second}, 1, nil, time.Second},
		{"cap at max duration", backoff.Policy{Base: time.Hour, Max: math.MaxInt64}, 200, nil, math.MaxInt64},
		{"jitter rnd zero is full delay", backoff.Policy{Jitter: 0.5}, 2, fixed(0), 2 * time.Second},
		{"equal jitter half", backoff.Policy{Jitter: 0.5}, 2, fixed(0.5), 1500 * time.Millisecond},
		{"full jitter", backoff.Policy{Jitter: 1}, 3, fixed(0.25), 3 * time.Second},
		{"jitter applies after cap", backoff.Policy{Max: 10 * time.Second, Jitter: 0.5}, 10, fixed(0.5), 7500 * time.Millisecond},
		{"rnd one clamps below one", backoff.Policy{Jitter: 1}, 1, fixed(1), time.Nanosecond},
		{"rnd above one clamps", backoff.Policy{Jitter: 0.5}, 1, fixed(7), 500*time.Millisecond + time.Nanosecond},
		{"negative rnd clamps to zero", backoff.Policy{Jitter: 0.5}, 1, fixed(-1), time.Second},
		{"NaN rnd clamps to zero", backoff.Policy{Jitter: 0.5}, 1, fixed(math.NaN()), time.Second},
		{"negative base uses default", backoff.Policy{Base: -time.Second}, 1, nil, time.Second},
		{"negative max uses default", backoff.Policy{Max: -time.Second}, 30, nil, 5 * time.Minute},
		{"factor below one clamps to one", backoff.Policy{Factor: 0.5}, 5, nil, time.Second},
		{"NaN factor clamps to one", backoff.Policy{Factor: math.NaN()}, 5, nil, time.Second},
		{"infinite factor caps", backoff.Policy{Factor: math.Inf(1)}, 2, nil, 5 * time.Minute},
		{"jitter above one clamps", backoff.Policy{Jitter: 3}, 1, fixed(0.5), 500 * time.Millisecond},
		{"negative jitter is none", backoff.Policy{Jitter: -1}, 1, fixed(0.5), time.Second},
		{"NaN jitter is none", backoff.Policy{Jitter: math.NaN()}, 1, fixed(0.5), time.Second},
		{"subtract mode is the default", backoff.Policy{Jitter: 0.5, JitterMode: backoff.JitterSubtract}, 2, fixed(0.5), 1500 * time.Millisecond},
		{"unknown mode acts as subtract", backoff.Policy{Jitter: 0.5, JitterMode: 9}, 2, fixed(0.5), 1500 * time.Millisecond},
		{"symmetric low end", backoff.Policy{Jitter: 0.5, JitterMode: backoff.JitterSymmetric}, 2, fixed(0), time.Second},
		{"symmetric middle is unjittered", backoff.Policy{Jitter: 0.5, JitterMode: backoff.JitterSymmetric}, 2, fixed(0.5), 2 * time.Second},
		{"symmetric quarter", backoff.Policy{Jitter: 0.5, JitterMode: backoff.JitterSymmetric}, 2, fixed(0.25), 1500 * time.Millisecond},
		{"symmetric high end", backoff.Policy{Jitter: 0.5, JitterMode: backoff.JitterSymmetric}, 2, fixed(1), 3 * time.Second},
		{"symmetric NaN rnd is low end", backoff.Policy{Jitter: 0.5, JitterMode: backoff.JitterSymmetric}, 2, fixed(math.NaN()), time.Second},
		{"symmetric capped at max", backoff.Policy{Max: 10 * time.Second, Jitter: 0.5, JitterMode: backoff.JitterSymmetric}, 10, fixed(0.99), 10 * time.Second},
		{"symmetric below cap", backoff.Policy{Max: 10 * time.Second, Jitter: 0.5, JitterMode: backoff.JitterSymmetric}, 10, fixed(0), 5 * time.Second},
		{"symmetric full jitter low end", backoff.Policy{Jitter: 1, JitterMode: backoff.JitterSymmetric}, 1, fixed(0), 0},
		{"symmetric without jitter", backoff.Policy{JitterMode: backoff.JitterSymmetric}, 3, fixed(0.9), 4 * time.Second},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := tt.policy.Delay(tt.attempt, tt.rnd); got != tt.want {
				t.Errorf("Delay(%d) = %v, want %v", tt.attempt, got, tt.want)
			}
		})
	}
}

func TestDelayNoJitterSkipsRand(t *testing.T) {
	t.Parallel()
	called := false
	backoff.Policy{}.Delay(3, func() float64 { called = true; return 0.5 })
	if called {
		t.Error("rnd called for a policy without jitter")
	}
}

func TestDelayDefaultRand(t *testing.T) {
	t.Parallel()
	p := backoff.Policy{Base: time.Second, Jitter: 1}
	for range 100 {
		if d := p.Delay(1, nil); d < 0 || d > time.Second {
			t.Fatalf("Delay with default rand = %v, want within [0, 1s]", d)
		}
	}
}

// TestDelayBounds checks, for random valid policies, attempts and jitter
// draws, that each delay stays within its documented bounds and never
// shrinks as failures add up.
func TestDelayBounds(t *testing.T) {
	t.Parallel()
	src := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // seeded for reproducible property cases
	for i := range 20000 {
		p := backoff.Policy{
			Base:   time.Duration(src.Int64N(int64(time.Hour))) + 1,
			Factor: 1 + src.Float64()*4,
			Jitter: src.Float64(),
		}
		p.Max = p.Base + time.Duration(src.Int64N(int64(24*time.Hour)))
		if err := p.Validate(); err != nil {
			t.Fatalf("case %d: generated policy invalid: %v", i, err)
		}
		attempt := src.IntN(80)
		r := src.Float64()

		got := p.Delay(attempt, fixed(r))
		full := p.Delay(attempt, fixed(0))
		low := time.Duration(float64(full) * (1 - p.Jitter))
		if got < 0 || got > p.Max || got > full || got < low-1 {
			t.Fatalf("case %d: %+v Delay(%d, %v) = %v, want within [%v, %v], max %v", i, p, attempt, r, got, low, full, p.Max)
		}
		if next := p.Delay(attempt+1, fixed(r)); next < got {
			t.Fatalf("case %d: %+v Delay(%d) = %v is below Delay(%d) = %v", i, p, attempt+1, next, attempt, got)
		}
	}
}

func TestDelaySymmetricBounds(t *testing.T) {
	t.Parallel()
	src := rand.New(rand.NewPCG(3, 4)) //nolint:gosec // seeded for reproducible property cases
	for i := range 20000 {
		p := backoff.Policy{
			Base:       time.Duration(src.Int64N(int64(time.Hour))) + 1,
			Factor:     1 + src.Float64()*4,
			Jitter:     src.Float64(),
			JitterMode: backoff.JitterSymmetric,
		}
		p.Max = p.Base + time.Duration(src.Int64N(int64(24*time.Hour)))
		attempt := src.IntN(80)
		r := src.Float64()

		got := p.Delay(attempt, fixed(r))
		plain := backoff.Policy{Base: p.Base, Max: p.Max, Factor: p.Factor}.Delay(attempt, nil)
		low := time.Duration(float64(plain) * (1 - p.Jitter))
		high := min(time.Duration(float64(plain)*(1+p.Jitter))+1, p.Max)
		if got < low-1 || got > high || got > p.Max {
			t.Fatalf("case %d: %+v Delay(%d, %v) = %v, want within [%v, %v], max %v", i, p, attempt, r, got, low, high, p.Max)
		}
	}
}

func TestJitterModeString(t *testing.T) {
	t.Parallel()
	tests := []struct {
		mode backoff.JitterMode
		want string
	}{
		{backoff.JitterSubtract, "subtract"},
		{backoff.JitterSymmetric, "symmetric"},
		{backoff.JitterMode(7), "JitterMode(7)"},
	}
	for _, tt := range tests {
		if got := tt.mode.String(); got != tt.want {
			t.Errorf("JitterMode(%d).String() = %q, want %q", int(tt.mode), got, tt.want)
		}
	}
}

func TestValidate(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		policy backoff.Policy
		ok     bool
	}{
		{"zero", backoff.Policy{}, true},
		{"full", backoff.Policy{Base: time.Second, Max: time.Minute, Factor: 1.5, Jitter: 1}, true},
		{"factor one", backoff.Policy{Factor: 1}, true},
		{"max equals base", backoff.Policy{Base: time.Second, Max: time.Second}, true},
		{"base above default max only", backoff.Policy{Base: time.Hour}, false},
		{"base above default max with max", backoff.Policy{Base: time.Hour, Max: 2 * time.Hour}, true},
		{"negative base", backoff.Policy{Base: -1}, false},
		{"negative max", backoff.Policy{Max: -1}, false},
		{"max below base", backoff.Policy{Base: time.Minute, Max: time.Second}, false},
		{"factor below one", backoff.Policy{Factor: 0.9}, false},
		{"negative factor", backoff.Policy{Factor: -2}, false},
		{"NaN factor", backoff.Policy{Factor: math.NaN()}, false},
		{"negative jitter", backoff.Policy{Jitter: -0.1}, false},
		{"jitter above one", backoff.Policy{Jitter: 1.1}, false},
		{"NaN jitter", backoff.Policy{Jitter: math.NaN()}, false},
		{"symmetric mode", backoff.Policy{Jitter: 0.5, JitterMode: backoff.JitterSymmetric}, true},
		{"unknown mode", backoff.Policy{JitterMode: 5}, false},
		{"negative mode", backoff.Policy{JitterMode: -1}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := tt.policy.Validate()
			if tt.ok {
				if err != nil {
					t.Errorf("Validate() = %v, want nil", err)
				}
				return
			}
			if !errors.Is(err, backoff.ErrInvalidPolicy) {
				t.Errorf("Validate() = %v, want ErrInvalidPolicy", err)
			}
		})
	}
}
