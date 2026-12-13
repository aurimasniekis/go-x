//go:build linux

package hostexec

import (
	"syscall"
	"testing"
)

func TestProcAttrPdeathsig(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		sig  syscall.Signal
	}{
		{"none", 0},
		{"kill", syscall.SIGKILL},
		{"term", syscall.SIGTERM},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			attr := procAttr(tc.sig)
			if attr.Pdeathsig != tc.sig {
				t.Errorf("Pdeathsig = %v, want %v", attr.Pdeathsig, tc.sig)
			}
			if !attr.Setpgid {
				t.Error("Setpgid must stay set")
			}
		})
	}
}

func TestLocalParentDeathSignal(t *testing.T) {
	t.Parallel()
	h := Local(WithParentDeathSignal(syscall.SIGKILL))
	if h.pdeathsig != syscall.SIGKILL {
		t.Errorf("host pdeathsig = %v, want SIGKILL", h.pdeathsig)
	}
	if got := Local().pdeathsig; got != 0 {
		t.Errorf("default pdeathsig = %v, want 0", got)
	}
}
