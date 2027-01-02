package main

import (
	"bufio"
	"context"
	"database/sql"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/auditchain"
	"github.com/aurimasniekis/go-x/network/egress"
	policy "github.com/aurimasniekis/go-x/policy/core"
	"github.com/aurimasniekis/go-x/redact"
	"github.com/aurimasniekis/go-x/workload/identity"
)

const incident = `apiVersion: policy/v1
id: incident
rules:
  - id: stop-events
    when: destination.host == "events.example.com"
    result: {effect: deny, reason: stopped during an incident}
`

// refusedBy is the code of a refused request, or "" for one that got through.
func refusedBy(t *testing.T, c *http.Client, method, address, body string) string {
	t.Helper()
	status, got := call(t, c, method, address, body)
	if status < http.StatusBadRequest {
		return ""
	}
	return refused(t, got).Code
}

// An open stream ends once the rules cannot be confirmed any more, though
// nothing changes: at most the maximum age plus the revalidation interval
// after the last confirmation.
func TestStreamEndsWhenTheRulesCannotBeConfirmed(t *testing.T) {
	t.Parallel()
	leader, _ := start(t, withToken(testToken))
	follower, _ := start(t, func(c *Config) {
		c.Follow = leader.pageURL
		c.FollowerToken = redact.NewSecret(testToken)
		// Open flows are decided again by the age alone: the gateway's own
		// interval, a minute, is longer than this test may take.
		c.times = timing{accessAge: 5 * time.Second, emergencyAge: 5 * time.Second}
	})
	converged(t, leader, follower, docEmergency)
	w := follower.work(t, "build-agent")
	c := proxyClient(t, follower, w, trusting(t, follower, w.tenant))
	lines, body := openStream(t, c, w)
	defer func() { _ = body.Close() }()
	leader.Close()
	cut(t, lines)
	// Refused already at the CONNECT, which a client reports as an error.
	status, got, err := try(timeout(t), c, http.MethodGet, serviceURL(w, hostAPI, "/items"), "")
	if err == nil && status < http.StatusBadRequest {
		t.Fatalf("let through: %d %q", status, got)
	}
}

// The intervals the README states.
func TestDefaultTimes(t *testing.T) {
	t.Parallel()
	want := timing{accessAge: 30 * time.Second, emergencyAge: 15 * time.Second, drain: 5 * time.Second}
	if got := (timing{}).withDefaults(); got != want {
		t.Errorf("defaults: %+v", got)
	}
	n, _ := start(t, func(c *Config) { c.times = timing{} })
	if got := n.documents[docAccess].Value().MaxAge(); got != want.accessAge {
		t.Errorf("access: %s", got)
	}
	if got := n.documents[docEmergency].Value().MaxAge(); got != want.emergencyAge {
		t.Errorf("emergency: %s", got)
	}
}

// Nothing that is left out of a request lifts an emergency.
func TestOnlyLiftLiftsTheEmergency(t *testing.T) {
	t.Parallel()
	n, _ := start(t, nil)
	publish(t, n, docEmergency, incident)
	w := n.work(t, "build-agent")
	c := proxyClient(t, n, w, trusting(t, n, w.tenant))
	for name, form := range map[string]url.Values{
		"no content":      {},
		"misspelled":      {"contnet": {incident}},
		"empty":           {"content": {""}},
		"blank":           {"content": {" \r\n"}},
		"no rules":        {"content": {liftedEmergency}},
		"only a document": {"content": {"apiVersion: policy/v1\nid: incident\n"}},
		"disabled policy": {"content": {strings.Replace(incident, "rules:", "disabled: true\nrules:", 1)}},
		"disabled rule":   {"content": {strings.Replace(incident, "    when:", "    disabled: true\n    when:", 1)}},
	} {
		form.Set("name", docEmergency)
		form.Set("expect", "2")
		if status, _ := onPage(t, n, "/publish", form); status != http.StatusBadRequest {
			t.Errorf("%s: %d", name, status)
		}
	}
	if status, _ := onPage(t, n, "/lift", url.Values{}); status != http.StatusBadRequest {
		t.Errorf("lift without the revision: %d", status)
	}
	// A lift by someone who saw another revision does not end this incident.
	if status, _ := onPage(t, n, "/lift", url.Values{"expect": {"1"}}); status < http.StatusBadRequest {
		t.Errorf("lift of a stale revision: %d", status)
	}
	if _, head, err := n.store.Active(t.Context(), docEmergency); err != nil || head.Number != 2 {
		t.Fatalf("active %d, %v", head.Number, err)
	}
	// Loading refuses what the page does, whoever wrote it to the database.
	if err := n.documents[docEmergency].Validate(t.Context(), docEmergency, nil); err == nil {
		t.Error("empty content compiles")
	}
	// Refused already at the CONNECT, which a client reports as an error.
	status, got, err := try(timeout(t), c, http.MethodGet, serviceURL(w, hostEvents, "/events"), "")
	if err == nil && status < http.StatusBadRequest {
		t.Fatalf("during the incident: %d %q", status, got)
	}
	if status, page := onPage(t, n, "/lift", url.Values{"expect": {"2"}}); status != http.StatusOK {
		t.Fatalf("lift: %d %s", status, page)
	}
	_, body := openStream(t, c, w)
	_ = body.Close()
}

