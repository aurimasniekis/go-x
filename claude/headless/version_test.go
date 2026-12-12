package headless_test

import (
	"errors"
	"testing"

	"github.com/aurimasniekis/go-x/claude/headless"
)

func TestParseVersion(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		in   string
		want headless.Version
		err  bool
	}{
		{"plain", "2.1.346", headless.Version{Major: 2, Minor: 1, Patch: 346}, false},
		{"cli output", "2.1.346 (Claude Code)\n", headless.Version{Major: 2, Minor: 1, Patch: 346}, false},
		{"v prefix", "v1.0.0", headless.Version{Major: 1}, false},
		{"prerelease", "3.2.1-beta.4", headless.Version{Major: 3, Minor: 2, Patch: 1}, false},
		{"after text", "claude 10.20.30", headless.Version{Major: 10, Minor: 20, Patch: 30}, false},
		{"skips partial", "1.2 then 4.5.6", headless.Version{Major: 4, Minor: 5, Patch: 6}, false},
		{"empty", "", headless.Version{}, true},
		{"two parts", "2.1", headless.Version{}, true},
		{"letters", "a.b.c", headless.Version{}, true},
		{"too long", "1234567890.1.1", headless.Version{}, true},
		{"trailing dot", "1.2.", headless.Version{}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := headless.ParseVersion(tt.in)
			if tt.err {
				if !errors.Is(err, headless.ErrInvalidVersion) {
					t.Fatalf("ParseVersion(%q) error = %v, want ErrInvalidVersion", tt.in, err)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Fatalf("ParseVersion(%q) = %v, %v; want %v", tt.in, got, err, tt.want)
			}
		})
	}
}

func TestVersionCompare(t *testing.T) {
	t.Parallel()
	v := func(s string) headless.Version {
		t.Helper()
		got, err := headless.ParseVersion(s)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	tests := []struct {
		name string
		a, b string
		want int
	}{
		{"equal", "2.1.259", "2.1.259", 0},
		{"patch", "2.1.258", "2.1.259", -1},
		{"minor", "2.2.0", "2.1.999", 1},
		{"major", "1.9.9", "2.0.0", -1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := v(tt.a).Compare(v(tt.b)); got != tt.want {
				t.Fatalf("%s.Compare(%s) = %d, want %d", tt.a, tt.b, got, tt.want)
			}
		})
	}
	if s := v("2.1.346").String(); s != "2.1.346" {
		t.Fatalf("String() = %q", s)
	}
	if v(headless.MinimumVersion).Compare(v(headless.TestedVersion)) > 0 {
		t.Fatal("MinimumVersion is newer than TestedVersion")
	}
}
