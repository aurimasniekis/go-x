package main

import (
	"bufio"
	"context"
	"crypto/x509"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"testing"
)

// The listener of a workload whose lease has ended serves nobody.
func TestRevokedWorkloadHasNoTransparentAccess(t *testing.T) {
	t.Parallel()
	n, _ := start(t, nil)
	w := n.work(t, "build-agent")
	c := transparentClient(t, w, trusting(t, n, w.tenant))
	if status, body := call(t, c, http.MethodGet, serviceURL(w, hostAPI, "/items"), ""); status != http.StatusOK {
		t.Fatalf("before: %d %q", status, body)
	}
	if _, err := n.identities.Revoke(t.Context(), w.tenant, w.name); err != nil {
		t.Fatal(err)
	}
	// No name.
	if _, _, err := try(timeout(t), c, http.MethodGet, serviceURL(w, hostAPI, "/items"), ""); !isDNSError(err) {
		t.Errorf("by name: %v", err)
	}
	// And no connection for one who knows the address.
	direct := &http.Transport{
		TLSClientConfig: trusting(t, n, w.tenant), DisableKeepAlives: true,
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, w.network.tlsAddress)
		},
	}
	status, body, err := try(timeout(t), &http.Client{Transport: direct}, http.MethodGet, serviceURL(w, hostAPI, "/items"), "")
	if err == nil && status < http.StatusBadRequest {
		t.Errorf("by address: %d %q", status, body)
	}
}

func isDNSError(err error) bool {
	_, ok := errors.AsType[*net.DNSError](err)
	return ok
}

// A name that was given out is on record.
func TestDNSAnswersAreRecorded(t *testing.T) {
	t.Parallel()
	n, _ := start(t, nil)
	publish(t, n, docAccess, strings.Replace(string(firstAccess), "result: {effect: allow}\n  - id: read",
		"result: {effect: allow, obligations: [{type: audit.require}]}\n  - id: read", 1))
	w := n.work(t, "build-agent")
	call(t, transparentClient(t, w, trusting(t, n, w.tenant)), http.MethodGet, serviceURL(w, hostAPI, "/items"), "")
	audited(t, n, "the name", action("dns.resolve"))
}

// A grant cannot tunnel a host that is not the exception, whatever it says.
func TestOnlyOneHostCanBeTunneled(t *testing.T) {
	t.Parallel()
	n, _ := start(t, nil)
	w := n.work(t, "build-agent")
	// No rule for the host has to see a request, which alone would keep it
	// from being tunneled.
	withoutRule := strings.Replace(string(firstAccess), "id: events", "id: events\n    disabled: true", 1)
	onPage(t, n, "/publish", publication(docAccess, withoutRule+`  - id: tunnel
    when: action == "network.connect" && destination.host == "events.example.com"
    result: {effect: allow, obligations: [{type: tls.mode, parameters: {mode: passthrough}}]}
`, "1"))
	pinned := pool(n.upstream.roots)
	for name, c := range map[string]*http.Client{
		"transparent": transparentClient(t, w, pinned),
		"proxy":       proxyClient(t, n, w, pinned),
	} {
		ctx := timeout(t)
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, serviceURL(w, hostEvents, "/events"), http.NoBody)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := c.Do(req)
		if err != nil {
			continue
		}
		line, _ := bufio.NewReader(resp.Body).ReadString('\n')
		_ = resp.Body.Close()
		t.Errorf("%s: reached the service itself: %q", name, line)
	}
}

// The roots can sign only for example.com, and no key is stored readable.
func TestAuthoritiesAreConstrainedAndSealed(t *testing.T) {
	t.Parallel()
	n, _ := start(t, nil)
	for _, w := range n.workloads {
		generations, err := n.authority.Generations(t.Context(), w.tenant)
		if err != nil {
			t.Fatal(err)
		}
		for i := range generations {
			if got := generations[i].Root.PermittedDNSDomains; !slices.Equal(got, []string{"example.com"}) {
				t.Errorf("%s may sign for %q", w.tenant, got)
			}
		}
	}
	db, err := sql.Open("sqlite", "file:"+n.dir+"/pki.db?_pragma=busy_timeout(10000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	rows, err := db.QueryContext(t.Context(), "SELECT doc FROM pki_ca_domains")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	keys := 0
	var walk func(name string, v any)
	walk = func(name string, v any) {
		switch v := v.(type) {
		case map[string]any:
			for k, e := range v {
				walk(k, e)
			}
		case []any:
			for _, e := range v {
				walk(name, e)
			}
		case string:
			if name != "root_key" && name != "issuer_key" && name != "key" {
				return
			}
			der, err := base64.StdEncoding.DecodeString(v)
			if err != nil {
				t.Fatal(err)
			}
			keys++
			_, pkcs8 := x509.ParsePKCS8PrivateKey(der)
			_, ec := x509.ParseECPrivateKey(der)
			if pkcs8 == nil || ec == nil {
				t.Errorf("%s is stored unsealed", name)
			}
		}
	}
	for rows.Next() {
		var doc []byte
		if err := rows.Scan(&doc); err != nil {
			t.Fatal(err)
		}
		var v any
		if err := json.Unmarshal(doc, &v); err != nil {
			t.Fatal(err)
		}
		walk("", v)
	}
	if err := rows.Err(); err != nil || keys < 4 {
		t.Fatalf("%d keys looked at, %v", keys, err)
	}
}

// With a name that leads to the page, the gateway still does not go there.
func TestWorkloadCannotReachThePageByName(t *testing.T) {
	t.Parallel()
	n, _ := start(t, nil)
	n.upstream.aliases.Store("page.example.com", netip.AddrFrom4([4]byte{127, 0, 0, 1}))
	w := n.work(t, "build-agent")
	publish(t, n, docAccess, "apiVersion: policy/v1\nid: access\nrules: [{id: everything, result: {effect: allow}}]")
	_, port, err := net.SplitHostPort(strings.TrimPrefix(n.pageURL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(timeout(t), http.MethodGet, "http://page.example.com:"+port+"/", http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := proxyClient(t, n, w, nil).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	// The page itself would answer 421 to this name.
	if resp.StatusCode == http.StatusMisdirectedRequest || strings.Contains(string(body), "loopback names") {
		t.Fatalf("reached the page: %d %s", resp.StatusCode, body)
	}
	t.Logf("PROBE %d %s", resp.StatusCode, body)
	if resp.StatusCode < http.StatusBadRequest || refused(t, string(body)).Code == "" {
		t.Fatalf("%d %q", resp.StatusCode, body)
	}
}
