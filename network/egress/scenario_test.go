package egress_test

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	approval "github.com/aurimasniekis/go-x/approval/core"
	"github.com/aurimasniekis/go-x/audit"
	credential "github.com/aurimasniekis/go-x/credential/core"
	gateway "github.com/aurimasniekis/go-x/gateway/core"
	"github.com/aurimasniekis/go-x/gateway/core/gatewaytest"
	"github.com/aurimasniekis/go-x/network/egress"
	policy "github.com/aurimasniekis/go-x/policy/core"
	"github.com/aurimasniekis/go-x/policy/live"
)

// document is a rule set in a store: publishing replaces it, and the live value
// loads it.
type document struct {
	mu       sync.Mutex
	rules    *egress.Rules
	sequence uint64
	value    *live.Value[*egress.Rules]
}

func publish(t *testing.T, doc *document, rules *egress.Rules) {
	t.Helper()
	doc.mu.Lock()
	doc.rules, doc.sequence = rules, doc.sequence+1
	doc.mu.Unlock()
	if doc.value == nil {
		v, err := live.New(func(_ context.Context, have uint64) (live.Snapshot[*egress.Rules], error) {
			doc.mu.Lock()
			defer doc.mu.Unlock()
			if have == doc.sequence {
				return live.Snapshot[*egress.Rules]{}, live.ErrUnchanged
			}
			return live.Snapshot[*egress.Rules]{Value: doc.rules, Revision: doc.rules.Revision(), Sequence: doc.sequence}, nil
		})
		if err != nil {
			t.Fatal(err)
		}
		doc.value = v
	}
	if _, err := doc.value.GetFresh(t.Context(), 0); err != nil {
		t.Fatal(err)
	}
}

// accounts authenticates the workload until it is revoked.
type accounts struct {
	mu      sync.Mutex
	revoked bool
}

func (a *accounts) Authenticate(ctx context.Context, r *http.Request) (gateway.Identity, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.revoked {
		return gateway.Identity{}, gatewaytest.ErrUnknownUser
	}
	return gatewaytest.Authenticator{"agent": identity()}.Authenticate(ctx, r)
}

