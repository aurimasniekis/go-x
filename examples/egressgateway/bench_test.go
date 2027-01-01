package main

import (
	"net/http"
	"path/filepath"
	"testing"
)

// One allowed request through the proxy: tunnel, TLS to the gateway, decision,
// credential, audit and the fake upstream.
func BenchmarkProxiedRequest(b *testing.B) {
	needIPv6(b)
	n, err := Start(b.Context(), Config{PageAddr: "127.0.0.1:0", ProxyAddr: "127.0.0.1:0", Out: filepath.Join(b.TempDir(), "out")})
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(n.Close)
	w := n.workloads[0]
	bundle, err := n.bundle(b.Context(), w.tenant)
	if err != nil {
		b.Fatal(err)
	}
	c := proxyClientFor(n, w, pool(bundle.Certificates()))
	b.Cleanup(c.CloseIdleConnections)
	for b.Loop() {
		status, body, err := try(b.Context(), c, http.MethodGet, serviceURL(w, hostAPI, "/items"), "")
		if err != nil || status != http.StatusOK {
			b.Fatalf("%d %q %v", status, body, err)
		}
	}
}
