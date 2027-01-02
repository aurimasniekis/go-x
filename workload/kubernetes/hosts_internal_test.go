package kubernetes

import (
	"net/netip"
	"slices"
	"testing"
)

// Only addresses on the workload's node are taken from the log of the canary.
func TestOnHosts(t *testing.T) {
	t.Parallel()
	got := onHosts([]string{"192.0.2.1:30000", "10.0.0.1:30000", "10.0.0.1:0", "nonsense"},
		[]netip.Addr{netip.MustParseAddr("10.0.0.1")})
	if !slices.Equal(got, []string{"10.0.0.1:30000"}) {
		t.Errorf("onHosts = %v", got)
	}
}
