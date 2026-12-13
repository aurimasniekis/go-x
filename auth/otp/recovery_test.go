package otp_test

import (
	"bytes"
	"errors"
	"io"
	"regexp"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/auth/otp"
)

// cycleReader returns the bytes 0 to 255 in order, again and again.
type cycleReader struct{ n byte }

func (r *cycleReader) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = r.n
		r.n++
	}

	return len(p), nil
}

func TestRecoveryGenerateFormat(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		rc      otp.RecoveryCodes
		count   int
		pattern string
	}{
		{name: "default", count: 10, pattern: "^[0-9a-hjkmnp-tv-z]{4}(-[0-9a-hjkmnp-tv-z]{4}){3}$"},
		{name: "ungrouped", rc: otp.RecoveryCodes{Group: -1}, count: 10, pattern: "^[0-9a-hjkmnp-tv-z]{16}$"},
		{name: "groups of five", rc: otp.RecoveryCodes{Count: 3, Length: 20, Group: 5}, count: 3, pattern: "^[0-9a-hjkmnp-tv-z]{5}(-[0-9a-hjkmnp-tv-z]{5}){3}$"},
		{name: "uneven groups", rc: otp.RecoveryCodes{Count: 1, Length: 18, Group: 4}, count: 1, pattern: "^([0-9a-hjkmnp-tv-z]{4}-){4}[0-9a-hjkmnp-tv-z]{2}$"},
		{name: "longest", rc: otp.RecoveryCodes{Count: 2, Length: otp.MaxRecoveryLength, Group: -1}, count: 2, pattern: "^[0-9a-hjkmnp-tv-z]{64}$"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			codes, err := tt.rc.Generate(nil)
			if err != nil {
				t.Fatal(err)
			}

			if len(codes) != tt.count {
				t.Fatalf("got %d codes, want %d", len(codes), tt.count)
			}

			re := regexp.MustCompile(tt.pattern)
			seen := map[string]bool{}

			for _, c := range codes {
				if !re.MatchString(c) {
					t.Errorf("code %q does not match %s", c, tt.pattern)
				}

				if seen[c] {
					t.Errorf("duplicate code %q", c)
				}

				seen[c] = true

				if otp.NormalizeRecovery(c) != strings.ReplaceAll(c, "-", "") {
					t.Errorf("code %q is not stable under NormalizeRecovery", c)
				}
			}
		})
	}
}

func TestRecoveryGenerateDeterministic(t *testing.T) {
	t.Parallel()

	codes, err := otp.RecoveryCodes{Count: 2}.Generate(&cycleReader{})
	if err != nil {
		t.Fatal(err)
	}

	want := []string{"0123-4567-89ab-cdef", "ghjk-mnpq-rstv-wxyz"}
	if strings.Join(codes, ",") != strings.Join(want, ",") {
		t.Errorf("codes = %q, want %q", codes, want)
	}
}

// TestRecoveryAlphabetUnbiased feeds every byte value equally often and
// checks that every symbol comes out equally often: 256 is a multiple of
// the 32-symbol alphabet, so masking a random byte introduces no bias.
func TestRecoveryAlphabetUnbiased(t *testing.T) {
	t.Parallel()

	rc := otp.RecoveryCodes{Count: 64, Length: 64, Group: -1} // 4096 bytes: 16 rounds of 0..255
	codes, err := rc.Generate(&cycleReader{})
	if err != nil {
		t.Fatal(err)
	}

	counts := map[rune]int{}

	for _, c := range codes {
		for _, r := range c {
			counts[r]++
		}
	}

	if len(counts) != 32 {
		t.Fatalf("got %d distinct symbols, want 32", len(counts))
	}

	for r, n := range counts {
		if n != 4096/32 {
			t.Errorf("symbol %q appears %d times, want %d", r, n, 4096/32)
		}
	}
}

func TestRecoveryGenerateReaderError(t *testing.T) {
	t.Parallel()

	_, err := otp.RecoveryCodes{}.Generate(bytes.NewReader(make([]byte, 10)))
	if !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("err = %v, want io.ErrUnexpectedEOF", err)
	}
}

