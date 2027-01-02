package main

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/auditchain"
	"github.com/aurimasniekis/go-x/network/egress"
	"github.com/aurimasniekis/go-x/policy/revisions"
	"github.com/aurimasniekis/go-x/redact"
)

const testToken = "follower-token-for-this-test"

func pairOfGateways(t *testing.T) (leader, follower *Node) {
	t.Helper()
	leader, _ = start(t, withToken(testToken))
	follower, _ = start(t, func(c *Config) {
		c.Follow = leader.pageURL
		c.FollowerToken = redact.NewSecret(testToken)
	})
	return leader, follower
}

// converged waits until both gateways apply the active revision of the
// document and nothing runs under an older one.
func converged(t *testing.T, leader, follower *Node, name string) revisions.Convergence {
	t.Helper()
	ctx := timeout(t)
	_, head, err := leader.store.Active(ctx, name)
	if err != nil {
		t.Fatal(err)
	}
	for {
		// The follower's reports are written to the leader's database too.
		written := leader.written.wait()
		c, err := leader.store.Converged(ctx, name, head.Sequence)
		if err != nil {
			t.Fatal(err)
		}
		if c.Done() && len(c.Missing("gateway-1", "gateway-2")) == 0 {
			return c
		}
		select {
		case <-written:
		case <-ctx.Done():
			t.Fatalf("no convergence on %s: %+v", name, c)
		}
	}
}

func TestSecondGatewayFollows(t *testing.T) {
	t.Parallel()
	leader, follower := pairOfGateways(t)
	converged(t, leader, follower, docAccess)
	w := follower.work(t, "build-agent")
	c := proxyClient(t, follower, w, trusting(t, follower, w.tenant))
	if status, body := call(t, c, http.MethodGet, serviceURL(w, hostAPI, "/items"), ""); status != http.StatusOK {
		t.Fatalf("through the follower: %d %q", status, body)
	}
	// It has no approvals of its own.
	status, body := call(t, c, http.MethodPost, serviceURL(w, hostAPI, "/items"), "x")
	if status != http.StatusForbidden || refused(t, body).Code != egress.CodeApprovalUnavailable {
		t.Fatalf("write through the follower: %d %q", status, body)
	}

	publish(t, leader, docAccess, strings.Replace(string(firstAccess), "id: read", "id: read\n    disabled: true", 1))
	converged(t, leader, follower, docAccess)
	if status, body := call(t, c, http.MethodGet, serviceURL(w, hostAPI, "/items"), ""); status != http.StatusForbidden {
		t.Fatalf("after convergence: %d %q", status, body)
	}
	if page := getPage(t, leader); !strings.Contains(page, "gateway-2") {
		t.Error("the page does not show the follower")
	}
}

func TestEmergencyRevocation(t *testing.T) {
	t.Parallel()
	leader, follower := pairOfGateways(t)
	converged(t, leader, follower, docEmergency)
	var streams []func()
	for _, n := range []*Node{leader, follower} {
		w := n.work(t, "build-agent")
		lines, body := openStream(t, proxyClient(t, n, w, trusting(t, n, w.tenant)), w)
		streams = append(streams, func() { defer func() { _ = body.Close() }(); cut(t, lines) })
	}
	publish(t, leader, docEmergency, `apiVersion: policy/v1
id: incident
rules:
  - id: stop-events
    when: destination.host == "events.example.com"
    result: {effect: deny, reason: stopped during an incident}
`)
	for _, isCut := range streams {
		isCut()
	}
	converged(t, leader, follower, docEmergency)
	// Lifting is an action of its own.
	_, head, err := leader.store.Active(t.Context(), docEmergency)
	if err != nil {
		t.Fatal(err)
	}
	if status, page := onPage(t, leader, "/lift", url.Values{"expect": {itoa(head.Number)}}); status != http.StatusOK {
		t.Fatalf("lift: %d %s", status, page)
	}
	converged(t, leader, follower, docEmergency)
	w := follower.work(t, "build-agent")
	_, body := openStream(t, proxyClient(t, follower, w, trusting(t, follower, w.tenant)), w)
	_ = body.Close()
}

// A gateway that never got its documents lets nothing through.
func TestFollowerWithoutItsSourceRefuses(t *testing.T) {
	t.Parallel()
	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()
	n, _ := start(t, func(c *Config) {
		c.Follow = gone.URL
		c.FollowerToken = redact.NewSecret(testToken)
	})
	w := n.work(t, "build-agent")
	status, body, err := try(timeout(t), proxyClient(t, n, w, trusting(t, n, w.tenant)), http.MethodGet, serviceURL(w, hostAPI, "/items"), "")
	if err == nil && status < http.StatusBadRequest {
		t.Fatalf("let through: %d %q", status, body)
	}
}

func TestDocumentsNeedTheFollowerToken(t *testing.T) {
	t.Parallel()
	leader, _ := start(t, withToken(testToken))
	status, _ := call(t, pageClient(t), http.MethodGet, leader.pageURL+"/revisions?name=access", "")
	if status != http.StatusForbidden {
		t.Errorf("without a token: %d", status)
	}
	closed, _ := start(t, nil)
	status, _ = call(t, pageClient(t), http.MethodGet, closed.pageURL+"/revisions?name=access", "")
	if status != http.StatusNotFound {
		t.Errorf("without a token configured: %d", status)
	}
}

func TestAuditStoreOffAndOnLosesNothing(t *testing.T) {
	t.Parallel()
	n, _ := start(t, nil)
	w := n.work(t, "build-agent")
	c := proxyClient(t, n, w, trusting(t, n, w.tenant))

	toggle := func(state string) {
		t.Helper()
		if status, page := onPage(t, n, "/audit-store", url.Values{"state": {state}}); status != http.StatusOK {
			t.Fatalf("store %s: %d %s", state, status, page)
		}
	}
	toggle("off")
	// The credential is still used: its record is safe in the buffer.
	paths := []string{"/while-off-1", "/while-off-2", "/while-off-3"}
	for _, p := range paths {
		if status, body := call(t, c, http.MethodGet, serviceURL(w, hostAPI, p), ""); status != http.StatusOK {
			t.Fatalf("%s: %d %q", p, status, body)
		}
	}
	status, err := n.audit.buffer.Status(t.Context())
	if err != nil || status.Pending == 0 {
		t.Fatalf("pending = %d, %v", status.Pending, err)
	}
	if page := getPage(t, n); !strings.Contains(page, "<strong>off</strong>") || strings.Contains(page, paths[0]) {
		t.Fatal("the page should show the store off and without the new events")
	}
	toggle("on")
	for _, p := range paths {
		audited(t, n, "the start of "+p, func(r auditchain.Record) bool {
			return r.Event.Action == "gateway.allow" && r.Event.Details["path"] == p
		})
		audited(t, n, "the end of "+p, func(r auditchain.Record) bool {
			return ended(r) && r.Event.Details["path"] == p
		})
	}
	audited(t, n, "switching on", action("audit.store.on"))
	status, err = n.audit.buffer.Status(t.Context())
	if err != nil || status.Lost != 0 || status.Dead != 0 {
		t.Fatalf("lost %d, dead %d, %v", status.Lost, status.Dead, err)
	}
	verified, err := n.audit.chain.Verify(t.Context())
	if err != nil || !verified.OK {
		t.Fatalf("chain: %+v %v", verified, err)
	}
}