// One workload, from its first request to its revocation.
func TestFromFirstRequestToRevocation(t *testing.T) {
	t.Parallel()
	const token = "upstream-token"
	rules := func(extra ...policy.Rule) *egress.Rules {
		return compile(t, grant(pol("api", append([]policy.Rule{
			allow("read", `action == "http.request" && destination.host == "api.example.com" && request.method == "GET" && request.path startsWith "/repos/"`,
				credentialUse("api/token")),
			allow("stream", `action == "http.request" && request.method == "GET" && request.path == "/stream"`),
			rule("write", `action == "http.request" && request.method == "POST"`, policy.EffectRequireApproval,
				approvers("maintainers", "uses", 2)),
		}, extra...)...)))
	}
	main, stop := &document{}, &document{}
	publish(t, main, rules())
	publish(t, stop, emergency(t))

	approvals := manager(t)
	d, err := egress.New(main.value, stop.value, egress.WithApprovals(approvals))
	if err != nil {
		t.Fatal(err)
	}

	var (
		mu       sync.Mutex
		received []string // "METHOD path authorization body"
	)
	broker, err := credential.New([]credential.Binding{{
		Tenant: "blue", Ref: "api/token", Hosts: []string{host},
		Scheme: credential.Bearer, Provider: credential.Static(token),
	}})
	if err != nil {
		t.Fatal(err)
	}
	sink := &audit.MemorySink{}
	who := &accounts{}
	e := newEnv(t, d, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		mu.Lock()
		received = append(received, strings.Join([]string{r.Method, r.URL.Path, r.Header.Get("Authorization"), string(body)}, " "))
		mu.Unlock()
		if strings.HasSuffix(r.URL.Path, "stream") {
			_, _ = io.WriteString(w, "first\n")
			_ = http.NewResponseController(w).Flush()
			<-r.Context().Done()
			return
		}
		_, _ = io.WriteString(w, "ok")
	}, gateway.WithAuthenticator(who), gateway.WithCredentials(broker), gateway.WithAudit(audit.New(sink)))
	client := e.proxy.Client(t, "agent", e.ca.Pool())

	type refusal struct {
		Code    string            `json:"code"`
		Details map[string]string `json:"details"`
	}
	send := func(method, path, body string) (*http.Response, refusal) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), method, e.up.URL(path), strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer made-up-by-the-workload")
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = resp.Body.Close() })
		var r refusal
		if resp.StatusCode != http.StatusOK {
			if err := json.NewDecoder(resp.Body).Decode(&r); err != nil {
				t.Fatal(err)
			}
		}
		return resp, r
	}
	status := func(method, path, body string, want int) refusal {
		t.Helper()
		resp, r := send(method, path, body)
		if resp.StatusCode != want {
			t.Fatalf("%s %s: status %d %+v, want %d", method, path, resp.StatusCode, r, want)
		}
		_ = resp.Body.Close()
		return r
	}
	upstream := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(received)
	}
	// open starts a stream and returns what cuts it.
	open := func(method string) func() {
		t.Helper()
		path, body := "/stream", ""
		if method == http.MethodPost {
			path, body = "/write-stream", "go"
		}
		resp, r := send(method, path, body) //nolint:bodyclose // send registers the close
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("stream: %d %+v", resp.StatusCode, r)
		}
		reader := bufio.NewReader(resp.Body)
		if line, err := reader.ReadString('\n'); err != nil || line != "first\n" {
			t.Fatalf("stream: %q, %v", line, err)
		}
		return func() {
			t.Helper()
			if rest, err := io.ReadAll(reader); err == nil {
				t.Fatalf("the stream ended as if complete: %q", rest)
			}
		}
	}

	// A permitted read carries the credential of the broker, not the workload's.
	status(http.MethodGet, "/repos/a", "", http.StatusOK)
	if got := upstream(); len(got) != 1 || got[0] != "GET /repos/a Bearer "+token+" " {
		t.Fatalf("upstream: %q", got)
	}
	status(http.MethodGet, "/admin", "", http.StatusForbidden)

	// A write waits for a person, and runs as it was approved.
	r := status(http.MethodPost, "/items", "one", http.StatusForbidden)
	if r.Code != egress.CodeApprovalRequired || len(upstream()) != 1 {
		t.Fatalf("unapproved write: %+v, upstream %q", r, upstream())
	}
	id := r.Details[egress.DetailApprovalID]
	approve(t, approvals, id, "maria")
	if other := status(http.MethodPost, "/items", "two", http.StatusForbidden); other.Details[egress.DetailApprovalID] == id {
		t.Fatal("another body used the approval")
	}
	status(http.MethodPost, "/items", "one", http.StatusOK)
	status(http.MethodPost, "/items", "one", http.StatusOK)
	if r := status(http.MethodPost, "/items", "one", http.StatusForbidden); r.Details[egress.DetailApprovalID] == id {
		t.Fatal("a third use of two")
	}
	if got := upstream(); len(got) != 3 || got[2] != "POST /items  one" {
		t.Fatalf("upstream: %q", got)
	}

	// A change of the rules cuts what they no longer permit.
	cut := open(http.MethodGet)
	publish(t, main, rules(deny("no-streams", `action == "http.request" && request.path == "/stream"`)))
	e.gateway.Invalidate()
	cut()
	status(http.MethodGet, "/stream", "", http.StatusForbidden)
	publish(t, main, rules())

	// Revoking an approval by hand ends what runs on it.
	r = status(http.MethodPost, "/write-stream", "go", http.StatusForbidden)
	id = r.Details[egress.DetailApprovalID]
	approve(t, approvals, id, "maria")
	cut = open(http.MethodPost)
	if _, err := approvals.Revoke(t.Context(), id, "marek"); err != nil {
		t.Fatal(err)
	}
	e.gateway.Invalidate()
	cut()

	// The emergency document stops a destination at once.
	cut = open(http.MethodGet)
	publish(t, stop, emergency(t, pol("stop", deny("stop", `destination.host == "api.example.com"`))))
	e.gateway.Invalidate()
	cut()
	before := len(upstream())
	if resp, err := client.Get(e.up.URL("/repos/a")); err == nil { //nolint:noctx // expected to fail
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			t.Fatal("reached a stopped destination")
		}
	}
	publish(t, stop, emergency(t))

	// The workload is revoked: its streams end, and nothing new begins.
	cut = open(http.MethodGet)
	who.mu.Lock()
	who.revoked = true
	who.mu.Unlock()
	e.gateway.Disconnect("agent")
	cut()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, e.up.URL("/repos/a"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp, err := e.proxy.Client(t, "agent", e.ca.Pool()).Do(req); err == nil {
		_ = resp.Body.Close()
		t.Fatalf("a revoked workload got status %d", resp.StatusCode)
	}
	if got := len(upstream()); got != before+1 {
		t.Errorf("upstream saw %d requests after the stop, want the one stream", got-before)
	}

	var actions []string
	for _, event := range sink.Events() {
		actions = append(actions, event.Action)
	}
	for _, want := range []string{"gateway.allow", "gateway.deny", "gateway.end", "gateway.cancel"} {
		if !slices.Contains(actions, want) {
			t.Errorf("no %s event", want)
		}
	}
	if got, err := approvals.List(t.Context(), approval.Filter{Tenant: "blue", State: approval.Used}); err != nil || len(got) != 1 {
		t.Errorf("used approvals: %d, %v", len(got), err)
	}
}
