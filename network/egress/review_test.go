package egress_test

import (
	"context"
	"errors"
	"io"
	"math/rand/v2"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	approval "github.com/aurimasniekis/go-x/approval/core"
	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/clock"
	gateway "github.com/aurimasniekis/go-x/gateway/core"
	"github.com/aurimasniekis/go-x/network/egress"
	policy "github.com/aurimasniekis/go-x/policy/core"
	"github.com/aurimasniekis/go-x/policy/live"
)

// writeRules asks for an approval of each POST and names a credential.
func writeRules(tb testing.TB, credential string, extra ...any) *egress.Rules {
	tb.Helper()
	return compile(tb, grant(pol("api", rule("write", `action == "http.request" && request.method == "POST"`,
		policy.EffectRequireApproval, approvers("maintainers", extra...), credentialUse(credential)))))
}

// spend has a flow spend an approval on a POST under the source's rules.
func spend(t *testing.T, d *egress.Decider, m *approval.Manager, op gateway.Operation) {
	t.Helper()
	approve(t, m, pending(t, d, op), "maria")
	if v := decide(t, d, op, true); !v.Allow {
		t.Fatalf("the approved request was refused: %+v", v)
	}
}

// A re-decision may be of a request that was not sent yet: what the flow spent
// has to satisfy the rules of now.
func TestRedecisionUnderNewRules(t *testing.T) {
	t.Parallel()
	const strategy = "invalidation"
	onChange := []any{strategy, string(approval.InvalidateOnChange)}
	onAny := []any{strategy, string(approval.InvalidateOnAnyChange)}
	material := []any{strategy, string(approval.InvalidateOnMaterialChange)}
	for name, tt := range map[string]struct {
		before, after []any
		credential    string // of the new rules
		allow         bool
	}{
		"same rules":                 {nil, nil, "api/limited", true},
		"fewer approvals":            {[]any{"count", 1, "exclude_owner", true}, nil, "api/limited", true},
		"another credential":         {nil, nil, "api/admin", false},
		"more approvals":             {nil, []any{"count", 2}, "api/limited", false},
		"originator excluded":        {nil, []any{"exclude_originator", true}, "api/limited", false},
		"owner excluded":             {nil, []any{"exclude_owner", true}, "api/limited", false},
		"distinct approvers":         {nil, []any{"distinct_approvers", true}, "api/limited", false},
		"no self-approval any more":  {[]any{"allow_self_approval", true}, nil, "api/limited", false},
		"shorter validity, in time":  {nil, []any{"valid_for", "1m"}, "api/limited", true},
		"longer validity":            {nil, []any{"valid_for", "1h"}, "api/limited", true},
		"policy change":              {onChange, []any{strategy, string(approval.InvalidateOnChange), "uses", 2}, "api/limited", false},
		"policy unchanged":           {onChange, onChange, "api/limited", true},
		"strategy added by new rule": {nil, onAny, "api/limited", false},
		"material, unchanged":        {material, material, "api/limited", true},
		"material change":            {material, []any{strategy, string(approval.InvalidateOnMaterialChange), "valid_for", "1h"}, "api/limited", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := manager(t)
			src := serve(writeRules(t, "api/limited", tt.before...))
			d, err := egress.New(src, serve(emergency(t)), egress.WithApprovals(m))
			if err != nil {
				t.Fatal(err)
			}
			op := requestOp("POST", "/items")
			spend(t, d, m, op)
			src.set(writeRules(t, tt.credential, tt.after...), nil)
			if v := decide(t, d, op, false); v.Allow != tt.allow {
				t.Errorf("allow = %v, want %v: %+v", v.Allow, tt.allow, v)
			}
		})
	}
}

