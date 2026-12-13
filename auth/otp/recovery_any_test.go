package otp_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/auth/otp"
)

func TestMatchRecoveryAny(t *testing.T) {
	t.Parallel()

	current := otp.RecoveryHMAC(bytes.Repeat([]byte{1}, 32), "usr_1")
	old := otp.RecoveryHMAC(bytes.Repeat([]byte{2}, 32), "usr_1")
	older := otp.RecoveryHMAC(bytes.Repeat([]byte{3}, 32), "usr_1")
	digests := []func(string) []byte{current, old, older}

	stored := [][]byte{
		current(otp.NormalizeRecovery("0123-4567-89ab-cdef")),
		old(otp.NormalizeRecovery("ghjk-mnpq-rstv-wxyz")),
		older(otp.NormalizeRecovery("zzzz-zzzz-zzzz-zzzz")),
	}
	used := append([][]byte(nil), stored...)
	used[1] = nil
	both := [][]byte{
		old(otp.NormalizeRecovery("0123-4567-89ab-cdef")),
		stored[0],
	}

	tests := []struct {
		name      string
		digests   []func(string) []byte
		code      string
		stored    [][]byte
		wantIndex int
		wantKey   int
		wantOK    bool
	}{
		{name: "current key", digests: digests, code: "0123-4567-89ab-cdef", stored: stored, wantIndex: 0, wantKey: 0, wantOK: true},
		{name: "old key", digests: digests, code: " GHJK MNPQ RSTV WXYZ", stored: stored, wantIndex: 1, wantKey: 1, wantOK: true},
		{name: "oldest key", digests: digests, code: "zzzz-zzzz-zzzz-zzzz", stored: stored, wantIndex: 2, wantKey: 2, wantOK: true},
		{name: "unknown code", digests: digests, code: "0000-0000-0000-0000", stored: stored, wantIndex: -1, wantKey: -1},
		{name: "key not offered", digests: digests[:1], code: "ghjk-mnpq-rstv-wxyz", stored: stored, wantIndex: -1, wantKey: -1},
		{name: "used entry", digests: digests, code: "ghjk-mnpq-rstv-wxyz", stored: used, wantIndex: -1, wantKey: -1},
		{name: "lowest key wins", digests: digests, code: "0123-4567-89ab-cdef", stored: both, wantIndex: 1, wantKey: 0, wantOK: true},
		{name: "nil function skipped", digests: []func(string) []byte{nil, old}, code: "ghjk-mnpq-rstv-wxyz", stored: stored, wantIndex: 1, wantKey: 1, wantOK: true},
		{name: "empty digest skipped", digests: []func(string) []byte{func(string) []byte { return nil }, old}, code: "ghjk-mnpq-rstv-wxyz", stored: stored, wantIndex: 1, wantKey: 1, wantOK: true},
		{name: "no functions", code: "ghjk-mnpq-rstv-wxyz", stored: stored, wantIndex: -1, wantKey: -1},
		{name: "no stored", digests: digests, code: "ghjk-mnpq-rstv-wxyz", wantIndex: -1, wantKey: -1},
		{name: "empty input", digests: digests, code: " - ", stored: stored, wantIndex: -1, wantKey: -1},
		{name: "too long", digests: digests, code: strings.Repeat("a", otp.MaxRecoveryLength+1), stored: stored, wantIndex: -1, wantKey: -1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			idx, key, ok := otp.MatchRecoveryAny(tt.digests, tt.code, tt.stored)
			if idx != tt.wantIndex || key != tt.wantKey || ok != tt.wantOK {
				t.Errorf("MatchRecoveryAny = %d, %d, %v; want %d, %d, %v",
					idx, key, ok, tt.wantIndex, tt.wantKey, tt.wantOK)
			}
		})
	}
}

func TestMatchRecoveryAnyDigestCalls(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		code string
		want int
	}{
		{name: "valid input digests with every function", code: "abcd", want: 2},
		{name: "empty input skips every function", code: "--", want: 0},
		{name: "too long skips every function", code: strings.Repeat("a", 65), want: 0},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			calls := 0
			digest := func(string) []byte {
				calls++

				return []byte{1}
			}

			_, _, ok := otp.MatchRecoveryAny([]func(string) []byte{digest, digest}, tt.code, [][]byte{{}, {2}})
			if ok {
				t.Error("matched")
			}

			if calls != tt.want {
				t.Errorf("digest calls = %d, want %d", calls, tt.want)
			}
		})
	}
}
