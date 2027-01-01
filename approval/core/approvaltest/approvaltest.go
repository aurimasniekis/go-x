package approvaltest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/approval/core"
	"github.com/aurimasniekis/go-x/clock"
)

// start is the time the fake clock of every case begins at.
var errHook = errors.New("approvaltest: hook failed")

// Start returns the time the clock of every case begins at.
func start() time.Time { return time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC) }

type env struct {
	store approval.Store
	clock *clock.Fake
	m     *approval.Manager
}

// groups lists who may vote for an approver group.
func resolver(_ context.Context, actor, approvers string, _ approval.Operation) (bool, error) {
	groups := map[string][]string{
		"leads":  {"lena", "liam", "alice"},
		"owners": {"omar", "olga", "lena"},
	}
	return slices.Contains(groups[approvers], actor), nil
}

func newEnv(t *testing.T, newStore func(t *testing.T) approval.Store, opts ...approval.Option) env {
	t.Helper()
	e := env{store: newStore(t), clock: clock.NewFake(start())}
	m, err := approval.New(e.store, resolver, append([]approval.Option{approval.WithClock(e.clock)}, opts...)...)
	noErr(t, err)
	e.m = m
	return e
}

func noErr(tb testing.TB, err error) {
	tb.Helper()
	if err != nil {
		tb.Fatal(err)
	}
}

func wantErr(tb testing.TB, err, want error) {
	tb.Helper()
	if !errors.Is(err, want) {
		tb.Fatalf("error = %v, want %v", err, want)
	}
}

func equal[T comparable](tb testing.TB, what string, got, want T) {
	tb.Helper()
	if got != want {
		tb.Fatalf("%s = %v, want %v", what, got, want)
	}
}

func op() approval.Operation {
	return approval.Operation{
		Tenant: "acme", Requester: "alice", Action: "deploy", Resource: "service/api",
		Parameters: map[string]any{"version": "1.4.0", "replicas": 3, "zones": []any{"a", "b"}},
	}
}

func oneStep() approval.Requirement {
	return approval.Requirement{Steps: []approval.Step{{Approvers: "leads", Count: 1}}}
}

func twoSteps() approval.Requirement {
	return approval.Requirement{Steps: []approval.Step{{Approvers: "leads", Count: 2}, {Approvers: "owners", Count: 1}}}
}

func yes(actor string) approval.Vote { return approval.Vote{Actor: actor, Approve: true} }

func (e env) request(tb testing.TB, o approval.Operation, req approval.Requirement) approval.Request {
	tb.Helper()
	r, err := e.m.Request(tb.Context(), o, req)
	noErr(tb, err)
	return r
}

func (e env) approved(tb testing.TB, o approval.Operation, req approval.Requirement) approval.Request {
	tb.Helper()
	r := e.request(tb, o, req)
	r, err := e.m.Decide(tb.Context(), r.ID, yes("lena"))
	noErr(tb, err)
	equal(tb, "state", r.State, approval.Approved)
	return r
}

func (e env) state(tb testing.TB, id string) approval.State {
	tb.Helper()
	r, err := e.m.Get(tb.Context(), id)
	noErr(tb, err)
	return r.State
}

// Run runs the suite. newStore must return a new, empty store on every call.
func Run(t *testing.T, newStore func(t *testing.T) approval.Store) {
	t.Helper()
	for _, c := range []struct {
		name string
		run  func(*testing.T, func(t *testing.T) approval.Store)
	}{
		{"RequestAndJoin", requestAndJoin},
		{"Approve", approve},
		{"TwoSteps", twoStepVotes},
		{"DistinctApprovers", distinctApprovers},
		{"Exclusions", exclusions},
		{"CurrentRequirement", currentRequirement},
		{"Invalidation", invalidation},
		{"Reject", reject},
		{"VoterRejects", voterRejects},
		{"StaleVote", staleVote},
		{"Administrator", administrator},
		{"TakeoverCaps", takeoverCaps},
		{"TakeoverFields", takeoverFields},
		{"TakeoverValidity", takeoverValidity},
		{"Cancel", cancel},
		{"Revoke", revoke},
		{"Consume", consume},
		{"Binding", binding},
		{"Expiry", expiry},
		{"ParallelConsume", parallelConsume},
		{"ParallelVotes", parallelVotes},
		{"ParallelRequests", parallelRequests},
		{"PendingLimit", pendingLimit},
		{"List", list},
		{"StoreWrites", storeWrites},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			c.run(t, newStore)
		})
	}
}

func requestAndJoin(t *testing.T, newStore func(t *testing.T) approval.Store) {
	t.Helper()
	e := newEnv(t, newStore)
	ctx := t.Context()
	r := e.request(t, op(), oneStep())
	equal(t, "state", r.State, approval.Pending)
	equal(t, "step", r.Step, 1)
	equal(t, "uses", r.UsesLeft, 1)
	equal(t, "prefix", strings.HasPrefix(r.ID, "apr_"), true)
	equal(t, "deadline", r.ExpiresAt, start().Add(approval.DefaultDecideIn))
	digest, err := op().Digest()
	noErr(t, err)
	equal(t, "digest", r.Digest, digest)

	got, err := e.m.Get(ctx, r.ID)
	noErr(t, err)
	stored, err := got.Operation.Digest()
	noErr(t, err)
	equal(t, "stored operation digest", stored, digest)
	equal(t, "valid for", got.Requirement.ValidFor, approval.DefaultValidFor)
	equal(t, "created", got.CreatedAt, start())

	longer := oneStep()
	longer.DecideIn = 2 * time.Hour
	equal(t, "joined", e.request(t, op(), longer).ID, r.ID)

	scoped := oneStep()
	scoped.Scope = "s1"
	equal(t, "another scope joins", e.request(t, op(), scoped).ID == r.ID, false)
	other := op()
	other.Executor = "robot"
	equal(t, "another operation joins", e.request(t, other, oneStep()).ID == r.ID, false)

	_, err = e.m.Decide(ctx, r.ID, yes("lena"))
	noErr(t, err)
	again := e.request(t, op(), oneStep())
	equal(t, "approved and unused is joined", again.ID, r.ID)
	equal(t, "state", again.State, approval.Approved)
	_, err = e.m.Consume(ctx, r.ID, op(), r.Requirement)
	noErr(t, err)
	equal(t, "used is not joined", e.request(t, op(), oneStep()).ID == r.ID, false)

	_, err = e.m.Get(ctx, "apr_missing")
	wantErr(t, err, approval.ErrNotFound)
	_, err = e.m.Decide(ctx, "apr_missing", yes("lena"))
	wantErr(t, err, approval.ErrNotFound)
	_, err = e.m.Consume(ctx, "apr_missing", op(), oneStep())
	wantErr(t, err, approval.ErrNotFound)
}

func approve(t *testing.T, newStore func(t *testing.T) approval.Store) {
	t.Helper()
	e := newEnv(t, newStore)
	ctx := t.Context()
	r := e.request(t, op(), oneStep())
	_, err := e.m.Decide(ctx, r.ID, yes("alice"))
	wantErr(t, err, approval.ErrSelfApproval)
	_, err = e.m.Decide(ctx, r.ID, yes("mallory"))
	wantErr(t, err, approval.ErrNotApprover)
	_, err = e.m.Decide(ctx, r.ID, yes("omar"))
	wantErr(t, err, approval.ErrNotApprover)
	equal(t, "state after refusals", e.state(t, r.ID), approval.Pending)

	e.clock.Advance(time.Minute)
	done, err := e.m.Decide(ctx, r.ID, approval.Vote{Actor: "lena", Approve: true, Comment: "ok", Step: 1})
	noErr(t, err)
	equal(t, "state", done.State, approval.Approved)
	got, err := e.m.Get(ctx, r.ID)
	noErr(t, err)
	equal(t, "stored state", got.State, approval.Approved)
	equal(t, "approved at", got.ApprovedAt, start().Add(time.Minute))
	equal(t, "expires", got.ExpiresAt, start().Add(time.Minute+approval.DefaultValidFor))
	equal(t, "version", got.Version, done.Version)
	equal(t, "decisions", len(got.Decisions), 1)
	equal(t, "decision", got.Decisions[0], approval.Decision{
		Step: 1, Approvers: "leads", Actor: "lena", Approve: true, Comment: "ok", At: start().Add(time.Minute),
	})
	_, err = e.m.Decide(ctx, r.ID, yes("liam"))
	wantErr(t, err, approval.ErrNotPending)

	own := oneStep()
	own.AllowSelfApproval = true
	mine := op()
	mine.Resource = "service/own"
	r = e.request(t, mine, own)
	done, err = e.m.Decide(ctx, r.ID, yes("alice"))
	noErr(t, err)
	equal(t, "self-approval with the option", done.State, approval.Approved)
}