func TestShortenedValidityOfAnOldApproval(t *testing.T) {
	t.Parallel()
	c := clock.NewFake(time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC))
	m, err := approval.New(approval.NewMemoryStore(), members, approval.WithClock(c))
	if err != nil {
		t.Fatal(err)
	}
	src := serve(writeRules(t, "api/limited"))
	d, err := egress.New(src, serve(emergency(t)), egress.WithApprovals(m), egress.WithClock(c))
	if err != nil {
		t.Fatal(err)
	}
	op := requestOp("POST", "/items")
	spend(t, d, m, op)
	c.Advance(2 * time.Minute)
	src.set(writeRules(t, "api/limited", "valid_for", "1m"), nil)
	if v := decide(t, d, op, false); v.Allow {
		t.Errorf("an approval older than the new validity: %+v", v)
	}
}

// The credential an approval was given for is the only one the request gets,
// also when the rules change between the decision and the sending.
func TestNoOtherCredentialThroughTheGateway(t *testing.T) {
	t.Parallel()
	m := manager(t)
	src := serve(writeRules(t, "api/limited"))
	hook := &consumeHook{Approvals: m}
	d, err := egress.New(src, serve(emergency(t)), egress.WithApprovals(hook))
	if err != nil {
		t.Fatal(err)
	}
	credentials := &credentialRecorder{}
	var reached atomic.Int64
	e := newEnv(t, d, func(w http.ResponseWriter, _ *http.Request) { reached.Add(1); _, _ = io.WriteString(w, "ok") },
		gateway.WithCredentials(credentials), gateway.WithAudit(audit.New(&audit.MemorySink{})))
	hook.after = func() {
		src.set(writeRules(t, "api/admin", "count", 2), nil)
		e.gateway.Invalidate()
	}
	post := func() int {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, e.up.URL("/items"), strings.NewReader("x"))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := e.proxy.Client(t, "agent", e.ca.Pool()).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		return resp.StatusCode
	}
	post()
	filed, err := m.List(t.Context(), approval.Filter{Tenant: "blue"})
	if err != nil || len(filed) != 1 {
		t.Fatalf("List: %v, %v", filed, err)
	}
	approve(t, m, filed[0].ID, "maria")
	if status := post(); status != http.StatusForbidden || reached.Load() != 0 || credentials.attached.Load() != 0 {
		t.Errorf("status %d, %d requests upstream, %d credentials attached", status, reached.Load(), credentials.attached.Load())
	}
}

type consumeHook struct {
	egress.Approvals
	after func()
}

func (h *consumeHook) Consume(ctx context.Context, id string, op approval.Operation, r approval.Requirement) (approval.Request, error) {
	out, err := h.Approvals.Consume(ctx, id, op, r)
	if err == nil {
		h.after()
	}
	return out, err
}

type credentialRecorder struct{ attached atomic.Int64 }

func (c *credentialRecorder) Attach(context.Context, string, string, *http.Request) (func(int), error) {
	c.attached.Add(1)
	return func(int) {}, nil
}

// The rules that count are those of when the body has arrived.
func TestRulesAreReadAgainAfterTheBody(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		publish func(t *testing.T, rules, stop *source)
		code    string // "" when the decision is an error
	}{
		"emergency deny": {func(t *testing.T, _, stop *source) {
			t.Helper()
			stop.set(emergency(t, pol("stop", deny("all", ""))), nil)
		}, egress.CodeDenied},
		"lower body limit": {func(t *testing.T, rules, _ *source) {
			t.Helper()
			rules.set(compile(t, grant(pol("api", rule("write", "", policy.EffectRequireApproval, approvers("maintainers"),
				obligation(egress.ObligationBodyLimit, map[string]any{"max": 1}))))), nil)
		}, egress.CodeBodyTooLarge},
		"stale": {func(_ *testing.T, rules, _ *source) { rules.set(nil, live.ErrStale) }, ""},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m := manager(t)
			rules, stop := serve(writesNeedApproval(t)), serve(emergency(t))
			d, err := egress.New(rules, stop, egress.WithApprovals(m))
			if err != nil {
				t.Fatal(err)
			}
			op := withBody(requestOp("POST", "/items"), "hello")
			id := pending(t, d, op)
			approve(t, m, id, "maria")
			digest := op.BodyDigest
			var once sync.Once
			op.BodyDigest = func(ctx context.Context, limit int64) ([32]byte, error) {
				out, err := digest(ctx, limit)
				once.Do(func() { tt.publish(t, rules, stop) })
				return out, err
			}
			v, err := d.Decide(t.Context(), op, true)
			if v.Allow || v.Code != tt.code || (tt.code == "") != (err != nil) {
				t.Errorf("%+v, %v", v, err)
			}
			if r, err := m.Get(t.Context(), id); err != nil || r.State != approval.Approved {
				t.Errorf("the approval was spent: %+v, %v", r.State, err)
			}
		})
	}
}

