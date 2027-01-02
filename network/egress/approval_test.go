package egress_test

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	approval "github.com/aurimasniekis/go-x/approval/core"
	"github.com/aurimasniekis/go-x/clock"
	gateway "github.com/aurimasniekis/go-x/gateway/core"
	"github.com/aurimasniekis/go-x/network/egress"
	policy "github.com/aurimasniekis/go-x/policy/core"
)

// counting counts what a Decider asks of the approvals.
type counting struct {
	*approval.Manager

	requests, consumes atomic.Int64
}

func (c *counting) Request(ctx context.Context, op approval.Operation, req approval.Requirement) (approval.Request, error) {
	c.requests.Add(1)
	return c.Manager.Request(ctx, op, req)
}

func (c *counting) Consume(ctx context.Context, id string, op approval.Operation, req approval.Requirement) (approval.Request, error) {
	c.consumes.Add(1)
	return c.Manager.Consume(ctx, id, op, req)
}

// pending asks for op and returns the ID of the request that waits.
func pending(t *testing.T, d *egress.Decider, op gateway.Operation) string {
	t.Helper()
	v := decide(t, d, op, true)
	if v.Allow || v.Code != egress.CodeApprovalRequired || v.Details[egress.DetailApprovalID] == "" {
		t.Fatalf("got %+v, want a pending approval", v)
	}
	return v.Details[egress.DetailApprovalID]
}

func TestApprovalIsSpentOnce(t *testing.T) {
	t.Parallel()
	m := &counting{Manager: manager(t)}
	d := decider(t, writesNeedApproval(t), egress.WithApprovals(m))
	op := withBody(requestOp("POST", "/items"), "one item")

	id := pending(t, d, op)
	if again := pending(t, d, op); again != id {
		t.Errorf("a retry filed %s besides %s", again, id)
	}
	approve(t, m.Manager, id, "maria")
	v := decide(t, d, op, true)
	if !v.Allow || !v.AuditRequired || v.Revalidate != time.Second {
		t.Fatalf("approved: %+v", v)
	}

	// Re-decisions consume and file nothing.
	requests, consumes := m.requests.Load(), m.consumes.Load()
	again := op
	again.BodyDigest = nil
	for range 3 {
		if !decide(t, d, again, false).Allow {
			t.Fatal("the flow that spent the approval is refused")
		}
	}
	other := again
	other.FlowID = "flw_other"
	if v := decide(t, d, other, false); v.Allow || v.Code != egress.CodeApprovalRequired {
		t.Errorf("another flow: %+v", v)
	}
	changed := again
	changed.Path = "/elsewhere"
	if v := decide(t, d, changed, false); v.Allow {
		t.Errorf("the same flow ID for another request: %+v", v)
	}
	if m.requests.Load() != requests || m.consumes.Load() != consumes {
		t.Error("a re-decision asked the approvals to file or spend")
	}

	retry := op
	retry.FlowID = "flw_2"
	if next := pending(t, d, retry); next == id {
		t.Error("the spent approval was offered again")
	}
}