func twoStepVotes(t *testing.T, newStore func(t *testing.T) approval.Store) {
	t.Helper()
	e := newEnv(t, newStore)
	ctx := t.Context()
	r := e.request(t, op(), twoSteps())
	_, err := e.m.Decide(ctx, r.ID, yes("omar"))
	wantErr(t, err, approval.ErrNotApprover) // steps run in order
	_, err = e.m.Decide(ctx, r.ID, approval.Vote{Actor: "lena", Approve: true, Step: 2})
	wantErr(t, err, approval.ErrWrongStep)

	r, err = e.m.Decide(ctx, r.ID, yes("lena"))
	noErr(t, err)
	equal(t, "step after one of two", r.Step, 1)
	_, err = e.m.Decide(ctx, r.ID, yes("lena"))
	wantErr(t, err, approval.ErrDuplicateVote)
	r, err = e.m.Decide(ctx, r.ID, yes("liam"))
	noErr(t, err)
	equal(t, "step", r.Step, 2)
	equal(t, "state", r.State, approval.Pending)
	_, err = e.m.Consume(ctx, r.ID, op(), r.Requirement)
	wantErr(t, err, approval.ErrNotApproved)
	_, err = e.m.Decide(ctx, r.ID, approval.Vote{Actor: "liam", Approve: true, Step: 1})
	wantErr(t, err, approval.ErrWrongStep) // a repeated call

	// A member of both groups counts once in each step.
	r, err = e.m.Decide(ctx, r.ID, yes("lena"))
	noErr(t, err)
	equal(t, "state", r.State, approval.Approved)
	equal(t, "decisions", len(r.Decisions), 3)
}

func distinctApprovers(t *testing.T, newStore func(t *testing.T) approval.Store) {
	t.Helper()
	e := newEnv(t, newStore)
	ctx := t.Context()
	req := twoSteps()
	req.DistinctApprovers, req.MinGroups = true, 2
	r := e.request(t, op(), req)
	for _, actor := range []string{"lena", "liam"} {
		_, err := e.m.Decide(ctx, r.ID, yes(actor))
		noErr(t, err)
	}
	_, err := e.m.Decide(ctx, r.ID, yes("lena"))
	wantErr(t, err, approval.ErrDuplicateVote)
	done, err := e.m.Decide(ctx, r.ID, yes("omar"))
	noErr(t, err)
	equal(t, "state", done.State, approval.Approved)
}

func reject(t *testing.T, newStore func(t *testing.T) approval.Store) {
	t.Helper()
	e := newEnv(t, newStore)
	ctx := t.Context()
	r := e.request(t, op(), twoSteps())
	_, err := e.m.Decide(ctx, r.ID, approval.Vote{Actor: "mallory"})
	wantErr(t, err, approval.ErrNotApprover)
	_, err = e.m.Decide(ctx, r.ID, yes("lena"))
	noErr(t, err)
	done, err := e.m.Decide(ctx, r.ID, approval.Vote{Actor: "liam", Comment: "not today"})
	noErr(t, err)
	equal(t, "state", done.State, approval.Rejected)
	equal(t, "stored state", e.state(t, r.ID), approval.Rejected)
	_, err = e.m.Decide(ctx, r.ID, yes("liam"))
	wantErr(t, err, approval.ErrNotPending)
	_, err = e.m.Consume(ctx, r.ID, op(), r.Requirement)
	wantErr(t, err, approval.ErrNotApproved)
}

func cancel(t *testing.T, newStore func(t *testing.T) approval.Store) {
	t.Helper()
	e := newEnv(t, newStore)
	ctx := t.Context()
	r := e.request(t, op(), oneStep())
	_, err := e.m.Cancel(ctx, r.ID, "lena")
	wantErr(t, err, approval.ErrNotRequester)
	done, err := e.m.Cancel(ctx, r.ID, "alice")
	noErr(t, err)
	equal(t, "state", done.State, approval.Canceled)
	equal(t, "stored state", e.state(t, r.ID), approval.Canceled)
	_, err = e.m.Cancel(ctx, r.ID, "alice")
	wantErr(t, err, approval.ErrNotPending)
	_, err = e.m.Decide(ctx, r.ID, yes("lena"))
	wantErr(t, err, approval.ErrNotPending)

	r = e.approved(t, op(), oneStep())
	_, err = e.m.Cancel(ctx, r.ID, "alice")
	wantErr(t, err, approval.ErrNotPending)
}

func revoke(t *testing.T, newStore func(t *testing.T) approval.Store) {
	t.Helper()
	e := newEnv(t, newStore)
	ctx := t.Context()
	r := e.request(t, op(), oneStep())
	_, err := e.m.Revoke(ctx, r.ID, "lena")
	wantErr(t, err, approval.ErrNotApproved)
	_, err = e.m.Decide(ctx, r.ID, yes("lena"))
	noErr(t, err)
	_, err = e.m.Revoke(ctx, r.ID, "mallory")
	wantErr(t, err, approval.ErrNotApprover)
	done, err := e.m.Revoke(ctx, r.ID, "liam")
	noErr(t, err)
	equal(t, "state", done.State, approval.Revoked)
	equal(t, "stored state", e.state(t, r.ID), approval.Revoked)
	_, err = e.m.Consume(ctx, r.ID, op(), r.Requirement)
	wantErr(t, err, approval.ErrNotApproved)
	_, err = e.m.Revoke(ctx, r.ID, "liam")
	wantErr(t, err, approval.ErrNotApproved)

	// An approver of any step may revoke.
	req := twoSteps()
	req.Uses = 2
	r = e.request(t, op(), req)
	for _, actor := range []string{"lena", "liam", "omar"} {
		_, err = e.m.Decide(ctx, r.ID, yes(actor))
		noErr(t, err)
	}
	_, err = e.m.Consume(ctx, r.ID, op(), r.Requirement)
	noErr(t, err)
	done, err = e.m.Revoke(ctx, r.ID, "olga")
	noErr(t, err)
	equal(t, "state", done.State, approval.Revoked)
	equal(t, "uses left", done.UsesLeft, 1)
}

func consume(t *testing.T, newStore func(t *testing.T) approval.Store) {
	t.Helper()
	e := newEnv(t, newStore)
	ctx := t.Context()
	req := oneStep()
	req.Uses = 2
	r := e.request(t, op(), req)
	_, err := e.m.Consume(ctx, r.ID, op(), r.Requirement)
	wantErr(t, err, approval.ErrNotApproved)
	_, err = e.m.Decide(ctx, r.ID, yes("lena"))
	noErr(t, err)

	e.clock.Advance(time.Minute)
	used, err := e.m.Consume(ctx, r.ID, op(), r.Requirement)
	noErr(t, err)
	equal(t, "state", used.State, approval.Approved)
	equal(t, "uses left", used.UsesLeft, 1)
	used, err = e.m.Consume(ctx, r.ID, op(), r.Requirement)
	noErr(t, err)
	equal(t, "state", used.State, approval.Used)
	equal(t, "closed at", used.ClosedAt, start().Add(time.Minute))
	equal(t, "stored state", e.state(t, r.ID), approval.Used)
	_, err = e.m.Consume(ctx, r.ID, op(), r.Requirement)
	wantErr(t, err, approval.ErrUsed)
	_, err = e.m.Revoke(ctx, r.ID, "lena")
	wantErr(t, err, approval.ErrUsed)
}