// The revision names both sets, in the verdict and in what an approval is
// checked against.
func TestEmergencyRevision(t *testing.T) {
	t.Parallel()
	m := manager(t)
	rules := writeRules(t, "api/limited", "invalidation", string(approval.InvalidateOnAnyChange))
	stop := serve(emergency(t))
	d, err := egress.New(serve(rules), stop, egress.WithApprovals(m))
	if err != nil {
		t.Fatal(err)
	}
	op := requestOp("POST", "/items")
	first := pending(t, d, op)
	approve(t, m, first, "maria")
	other := emergency(t, pol("e", deny("other", `destination.host == "other.example.com"`)))
	stop.set(other, nil)
	v := decide(t, d, op, true)
	if v.Allow || v.Details[egress.DetailApprovalID] == first {
		t.Errorf("a change of the emergency document did not count: %+v", v)
	}
	if want := rules.Revision() + "+" + other.Revision(); v.Revision != want {
		t.Errorf("revision %q, want %q", v.Revision, want)
	}
}

func tunnelRule() policy.Rule {
	return allow("tunnel", `action == "network.connect"`, tlsMode(egress.TLSPassthrough))
}

func denyDelete() policy.Rule {
	return deny("nodelete", `action == "http.request" && request.method == "DELETE"`)
}

func defaultDeny(p policy.Policy) policy.Policy {
	p.Default = &policy.RuleResult{Effect: policy.EffectDeny}
	return p
}

func TestTunnelRefusedWhateverTheOrder(t *testing.T) {
	t.Parallel()
	a := defaultDeny(pol("a", tunnelRule()))
	onlyDefault := policy.Policy{ID: "c", Default: &policy.RuleResult{
		Effect: policy.EffectAllow, Obligations: []policy.Obligation{credentialUse("api/token")},
	}}
	for name, layers := range map[string][]policy.Layer{
		"a default deny first": {grant(a, pol("b", denyDelete()))},
		"a default deny last":  {grant(pol("b", denyDelete()), a)},
		"two grant layers":     {grant(a), {Name: "more", Mode: policy.Grant, Policies: []policy.Policy{pol("b", denyDelete())}}},
		"only a default":       {grant(a, onlyDefault)},
		"a guard behind it":    {grant(a), guard("g", pol("g", denyDelete()))},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d := decider(t, compile(t, layers...), egress.WithTLSMode(gateway.TLSSelective))
			if v := decide(t, d, connectOp(host), true); v.Allow || v.Code != egress.CodeTunnel {
				t.Errorf("%+v", v)
			}
		})
	}
}

