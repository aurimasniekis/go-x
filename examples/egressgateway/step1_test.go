package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/auditchain"
	"github.com/aurimasniekis/go-x/network/egress"
	policy "github.com/aurimasniekis/go-x/policy/core"
)

type refusal struct {
	Code    string            `json:"code"`
	Details map[string]string `json:"details"`
}

func refused(t *testing.T, body string) refusal {
	t.Helper()
	var r refusal
	if err := json.Unmarshal([]byte(body), &r); err != nil {
		t.Fatalf("refusal %q: %v", body, err)
	}
	return r
}

// publish replaces a document through the page.
func publish(t *testing.T, n *Node, name, content string) {
	t.Helper()
	_, head, err := n.store.Active(t.Context(), name)
	if err != nil {
		t.Fatal(err)
	}
	status, page := onPage(t, n, "/publish", url.Values{
		"name": {name}, "content": {content}, "expect": {itoa(head.Number)},
	})
	if status != http.StatusOK {
		t.Fatalf("publish: %d\n%s", status, page)
	}
}

func TestAllowDenyAndCredential(t *testing.T) {
	t.Parallel()
	n, _ := start(t, nil)
	w := n.work(t, "build-agent")
	c := proxyClient(t, n, w, trusting(t, n, w.tenant))

	status, body := call(t, c, http.MethodGet, serviceURL(w, hostAPI, "/items"), "")
	if status != http.StatusOK || body != "three items (credential accepted)\n" {
		t.Fatalf("allowed read: %d %q", status, body)
	}
	status, body = call(t, c, http.MethodDelete, serviceURL(w, hostAPI, "/items"), "")
	if status != http.StatusForbidden || refused(t, body).Code != egress.CodeDenied {
		t.Fatalf("denied delete: %d %q", status, body)
	}
	// A host no rule names: the connection is inspected, and the request in it
	// is refused.
	status, body = call(t, c, http.MethodGet, serviceURL(w, "elsewhere.example.com", "/"), "")
	if status != http.StatusForbidden || refused(t, body).Code != egress.CodeDenied {
		t.Fatalf("unknown host: %d %q", status, body)
	}
	// A client without a lease gets nowhere.
	stranger := *w
	stranger.token = "nothing"
	if _, _, err := try(timeout(t), proxyClient(t, n, &stranger, trusting(t, n, w.tenant)), http.MethodGet, serviceURL(w, hostAPI, "/items"), ""); err == nil {
		t.Fatal("no lease: no error")
	}
	audited(t, n, "credential use", action("credential.use"))
	audited(t, n, "denial", action("gateway.deny"))
}

func TestApprovalRunsOnce(t *testing.T) {
	t.Parallel()
	n, _ := start(t, nil)
	w := n.work(t, "build-agent")
	c := proxyClient(t, n, w, trusting(t, n, w.tenant))
	address := serviceURL(w, hostAPI, "/items")

	status, body := call(t, c, http.MethodPost, address, "one")
	first := refused(t, body)
	if status != http.StatusForbidden || first.Code != egress.CodeApprovalRequired || first.Details[egress.DetailApprovalID] == "" {
		t.Fatalf("write before approval: %d %q", status, body)
	}
	id := first.Details[egress.DetailApprovalID]
	if page := getPage(t, n); !strings.Contains(page, id) {
		t.Fatalf("the page does not list %s", id)
	}
	if status, page := onPage(t, n, "/approve", url.Values{"id": {id}, "version": {"1"}}); status != http.StatusOK {
		t.Fatalf("approve: %d %s", status, page)
	}
	// Another body is another operation.
	if status, body = call(t, c, http.MethodPost, address, "two"); status != http.StatusForbidden {
		t.Fatalf("other body: %d %q", status, body)
	}
	if status, body = call(t, c, http.MethodPost, address, "one"); status != http.StatusCreated {
		t.Fatalf("approved write: %d %q", status, body)
	}
	if status, body = call(t, c, http.MethodPost, address, "one"); status != http.StatusForbidden {
		t.Fatalf("the approval worked twice: %d %q", status, body)
	}
	audited(t, n, "approval", action("approval.decide"))
}