func TestRestrictsNothing(t *testing.T) {
	t.Parallel()
	const head = "apiVersion: policy/v1\nid: incident\n"
	for name, c := range map[string]struct {
		document string
		want     bool
	}{
		"lifted":                   {liftedEmergency, true},
		"no rules key":             {head, true},
		"disabled policy":          {head + "disabled: true\ndefault: {effect: deny}\nrules: [{id: a, result: {effect: deny}}]\n", true},
		"only disabled rules":      {head + "rules: [{id: a, disabled: true, result: {effect: deny}}]\n", true},
		"allow default":            {head + "rules: []\ndefault: {effect: allow}\n", true},
		"allow rule":               {head + "rules: [{id: a, result: {effect: allow}}]\n", true},
		"deny rule":                {incident, false},
		"deny default, no rules":   {head + "rules: []\ndefault: {effect: deny}\n", false},
		"deny default, rules off":  {head + "rules: [{id: a, disabled: true, result: {effect: allow}}]\ndefault: {effect: deny}\n", false},
		"one enabled rule of two":  {head + "rules: [{id: a, disabled: true, result: {effect: deny}}, {id: b, result: {effect: deny}}]\n", false},
		"allow with an obligation": {head + "rules: [{id: a, result: {effect: allow, obligations: [{type: t}]}}]\n", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p, err := emergencyPolicies([]byte(c.document))
			if err != nil {
				t.Fatal(err)
			}
			if got := restrictsNothing(p); got != c.want {
				t.Errorf("got %v", got)
			}
		})
	}
}

// The strictest emergency document has no rule at all.
func TestEmergencyCanBlockEverything(t *testing.T) {
	t.Parallel()
	n, _ := start(t, nil)
	w := n.work(t, "build-agent")
	c := proxyClient(t, n, w, trusting(t, n, w.tenant))
	publish(t, n, docEmergency, "apiVersion: policy/v1\nid: incident\nrules: []\ndefault: {effect: deny, reason: all stop}\n")
	for _, host := range []string{hostAPI, hostEvents} {
		// Refused already at the CONNECT, which a client reports as an error.
		status, got, err := try(timeout(t), c, http.MethodGet, serviceURL(w, host, "/items"), "")
		if err == nil && status < http.StatusBadRequest {
			t.Errorf("%s let through: %d %q", host, status, got)
		}
	}
	e, err := n.Explain(t.Context(), Question{
		Workload: w.id(), Action: egress.ActionRequest, Method: "GET", Scheme: "https",
		Host: hostAPI, Port: int(w.network.tlsPort), Path: "/items",
	})
	// The emergency document's default is what refuses.
	if err != nil || e.Verdict.Allow || !slices.ContainsFunc(e.Rules(), func(r egress.Rule) bool {
		return r.Document == egress.DocumentEmergency && r.Rule == "" && r.Effect == policy.EffectDeny
	}) {
		t.Errorf("explained as %+v %+v, %v", e.Verdict, e.Rules(), err)
	}
}

// Two workloads of different tenants never have one identity.
func TestIdentitiesDoNotCollide(t *testing.T) {
	t.Parallel()
	of := func(tenant, workloadID string) string {
		return identityOf(identity.Lease{Claims: identity.Claims{Tenant: tenant, WorkloadID: workloadID}}).ID
	}
	if a, b := of("a", "b/c"), of("a/b", "c"); a == b {
		t.Errorf("both are %q", a)
	}
	w := &workload{tenant: "a/b", name: "c"}
	if w.id() != of("a/b", "c") {
		t.Errorf("%q and %q", w.id(), of("a/b", "c"))
	}
}