// Shuffling policies and layers never turns a refusal into a tunnel: every
// order answers alike.
func TestOrderNeverMakesATunnel(t *testing.T) {
	t.Parallel()
	pool := []policy.Rule{
		tunnelRule(),
		allow("all", ""),
		denyDelete(),
		deny("other", `destination.host == "other.example.com"`),
		deny("here", `destination.host == "api.example.com" && action == "http.request"`),
		allow("cred", `action == "http.request"`, credentialUse("api/token")),
		allow("limit", `action == "http.request"`, obligation(egress.ObligationBodyLimit, map[string]any{"max": 1})),
		rule("ask", `action == "http.request"`, policy.EffectRequireApproval, approvers("maintainers")),
		allow("inspect", `destination.port == 8443`, tlsMode(egress.TLSInspect)),
	}
	r := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // repeatable cases, not secrets
	seen := map[bool]int{}
	for i := range 150 {
		var policies [2][]policy.Policy // of grants, of guards
		for j := range 2 + r.IntN(4) {
			p := pol("p"+strconv.Itoa(j), pool[r.IntN(len(pool))])
			if r.IntN(3) == 0 {
				p = defaultDeny(p)
			}
			mode := 0
			if j > 0 && r.IntN(4) == 0 {
				mode = 1
			}
			if j == 0 {
				p.Rules = []policy.Rule{tunnelRule()}
			}
			policies[mode] = append(policies[mode], p)
		}
		var answers []bool
		for range 6 {
			grants, guards := slices.Clone(policies[0]), slices.Clone(policies[1])
			r.Shuffle(len(grants), func(a, b int) { grants[a], grants[b] = grants[b], grants[a] })
			r.Shuffle(len(guards), func(a, b int) { guards[a], guards[b] = guards[b], guards[a] })
			cut := r.IntN(len(grants) + 1)
			layers := []policy.Layer{
				grant(grants[:cut]...),
				{Name: "more", Mode: policy.Grant, Policies: grants[cut:]},
				guard("g", guards...),
			}
			r.Shuffle(len(layers), func(a, b int) { layers[a], layers[b] = layers[b], layers[a] })
			d := decider(t, compile(t, layers...), egress.WithTLSMode(gateway.TLSSelective))
			v, err := d.Decide(t.Context(), connectOp(host), true)
			answers = append(answers, err == nil && v.Passthrough)
		}
		if slices.Contains(answers, !answers[0]) {
			t.Fatalf("case %d: the order decides: %v, %+v", i, answers, policies)
		}
		seen[answers[0]]++
	}
	if seen[true] == 0 || seen[false] == 0 {
		t.Fatalf("the cases are one-sided: %v", seen)
	}
}

// The emergency document is asked whether a tunnel would hide something.
func TestEmergencyNeedsTheRequest(t *testing.T) {
	t.Parallel()
	d, err := egress.New(serve(compile(t, grant(pol("a", tunnelRule())))), serve(emergency(t, pol("e", denyDelete()))),
		egress.WithTLSMode(gateway.TLSSelective))
	if err != nil {
		t.Fatal(err)
	}
	if v := decide(t, d, connectOp(host), true); v.Allow {
		t.Errorf("%+v", v)
	}
}

// What a rule asks of the connection itself a tunnel cannot carry out, and the
// rules compile with a warning.
func TestConnectOnlyObligations(t *testing.T) {
	t.Parallel()
	const conn = `action == "network.connect"`
	for name, r := range map[string]policy.Rule{
		"credential": allow("r", conn, credentialUse("x")),
		"approval":   allow("r", conn, approvers("a")),
		"body":       allow("r", conn, obligation(egress.ObligationBodyLimit, map[string]any{"max": 1})),
		"effect":     rule("r", `action in ["network.connect", "dns.resolve"]`, policy.EffectRequireApproval),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rules := compile(t, grant(pol("a", tunnelRule(), r)))
			if w := rules.Warnings(); len(w) != 1 || !strings.Contains(w[0], "inspected connection") {
				t.Errorf("warnings: %q", w)
			}
			d := decider(t, rules, egress.WithTLSMode(gateway.TLSSelective))
			if v := decide(t, d, connectOp(host), true); v.Allow {
				t.Errorf("tunneled: %+v", v)
			}
		})
	}
	quiet := compile(t, grant(pol("a", tunnelRule(),
		deny("stop", conn+` && destination.port == 1`),
		allow("log", conn, obligation(egress.ObligationAudit, nil)),
		allow("write", `action == "http.request" && action != "network.connect"`, credentialUse("x")))))
	if w := quiet.Warnings(); len(w) != 0 {
		t.Errorf("warnings: %q", w)
	}
}

func TestAuditedTunnel(t *testing.T) {
	t.Parallel()
	d := decider(t, compile(t, grant(pol("a", tunnelRule(),
		allow("log", `action == "network.connect"`, obligation(egress.ObligationAudit, nil))))), egress.WithTLSMode(gateway.TLSSelective))
	if v := decide(t, d, connectOp(host), true); !v.Passthrough || !v.AuditRequired {
		t.Errorf("%+v", v)
	}
}