func binding(t *testing.T, newStore func(t *testing.T) approval.Store) {
	t.Helper()
	e := newEnv(t, newStore)
	ctx := t.Context()
	req := oneStep()
	req.Scope = "session-1"
	r := e.approved(t, op(), req)
	for name, change := range map[string]func(*approval.Operation){
		"tenant":          func(o *approval.Operation) { o.Tenant = "other" },
		"executor":        func(o *approval.Operation) { o.Executor = "robot" },
		"originator":      func(o *approval.Operation) { o.Originator = "bob" },
		"owner":           func(o *approval.Operation) { o.Owner = "bob" },
		"no tenant":       func(o *approval.Operation) { o.Tenant = "" },
		"requester":       func(o *approval.Operation) { o.Requester = "bob" },
		"action":          func(o *approval.Operation) { o.Action = "delete" },
		"resource":        func(o *approval.Operation) { o.Resource = "service/db" },
		"parameter value": func(o *approval.Operation) { o.Parameters["replicas"] = 30 },
		"parameter type":  func(o *approval.Operation) { o.Parameters["replicas"] = "3" },
		"added parameter": func(o *approval.Operation) { o.Parameters["force"] = true },
		"removed":         func(o *approval.Operation) { delete(o.Parameters, "version") },
		"no parameters":   func(o *approval.Operation) { o.Parameters = nil },
		"list order":      func(o *approval.Operation) { o.Parameters["zones"] = []any{"b", "a"} },
	} {
		changed := op()
		change(&changed)
		_, err := e.m.Consume(ctx, r.ID, changed, req)
		if !errors.Is(err, approval.ErrMismatch) {
			t.Errorf("%s: error = %v, want ErrMismatch", name, err)
		}
	}
	for _, scope := range []string{"", "session-2"} {
		current := req
		current.Scope = scope
		_, err := e.m.Consume(ctx, r.ID, op(), current)
		wantErr(t, err, approval.ErrMismatch)
	}
	equal(t, "nothing was spent", e.state(t, r.ID), approval.Approved)

	// Changing what Get returned changes nothing stored.
	got, err := e.m.Get(ctx, r.ID)
	noErr(t, err)
	got.Operation.Parameters["replicas"] = 30
	got.Requirement.Steps[0].Approvers = "mallory"
	got.Decisions[0].Actor = "mallory"
	zones, ok := got.Operation.Parameters["zones"].([]any)
	equal(t, "zones are a list", ok, true)
	zones[0] = "z"
	again, err := e.m.Get(ctx, r.ID)
	noErr(t, err)
	digest, err := again.Operation.Digest()
	noErr(t, err)
	equal(t, "digest", digest, r.Digest)
	equal(t, "step", again.Requirement.Steps[0].Approvers, "leads")
	equal(t, "actor", again.Decisions[0].Actor, "lena")
	_, err = e.m.Consume(ctx, r.ID, again.Operation, req)
	noErr(t, err)
}

func expiry(t *testing.T, newStore func(t *testing.T) approval.Store) {
	t.Helper()
	e := newEnv(t, newStore)
	ctx := t.Context()
	req := oneStep()
	req.DecideIn, req.ValidFor = time.Minute, time.Second
	r := e.request(t, op(), req)

	e.clock.Advance(time.Minute - time.Millisecond)
	equal(t, "just before the deadline", e.state(t, r.ID), approval.Pending)
	e.clock.Advance(time.Millisecond)
	got, err := e.m.Get(ctx, r.ID)
	noErr(t, err)
	equal(t, "at the deadline", got.State, approval.Expired)
	equal(t, "closed at", got.ClosedAt, got.ExpiresAt)
	_, err = e.m.Decide(ctx, r.ID, yes("lena"))
	wantErr(t, err, approval.ErrExpired)
	_, err = e.m.Cancel(ctx, r.ID, "alice")
	wantErr(t, err, approval.ErrExpired)
	_, err = e.m.Revoke(ctx, r.ID, "lena")
	wantErr(t, err, approval.ErrExpired)
	_, err = e.m.Consume(ctx, r.ID, op(), r.Requirement)
	wantErr(t, err, approval.ErrExpired)

	next := e.approved(t, op(), req)
	equal(t, "an expired request is not joined", next.ID == r.ID, false)
	e.clock.Advance(time.Second)
	_, err = e.m.Consume(ctx, next.ID, op(), next.Requirement)
	wantErr(t, err, approval.ErrExpired)
	_, err = e.m.Revoke(ctx, next.ID, "lena")
	wantErr(t, err, approval.ErrExpired)
	equal(t, "state", e.state(t, next.ID), approval.Expired)

	last := e.approved(t, op(), req)
	e.clock.Advance(time.Second - time.Millisecond)
	_, err = e.m.Consume(ctx, last.ID, op(), last.Requirement)
	noErr(t, err)
}

func exclusions(t *testing.T, newStore func(t *testing.T) approval.Store) {
	t.Helper()
	e := newEnv(t, newStore)
	ctx := t.Context()
	o := op()
	o.Requester, o.Executor, o.Originator, o.Owner = "agent", "liam", "lena", "alice"

	// By default the requester and the executor are excluded, the others not.
	r := e.request(t, o, oneStep())
	_, err := e.m.Decide(ctx, r.ID, yes("liam"))
	wantErr(t, err, approval.ErrSelfApproval)
	done, err := e.m.Decide(ctx, r.ID, yes("lena"))
	noErr(t, err)
	equal(t, "the originator approves", done.State, approval.Approved)

	req := oneStep()
	req.ExcludeOriginator, req.ExcludeOwner, req.Scope = true, true, "strict"
	r = e.request(t, o, req)
	for _, actor := range []string{"lena", "alice"} {
		_, err = e.m.Decide(ctx, r.ID, yes(actor))
		wantErr(t, err, approval.ErrExcluded)
	}
	// Anyone in the group may still reject.
	done, err = e.m.Decide(ctx, r.ID, approval.Vote{Actor: "lena"})
	noErr(t, err)
	equal(t, "state", done.State, approval.Rejected)
}

