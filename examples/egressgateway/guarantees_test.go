package main

import (
	"context"
	"database/sql"
	"net/http"
	"net/url"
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
		c.times = timing{accessAge: 5 * time.Second, emergencyAge: 5 * time.Second, revalidate: time.Second}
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
	want := timing{accessAge: 30 * time.Second, emergencyAge: 15 * time.Second, revalidate: 5 * time.Second, drain: 5 * time.Second}
	if got := (timing{}).withDefaults(); got != want {
		t.Errorf("defaults: %+v", got)
	}
	n, _ := start(t, nil)
	if got := n.documents[docAccess].maxAge; got != want.accessAge {
		t.Errorf("access: %s", got)
	}
	if got := n.documents[docEmergency].maxAge; got != want.emergencyAge {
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
	if err := n.validate(t.Context(), docEmergency, nil); err == nil {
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
	d, _, err := n.Explain(t.Context(), Question{
		Workload: w.id(), Action: egress.ActionRequest, Method: "GET", Scheme: "https",
		Host: hostAPI, Port: int(w.network.tlsPort), Path: "/items",
	})
	if err != nil || d.Effect != policy.EffectDeny {
		t.Errorf("explained as %s, %v", d.Effect, err)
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
	effect := func(q Question) policy.Effect {
		t.Helper()
		q.Workload = w.id()
		d, _, err := n.Explain(t.Context(), q)
		if err != nil {
			t.Fatal(err)
		}
		return d.Effect
	}
	if got := effect(Question{Action: egress.ActionRequest, Method: "GET", Scheme: "https", Host: "API.Example.com.", Port: port, Path: "/items"}); got != policy.EffectAllow {
		t.Errorf("upper case host: %s", got)
	}
	// A name is resolved without a port: a rule on the port must not see the
	// form's.
	publish(t, n, docAccess, "apiVersion: policy/v1\nid: access\nrules: [{id: names, when: 'action == \"dns.resolve\" && destination.port == 0', result: {effect: allow}}]")
	if got := effect(Question{Action: egress.ActionResolve, Host: hostAPI, Port: port}); got != policy.EffectAllow {
		t.Errorf("a name: %s", got)
	}
	if _, err := n.identities.Revoke(t.Context(), w.tenant, w.name); err != nil {
		t.Fatal(err)
	}
	if _, _, err := n.Explain(t.Context(), Question{Workload: w.id(), Action: egress.ActionRequest, Method: "GET", Scheme: "https", Host: hostAPI}); err == nil {
		t.Error("a revoked workload is explained as if it were not")
	}
}

// activations counts the audit events of one action and outcome once marker,
// an event recorded after them, has arrived.
func activations(t *testing.T, n *Node) map[string]int {
	t.Helper()
	if err := n.record(t.Context(), "test.marker", "test", "marker"); err != nil {
		t.Fatal(err)
	}
	audited(t, n, "the marker", action("test.marker"))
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
	if got := activations(t, n); got["policy.activate success"] != 1 {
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
	if got := activations(t, n); got["policy.activate success"] != 1 || got["policy.activate failure"] == 0 {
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