// The body, and everything else that changes the effect, is what was approved.
func TestApprovalCoversTheRequest(t *testing.T) {
	t.Parallel()
	m := manager(t)
	d := decider(t, writesNeedApproval(t), egress.WithApprovals(m),
		egress.WithParties(func(gateway.Identity) egress.Parties {
			return egress.Parties{Executor: "runner", Originator: "maria", Owner: "marek"}
		}))
	base := func() gateway.Operation {
		op := withBody(requestOp("POST", "/items"), "one item")
		op.Name, op.Resource = "item.create", map[string]string{"list": "a"}
		return op
	}
	id := pending(t, d, base())
	approve(t, m, id, "maria") // a person may approve what their own agent asked for

	changes := map[string]func(*gateway.Operation){
		"body":     func(op *gateway.Operation) { *op = withBody(*op, "two items") },
		"method":   func(op *gateway.Operation) { op.Method = "PUT" },
		"path":     func(op *gateway.Operation) { op.Path = "/other" },
		"query":    func(op *gateway.Operation) { op.Query = "force=1" },
		"scheme":   func(op *gateway.Operation) { op.Scheme = "http" },
		"host":     func(op *gateway.Operation) { op.Host = "other.example.com" },
		"port":     func(op *gateway.Operation) { op.Port = 8443 },
		"resource": func(op *gateway.Operation) { op.Resource = map[string]string{"list": "b"} },
		"identity": func(op *gateway.Operation) { op.Identity.ID = "another" },
		"tenant":   func(op *gateway.Operation) { op.Identity.Tenant = "green" },
	}
	for name, change := range changes {
		op := base()
		change(&op)
		if got := pending(t, d, op); got == id {
			t.Errorf("a change of %s kept the approval", name)
		}
	}
	request, err := m.Get(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	o := request.Operation
	if o.Requester != "agent" || o.Executor != "runner" || o.Originator != "maria" || o.Owner != "marek" ||
		o.Resource != "https://api.example.com:443/items" || o.Parameters["body_sha256"] == nil {
		t.Errorf("operation: %+v", o)
	}
	if !decide(t, d, base(), true).Allow {
		t.Error("the approved request is refused")
	}
}

func TestSelfApproval(t *testing.T) {
	t.Parallel()
	m := manager(t)
	d := decider(t, writesNeedApproval(t), egress.WithApprovals(m))
	op := requestOp("POST", "/items")
	op.Identity.ID = "maria"
	id := pending(t, d, op)
	if _, err := m.Decide(t.Context(), id, approval.Vote{Actor: "maria", Approve: true}); err == nil {
		t.Error("the requester approved its own request")
	}
}

// An approval is checked against what the policy asks when it is used.
func TestApprovalIsEvaluatedAgain(t *testing.T) {
	t.Parallel()
	rules := func(count int, extra ...policy.Rule) *egress.Rules {
		return compile(t, grant(pol("api", append([]policy.Rule{
			rule("write", "", policy.EffectRequireApproval, approvers("maintainers", "count", count)),
		}, extra...)...)))
	}
	m := manager(t)
	src := serve(rules(1))
	d, err := egress.New(src, serve(emergency(t)), egress.WithApprovals(m))
	if err != nil {
		t.Fatal(err)
	}
	op := requestOp("POST", "/items")
	id := pending(t, d, op)
	approve(t, m, id, "maria")

	src.set(rules(2), nil)
	if got := pending(t, d, op); got != id {
		t.Errorf("filed %s, want the same request to collect another vote", got)
	}
	approve(t, m, id, "marek")

	// A denial wins over an approval that was given.
	src.set(rules(2, deny("stop", "")), nil)
	if v := decide(t, d, op, true); v.Allow || v.Code != egress.CodeDenied {
		t.Errorf("denied now: %+v", v)
	}
	src.set(rules(2), nil)
	if !decide(t, d, op, true).Allow {
		t.Fatal("two votes do not allow")
	}
	// And over the flow that spent it.
	src.set(rules(2, deny("stop", "")), nil)
	if v := decide(t, d, op, false); v.Allow {
		t.Errorf("re-decision under a denial: %+v", v)
	}
}

func TestRevokedApprovalEndsItsFlows(t *testing.T) {
	t.Parallel()
	m := manager(t)
	d := decider(t, compile(t, grant(pol("api",
		rule("write", "", policy.EffectRequireApproval, approvers("maintainers", "uses", 2))))), egress.WithApprovals(m))
	op := requestOp("POST", "/items")
	id := pending(t, d, op)
	approve(t, m, id, "maria")
	if !decide(t, d, op, true).Allow || !decide(t, d, op, false).Allow {
		t.Fatal("not allowed")
	}
	if _, err := m.Revoke(t.Context(), id, "maria"); err != nil {
		t.Fatal(err)
	}
	if v := decide(t, d, op, false); v.Allow || v.Code != egress.CodeApprovalRequired {
		t.Errorf("after revocation: %+v", v)
	}
}

// Of concurrent retries only as many run as the approval has uses.
func TestConcurrentRetries(t *testing.T) {
	t.Parallel()
	m := manager(t)
	d := decider(t, writesNeedApproval(t), egress.WithApprovals(m))
	op := requestOp("POST", "/items")
	approve(t, m, pending(t, d, op), "maria")

	var allowed atomic.Int64
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Go(func() {
			retry := op
			retry.FlowID = "flw_" + string(rune('a'+i))
			v, err := d.Decide(context.Background(), retry, true)
			if err != nil {
				t.Errorf("Decide: %v", err)
			}
			if v.Allow {
				allowed.Add(1)
			}
		})
	}
	wg.Wait()
	if n := allowed.Load(); n != 1 {
		t.Errorf("%d retries ran on one approval", n)
	}
}

func TestApprovedFlowsAreBounded(t *testing.T) {
	t.Parallel()
	m := manager(t)
	c := clock.NewFake(time.Now())
	d := decider(t, writesNeedApproval(t), egress.WithApprovals(m), egress.WithClock(c), egress.WithMaxApprovedFlows(1))
	flow := func(name string) gateway.Operation {
		op := requestOp("POST", "/"+name)
		op.FlowID = name
		return op
	}
	first, second := flow("first"), flow("second")
	approve(t, m, pending(t, d, first), "maria")
	if !decide(t, d, first, true).Allow {
		t.Fatal("not allowed")
	}
	id := pending(t, d, second)
	approve(t, m, id, "maria")
	if v := decide(t, d, second, true); v.Allow || v.Code != egress.CodeApprovalUnavailable {
		t.Fatalf("no room: %+v", v)
	}
	if r, err := m.Get(t.Context(), id); err != nil || r.State != approval.Approved {
		t.Fatalf("the approval was spent without room: %+v, %v", r.State, err)
	}
	// A flow that is asked about stays.
	for range 3 {
		c.Advance(4 * time.Minute)
		if !decide(t, d, first, false).Allow {
			t.Fatal("a live flow was forgotten")
		}
	}
	c.Advance(5 * time.Minute)
	if !decide(t, d, second, true).Allow {
		t.Fatal("no room although the first flow is gone")
	}
	if v := decide(t, d, first, false); v.Allow {
		t.Errorf("a forgotten flow goes on: %+v", v)
	}
	c.Advance(5 * time.Minute)
	if v := decide(t, d, second, false); v.Allow {
		t.Errorf("a forgotten flow goes on: %+v", v)
	}
}