func currentRequirement(t *testing.T, newStore func(t *testing.T) approval.Store) {
	t.Helper()
	e := newEnv(t, newStore)
	ctx := t.Context()
	one := oneStep()
	two := oneStep()
	two.Steps[0].Count = 2

	// Two approvers are needed now: nothing is spent, and the missing decision
	// can be collected.
	r := e.approved(t, op(), one)
	e.clock.Advance(time.Minute)
	got, err := e.m.Consume(ctx, r.ID, op(), two)
	wantErr(t, err, approval.ErrInsufficient)
	wantErr(t, err, approval.ErrNotApproved)
	equal(t, "state", got.State, approval.Pending)
	equal(t, "deadline", got.ExpiresAt, start().Add(time.Minute+approval.DefaultDecideIn))
	equal(t, "uses left", got.UsesLeft, 1)
	_, err = e.m.Decide(ctx, r.ID, yes("lena"))
	wantErr(t, err, approval.ErrDuplicateVote) // the first vote still counts
	got, err = e.m.Decide(ctx, r.ID, yes("liam"))
	noErr(t, err)
	equal(t, "state", got.State, approval.Approved)
	stored, err := e.m.Get(ctx, r.ID)
	noErr(t, err)
	equal(t, "stored count", stored.Requirement.Steps[0].Count, 2)
	// A weaker requirement takes an approval that meets a stronger one.
	_, err = e.m.Consume(ctx, r.ID, op(), one)
	noErr(t, err)

	// A repeated request takes a stronger requirement over, not a weaker one.
	r = e.approved(t, op(), one)
	again := e.request(t, op(), two)
	equal(t, "joined", again.ID, r.ID)
	equal(t, "state", again.State, approval.Pending)
	weaker := e.request(t, op(), one)
	equal(t, "state", weaker.State, approval.Pending)
	equal(t, "count", weaker.Requirement.Steps[0].Count, 2)
	_, err = e.m.Cancel(ctx, r.ID, "alice")
	noErr(t, err)

	// An exclusion added later discounts a vote already given.
	o := op()
	o.Originator, o.Resource = "lena", "service/excluded"
	r = e.approved(t, o, one)
	strict := one
	strict.ExcludeOriginator = true
	got, err = e.m.Consume(ctx, r.ID, o, strict)
	wantErr(t, err, approval.ErrInsufficient)
	equal(t, "state", got.State, approval.Pending)

	// Another group is needed in front of the one that voted.
	o.Resource, o.Originator = "service/groups", ""
	r = e.approved(t, o, one)
	owners := approval.Requirement{Steps: []approval.Step{{Approvers: "owners", Count: 1}, {Approvers: "leads", Count: 1}}}
	got, err = e.m.Consume(ctx, r.ID, o, owners)
	wantErr(t, err, approval.ErrInsufficient)
	equal(t, "open step", got.Step, 1)
	got, err = e.m.Decide(ctx, r.ID, yes("omar"))
	noErr(t, err)
	equal(t, "the lead vote still counts", got.State, approval.Approved)

	// One vote does not meet two steps of one group.
	o.Resource = "service/twice"
	twoLeads := approval.Requirement{Steps: []approval.Step{{Approvers: "leads", Count: 1}, {Approvers: "leads", Count: 1}}}
	r = e.request(t, o, twoLeads)
	got, err = e.m.Decide(ctx, r.ID, yes("lena"))
	noErr(t, err)
	equal(t, "state", got.State, approval.Pending)
	equal(t, "step", got.Step, 2)

	// Distinct approvers asked for later discount a second vote of one person.
	o.Resource = "service/distinct"
	both := approval.Requirement{Steps: []approval.Step{{Approvers: "leads", Count: 1}, {Approvers: "owners", Count: 1}}}
	r = e.request(t, o, both)
	for range 2 {
		_, err = e.m.Decide(ctx, r.ID, yes("lena"))
		noErr(t, err)
	}
	apart := both
	apart.DistinctApprovers = true
	got, err = e.m.Consume(ctx, r.ID, o, apart)
	wantErr(t, err, approval.ErrInsufficient)
	equal(t, "open step", got.Step, 2)

	// Taking a requirement over does not extend a pending deadline.
	o.Resource = "service/deadline"
	r = e.request(t, o, one)
	e.clock.Advance(time.Minute)
	later := two
	later.DecideIn = 2 * time.Hour
	got = e.request(t, o, later)
	equal(t, "count", got.Requirement.Steps[0].Count, 2)
	equal(t, "deadline", got.ExpiresAt, r.ExpiresAt)

	// Shorter validity and fewer uses apply at once.
	o.Resource = "service/limits"
	many := one
	many.Uses = 3
	r = e.approved(t, o, many)
	_, err = e.m.Consume(ctx, r.ID, o, many)
	noErr(t, err)
	_, err = e.m.Consume(ctx, r.ID, o, one)
	wantErr(t, err, approval.ErrUsed)
	short := many
	short.ValidFor = time.Minute
	e.clock.Advance(time.Minute)
	_, err = e.m.Consume(ctx, r.ID, o, short)
	wantErr(t, err, approval.ErrExpired)
	// A repeated request for one use finds nothing left and files anew.
	next := e.request(t, o, one)
	equal(t, "joined", next.ID == r.ID, false)
	equal(t, "old state", e.state(t, r.ID), approval.Used)
	// A shorter validity also shortens the stored approval.
	o.Resource = "service/shorter"
	r = e.approved(t, o, one)
	briefly := one
	briefly.ValidFor = time.Minute
	got = e.request(t, o, briefly)
	equal(t, "expires", got.ExpiresAt, got.ApprovedAt.Add(time.Minute))

	// An approval older than the current validity is not joined.
	o.Resource = "service/stale"
	r = e.approved(t, o, one)
	e.clock.Advance(time.Minute)
	next = e.request(t, o, briefly)
	equal(t, "joined", next.ID == r.ID, false)
	equal(t, "old state", e.state(t, r.ID), approval.Expired)

	// A current requirement that is not covered replaces the stored one as a
	// whole, so pending votes may now be enough.
	o.Resource = "service/relaxed"
	twice := two
	twice.Uses = 2
	r = e.request(t, o, twice)
	_, err = e.m.Decide(ctx, r.ID, yes("lena"))
	noErr(t, err)
	got = e.request(t, o, one)
	equal(t, "joined", got.ID, r.ID)
	equal(t, "state", got.State, approval.Approved)
	equal(t, "uses left", got.UsesLeft, 1)
}

func invalidation(t *testing.T, newStore func(t *testing.T) approval.Store) {
	t.Helper()
	e := newEnv(t, newStore)
	ctx := t.Context()
	base := oneStep()
	base.Revision, base.PolicyDigest, base.Permission = "r1", "p1", "x1"
	for i, tc := range []struct {
		strategy approval.Invalidation
		name     string
		change   func(*approval.Requirement)
		ends     bool
	}{
		{"", "anything", func(q *approval.Requirement) { q.Revision, q.PolicyDigest, q.Permission = "r2", "p2", "x2" }, false},
		{approval.InvalidateOnChange, "revision", func(q *approval.Requirement) { q.Revision = "r2" }, false},
		{approval.InvalidateOnChange, "policies", func(q *approval.Requirement) { q.PolicyDigest = "p2" }, true},
		{approval.InvalidateOnAnyChange, "policies", func(q *approval.Requirement) { q.PolicyDigest = "p2" }, false},
		{approval.InvalidateOnAnyChange, "revision", func(q *approval.Requirement) { q.Revision = "r2" }, true},
		{approval.InvalidateOnMaterialChange, "revision", func(q *approval.Requirement) { q.Revision = "r2" }, false},
		{approval.InvalidateOnMaterialChange, "permission", func(q *approval.Requirement) { q.Permission = "x2" }, true},
		{approval.InvalidateOnMaterialChange, "valid for", func(q *approval.Requirement) { q.ValidFor = time.Hour }, true},
		{approval.InvalidateOnMaterialChange, "uses", func(q *approval.Requirement) { q.Uses = 2 }, true},
		{approval.InvalidateOnMaterialChange, "steps", func(q *approval.Requirement) {
			q.Steps = []approval.Step{{Approvers: "owners", Count: 1}}
		}, true},
		{approval.InvalidateOnMaterialChange, "self approval", func(q *approval.Requirement) { q.AllowSelfApproval = true }, true},
		{approval.InvalidateOnMaterialChange, "originator", func(q *approval.Requirement) { q.ExcludeOriginator = true }, true},
		{approval.InvalidateOnMaterialChange, "owner", func(q *approval.Requirement) { q.ExcludeOwner = true }, true},
		{approval.InvalidateOnMaterialChange, "distinct", func(q *approval.Requirement) { q.DistinctApprovers = true }, true},
		{approval.InvalidateOnMaterialChange, "min groups", func(q *approval.Requirement) { q.MinGroups = 1 }, true},
		// The stored strategy applies when the current one is the default.
		{approval.InvalidateOnChange, "then revalidate", func(q *approval.Requirement) {
			q.Invalidation, q.PolicyDigest = approval.Revalidate, "p2"
		}, true},
	} {
		name := fmt.Sprint(tc.strategy, " ", tc.name)
		o := op()
		o.Resource = fmt.Sprint("service/", i)
		req := base
		req.Invalidation = tc.strategy
		current := req
		tc.change(&current)

		r := e.approved(t, o, req)
		_, err := e.m.Consume(ctx, r.ID, o, current)
		if !tc.ends {
			noErr(t, err)
			continue
		}
		wantErr(t, err, approval.ErrInvalidated)
		equal(t, name, e.state(t, r.ID), approval.Invalidated)
		// Going back does not revive it.
		_, err = e.m.Consume(ctx, r.ID, o, req)
		wantErr(t, err, approval.ErrInvalidated)
		_, err = e.m.Revoke(ctx, r.ID, "lena")
		wantErr(t, err, approval.ErrInvalidated)
		_, err = e.m.Decide(ctx, r.ID, yes("lena"))
		wantErr(t, err, approval.ErrInvalidated)

		// A repeated request ends the old one the same way and files anew.
		o.Resource += "/again"
		r = e.request(t, o, req)
		next := e.request(t, o, current)
		equal(t, name+" joined", next.ID == r.ID, false)
		equal(t, name, e.state(t, r.ID), approval.Invalidated)
	}

	// The strategy of the current requirement applies too, and a current
	// requirement that lacks what the stored one compares changes nothing.
	o := op()
	o.Resource = "service/current"
	r := e.approved(t, o, base)
	current := base
	current.Invalidation, current.Revision = approval.InvalidateOnAnyChange, "r2"
	_, err := e.m.Consume(ctx, r.ID, o, current)
	wantErr(t, err, approval.ErrInvalidated)

	for _, strategy := range []approval.Invalidation{approval.InvalidateOnChange, approval.InvalidateOnAnyChange} {
		o.Resource = "service/missing/" + string(strategy)
		req := base
		req.Invalidation = strategy
		r = e.approved(t, o, req)
		_, err = e.m.Consume(ctx, r.ID, o, oneStep())
		wantErr(t, err, approval.ErrInvalidRequirement)
		_, err = e.m.Request(ctx, o, oneStep())
		wantErr(t, err, approval.ErrInvalidRequirement)
		equal(t, "state", e.state(t, r.ID), approval.Approved)
	}
}