// openStream starts reading the events service and returns after its first
// line.
func openStream(t *testing.T, c *http.Client, w *workload) (*bufio.Reader, io.Closer) {
	t.Helper()
	req, err := http.NewRequestWithContext(timeout(t), http.MethodGet, serviceURL(w, hostEvents, "/events"), http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	lines := bufio.NewReader(resp.Body)
	if line, err := lines.ReadString('\n'); err != nil || line != "event 1\n" {
		t.Fatalf("stream: %d %q %v", resp.StatusCode, line, err)
	}
	return lines, resp.Body
}

// cut reads the stream to its end, which has to be an error: a cut response
// must not look complete. The request of openStream has a deadline, and running
// into it is not a cut.
func cut(t *testing.T, lines *bufio.Reader) {
	t.Helper()
	ctx := timeout(t)
	for {
		if _, err := lines.ReadString('\n'); err != nil {
			if ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded) {
				t.Fatal("the stream was not cut")
			}
			if err == io.EOF {
				t.Fatal("the stream ended as if it were complete")
			}
			return
		}
	}
}

func TestPolicyChangeCutsStream(t *testing.T) {
	t.Parallel()
	n, _ := start(t, nil)
	w := n.work(t, "build-agent")
	c := proxyClient(t, n, w, trusting(t, n, w.tenant))
	lines, body := openStream(t, c, w)
	defer func() { _ = body.Close() }()

	without := strings.Replace(string(firstAccess), "id: events", "id: events\n    disabled: true", 1)
	publish(t, n, docAccess, without)
	cut(t, lines)
	status, got, err := try(timeout(t), c, http.MethodGet, serviceURL(w, hostEvents, "/events"), "")
	if err == nil && status == http.StatusOK {
		t.Fatalf("still allowed: %q", got)
	}
	audited(t, n, "cancel", action("gateway.cancel"))
}

func TestPublishRefusesBadDocuments(t *testing.T) {
	t.Parallel()
	n, _ := start(t, nil)
	const header = "apiVersion: policy/v1\nid: access\n"
	for name, content := range map[string]string{
		"syntax":  header + "rules: [",
		"schema":  header + "rules: [{id: a, when: 'nothing == 1', result: {effect: allow}}]",
		"warning": header + "rules: [{id: a, when: 'action == \"network.connect\"', result: {effect: allow, obligations: [{type: credential.use, parameters: {reference: x}}]}}]",
	} {
		status, _ := onPage(t, n, "/publish", url.Values{"name": {docAccess}, "content": {content}, "expect": {"1"}})
		if status != http.StatusBadRequest {
			t.Errorf("%s: %d", name, status)
		}
	}
	// A stale editor does not overwrite.
	if status, _ := onPage(t, n, "/publish", url.Values{"name": {docAccess}, "content": {string(firstAccess)}, "expect": {"7"}}); status != http.StatusBadRequest {
		t.Errorf("stale revision: %d", status)
	}
	if latest, err := n.store.Latest(t.Context(), docAccess); err != nil || latest != 1 {
		t.Errorf("latest = %d, %v: a refused document left a revision", latest, err)
	}
}

func TestExplain(t *testing.T) {
	t.Parallel()
	n, _ := start(t, nil)
	w := n.work(t, "build-agent")
	q := Question{Workload: w.id(), Action: egress.ActionRequest, Method: "POST", Scheme: "https", Host: hostAPI, Port: int(w.network.tlsPort), Path: "/items"}
	e, err := n.Explain(t.Context(), q)
	if err != nil {
		t.Fatal(err)
	}
	if e.Verdict.Code != egress.CodeApprovalRequired || !slices.ContainsFunc(e.Rules(), func(r egress.Rule) bool {
		return r.Layer == "access" && r.Policy == "access" && r.Rule == "write" && r.Effect == policy.EffectRequireApproval
	}) {
		t.Fatalf("%+v %+v", e.Verdict, e.Rules())
	}
	status, page := onPage(t, n, "/explain", url.Values{
		"workload": {w.id()}, "action": {egress.ActionRequest}, "method": {"DELETE"},
		"host": {hostAPI}, "port": {itoa(int64(w.network.tlsPort))}, "path": {"/items"},
	})
	if status != http.StatusOK || !strings.Contains(page, "<strong>refused</strong> "+egress.CodeDenied) {
		t.Fatalf("explain page: %d\n%s", status, page)
	}
	// Explaining files nothing.
	if !strings.Contains(getPage(t, n), "Nothing waits.") {
		t.Error("explaining filed an approval")
	}
}

