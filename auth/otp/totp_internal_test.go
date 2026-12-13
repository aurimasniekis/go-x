package otp

import (
	"testing"
	"time"
)

func TestVerifyComputesEveryStep(t *testing.T) {
	t.Parallel()

	secret := []byte("12345678901234567890")
	at := time.Unix(1111111111, 0)

	tests := []struct {
		name     string
		totp     TOTP
		code     func(TOTP) string
		lastStep int64
		want     int
	}{
		{name: "match at first step", code: func(tt TOTP) string { return tt.Code(secret, tt.Step(at)-1) }, want: 3},
		{name: "match at current step", code: func(tt TOTP) string { return tt.Code(secret, tt.Step(at)) }, want: 3},
		{name: "no match", code: func(TOTP) string { return "000000" }, want: 3},
		{name: "replayed", code: func(tt TOTP) string { return tt.Code(secret, tt.Step(at)) }, lastStep: 37037037, want: 3},
		{name: "skew 3", totp: TOTP{Skew: 3}, code: func(tt TOTP) string { return tt.Code(secret, tt.Step(at)-3) }, want: 7},
		{name: "no skew", totp: TOTP{Skew: -1}, code: func(TOTP) string { return "123456" }, want: 1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			calls := 0
			counting := func(s []byte, step int64) uint32 {
				calls++

				return hotp(s, step)
			}

			tt.totp.verify(secret, tt.code(tt.totp), at, tt.lastStep, counting)

			if calls != tt.want {
				t.Errorf("HMAC calls = %d, want %d", calls, tt.want)
			}
		})
	}
}

func TestVerifyLatestStepWins(t *testing.T) {
	t.Parallel()

	// A generator that gives every step the same code makes the whole
	// window match.
	same := func([]byte, int64) uint32 { return 123456 }
	secret := []byte("12345678901234567890")
	at := time.Unix(1111111111, 0)
	now := TOTP{}.Step(at)

	tests := []struct {
		name     string
		lastStep int64
		wantStep int64
		wantOK   bool
	}{
		{name: "fresh", lastStep: 0, wantStep: now + 1, wantOK: true},
		{name: "after previous", lastStep: now - 1, wantStep: now + 1, wantOK: true},
		{name: "after latest", lastStep: now + 1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			step, ok := TOTP{}.verify(secret, "123456", at, tt.lastStep, same)
			if step != tt.wantStep || ok != tt.wantOK {
				t.Errorf("verify = %d, %v; want %d, %v", step, ok, tt.wantStep, tt.wantOK)
			}
		})
	}
}

func TestSelectInt64(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		v    int
		x, y int64
		want int64
	}{
		{name: "pick x", v: 1, x: 5, y: 9, want: 5},
		{name: "pick y", v: 0, x: 5, y: 9, want: 9},
		{name: "negative x", v: 1, x: -7, y: 9, want: -7},
		{name: "negative y", v: 0, x: 5, y: -9, want: -9},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := selectInt64(tt.v, tt.x, tt.y); got != tt.want {
				t.Errorf("selectInt64 = %d, want %d", got, tt.want)
			}
		})
	}
}