func voterRejects(t *testing.T, newStore func(t *testing.T) approval.Store) {
	t.Helper()
	e := newEnv(t, newStore)
	ctx := t.Context()
	for name, tc := range map[string]struct {
		approvals []string
		rejecter  string
	}{
		"in the open step":   {[]string{"lena"}, "lena"},
		"after their step":   {[]string{"lena", "liam"}, "liam"},
		"also in the next":   {[]string{"liam", "lena"}, "lena"},
		"after another step": {[]string{"lena", "liam", "omar"}, "liam"},
	} {
		o := op()
		o.Resource = name
		req := twoSteps()
		req.Steps[1].Count = 2
		r := e.request(t, o, req)
		for _, actor := range tc.approvals {
			_, err := e.m.Decide(ctx, r.ID, yes(actor))
			noErr(t, err)
		}
		got, err := e.m.Decide(ctx, r.ID, approval.Vote{Actor: tc.rejecter})
		noErr(t, err)
		equal(t, name, got.State, approval.Rejected)
		stored, err := e.m.Get(ctx, r.ID)
		noErr(t, err)
		equal(t, name+" votes", len(stored.Decisions), len(tc.approvals)+1)
	}
}

func staleVote(t *testing.T, newStore func(t *testing.T) approval.Store) {
	t.Helper()
	e := newEnv(t, newStore)
	ctx := t.Context()
	r := e.request(t, op(), twoSteps())
	seen := r.Version
	_, err := e.m.Decide(ctx, r.ID, approval.Vote{Actor: "lena", Approve: true, Version: seen})
	noErr(t, err)
	_, err = e.m.Decide(ctx, r.ID, approval.Vote{Actor: "liam", Approve: true, Version: seen})
	wantErr(t, err, approval.ErrStaleVote)
	more := twoSteps()
	more.Steps[0].Count = 3
	now := e.request(t, op(), more)
	_, err = e.m.Decide(ctx, r.ID, approval.Vote{Actor: "liam", Version: now.Version - 1})
	wantErr(t, err, approval.ErrStaleVote)
	_, err = e.m.Decide(ctx, r.ID, approval.Vote{Actor: "liam", Approve: true, Version: now.Version})
	noErr(t, err)
}

func administrator(t *testing.T, newStore func(t *testing.T) approval.Store) {
	t.Helper()
	isAdmin := func(_ context.Context, actor string, _ approval.Operation) (bool, error) {
		if actor == "broken" {
			return true, errHook
		}
		return actor == "root", nil
	}
	e := newEnv(t, newStore, approval.WithAdministrator(isAdmin))
	ctx := t.Context()

	pending := e.request(t, op(), oneStep())
	_, err := e.m.Revoke(ctx, pending.ID, "lena")
	wantErr(t, err, approval.ErrNotApproved)
	_, err = e.m.Revoke(ctx, pending.ID, "broken")
	wantErr(t, err, errHook)
	equal(t, "state", e.state(t, pending.ID), approval.Pending)
	got, err := e.m.Revoke(ctx, pending.ID, "root")
	noErr(t, err)
	equal(t, "state", got.State, approval.Revoked)
	equal(t, "stored state", e.state(t, pending.ID), approval.Revoked)
	_, err = e.m.Decide(ctx, pending.ID, yes("lena"))
	wantErr(t, err, approval.ErrNotPending)
	_, err = e.m.Revoke(ctx, pending.ID, "root")
	wantErr(t, err, approval.ErrNotApproved)

	done := e.approved(t, op(), oneStep())
	_, err = e.m.Revoke(ctx, done.ID, "mallory")
	wantErr(t, err, approval.ErrNotApprover)
	_, err = e.m.Revoke(ctx, done.ID, "broken")
	wantErr(t, err, errHook)
	equal(t, "state", e.state(t, done.ID), approval.Approved)
	_, err = e.m.Revoke(ctx, done.ID, "root")
	noErr(t, err)
	_, err = e.m.Consume(ctx, done.ID, op(), oneStep())
	wantErr(t, err, approval.ErrNotApproved)

	// Without the option nobody is an administrator.
	plain := newEnv(t, newStore)
	r := plain.request(t, op(), oneStep())
	_, err = plain.m.Revoke(ctx, r.ID, "root")
	wantErr(t, err, approval.ErrNotApproved)
	r = plain.approved(t, op(), oneStep())
	_, err = plain.m.Revoke(ctx, r.ID, "root")
	wantErr(t, err, approval.ErrNotApprover)
}

// takeoverCaps checks that no replacement requirement gives votes already cast
// more uses or a longer validity.
func takeoverCaps(t *testing.T, newStore func(t *testing.T) approval.Store) {
	t.Helper()
	e := newEnv(t, newStore)
	ctx := t.Context()
	more := func(req approval.Requirement) approval.Requirement {
		req.Uses, req.ValidFor, req.ExcludeOwner = approval.MaxUses, time.Hour, true
		return req
	}
	capped := func(name string, r approval.Request) {
		t.Helper()
		equal(t, name+" uses", r.Requirement.Uses, 1)
		equal(t, name+" uses left", r.UsesLeft, 1)
		equal(t, name+" validity", r.Requirement.ValidFor, approval.DefaultValidFor)
	}
	two := oneStep()
	two.Steps[0].Count = 2

	o := op()
	o.Resource = "approved"
	r := e.approved(t, o, oneStep())
	got := e.request(t, o, more(oneStep()))
	equal(t, "joined", got.ID, r.ID)
	equal(t, "state", got.State, approval.Approved)
	capped("approved", got)
	equal(t, "expires", got.ExpiresAt, r.ExpiresAt)
	_, err := e.m.Consume(ctx, r.ID, o, more(oneStep()))
	noErr(t, err)
	_, err = e.m.Consume(ctx, r.ID, o, more(oneStep()))
	wantErr(t, err, approval.ErrUsed)

	o.Resource = "reopened"
	r = e.approved(t, o, oneStep())
	got, err = e.m.Consume(ctx, r.ID, o, more(two))
	wantErr(t, err, approval.ErrInsufficient)
	capped("reopened", got)
	got, err = e.m.Decide(ctx, r.ID, yes("liam"))
	noErr(t, err)
	capped("approved again", got)
	equal(t, "expires", got.ExpiresAt, got.ApprovedAt.Add(approval.DefaultValidFor))

	o.Resource = "pending"
	r = e.request(t, o, two)
	_, err = e.m.Decide(ctx, r.ID, yes("lena"))
	noErr(t, err)
	got = e.request(t, o, more(oneStep()))
	equal(t, "state", got.State, approval.Approved)
	capped("pending", got)
	equal(t, "expires", got.ExpiresAt, got.ApprovedAt.Add(approval.DefaultValidFor))

	// Before anybody approved there is nothing to protect.
	o.Resource = "unvoted"
	e.request(t, o, oneStep())
	got = e.request(t, o, more(oneStep()))
	equal(t, "uses left", got.UsesLeft, approval.MaxUses)
	equal(t, "validity", got.Requirement.ValidFor, time.Hour)
}