func TestRevokedIdentityLosesItsStream(t *testing.T) {
	t.Parallel()
	n, _ := start(t, nil)
	w := n.work(t, "build-agent")
	c := proxyClient(t, n, w, trusting(t, n, w.tenant))
	lines, body := openStream(t, c, w)
	defer func() { _ = body.Close() }()
	if status, page := onPage(t, n, "/revoke", url.Values{"workload": {w.id()}}); status != http.StatusOK {
		t.Fatalf("revoke: %d %s", status, page)
	}
	cut(t, lines)
	if _, _, err := try(timeout(t), c, http.MethodGet, serviceURL(w, hostAPI, "/items"), ""); err == nil {
		t.Fatal("a revoked workload still connects")
	}
}

// The fake secret and the lease tokens are nowhere a person or a log reader
// looks.
func TestSecretsAreNotShown(t *testing.T) {
	t.Parallel()
	n, logged := start(t, withToken("follower-token-for-this-test"))
	w := n.work(t, "build-agent")
	c := proxyClient(t, n, w, trusting(t, n, w.tenant))
	secret := n.secret.Reveal()

	var seen []string
	_, body := call(t, c, http.MethodGet, serviceURL(w, hostAPI, "/items"), "")
	seen = append(seen, body)
	_, body = call(t, c, http.MethodPost, serviceURL(w, hostAPI, "/items"), "one")
	seen = append(seen, body)
	id := refused(t, body).Details[egress.DetailApprovalID]
	seen = append(seen, getPage(t, n))
	if status, page := onPage(t, n, "/approve", url.Values{"id": {id}, "version": {"1"}}); status != http.StatusOK {
		t.Fatalf("approve: %d %s", status, page)
	}
	status, body := call(t, c, http.MethodPost, serviceURL(w, hostAPI, "/items"), "one")
	if status != http.StatusCreated {
		t.Fatalf("the approved write: %d %q", status, body)
	}
	seen = append(seen, body)
	// Its start is recorded before it runs, and its end after.
	audited(t, n, "the write's start", func(r auditchain.Record) bool {
		return r.Event.Action == "gateway.allow" && r.Event.Details["method"] == http.MethodPost
	})
	audited(t, n, "the write's end", func(r auditchain.Record) bool {
		return ended(r) && r.Event.Details["method"] == http.MethodPost
	})
	seen = append(seen, getPage(t, n))

	events, err := n.audit.chain.List(t.Context(), auditchain.ListOptions{Limit: auditchain.MaxListLimit})
	if err != nil {
		t.Fatal(err)
	}
	list, err := json.Marshal(events.Records)
	if err != nil {
		t.Fatal(err)
	}
	seen = append(seen, string(list), logged.String())
	files, err := filepath.Glob(filepath.Join(n.cfg.Out, "*"))
	if err != nil || len(files) == 0 {
		t.Fatalf("workload files: %v %v", files, err)
	}
	for _, name := range files {
		content, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(content), secret) {
			t.Errorf("%s holds the secret", filepath.Base(name))
		}
	}
	for i, s := range seen {
		for what, value := range map[string]string{"secret": secret, "lease token": w.token, "follower token": "follower-token-for-this-test"} {
			if strings.Contains(s, value) {
				t.Errorf("output %d holds the %s", i, what)
			}
		}
	}
}
