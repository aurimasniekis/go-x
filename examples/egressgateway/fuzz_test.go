package main

import (
	"net"
	"net/netip"
	"strings"
	"testing"
)

// Only "localhost" and loopback addresses name the page.
func FuzzLoopbackHost(f *testing.F) {
	for _, seed := range []string{"127.0.0.1:8080", "[::1]:80", "localhost", "LocalHost:1", "attacker.example", "127.0.0.1.attacker.example", "localhost.attacker.example:80", "0.0.0.0", "", "[", "::1"} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, host string) {
		if !loopbackHost(host) {
			return
		}
		name := host
		if h, _, err := net.SplitHostPort(host); err == nil {
			name = h
		}
		if ip, err := netip.ParseAddr(strings.Trim(name, "[]")); strings.EqualFold(name, "localhost") || err == nil && ip.IsLoopback() {
			return
		}
		t.Fatalf("accepted %q", host)
	})
}