// takeoverFields checks that a repeated request takes over every rule the
// stored requirement lacks.
func takeoverFields(t *testing.T, newStore func(t *testing.T) approval.Store) {
	t.Helper()
	e := newEnv(t, newStore)
	lax := oneStep()
	lax.AllowSelfApproval = true
	type field struct {
		stored approval.Requirement
		change func(*approval.Requirement)
		has    func(approval.Requirement) bool
	}
	fields := map[string]field{
		"self approval": {
			lax,
			func(q *approval.Requirement) { q.AllowSelfApproval = false },
			func(q approval.Requirement) bool { return !q.AllowSelfApproval },
		},
		"originator": {
			oneStep(),
			func(q *approval.Requirement) { q.ExcludeOriginator = true },
			func(q approval.Requirement) bool { return q.ExcludeOriginator },
		},
		"owner": {
			oneStep(),
			func(q *approval.Requirement) { q.ExcludeOwner = true },
			func(q approval.Requirement) bool { return q.ExcludeOwner },
		},
		"distinct": {
			oneStep(),
			func(q *approval.Requirement) { q.DistinctApprovers = true },
			func(q approval.Requirement) bool { return q.DistinctApprovers },
		},
		"min groups": {
			oneStep(),
			func(q *approval.Requirement) { q.MinGroups = 1 },
			func(q approval.Requirement) bool { return q.MinGroups == 1 },
		},
	}
	for name := range fields {
		tc := fields[name]
		o := op()
		o.Resource = name
		r := e.request(t, o, tc.stored)
		current := tc.stored
		tc.change(&current)
		got := e.request(t, o, current)
		equal(t, name+" joined", got.ID, r.ID)
		stored, err := e.m.Get(t.Context(), r.ID)
		noErr(t, err)
		equal(t, name, tc.has(stored.Requirement), true)
	}
	takeoverStrategies(t, e)
}

// takeoverStrategies checks that votes given under an invalidation strategy
// keep it through a takeover, and that a request nobody approved does not.
func takeoverStrategies(t *testing.T, e env) {
	t.Helper()
	ctx := t.Context()
	takeoverKeeps(t, e)
	const (
		keep     = approval.Revalidate
		onChange = approval.InvalidateOnChange
		onAny    = approval.InvalidateOnAnyChange
	)
	type strategies struct {
		stored, current, first approval.Invalidation
		also                   []approval.Invalidation
		voted                  bool
	}
	for name, tc := range map[string]strategies{
		"change kept":      {stored: onChange, current: keep, first: onChange, voted: true},
		"any change kept":  {stored: onAny, current: keep, first: onAny, voted: true},
		"stricter arrives": {stored: onChange, current: onAny, first: onAny, also: []approval.Invalidation{onChange}, voted: true},
		"weaker arrives":   {stored: onAny, current: onChange, first: onAny, also: []approval.Invalidation{onChange}, voted: true},
		"without votes":    {stored: onChange, current: keep, first: keep},
	} {
		o := op()
		o.Resource = "strategy/" + name
		req := oneStep()
		req.Steps[0].Count = 2
		req.Invalidation, req.Revision, req.PolicyDigest = tc.stored, "r1", "p1"
		r := e.request(t, o, req)
		if tc.voted {
			_, err := e.m.Decide(ctx, r.ID, yes("lena"))
			noErr(t, err)
		}
		// One more approver is needed, which takes the requirement over.
		current := req
		current.Steps = []approval.Step{{Approvers: "leads", Count: 3}}
		current.Invalidation = tc.current
		got := e.request(t, o, current)
		equal(t, name+" joined", got.ID, r.ID)
		stored, err := e.m.Get(ctx, r.ID)
		noErr(t, err)
		equal(t, name+" count", stored.Requirement.Steps[0].Count, 3)
		equal(t, name+" strategy", stored.Requirement.Invalidation, tc.first)
		equal(t, name+" also", fmt.Sprint(stored.Requirement.AlsoInvalidate), fmt.Sprint(tc.also))
	}

	// Material change ranks below change.
	ranked := oneStep()
	ranked.PolicyDigest = "p1"
	ranked.Invalidation, ranked.AlsoInvalidate = approval.InvalidateOnMaterialChange, []approval.Invalidation{onChange}
	o := op()
	o.Resource = "ranked"
	r := e.request(t, o, ranked)
	equal(t, "first", r.Requirement.Invalidation, onChange)
	equal(t, "then", fmt.Sprint(r.Requirement.AlsoInvalidate), fmt.Sprint([]approval.Invalidation{approval.InvalidateOnMaterialChange}))

	// A kept strategy still ends the request and still needs its field.
	for name, tc := range map[string]struct {
		change func(*approval.Requirement)
		want   error
	}{
		"policies changed":  {func(q *approval.Requirement) { q.PolicyDigest = "p2" }, approval.ErrInvalidated},
		"revision changed":  {func(q *approval.Requirement) { q.Revision = "r2" }, approval.ErrInvalidated},
		"digest forgotten":  {func(q *approval.Requirement) { q.PolicyDigest = "" }, approval.ErrInvalidRequirement},
		"revision unstated": {func(q *approval.Requirement) { q.Revision = "" }, approval.ErrInvalidRequirement},
	} {
		o := op()
		o.Resource = "kept/" + name
		req := oneStep()
		req.Revision, req.PolicyDigest = "r1", "p1"
		req.Invalidation, req.AlsoInvalidate = onChange, []approval.Invalidation{onAny, keep, onChange}
		r := e.approved(t, o, req)
		equal(t, name+" strategy", r.Requirement.Invalidation, onAny)
		equal(t, name+" also", fmt.Sprint(r.Requirement.AlsoInvalidate), fmt.Sprint([]approval.Invalidation{onChange}))
		current := oneStep()
		current.Revision, current.PolicyDigest = "r1", "p1"
		tc.change(&current)
		_, err := e.m.Consume(ctx, r.ID, o, current)
		wantErr(t, err, tc.want)
	}
}

