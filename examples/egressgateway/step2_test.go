package main

import (
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/auditchain"
	"github.com/aurimasniekis/go-x/pki/ca"
)

func TestTransparentAccessAndDNS(t *testing.T) {
	t.Parallel()
	n, _ := start(t, nil)
	build, report := n.work(t, "build-agent"), n.work(t, "report-agent")
	c := transparentClient(t, build, trusting(t, n, build.tenant))

	status, body := call(t, c, http.MethodGet, serviceURL(build, hostAPI, "/items"), "")
	if status != http.StatusOK || body != "three items (credential accepted)\n" {
		t.Fatalf("transparent read: %d %q", status, body)
	}
	status, body = call(t, c, http.MethodDelete, serviceURL(build, hostAPI, "/items"), "")
	if status != http.StatusForbidden {
		t.Fatalf("transparent delete: %d %q", status, body)
	}
	// The DNS server does not answer for a name no rule names.
	_, _, err := try(timeout(t), c, http.MethodGet, serviceURL(build, "elsewhere.example.com", "/"), "")
	var dnsErr *net.DNSError
	if !errors.As(err, &dnsErr) || !dnsErr.IsNotFound {
		t.Fatalf("unknown name: %v", err)
	}
	// One authority per tenant: one tenant's roots do not verify the other's
	// certificates.
	crossed := transparentClient(t, report, trusting(t, n, build.tenant))
	_, _, err = try(timeout(t), crossed, http.MethodGet, serviceURL(report, hostAPI, "/items"), "")
	if _, ok := errors.AsType[x509.UnknownAuthorityError](err); !ok {
		t.Fatalf("the other tenant's roots: %v", err)
	}
	status, _ = call(t, transparentClient(t, report, trusting(t, n, report.tenant)), http.MethodGet, serviceURL(report, hostAPI, "/items"), "")
	if status != http.StatusOK {
		t.Fatalf("globex: %d", status)
	}
}

func TestPassthroughException(t *testing.T) {
	t.Parallel()
	n, _ := start(t, nil)
	w := n.work(t, "build-agent")
	// The client pins the server's own authority, not the gateway's: the
	// connection is a tunnel.
	pinned := pool(n.upstream.roots)
	for name, c := range map[string]*http.Client{
		"transparent": transparentClient(t, w, pinned),
		"proxy":       proxyClient(t, n, w, pinned),
	} {
		status, body := call(t, c, http.MethodGet, serviceURL(w, hostPinned, "/"), "")
		if status != http.StatusOK || body != "the pinned service\n" {
			t.Fatalf("%s: %d %q", name, status, body)
		}
	}
	// Everything else is inspected: pinning the upstream there fails.
	_, _, err := try(timeout(t), transparentClient(t, w, pinned), http.MethodGet, serviceURL(w, hostAPI, "/items"), "")
	if _, ok := errors.AsType[x509.UnknownAuthorityError](err); !ok {
		t.Fatalf("inspected host with the upstream's roots: %v", err)
	}
}

// A client that read its trust file once keeps working over a root rotation.
func TestRootRotationWhileAClientRuns(t *testing.T) {
	t.Parallel()
	n, _ := start(t, nil)
	w := n.work(t, "build-agent")
	address := serviceURL(w, hostAPI, "/items")

	// The issuer of each connection of the old client, in order.
	issuers := make(chan string, 10)
	old := trusting(t, n, w.tenant)
	old.VerifyConnection = func(s tls.ConnectionState) error {
		issuers <- s.PeerCertificates[1].SerialNumber.String()
		return nil
	}
	running := transparentClient(t, w, old) // a new connection for every request
	request := func(c *http.Client) {
		t.Helper()
		if status, body := call(t, c, http.MethodGet, address, ""); status != http.StatusOK {
			t.Fatalf("%d %q", status, body)
		}
	}
	request(running)

	rotate := func(step string) (int, string) {
		t.Helper()
		return onPage(t, n, "/rotate", url.Values{"tenant": {w.tenant}, "step": {step}})
	}
	if status, page := rotate("announce"); status != http.StatusOK {
		t.Fatalf("announce: %d %s", status, page)
	}
	if got := len(trusting(t, n, w.tenant).RootCAs.Subjects()); got != 2 { //nolint:staticcheck // a pool of our own
		t.Fatalf("%d roots after announce", got)
	}
	status, bundle := call(t, pageClient(t), http.MethodGet, n.pageURL+"/ca/"+w.tenant+".pem", "")
	if status != http.StatusOK || strings.Count(bundle, "BEGIN CERTIFICATE") != 2 {
		t.Fatalf("bundle: %d %s", status, bundle)
	}
	request(running)
	if status, page := rotate("activate"); status != http.StatusOK {
		t.Fatalf("activate: %d %s", status, page)
	}
	request(running) // the new root is cross-signed by the old one
	request(transparentClient(t, w, trusting(t, n, w.tenant)))
	if len(issuers) != 3 {
		t.Fatalf("%d connections", len(issuers))
	}
	first, second, third := <-issuers, <-issuers, <-issuers
	if first != second || second == third {
		t.Fatalf("issuers seen: %s %s %s", first, second, third)
	}
	// The old root stays until no certificate under it can be alive.
	if err := n.Rotate(t.Context(), w.tenant, "retire"); !errors.Is(err, ca.ErrTooEarly) {
		t.Fatalf("retire: %v", err)
	}
	audited(t, n, "activation", func(r auditchain.Record) bool { return r.Event.Action == "ca.activate" })
}