func TestApprovalRefusals(t *testing.T) {
	t.Parallel()
	t.Run("no approvals configured", func(t *testing.T) {
		t.Parallel()
		v := decide(t, decider(t, writesNeedApproval(t)), requestOp("POST", "/"), true)
		if v.Allow || v.Code != egress.CodeApprovalUnavailable {
			t.Errorf("%+v", v)
		}
	})
	t.Run("nobody named to approve", func(t *testing.T) {
		t.Parallel()
		d := decider(t, compile(t, grant(pol("p", rule("r", "", policy.EffectRequireApproval)))), egress.WithApprovals(manager(t)))
		if v := decide(t, d, requestOp("POST", "/"), true); v.Allow || v.Code != egress.CodeDenied {
			t.Errorf("%+v", v)
		}
	})
	t.Run("a body too long to approve", func(t *testing.T) {
		t.Parallel()
		d := decider(t, writesNeedApproval(t), egress.WithApprovals(manager(t)), egress.WithMaxApprovedBody(4))
		if v := decide(t, d, withBody(requestOp("POST", "/"), "five!"), true); v.Allow || v.Code != egress.CodeBodyTooLarge {
			t.Errorf("%+v", v)
		}
	})
	t.Run("no body digest", func(t *testing.T) {
		t.Parallel()
		d := decider(t, writesNeedApproval(t), egress.WithApprovals(manager(t)))
		op := requestOp("POST", "/")
		op.BodyDigest = nil
		if v, err := d.Decide(t.Context(), op, true); err == nil || v.Allow {
			t.Errorf("%+v, %v", v, err)
		}
	})
	t.Run("too many pending", func(t *testing.T) {
		t.Parallel()
		m, err := approval.New(approval.NewMemoryStore(), members, approval.WithMaxPending(1))
		if err != nil {
			t.Fatal(err)
		}
		d := decider(t, writesNeedApproval(t), egress.WithApprovals(m))
		pending(t, d, requestOp("POST", "/a"))
		if v := decide(t, d, requestOp("POST", "/b"), true); v.Allow || v.Code != egress.CodeApprovalLimit {
			t.Errorf("%+v", v)
		}
	})
}

// Several obligations make one requirement, the stricter of each setting.
func TestApprovalRequirement(t *testing.T) {
	t.Parallel()
	m := manager(t)
	d := decider(t, compile(t,
		grant(pol("api", rule("write", "", policy.EffectRequireApproval,
			approvers("maintainers", "valid_for", "30m", "uses", 3, "allow_self_approval", true,
				"invalidation", "invalidate_on_change")))),
		guard("parent", pol("parent", allow("two", "",
			approvers("maintainers", "count", 2, "valid_for", "10m", "decide_in", "5m"),
			approvers("security", "exclude_originator", true, "exclude_owner", true, "distinct_approvers", true,
				"min_groups", 2, "invalidation", "invalidate_on_any_change")))),
	), egress.WithApprovals(m))
	r, err := m.Get(t.Context(), pending(t, d, requestOp("POST", "/items")))
	if err != nil {
		t.Fatal(err)
	}
	q := r.Requirement
	steps := map[string]int{}
	for _, s := range q.Steps {
		steps[s.Approvers] = s.Count
	}
	if len(steps) != 2 || steps["maintainers"] != 2 || steps["security"] != 1 {
		t.Errorf("steps: %+v", q.Steps)
	}
	if q.ValidFor != 10*time.Minute || q.DecideIn != 5*time.Minute || q.Uses != 1 || q.AllowSelfApproval ||
		!q.ExcludeOriginator || !q.ExcludeOwner || !q.DistinctApprovers || q.MinGroups != 2 {
		t.Errorf("requirement: %+v", q)
	}
	// The manager puts the strictest strategy first.
	if q.Invalidation != approval.InvalidateOnAnyChange || len(q.AlsoInvalidate) != 1 || q.Revision == "" || q.PolicyDigest == "" || q.Permission == "" {
		t.Errorf("invalidation: %+v", q)
	}
}