// takeoverValidity checks that no change of requirement restarts the validity
// of votes already cast.
func takeoverValidity(t *testing.T, newStore func(t *testing.T) approval.Store) {
	t.Helper()
	e := newEnv(t, newStore)
	ctx := t.Context()
	a := oneStep()
	b := oneStep()
	b.Steps = []approval.Step{{Approvers: "owners", Count: 1}}
	// moved approves with lena under a, is moved to b after 14 minutes, through
	// Request or Consume, and then waits.
	moved := func(name string, byUse bool, wait time.Duration) (approval.Operation, approval.Request) {
		t.Helper()
		o := op()
		o.Resource = name
		r := e.approved(t, o, a)
		e.clock.Advance(14 * time.Minute)
		if byUse {
			_, err := e.m.Consume(t.Context(), r.ID, o, b)
			wantErr(t, err, approval.ErrInsufficient)
		} else {
			equal(t, name+" moved", e.request(t, o, b).ID, r.ID)
		}
		equal(t, name+" state", e.state(t, r.ID), approval.Pending)
		e.clock.Advance(wait)
		return o, r
	}
	for _, byUse := range []bool{false, true} {
		name := fmt.Sprintf("by use %t", byUse)

		// Back in time: the validity runs from the vote.
		o, r := moved(name+" in time", byUse, time.Second)
		got := e.request(t, o, a)
		equal(t, name+" joined", got.ID, r.ID)
		equal(t, name+" state", got.State, approval.Approved)
		equal(t, name+" approved at", got.ApprovedAt, r.ApprovedAt)
		equal(t, name+" expires", got.ExpiresAt, r.ExpiresAt)
		_, err := e.m.Consume(ctx, r.ID, o, a)
		noErr(t, err)

		// Back after the validity: neither a use nor a request revives it.
		o, r = moved(name+" late", byUse, 59*time.Minute)
		_, err = e.m.Consume(ctx, r.ID, o, a)
		wantErr(t, err, approval.ErrExpired)
		got = e.request(t, o, a)
		equal(t, name+" new request", got.ID != r.ID, true)
		equal(t, name+" new state", got.State, approval.Pending)
		equal(t, name+" new votes", len(got.Decisions), 0)
		equal(t, name+" old state", e.state(t, r.ID), approval.Expired)
		_, err = e.m.Consume(ctx, r.ID, o, a)
		wantErr(t, err, approval.ErrExpired)
	}

	// It runs from the latest vote that counts, not the first.
	pair := oneStep()
	pair.Steps[0].Count = 2
	o := op()
	o.Resource = "latest"
	r := e.request(t, o, pair)
	_, err := e.m.Decide(ctx, r.ID, yes("lena"))
	noErr(t, err)
	e.clock.Advance(5 * time.Minute)
	r, err = e.m.Decide(ctx, r.ID, yes("liam"))
	noErr(t, err)
	e.request(t, o, b)
	e.clock.Advance(time.Minute)
	equal(t, "latest vote", e.request(t, o, pair).ApprovedAt, r.ApprovedAt)

	// A request that has ended says so, however old its votes are.
	o.Resource = "revoked"
	r = e.approved(t, o, a)
	_, err = e.m.Revoke(ctx, r.ID, "lena")
	noErr(t, err)
	e.clock.Advance(time.Hour)
	_, err = e.m.Consume(ctx, r.ID, o, a)
	wantErr(t, err, approval.ErrNotApproved)

	// The first takeover of a pending request is no different.
	two := oneStep()
	two.Steps[0].Count = 2
	looser := oneStep()
	looser.ExcludeOwner = true
	for _, wait := range []time.Duration{14 * time.Minute, approval.DefaultValidFor} {
		o := op()
		o.Resource = "loosened " + wait.String()
		r := e.request(t, o, two)
		voted := e.clock.Now()
		_, err := e.m.Decide(ctx, r.ID, yes("lena"))
		noErr(t, err)
		e.clock.Advance(wait)
		_, err = e.m.Consume(ctx, r.ID, o, looser)
		if wait < approval.DefaultValidFor {
			wantErr(t, err, approval.ErrNotApproved)
			got := e.request(t, o, looser)
			equal(t, "joined", got.ID, r.ID)
			equal(t, "state", got.State, approval.Approved)
			equal(t, "expires", got.ExpiresAt, voted.Add(approval.DefaultValidFor))
			continue
		}
		wantErr(t, err, approval.ErrExpired)
		got := e.request(t, o, looser)
		equal(t, "new request", got.ID != r.ID, true)
		equal(t, "new state", got.State, approval.Pending)
	}
}

// takeoverKeeps checks that a stricter strategy arriving alone is taken over,
// and that votes keep the policy values they were given under.
func takeoverKeeps(t *testing.T, e env) {
	t.Helper()
	ctx := t.Context()
	for _, voted := range []bool{true, false} {
		o := op()
		o.Resource = fmt.Sprintf("keeps %t", voted)
		req := oneStep()
		req.Steps[0].Count = 2
		req.PolicyDigest, req.Revision, req.Permission = "p1", "r1", "read"
		vote := func(id string) {
			t.Helper()
			if voted {
				_, err := e.m.Decide(ctx, id, yes("lena"))
				noErr(t, err)
			}
		}
		r := e.request(t, o, req)
		vote(r.ID)
		// Only the strategy is stricter.
		stricter := req
		stricter.Invalidation = approval.InvalidateOnChange
		got := e.request(t, o, stricter)
		equal(t, "joined", got.ID, r.ID)
		equal(t, "strategy", got.Requirement.Invalidation, approval.InvalidateOnChange)

		o.Resource = fmt.Sprintf("values %t", voted)
		r = e.request(t, o, req)
		vote(r.ID)
		next := req
		next.Steps = []approval.Step{{Approvers: "leads", Count: 3}}
		next.PolicyDigest, next.Revision, next.Permission = "p2", "r2", "write"
		e.request(t, o, next)
		stored, err := e.m.Get(ctx, r.ID)
		noErr(t, err)
		want := next
		if voted {
			want = req
		}
		equal(t, "count", stored.Requirement.Steps[0].Count, 3)
		equal(t, "digest", stored.Requirement.PolicyDigest, want.PolicyDigest)
		equal(t, "revision", stored.Requirement.Revision, want.Revision)
		equal(t, "permission", stored.Requirement.Permission, want.Permission)
	}
}

// parallel calls fn n times at once and returns the errors.
func parallel(n int, fn func(i int) error) []error {
	errs := make([]error, n)
	gate := make(chan struct{})
	var wg sync.WaitGroup
	for i := range n {
		wg.Go(func() {
			<-gate
			errs[i] = fn(i)
		})
	}
	close(gate)
	wg.Wait()
	return errs
}

// successes counts nil errors and requires every other one to be want.
func successes(tb testing.TB, errs []error, want error) int {
	tb.Helper()
	n := 0
	for _, err := range errs {
		if err == nil {
			n++
			continue
		}
		wantErr(tb, err, want)
	}
	return n
}

func parallelConsume(t *testing.T, newStore func(t *testing.T) approval.Store) {
	t.Helper()
	e := newEnv(t, newStore)
	for _, uses := range []int{1, 3} {
		req := oneStep()
		req.Uses = uses
		r := e.approved(t, op(), req)
		errs := parallel(50, func(int) error {
			_, err := e.m.Consume(t.Context(), r.ID, op(), r.Requirement)
			return err
		})
		equal(t, fmt.Sprintf("successes of %d uses", uses), successes(t, errs, approval.ErrUsed), uses)
	}
	// The current requirement allows fewer uses than were granted.
	req := oneStep()
	req.Uses, req.Scope = 3, "fewer"
	r := e.approved(t, op(), req)
	req.Uses = 1
	errs := parallel(50, func(int) error {
		_, err := e.m.Consume(t.Context(), r.ID, op(), req)
		return err
	})
	equal(t, "successes under the current limit", successes(t, errs, approval.ErrUsed), 1)
}

func parallelVotes(t *testing.T, newStore func(t *testing.T) approval.Store) {
	t.Helper()
	e := newEnv(t, newStore)
	ctx := t.Context()
	r := e.request(t, op(), twoSteps())
	errs := parallel(20, func(int) error {
		_, err := e.m.Decide(ctx, r.ID, yes("lena"))
		return err
	})
	equal(t, "one person counts once", successes(t, errs, approval.ErrDuplicateVote), 1)
	got, err := e.m.Get(ctx, r.ID)
	noErr(t, err)
	equal(t, "decisions", len(got.Decisions), 1)
	equal(t, "step", got.Step, 1)

	// Votes that arrive with the one that completes a step do not move on to
	// the next step.
	actors := []string{"liam", "lena"}
	errs = parallel(2, func(i int) error {
		_, err := e.m.Decide(ctx, r.ID, approval.Vote{Actor: actors[i], Approve: true, Step: 1})
		return err
	})
	noErr(t, errs[0])
	got, err = e.m.Get(ctx, r.ID)
	noErr(t, err)
	equal(t, "decisions", len(got.Decisions), 2)
	equal(t, "step", got.Step, 2)
}

func parallelRequests(t *testing.T, newStore func(t *testing.T) approval.Store) {
	t.Helper()
	e := newEnv(t, newStore)
	ids := make([]string, 20)
	errs := parallel(len(ids), func(i int) error {
		r, err := e.m.Request(t.Context(), op(), oneStep())
		ids[i] = r.ID
		return err
	})
	equal(t, "successes", successes(t, errs, nil), len(ids))
	equal(t, "distinct requests", len(slices.Compact(slices.Sorted(slices.Values(ids)))), 1)
}