// An approval needs the version the approver saw, and a rejection is one.
func TestApprovalVersionAndReject(t *testing.T) {
	t.Parallel()
	n, _ := start(t, nil)
	w := n.work(t, "build-agent")
	c := proxyClient(t, n, w, trusting(t, n, w.tenant))
	address := serviceURL(w, hostAPI, "/items")
	_, body := call(t, c, http.MethodPost, address, "one")
	id := refused(t, body).Details[egress.DetailApprovalID]
	for _, version := range []string{"", "garbage", "0", "-5", "999"} {
		if status, _ := onPage(t, n, "/approve", url.Values{"id": {id}, "version": {version}}); status != http.StatusBadRequest {
			t.Errorf("approve with version %q: %d", version, status)
		}
	}
	if code := refusedBy(t, c, http.MethodPost, address, "one"); code != egress.CodeApprovalRequired {
		t.Fatalf("after refused approvals: %q", code)
	}
	if page := getPage(t, n); !strings.Contains(page, "<p>Version 1</p>") {
		t.Error("the page does not say the version")
	}
	if status, page := onPage(t, n, "/reject", url.Values{"id": {id}, "version": {"1"}}); status != http.StatusOK {
		t.Fatalf("reject: %d %s", status, page)
	}
	if code := refusedBy(t, c, http.MethodPost, address, "one"); code == "" {
		t.Fatal("a rejected write ran")
	}
}

// The secret goes to the host it is bound to, over TLS, and nowhere else.
func TestCredentialAndRulesAreBound(t *testing.T) {
	t.Parallel()
	n, _ := start(t, nil)
	w := n.work(t, "build-agent")
	c := proxyClient(t, n, w, trusting(t, n, w.tenant))
	// The same port without TLS is not what the rules name, for a read or for
	// a write.
	for _, q := range [][2]string{{http.MethodGet, hostAPI}, {http.MethodGet, hostEvents}, {http.MethodPost, hostAPI}} {
		plain := "http" + strings.TrimPrefix(serviceURL(w, q[1], "/items"), "https")
		if code := refusedBy(t, c, q[0], plain, "x"); code != egress.CodeDenied {
			t.Errorf("%s %s: %q", q[0], plain, code)
		}
	}
	publish(t, n, docAccess, strings.Replace(string(firstAccess), "result: {effect: allow}\n  - id: pinned",
		"result: {effect: allow, obligations: [{type: credential.use, parameters: {reference: api/token}}]}\n  - id: pinned", 1))
	if code := refusedBy(t, c, http.MethodGet, serviceURL(w, hostEvents, "/events"), ""); code != "credential_refused" {
		t.Errorf("the credential for another host: %q", code)
	}
}

func TestExplainSaysWhatTheGatewayDoes(t *testing.T) {
	t.Parallel()
	n, _ := start(t, nil)
	w := n.work(t, "build-agent")
	port := int(w.network.tlsPort)
	allowed := func(q Question) bool {
		t.Helper()
		q.Workload = w.id()
		e, err := n.Explain(t.Context(), q)
		if err != nil {
			t.Fatal(err)
		}
		return e.Verdict.Allow
	}
	if !allowed(Question{Action: egress.ActionRequest, Method: "GET", Scheme: "https", Host: "API.Example.com.", Port: port, Path: "/items"}) {
		t.Error("upper case host is refused")
	}
	// The endpoint's rule is only for requests that came to it.
	request := Question{Action: egress.ActionRequest, Method: "GET", Scheme: "https", Host: hostStatus, Port: port, Path: "/"}
	if allowed(request) {
		t.Error("allowed without the endpoint")
	}
	request.Endpoint = endpointName
	if !allowed(request) {
		t.Error("refused to the endpoint")
	}
	// A CONNECT that will be inspected succeeds for a host no rule names.
	if !allowed(Question{Action: egress.ActionConnect, Host: "elsewhere.example.com", Port: port}) {
		t.Error("an inspected connection is refused")
	}
	// A grant that fails on a connection does not stop one that will be
	// inspected, whose requests are decided on their own. The Decider is told
	// which connections those are.
	publish(t, n, docAccess, "apiVersion: policy/v1\nid: access\nrules: [{id: fails, when: 'request.method == \"GET\"', result: {effect: allow}}]")
	if !allowed(Question{Action: egress.ActionConnect, Host: hostEvents, Port: port}) {
		t.Error("an inspected connection is refused for a grant that fails on it")
	}
	// A name is resolved without a port: a rule on the port must not see the
	// form's.
	publish(t, n, docAccess, "apiVersion: policy/v1\nid: access\nrules: [{id: names, when: 'action == \"dns.resolve\" && destination.port == 0', result: {effect: allow}}]")
	if !allowed(Question{Action: egress.ActionResolve, Host: hostAPI, Port: port}) {
		t.Error("a name is refused")
	}
	if _, err := n.identities.Revoke(t.Context(), w.tenant, w.name); err != nil {
		t.Fatal(err)
	}
	if _, err := n.Explain(t.Context(), Question{Workload: w.id(), Action: egress.ActionRequest, Method: "GET", Scheme: "https", Host: hostAPI, Port: port, Path: "/"}); err == nil {
		t.Error("a revoked workload is explained as if it were not")
	}
}

