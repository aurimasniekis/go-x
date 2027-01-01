package main

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestPageRefusesOtherSites(t *testing.T) {
	t.Parallel()
	n, _ := start(t, nil)
	post := func(header, value, host string) int {
		t.Helper()
		form := url.Values{"state": {"off"}}
		req, err := http.NewRequestWithContext(timeout(t), http.MethodPost, n.pageURL+"/audit-store", strings.NewReader(form.Encode()))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set(header, value)
		if host != "" {
			req.Host = host
		}
		resp, err := pageClient(t).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	if got := post("Sec-Fetch-Site", "cross-site", ""); got != http.StatusForbidden {
		t.Errorf("cross-site: %d", got)
	}
	if got := post("Origin", "http://attacker.example", ""); got != http.StatusForbidden {
		t.Errorf("foreign origin: %d", got)
	}
	// DNS rebinding: the browser calls it same-origin.
	if got := post("Sec-Fetch-Site", "same-origin", "attacker.example:8080"); got != http.StatusMisdirectedRequest {
		t.Errorf("foreign host: %d", got)
	}
	if n.audit.store.off.Load() {
		t.Error("a refused request changed something")
	}
}

// What comes from a policy or a request is text on the page, not markup.
func TestPageEscapes(t *testing.T) {
	t.Parallel()
	n, _ := start(t, nil)
	w := n.work(t, "build-agent")
	publish(t, n, docAccess, strings.Replace(string(firstAccess), "Writes wait", "</textarea><script>alert(1)</script> Writes wait", 1))
	c := proxyClient(t, n, w, trusting(t, n, w.tenant))
	call(t, c, http.MethodPost, serviceURL(w, hostAPI, "/items?q=%3Cscript%3E&r=<img>"), "x")
	if page := getPage(t, n); strings.Contains(page, "<script>alert") || strings.Contains(page, "<img>") {
		t.Fatalf("markup reached the page:\n%s", page)
	}
}

func TestOnlyLoopback(t *testing.T) {
	t.Parallel()
	for _, address := range []string{"0.0.0.0:0", ":0", "192.0.2.1:0", "localhost:0", "[::1]:0"} {
		for _, cfg := range []Config{{PageAddr: address, ProxyAddr: "127.0.0.1:0"}, {PageAddr: "127.0.0.1:0", ProxyAddr: address}} {
			n, err := Start(t.Context(), cfg)
			if err == nil {
				n.Close()
			}
			if !errors.Is(err, errConfig) {
				t.Errorf("page %s, proxy %s: %v", cfg.PageAddr, cfg.ProxyAddr, err)
			}
		}
	}
}

func TestPageHeadersAndSize(t *testing.T) {
	t.Parallel()
	n, _ := start(t, nil)
	req, err := http.NewRequestWithContext(timeout(t), http.MethodGet, n.pageURL+"/", http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := pageClient(t).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	policy := resp.Header.Get("Content-Security-Policy")
	for _, want := range []string{"default-src 'none'", "script-src 'self';", "form-action 'self'", "frame-ancestors 'none'"} {
		if !strings.Contains(policy, want) {
			t.Errorf("Content-Security-Policy %q lacks %q", policy, want)
		}
	}
	status, _ := onPage(t, n, "/audit-store", url.Values{"state": {"off"}, "padding": {strings.Repeat("x", maxForm)}})
	if status != http.StatusBadRequest || n.audit.store.off.Load() {
		t.Errorf("a form over the limit: %d, store off %v", status, n.audit.store.off.Load())
	}
}

// A workload cannot use the gateway to reach the page and approve its own
// request.
func TestWorkloadCannotReachThePage(t *testing.T) {
	t.Parallel()
	n, _ := start(t, nil)
	w := n.work(t, "build-agent")
	publish(t, n, docAccess, "apiVersion: policy/v1\nid: access\nrules: [{id: everything, result: {effect: allow}}]")
	c := proxyClient(t, n, w, nil)
	status, body, err := try(timeout(t), c, http.MethodGet, n.pageURL+"/", "")
	if err == nil && status < http.StatusBadRequest {
		t.Fatalf("reached the page: %d %s", status, body)
	}
}