func pendingLimit(t *testing.T, newStore func(t *testing.T) approval.Store) {
	t.Helper()
	e := newEnv(t, newStore, approval.WithMaxPending(2))
	ctx := t.Context()
	numbered := func(i int) approval.Operation {
		o := op()
		o.Resource = fmt.Sprint("service/", i)
		return o
	}
	first := e.request(t, numbered(1), oneStep())
	e.request(t, numbered(2), oneStep())
	_, err := e.m.Request(ctx, numbered(3), oneStep())
	wantErr(t, err, approval.ErrTooManyPending)
	equal(t, "a repeat still joins", e.request(t, numbered(1), oneStep()).ID, first.ID)

	other := numbered(3)
	other.Requester = "bob"
	e.request(t, other, oneStep())
	other = numbered(3)
	other.Tenant = "globex"
	e.request(t, other, oneStep())

	_, err = e.m.Cancel(ctx, first.ID, "alice")
	noErr(t, err)
	e.request(t, numbered(3), oneStep())
	e.clock.Advance(approval.DefaultDecideIn)
	e.request(t, numbered(4), oneStep())
}

func list(t *testing.T, newStore func(t *testing.T) approval.Store) {
	t.Helper()
	e := newEnv(t, newStore)
	ctx := t.Context()
	var ids []string
	for i, who := range []string{"alice", "bob", "alice"} {
		o := op()
		o.Requester, o.Resource = who, fmt.Sprint("service/", i)
		req := oneStep()
		req.DecideIn = time.Duration(i+1) * time.Hour
		ids = append(ids, e.request(t, o, req).ID)
		e.clock.Advance(time.Second)
	}
	other := op()
	other.Tenant = ""
	single := e.request(t, other, oneStep()).ID
	_, err := e.m.Decide(ctx, ids[1], yes("lena"))
	noErr(t, err)

	check := func(name string, f approval.Filter, want ...string) {
		t.Helper()
		got, err := e.m.List(ctx, f)
		noErr(t, err)
		var have []string
		for i := range got {
			have = append(have, got[i].ID)
		}
		equal(t, name, strings.Join(have, " "), strings.Join(want, " "))
	}
	check("tenant", approval.Filter{Tenant: "acme"}, ids...)
	check("no tenant", approval.Filter{}, single)
	check("all tenants", approval.Filter{AllTenants: true}, ids[0], ids[1], ids[2], single)
	check("requester", approval.Filter{Tenant: "acme", Requester: "alice"}, ids[0], ids[2])
	first, err := e.m.Get(ctx, ids[0])
	noErr(t, err)
	check("digest", approval.Filter{Tenant: "acme", Digest: first.Digest}, ids[0])
	check("pending", approval.Filter{Tenant: "acme", State: approval.Pending}, ids[0], ids[2])
	check("approved", approval.Filter{Tenant: "acme", State: approval.Approved}, ids[1])
	check("rejected", approval.Filter{Tenant: "acme", State: approval.Rejected})
	check("expired", approval.Filter{Tenant: "acme", State: approval.Expired})
	check("page one", approval.Filter{Tenant: "acme", Limit: 2}, ids[0], ids[1])
	check("page two", approval.Filter{Tenant: "acme", Limit: 2, After: ids[1]}, ids[2])
	check("unknown after", approval.Filter{Tenant: "acme", After: "apr_missing"})
	e.clock.Advance(time.Hour)
	check("expired later", approval.Filter{Tenant: "acme", State: approval.Expired}, ids[0], ids[1])
	check("pending later", approval.Filter{Tenant: "acme", State: approval.Pending}, ids[2])
	check("approved later", approval.Filter{Tenant: "acme", State: approval.Approved})
}

// storeWrites checks the contract of the store's writes directly.
func storeWrites(t *testing.T, newStore func(t *testing.T) approval.Store) {
	t.Helper()
	e := newEnv(t, newStore)
	ctx := t.Context()
	fail := func(context.Context, approval.Querier, approval.Request) error { return errHook }
	digest, err := op().Digest()
	noErr(t, err)
	req := oneStep()
	req.DecideIn, req.ValidFor, req.Uses = time.Hour, time.Hour, 1
	r := approval.Request{
		ID: "apr_direct", Operation: op(), Digest: digest, Requirement: req,
		State: approval.Pending, Step: 1, UsesLeft: 1,
		CreatedAt: start(), ExpiresAt: start().Add(time.Hour), Version: 1,
	}
	_, _, err = e.store.Insert(ctx, r, 10, fail)
	wantErr(t, err, errHook)
	_, err = e.store.Get(ctx, r.ID)
	wantErr(t, err, approval.ErrNotFound)
	_, inserted, err := e.store.Insert(ctx, r, 10, nil)
	noErr(t, err)
	equal(t, "inserted", inserted, true)

	same := r
	same.ID = "apr_second"
	joined, inserted, err := e.store.Insert(ctx, same, 10, fail)
	noErr(t, err) // the hook does not run for a joined request
	equal(t, "inserted", inserted, false)
	equal(t, "joined", joined.ID, r.ID)

	next := r
	next.State, next.Step, next.ApprovedAt = approval.Approved, 0, start()
	vote := &approval.Decision{Step: 1, Actor: "lena", Approve: true, At: start()}
	wantErr(t, e.store.Save(ctx, next, vote, fail), errHook)
	got, err := e.store.Get(ctx, r.ID)
	noErr(t, err)
	equal(t, "state after a failed save", got.State, approval.Pending)
	equal(t, "votes after a failed save", len(got.Decisions), 0)
	noErr(t, e.store.Save(ctx, next, vote, nil))
	wantErr(t, e.store.Save(ctx, next, nil, nil), approval.ErrConflict)

	revoked := r
	revoked.ID, revoked.Operation.Resource = "apr_revoked", "service/revoked"
	revoked.Digest, err = revoked.Operation.Digest()
	noErr(t, err)
	revoked.State, revoked.Step, revoked.ApprovedAt = approval.Approved, 0, start()
	_, _, err = e.store.Insert(ctx, revoked, 10, nil)
	noErr(t, err)
	revoked.State, revoked.ClosedAt = approval.Revoked, start()
	noErr(t, e.store.Save(ctx, revoked, nil, nil))
	_, ok, err := e.store.Consume(ctx, approval.Consumption{
		ID: revoked.ID, Digest: revoked.Digest, At: start(), Limit: 1, ApprovedAfter: start().Add(-time.Second),
	}, nil)
	noErr(t, err)
	equal(t, "a revoked request is consumed", ok, false)

	c := approval.Consumption{ID: r.ID, Digest: digest, At: start(), Limit: 1, ApprovedAfter: start().Add(-time.Second)}
	_, _, err = e.store.Consume(ctx, c, fail)
	wantErr(t, err, errHook)
	got, err = e.store.Get(ctx, r.ID)
	noErr(t, err)
	equal(t, "uses after a failed consume", got.UsesLeft, 1)
	equal(t, "version", got.Version, int64(2))

	for name, change := range map[string]func(*approval.Consumption){
		"id":     func(c *approval.Consumption) { c.ID = "apr_missing" },
		"digest": func(c *approval.Consumption) { c.Digest = "sha256:00" },
		"scope":  func(c *approval.Consumption) { c.Scope = "x" },
		"time":   func(c *approval.Consumption) { c.At = r.ExpiresAt },
		"limit":  func(c *approval.Consumption) { c.Limit = 0 },
		"age":    func(c *approval.Consumption) { c.ApprovedAfter = start() },
	} {
		wrong := c
		change(&wrong)
		_, ok, err := e.store.Consume(ctx, wrong, nil)
		noErr(t, err)
		equal(t, name+" consumes", ok, false)
	}
	used, ok, err := e.store.Consume(ctx, c, nil)
	noErr(t, err)
	equal(t, "consumed", ok, true)
	equal(t, "state", used.State, approval.Used)
	equal(t, "version", used.Version, int64(3))

	canceled, stop := context.WithCancel(ctx)
	stop()
	_, _, err = e.store.Insert(canceled, same, 10, nil)
	wantErr(t, err, context.Canceled)
	_, err = e.store.Get(canceled, r.ID)
	wantErr(t, err, context.Canceled)
	_, err = e.store.List(canceled, approval.Filter{Limit: 1}, start())
	wantErr(t, err, context.Canceled)
	wantErr(t, e.store.Save(canceled, next, nil, nil), context.Canceled)
	_, _, err = e.store.Consume(canceled, c, nil)
	wantErr(t, err, context.Canceled)
}