// The operator is told which layer, policy and rule stand against a tunnel;
// the refused client is not.
func TestRefusedTunnelIsExplainedToTheOperatorOnly(t *testing.T) {
	t.Parallel()
	n, _ := start(t, nil)
	w := n.work(t, "build-agent")
	publish(t, n, docAccess, string(firstAccess)+`  - id: keep-secret-name
    when: action == "http.request" && destination.host == "pinned.example.com" && request.method == "DELETE"
    result: {effect: deny}
`)
	address := net.JoinHostPort(hostPinned, strconv.Itoa(int(w.network.tlsPort)))
	var d net.Dialer
	conn, err := d.DialContext(timeout(t), "tcp", n.proxyAddr)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if err := conn.SetDeadline(time.Now().Add(30 * time.Second)); err != nil {
		t.Fatal(err)
	}
	credentials := base64.StdEncoding.EncodeToString([]byte(w.name + ":" + w.token))
	if _, err := fmt.Fprintf(conn, "CONNECT %[1]s HTTP/1.1\r\nHost: %[1]s\r\nProxy-Authorization: Basic %[2]s\r\n\r\n", address, credentials); err != nil {
		t.Fatal(err)
	}
	resp, err := http.ReadResponse(bufio.NewReader(conn), &http.Request{Method: http.MethodConnect})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	answer, err := httputil.DumpResponse(resp, true)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusForbidden || strings.Contains(string(answer), "keep-secret-name") {
		t.Fatalf("the client got:\n%s", answer)
	}
	e, err := n.Explain(t.Context(), Question{Workload: w.id(), Action: egress.ActionConnect, Host: hostPinned, Port: int(w.network.tlsPort)})
	if err != nil || e.Verdict.Allow || !strings.Contains(e.Tunnel, "keep-secret-name") {
		t.Fatalf("explained as %+v %q, %v", e.Verdict, e.Tunnel, err)
	}
	_, page := onPage(t, n, "/explain", url.Values{
		"workload": {w.id()}, "action": {egress.ActionConnect}, "host": {hostPinned}, "port": {itoa(int64(w.network.tlsPort))},
	})
	for _, want := range []string{"No tunnel:", "keep-secret-name", "<td>access</td>"} {
		if !strings.Contains(page, want) {
			t.Errorf("the page does not say %q", want)
		}
	}
}

