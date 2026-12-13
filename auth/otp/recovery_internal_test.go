package otp

import (
	"strings"
	"testing"
)

func TestRecoveryFits(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		in   string
		want bool
	}{
		{name: "display form", in: "7k3m-q9xd-2fha-8wzn", want: true},
		{name: "longest", in: strings.Repeat("a", MaxRecoveryLength), want: true},
		{name: "one over", in: strings.Repeat("a", MaxRecoveryLength+1), want: false},
		{name: "long with separators", in: strings.Repeat("a-", MaxRecoveryLength) + "a", want: false},
		{name: "separators only", in: " - \t\r\n", want: false},
		{name: "empty", in: "", want: false},
		{name: "separators do not count", in: strings.Repeat("a \r\n\t-", MaxRecoveryLength-1) + "a", want: true},
		{name: "other bytes count", in: strings.Repeat("é", 33), want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			if got := recoveryFits(tt.in); got != tt.want {
				t.Errorf("recoveryFits(%q) = %v, want %v", tt.in, got, tt.want)
			}
		})
	}
}
