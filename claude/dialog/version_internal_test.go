package dialog

import "testing"

func TestParseVersion(t *testing.T) {
	t.Parallel()
	tests := []struct {
		in   string
		want version
		ok   bool
	}{
		{"2.1.336", version{2, 1, 336}, true},
		{"v2.1.336", version{2, 1, 336}, true},
		{"2.1.336 (Claude Code)", version{2, 1, 336}, true},
		{"build 7, 2.1.3-beta", version{2, 1, 3}, true},
		{"2.1", version{}, false},
		{"", version{}, false},
		{"1234567890.1.1", version{}, false},
	}
	for _, tt := range tests {
		got, ok := parseVersion(tt.in)
		if ok != tt.ok || got != tt.want {
			t.Errorf("parseVersion(%q) = %v, %v, want %v, %v", tt.in, got, ok, tt.want, tt.ok)
		}
	}
}

func TestVersionCompare(t *testing.T) {
	t.Parallel()
	tests := []struct {
		a, b version
		want int
	}{
		{version{2, 1, 336}, version{2, 1, 336}, 0},
		{version{2, 1, 9}, version{2, 1, 10}, -1},
		{version{2, 2, 0}, version{2, 1, 99}, 1},
		{version{1, 9, 9}, version{2, 0, 0}, -1},
	}
	for _, tt := range tests {
		if got := tt.a.compare(tt.b); got != tt.want {
			t.Errorf("%v.compare(%v) = %d, want %d", tt.a, tt.b, got, tt.want)
		}
	}
}