// A client that takes only a base URL reaches one service through the gateway,
// with its lease token, which does not go upstream.
func TestServiceEndpoint(t *testing.T) {
	t.Parallel()
	n, _ := start(t, nil)
	w := n.work(t, "build-agent")
	get := func(token string) (int, string) {
		t.Helper()
		req, err := http.NewRequestWithContext(timeout(t), http.MethodGet, n.endpointURL+"/", http.NoBody)
		if err != nil {
			t.Fatal(err)
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		resp, err := pageClient(t).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, string(body)
	}
	if status, body := get(w.token); status != http.StatusOK || body != "all systems up\n" {
		t.Fatalf("with the token: %d %q", status, body)
	}
	if status, body := get(""); status != http.StatusUnauthorized {
		t.Errorf("without a token: %d %q", status, body)
	}
	// Through the proxy the same host is refused: the rule names the endpoint.
	status, body := call(t, proxyClient(t, n, w, trusting(t, n, w.tenant)), http.MethodGet, serviceURL(w, hostStatus, "/"), "")
	if status != http.StatusForbidden || refused(t, body).Code != egress.CodeDenied {
		t.Errorf("through the proxy: %d %q", status, body)
	}
	audited(t, n, "the endpoint's request", func(r auditchain.Record) bool {
		return r.Event.Action == "gateway.allow" && r.Event.Details["entry"] == "endpoint"
	})
}

// activations counts the audit events of one action and outcome once a marker,
// an event recorded after them, has arrived. Every call takes a marker of its
// own: waiting for any marker would be answered by an earlier one.
func activations(t *testing.T, n *Node, marker string) map[string]int {
	t.Helper()
	if err := n.record(t.Context(), "test.marker", "test", marker); err != nil {
		t.Fatal(err)
	}
	audited(t, n, "the marker "+marker, func(r auditchain.Record) bool {
		return r.Event.Action == "test.marker" && r.Event.Target.ID == marker
	})
	list, err := n.audit.chain.List(t.Context(), auditchain.ListOptions{Limit: auditchain.MaxListLimit})
	if err != nil {
		t.Fatal(err)
	}
	count := map[string]int{}
	for i := range list.Records {
		e := &list.Records[i].Event
		count[e.Action+" "+string(e.Outcome)]++
	}
	return count
}

// The audit log says an activation succeeded only when one did.
func TestPublishRecordsTheOutcome(t *testing.T) {
	t.Parallel()
	n, _ := start(t, nil)
	ctx := audit.WithActor(t.Context(), audit.Actor{Kind: audit.KindUser, ID: approver})
	var publishers sync.WaitGroup
	for i := range 8 {
		publishers.Go(func() {
			_, _ = n.Publish(ctx, docAccess, []byte(string(firstAccess)+"# "+itoa(int64(i))+"\n"), 1)
		})
	}
	publishers.Wait()
	if got := activations(t, n, "published"); got["policy.activate success"] != 1 {
		t.Fatalf("eight publishers of one revision: %v", got)
	}

	// An activation the database refuses.
	db, err := sql.Open("sqlite", "file:"+n.dir+"/app.db?_pragma=busy_timeout(10000)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	// Only activating changes the sequence; appending does not.
	_, err = db.ExecContext(t.Context(), "CREATE TRIGGER refuse BEFORE UPDATE ON revision_heads "+
		"WHEN NEW.sequence <> OLD.sequence BEGIN SELECT RAISE(ABORT, 'refused'); END")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := n.Publish(ctx, docAccess, firstAccess, 2); err == nil {
		t.Fatal("published")
	}
	if got := activations(t, n, "refused"); got["policy.activate success"] != 1 || got["policy.activate failure"] == 0 {
		t.Fatalf("a refused activation: %v", got)
	}
}

// What cannot be recorded does not happen.
func TestNothingChangesUnrecorded(t *testing.T) {
	t.Parallel()
	n, _ := start(t, nil)
	if err := n.audit.bufferDB.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := n.Publish(t.Context(), docAccess, []byte(string(firstAccess)+"# x\n"), 1); err == nil {
		t.Error("published without a record")
	}
	if _, head, err := n.store.Active(t.Context(), docAccess); err != nil || head.Number != 1 {
		t.Errorf("active %d, %v", head.Number, err)
	}
	if err := n.auditStoreForm(t.Context(), formRequest(t, url.Values{"state": {"off"}})); err == nil {
		t.Error("switched without a record")
	}
	if n.audit.store.off.Load() {
		t.Error("the store is off")
	}
}

func formRequest(t *testing.T, form url.Values) *http.Request {
	t.Helper()
	r, err := http.NewRequestWithContext(t.Context(), http.MethodPost, "/", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return r
}

// A part that stops before the node does is said, and a stop is not.
func TestStoppedPartIsLogged(t *testing.T) {
	t.Parallel()
	n, logged := start(t, nil)
	n.logStopped(t.Context(), "a part that failed", func(context.Context) error { return errStoreOff })
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	n.logStopped(ended, "a part that was stopped", func(ctx context.Context) error { return ctx.Err() })
	if got := logged.String(); !strings.Contains(got, "a part that failed") || strings.Contains(got, "a part that was stopped") {
		t.Errorf("log:\n%s", got)
	}
}
