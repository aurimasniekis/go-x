package workload

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/workload/isolation"
)

// Whatever the proxy URL is, what the workload gets of an accepted one is a
// scheme, a host and a port.
func FuzzProxyURL(f *testing.F) {
	for _, s := range []string{
		"http://proxy:3128", "https://[::1]", "http://u:p@proxy", "http://proxy/p", "http://proxy?", "//proxy", "http://%41",
	} {
		f.Add(s, false)
		f.Add(s, true)
	}
	f.Fuzz(func(t *testing.T, raw string, noDNS bool) {
		g := Grant{Token: "the-token", ProxyURL: raw, Revoke: func(context.Context) error { return nil }}
		g.Roots = testRoot(t)
		proxy, port, err := checkGrant(Spec{Gateway: Gateway{NoDNS: noDNS}}, g, time.Time{})
		if err != nil || proxy == nil {
			return
		}
		value := proxy.Scheme + "://" + proxy.Host
		if port == 0 || port == 53 || proxy.User != nil || strings.Contains(value, "the-token") ||
			strings.ContainsAny(proxy.Host, "@/?# \r\n\x00") {
			t.Errorf("%q gave %q, port %d", raw, value, port)
		}
	})
}

// Whatever a Spec says, it does not run with a waiver or a support state that
// the Runner does not have.
func FuzzSpecProfile(f *testing.F) {
	f.Add("network.no_host", "network.no_vsock", "verified")
	f.Add("gateway.no_routing", "", "experimental")
	f.Add("", "network.no_hots", "")
	f.Fuzz(func(t *testing.T, waive, require, state string) {
		base := isolation.Profile{Waive: map[isolation.Guarantee]string{isolation.NoHost: "reason"}}
		s := Spec{Image: "i"}
		if waive != "" {
			s.Isolation.Profile.Waive = map[isolation.Guarantee]string{isolation.Guarantee(waive): "mine"}
		}
		if require != "" {
			s.Isolation.Require = []isolation.Guarantee{isolation.Guarantee(require)}
		}
		if state != "" {
			s.Isolation.Profile.AllowStates = []isolation.Support{isolation.Support(state)}
		}
		got, err := s.check(base)
		if err != nil {
			return
		}
		for g, reason := range got.Waive {
			if reason != base.Waive[g] {
				t.Errorf("waives %q: %q", g, reason)
			}
		}
		for _, allowed := range got.AllowStates {
			if !slices.Contains([]isolation.Support{isolation.Verified, isolation.Unverified}, allowed) {
				t.Errorf("allows %q", allowed)
			}
		}
	})
}