func TestNormalizeRecovery(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		in   string
		want string
	}{
		{name: "display form", in: "7k3m-q9xd-2fha-8wzn", want: "7k3mq9xd2fha8wzn"},
		{name: "upper case", in: "7K3M-Q9XD-2FHA-8WZN", want: "7k3mq9xd2fha8wzn"},
		{name: "spaces and whitespace", in: " 7k3m q9xd\t2fha\r\n8wzn ", want: "7k3mq9xd2fha8wzn"},
		{name: "carriage returns and line feeds", in: "7k3m\r\n7k3m\n\r", want: "7k3m7k3m"},
		{name: "vertical tab kept", in: "7k3m\v7k3m", want: "7k3m\v7k3m"},
		{name: "look-alikes", in: "OoIiLl", want: "001111"},
		{name: "other characters kept", in: "ab_c!é", want: "ab_c!é"},
		{name: "empty", in: "", want: ""},
		{name: "only separators", in: "- -", want: ""},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := otp.NormalizeRecovery(tt.in); got != tt.want {
				t.Errorf("NormalizeRecovery(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestRecoveryHMAC(t *testing.T) {
	t.Parallel()

	key := bytes.Repeat([]byte{7}, 32)
	other := bytes.Repeat([]byte{8}, 32)

	base := otp.RecoveryHMAC(key, "usr_1")("abcd")
	if len(base) != 32 {
		t.Fatalf("digest length %d, want 32", len(base))
	}

	tests := []struct {
		name string
		got  []byte
		same bool
	}{
		{name: "same inputs", got: otp.RecoveryHMAC(key, "usr_1")("abcd"), same: true},
		{name: "other user", got: otp.RecoveryHMAC(key, "usr_2")("abcd")},
		{name: "other key", got: otp.RecoveryHMAC(other, "usr_1")("abcd")},
		{name: "other code", got: otp.RecoveryHMAC(key, "usr_1")("abce")},
		{name: "boundary shift", got: otp.RecoveryHMAC(key, "usr_1a")("bcd")},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if bytes.Equal(tt.got, base) != tt.same {
				t.Errorf("equal = %v, want %v", !tt.same, tt.same)
			}
		})
	}
}

func TestRecoveryHMACCopiesKey(t *testing.T) {
	t.Parallel()

	key := bytes.Repeat([]byte{7}, 32)
	digest := otp.RecoveryHMAC(key, "u")
	before := digest("abcd")

	key[0] = 0
	if !bytes.Equal(digest("abcd"), before) {
		t.Error("digest changed after the caller modified the key")
	}
}

func TestMatchRecovery(t *testing.T) {
	t.Parallel()

	digest := otp.RecoveryHMAC(bytes.Repeat([]byte{1}, 32), "usr_1")
	codes := []string{"0123-4567-89ab-cdef", "ghjk-mnpq-rstv-wxyz", "zzzz-zzzz-zzzz-zzzz"}
	stored := make([][]byte, len(codes))

	for i, c := range codes {
		stored[i] = digest(otp.NormalizeRecovery(c))
	}

	used := append([][]byte(nil), stored...)
	used[1] = nil
	dup := [][]byte{stored[0], stored[2], stored[2]}

	tests := []struct {
		name      string
		code      string
		stored    [][]byte
		wantIndex int
		wantOK    bool
	}{
		{name: "first", code: codes[0], stored: stored, wantIndex: 0, wantOK: true},
		{name: "last", code: codes[2], stored: stored, wantIndex: 2, wantOK: true},
		{name: "as typed", code: " GHJK MNPQ RSTV WXYZ ", stored: stored, wantIndex: 1, wantOK: true},
		{name: "look-alikes", code: "OI23-4567-89ab-cdef", stored: stored, wantIndex: 0, wantOK: true},
		{name: "unknown", code: "0000-0000-0000-0000", stored: stored, wantIndex: -1},
		{name: "used entry", code: codes[1], stored: used, wantIndex: -1},
		{name: "duplicates give the first", code: codes[2], stored: dup, wantIndex: 1, wantOK: true},
		{name: "empty input", code: " - ", stored: stored, wantIndex: -1},
		{name: "no stored", code: codes[0], stored: nil, wantIndex: -1},
		{name: "too long", code: strings.Repeat("a", otp.MaxRecoveryLength+1), stored: stored, wantIndex: -1},
		{name: "line breaks as typed", code: "ghjk\r\nmnpq\nrstv\r\nwxyz", stored: stored, wantIndex: 1, wantOK: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			idx, ok := otp.MatchRecovery(digest, tt.code, tt.stored)
			if idx != tt.wantIndex || ok != tt.wantOK {
				t.Errorf("MatchRecovery = %d, %v; want %d, %v", idx, ok, tt.wantIndex, tt.wantOK)
			}
		})
	}
}

func TestMatchRecoveryDigestCalls(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		code   string
		digest []byte
		want   int
	}{
		{name: "valid input digests once", code: "abcd", digest: []byte{1}, want: 1},
		{name: "empty input skips digest", code: "--", want: 0},
		{name: "too long skips digest", code: strings.Repeat("a", 65), want: 0},
		{name: "separators do not count toward the limit", code: strings.Repeat("a-", 64), digest: []byte{1}, want: 1},
		{name: "separators past the limit still skip digest", code: strings.Repeat("a-", 64) + "a", want: 0},
		{name: "empty digest never matches", code: "abcd", digest: []byte{}, want: 1},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			calls := 0
			digest := func(string) []byte {
				calls++

				return tt.digest
			}

			// An empty stored entry must not match an empty digest.
			_, ok := otp.MatchRecovery(digest, tt.code, [][]byte{{}, {2}})
			if ok {
				t.Error("matched")
			}

			if calls != tt.want {
				t.Errorf("digest calls = %d, want %d", calls, tt.want)
			}
		})
	}
}