func TestHostLiterals(t *testing.T) {
	t.Parallel()
	compiles := func(when string) error {
		_, err := egress.CompileEmergency(t.Context(), []policy.Policy{pol("e", deny("r", when))})
		return err
	}
	for _, when := range []string{
		`destination.host == "API.example.com"`,
		`destination.host == "api.example.com."`,
		`destination.host == "api.example.com:443"`,
		`"API.example.com" != destination.host`,
		`destination.host in ["a.example.com", "B.example.com"]`,
		`destination["host"] == "[2001:db8::1]"`,
		`destination.host == "2001:DB8::1"`,
		`hostMatches("api.example.com.", destination.host)`,
		`hostMatches("*example.com", destination.host)`,
		`hostMatches("*.Example.com", destination.host)`,
		`destination.host endsWith ".Example.com"`,
		`glob("*.Example.com", destination.host)`,
	} {
		if err := compiles(when); !errors.Is(err, egress.ErrInvalidRules) {
			t.Errorf("%s compiled: %v", when, err)
		}
	}
	for _, when := range []string{
		`destination.host == "api.example.com"`,
		`destination.host == "2001:db8::1" || destination.host == "192.0.2.1" || destination.host != ""`,
		`hostMatches("*.example.com", destination.host)`,
		`destination.host startsWith "api." && destination.host endsWith ".com" && glob("*.com", destination.host)`,
		`subject.id == "Admin"`,
	} {
		if err := compiles(when); err != nil {
			t.Errorf("%s: %v", when, err)
		}
	}
}

func TestObligationAsAdvice(t *testing.T) {
	t.Parallel()
	for _, o := range []policy.Obligation{
		approvers("x"), credentialUse("x"), tlsMode(egress.TLSInspect),
		obligation(egress.ObligationAudit, nil), obligation(egress.ObligationBodyLimit, map[string]any{"max": 1}),
	} {
		r := policy.Rule{ID: "r", Result: policy.RuleResult{Effect: policy.EffectAllow, Advice: []policy.Obligation{o}}}
		_, err := egress.Compile(t.Context(), policy.Set{Layers: []policy.Layer{grant(pol("p", r))}})
		if !errors.Is(err, egress.ErrInvalidRules) {
			t.Errorf("%s compiled as advice: %v", o.Type, err)
		}
	}
}

// An approval covers the scheme and the classifier's name, and the rule's own
// body limit.
func TestApprovedOperationParts(t *testing.T) {
	t.Parallel()
	m := manager(t)
	d := decider(t, writesNeedApproval(t), egress.WithApprovals(m))
	op := requestOp("POST", "/items")
	op.Name, op.Resource = "repo.write", map[string]string{"repo": "x"}
	id := pending(t, d, op)
	filed, err := m.Get(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	// An approver reads these.
	for _, part := range []string{"method", "scheme", "host", "port", "path", "query", "body_sha256", "name", "resource"} {
		if _, ok := filed.Operation.Parameters[part]; !ok {
			t.Errorf("the operation does not name its %s", part)
		}
	}
	approve(t, m, id, "maria")
	scheme, name := op, op
	scheme.Scheme = "http"
	name.Name = "repo.delete"
	for label, other := range map[string]gateway.Operation{"scheme": scheme, "name": name} {
		if v := decide(t, d, other, true); v.Allow {
			t.Errorf("another %s used the approval: %+v", label, v)
		}
	}
	limited := decider(t, compile(t, grant(pol("p", rule("r", "", policy.EffectRequireApproval, approvers("maintainers"),
		obligation(egress.ObligationBodyLimit, map[string]any{"max": 4}))))), egress.WithApprovals(m))
	if v := decide(t, limited, withBody(requestOp("POST", "/"), "five!"), true); v.Allow || v.Code != egress.CodeBodyTooLarge {
		t.Errorf("%+v", v)
	}
}

// An approval given for one credential does not start a request with another.
func TestApprovalIsForOneCredential(t *testing.T) {
	t.Parallel()
	m := manager(t)
	src := serve(writeRules(t, "api/limited"))
	d, err := egress.New(src, serve(emergency(t)), egress.WithApprovals(m))
	if err != nil {
		t.Fatal(err)
	}
	op := requestOp("POST", "/items")
	first := pending(t, d, op)
	approve(t, m, first, "maria")
	src.set(writeRules(t, "api/admin"), nil)
	if v := decide(t, d, op, true); v.Allow || v.Details[egress.DetailApprovalID] == first {
		t.Errorf("%+v", v)
	}
}

// A change of what the rules permit ends an approval that asks for it.
func TestPermissionIsPartOfTheApproval(t *testing.T) {
	t.Parallel()
	limit := func(n int) *egress.Rules {
		return compile(t, grant(pol("api", rule("w", "", policy.EffectRequireApproval,
			approvers("maintainers", "invalidation", string(approval.InvalidateOnMaterialChange)),
			obligation(egress.ObligationBodyLimit, map[string]any{"max": n})))))
	}
	m := manager(t)
	src := serve(limit(10))
	d, err := egress.New(src, serve(emergency(t)), egress.WithApprovals(m))
	if err != nil {
		t.Fatal(err)
	}
	op := requestOp("POST", "/items")
	approve(t, m, pending(t, d, op), "maria")
	src.set(limit(1000), nil)
	if v := decide(t, d, op, true); v.Allow {
		t.Errorf("%+v", v)
	}
}

func TestTwoCredentialsFromRulesAndEmergency(t *testing.T) {
	t.Parallel()
	d, err := egress.New(serve(compile(t, grant(pol("a", allow("r", "", credentialUse("a")))))),
		serve(emergency(t, pol("e", allow("r", "", credentialUse("b"))))))
	if err != nil {
		t.Fatal(err)
	}
	if v, err := d.Decide(t.Context(), requestOp("GET", "/"), true); !errors.Is(err, egress.ErrIndeterminate) {
		t.Errorf("%+v, %v", v, err)
	}
}

func TestInspectDemandInPassthroughMode(t *testing.T) {
	t.Parallel()
	d := decider(t, compile(t, grant(pol("a", allow("r", "", tlsMode(egress.TLSInspect))))), egress.WithTLSMode(gateway.TLSPassthrough))
	if v := decide(t, d, connectOp(host), true); v.Allow || v.Code != egress.CodeTLSMode {
		t.Errorf("%+v", v)
	}
}

func TestResolveNeedsAPlainAllow(t *testing.T) {
	t.Parallel()
	d := decider(t, compile(t, grant(pol("a", rule("r", "", policy.EffectRequireApproval)))))
	if got, err := d.Resolve(t.Context(), identity(), host); err != nil || got.Allow {
		t.Errorf("%+v, %v", got, err)
	}
}

// One tenant cannot take every place for approved flows.
func TestApprovedFlowsPerTenant(t *testing.T) {
	t.Parallel()
	m := manager(t)
	d := decider(t, writesNeedApproval(t), egress.WithApprovals(m), egress.WithMaxApprovedFlowsPerTenant(1))
	flow := func(tenant, id, path string) gateway.Operation {
		op := requestOp("POST", path)
		op.Identity.Tenant, op.FlowID = tenant, id
		return op
	}
	spend(t, d, m, flow("blue", "1", "/a"))
	second := flow("blue", "2", "/b")
	approve(t, m, pending(t, d, second), "maria")
	if v := decide(t, d, second, true); v.Allow || v.Code != egress.CodeApprovalUnavailable {
		t.Errorf("%+v", v)
	}
	spend(t, d, m, flow("green", "3", "/c"))
	if _, err := egress.New(serve(nil), serve(nil), egress.WithMaxApprovedFlowsPerTenant(0)); !errors.Is(err, egress.ErrInvalidOption) {
		t.Errorf("zero: %v", err)
	}
}
