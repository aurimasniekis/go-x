package approval_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aurimasniekis/go-x/approval/core"
	"github.com/aurimasniekis/go-x/approval/core/approvaltest"
	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/pubsub"
)

func TestMemoryStore(t *testing.T) {
	t.Parallel()
	approvaltest.Run(t, func(*testing.T) approval.Store { return approval.NewMemoryStore() })
}

func TestMemoryStoreZeroValueAndTx(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	m := newManager(t, &approval.MemoryStore{})
	r := must[approval.Request](t)(m.RequestTx(ctx, nil, testOp(), testReq()))
	must[approval.Request](t)(m.DecideTx(ctx, nil, r.ID, yes("lena")))
	must[approval.Request](t)(m.GetTx(ctx, nil, r.ID))
	must[approval.Request](t)(m.ConsumeTx(ctx, nil, r.ID, testOp(), testReq()))
	r = must[approval.Request](t)(m.RequestTx(ctx, nil, testOp(), testReq()))
	must[approval.Request](t)(m.CancelTx(ctx, nil, r.ID, "alice"))
	r = must[approval.Request](t)(m.Request(ctx, testOp(), testReq()))
	must[approval.Request](t)(m.Decide(ctx, r.ID, yes("lena")))
	must[approval.Request](t)(m.RevokeTx(ctx, nil, r.ID, "liam"))
}

// plainStore hides the Tx methods.
type plainStore struct{ approval.Store }

func TestTxUnsupported(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	m := newManager(t, plainStore{approval.NewMemoryStore()})
	for name, call := range map[string]func() (approval.Request, error){
		"request": func() (approval.Request, error) { return m.RequestTx(ctx, nil, testOp(), testReq()) },
		"decide":  func() (approval.Request, error) { return m.DecideTx(ctx, nil, "x", yes("lena")) },
		"cancel":  func() (approval.Request, error) { return m.CancelTx(ctx, nil, "x", "alice") },
		"revoke":  func() (approval.Request, error) { return m.RevokeTx(ctx, nil, "x", "lena") },
		"consume": func() (approval.Request, error) { return m.ConsumeTx(ctx, nil, "x", testOp(), testReq()) },
		"get":     func() (approval.Request, error) { return m.GetTx(ctx, nil, "x") },
	} {
		if _, err := call(); !errors.Is(err, approval.ErrTxUnsupported) {
			t.Errorf("%s: error = %v", name, err)
		}
	}
}

func TestInvalidArguments(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := approval.NewMemoryStore()
	for name, err := range map[string]error{
		"nil store":    second(approval.New(nil, resolver)),
		"nil resolver": second(approval.New(store, nil)),
		"max pending":  second(approval.New(store, resolver, approval.WithMaxPending(0))),
		"poll":         second(approval.New(store, resolver, approval.WithPollInterval(0))),
	} {
		if !errors.Is(err, approval.ErrInvalidOption) {
			t.Errorf("%s: error = %v", name, err)
		}
	}
	// Nil values keep the defaults.
	m := newManager(t, store, approval.WithClock(nil), approval.WithBus(nil), approval.WithIDFunc(nil))

	long := strings.Repeat("x", 5<<10)
	step := approval.Step{Approvers: "leads", Count: 1}
	with := func(change func(*approval.Requirement)) approval.Requirement {
		req := testReq()
		change(&req)
		return req
	}
	for name, req := range map[string]approval.Requirement{
		"no steps":       {},
		"too many steps": {Steps: slices.Repeat([]approval.Step{step}, approval.MaxSteps+1)},
		"no group":       {Steps: []approval.Step{{Count: 1}}},
		"long group":     {Steps: []approval.Step{{Approvers: long, Count: 1}}},
		"zero count":     {Steps: []approval.Step{{Approvers: "leads"}}},
		"big count":      {Steps: []approval.Step{{Approvers: "leads", Count: approval.MaxCount + 1}}},
		"negative wait":  with(func(r *approval.Requirement) { r.DecideIn = -time.Second }),
		"tiny validity":  with(func(r *approval.Requirement) { r.ValidFor = time.Microsecond }),
		"negative uses":  with(func(r *approval.Requirement) { r.Uses = -1 }),
		"too many uses":  with(func(r *approval.Requirement) { r.Uses = approval.MaxUses + 1 }),
		"long scope":     with(func(r *approval.Requirement) { r.Scope = long }),
		"long revision":  with(func(r *approval.Requirement) { r.Revision = long }),
		"few groups":     with(func(r *approval.Requirement) { r.MinGroups = 2 }),
		"negative group": with(func(r *approval.Requirement) { r.MinGroups = -1 }),
		"strategy":       with(func(r *approval.Requirement) { r.Invalidation = "never" }),
		"no digest":      with(func(r *approval.Requirement) { r.Invalidation = approval.InvalidateOnChange }),
		"bad further":    with(func(r *approval.Requirement) { r.AlsoInvalidate = []approval.Invalidation{"never"} }),
		"further without digest": with(func(r *approval.Requirement) {
			r.AlsoInvalidate = []approval.Invalidation{approval.InvalidateOnChange}
		}),
		"no revision": with(func(r *approval.Requirement) { r.Invalidation = approval.InvalidateOnAnyChange }),
	} {
		if _, err := m.Request(ctx, testOp(), req); !errors.Is(err, approval.ErrInvalidRequirement) {
			t.Errorf("%s: error = %v", name, err)
		}
	}
	if _, err := m.Request(ctx, approval.Operation{}, testReq()); !errors.Is(err, approval.ErrInvalidOperation) {
		t.Errorf("request: error = %v", err)
	}
	if _, err := m.Consume(ctx, "x", approval.Operation{}, testReq()); !errors.Is(err, approval.ErrInvalidOperation) {
		t.Errorf("consume: error = %v", err)
	}
	if _, err := m.Consume(ctx, "x", testOp(), approval.Requirement{}); !errors.Is(err, approval.ErrInvalidRequirement) {
		t.Errorf("consume: error = %v", err)
	}
	for name, v := range map[string]approval.Vote{
		"no actor":      {},
		"long actor":    {Actor: long},
		"long comment":  {Actor: "lena", Comment: long},
		"negative step": {Actor: "lena", Step: -1},
		"negative seen": {Actor: "lena", Version: -1},
	} {
		if _, err := m.Decide(ctx, "x", v); !errors.Is(err, approval.ErrInvalidVote) {
			t.Errorf("%s: error = %v", name, err)
		}
	}
	if _, err := m.Cancel(ctx, "x", ""); !errors.Is(err, approval.ErrInvalidVote) {
		t.Errorf("cancel: error = %v", err)
	}
	if _, err := m.Revoke(ctx, "x", ""); !errors.Is(err, approval.ErrInvalidVote) {
		t.Errorf("revoke: error = %v", err)
	}
	for name, f := range map[string]approval.Filter{"limit": {Limit: -1}, "state": {State: "open"}} {
		if _, err := m.List(ctx, f); !errors.Is(err, approval.ErrInvalidOption) {
			t.Errorf("list %s: error = %v", name, err)
		}
	}
}

func second[T any](_ T, err error) error { return err }

func TestIDFunc(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := approval.NewMemoryStore()
	m := newManager(t, store, approval.WithIDFunc(func() (string, error) { return "one", nil }))
	r := must[approval.Request](t)(m.Request(ctx, testOp(), testReq()))
	if r.ID != "one" {
		t.Errorf("ID = %q", r.ID)
	}
	other := testOp()
	other.Resource = "service/db"
	if _, err := m.Request(ctx, other, testReq()); !errors.Is(err, approval.ErrInvalidOption) {
		t.Errorf("reused ID: error = %v", err)
	}
	for name, fn := range map[string]func() (string, error){
		"empty":  func() (string, error) { return "", nil },
		"failed": func() (string, error) { return "id", errBoom },
	} {
		m := newManager(t, store, approval.WithIDFunc(fn))
		if _, err := m.Request(ctx, testOp(), testReq()); !errors.Is(err, approval.ErrInvalidOption) {
			t.Errorf("%s: error = %v", name, err)
		}
	}
}

func TestResolver(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	member, fail := true, error(nil)
	c := newClock()
	var took time.Duration
	m, err := approval.New(approval.NewMemoryStore(),
		func(_ context.Context, actor, group string, op approval.Operation) (bool, error) {
			if group != "leads" || op.Action != "deploy" {
				t.Errorf("asked about %q in %q for %q", actor, group, op.Action)
			}
			op.Parameters["replicas"] = 99 // a copy
			c.Advance(took)
			return member, fail
		}, approval.WithClock(c))
	if err != nil {
		t.Fatal(err)
	}
	req := testReq()
	req.Steps[0].Count = 2
	r := must[approval.Request](t)(m.Request(ctx, testOp(), req))

	fail = errBoom
	if _, err := m.Decide(ctx, r.ID, yes("lena")); !errors.Is(err, errBoom) {
		t.Errorf("error = %v", err)
	}
	fail = nil
	must[approval.Request](t)(m.Decide(ctx, r.ID, yes("lena")))
	member = false // removed from the group: the next vote is refused
	if _, err := m.Decide(ctx, r.ID, yes("liam")); !errors.Is(err, approval.ErrNotApprover) {
		t.Errorf("error = %v", err)
	}
	member, took = true, 2*time.Hour // the request expires while the resolver runs
	if _, err := m.Decide(ctx, r.ID, yes("liam")); !errors.Is(err, approval.ErrExpired) {
		t.Errorf("error = %v", err)
	}
	took = 0
	req.Steps[0].Count = 1
	r = must[approval.Request](t)(m.Request(ctx, testOp(), req))
	got := must[approval.Request](t)(m.Decide(ctx, r.ID, yes("lena")))
	must[approval.Request](t)(m.Consume(ctx, got.ID, testOp(), testReq()))

	r = must[approval.Request](t)(m.Request(ctx, testOp(), req))
	must[approval.Request](t)(m.Decide(ctx, r.ID, yes("lena")))
	fail = errBoom
	if _, err := m.Revoke(ctx, r.ID, "liam"); !errors.Is(err, errBoom) {
		t.Errorf("revoke: error = %v", err)
	}
}

// conflictStore never takes a write.
type conflictStore struct{ approval.Store }

func (conflictStore) Save(context.Context, approval.Request, *approval.Decision, approval.Hook) error {
	return approval.ErrConflict
}

// brokenStore fails reads, and every use without a reason.
type brokenStore struct {
	approval.Store

	get bool
}

func (s brokenStore) List(context.Context, approval.Filter, time.Time) ([]approval.Request, error) {
	return nil, errBoom
}

func (s brokenStore) Consume(context.Context, approval.Consumption, approval.Hook) (approval.Request, bool, error) {
	if s.get {
		return approval.Request{}, false, errBoom
	}
	return approval.Request{}, false, nil
}

func TestStoreFailures(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	mem := approval.NewMemoryStore()
	m := newManager(t, conflictStore{mem})
	r := must[approval.Request](t)(m.Request(ctx, testOp(), testReq()))
	if _, err := m.Decide(ctx, r.ID, yes("lena")); !errors.Is(err, approval.ErrConflict) {
		t.Errorf("decide: error = %v", err)
	}
	m = newManager(t, brokenStore{Store: mem})
	if _, err := m.List(ctx, approval.Filter{}); !errors.Is(err, errBoom) {
		t.Errorf("list: error = %v", err)
	}
	// A store that takes no use for no visible reason does not grant one.
	must[approval.Request](t)(newManager(t, mem).Decide(ctx, r.ID, yes("lena")))
	if _, err := m.Consume(ctx, r.ID, testOp(), testReq()); !errors.Is(err, approval.ErrConflict) {
		t.Errorf("consume: error = %v", err)
	}
	if _, err := newManager(t, brokenStore{Store: mem, get: true}).Consume(ctx, r.ID, testOp(), testReq()); !errors.Is(err, errBoom) {
		t.Errorf("consume: error = %v", err)
	}
}

func TestAudit(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	sink := &failingSink{}
	var lost []string
	m := newManager(t, approval.NewMemoryStore(),
		approval.WithRecorder(audit.New(plainSink{sink})),
		approval.WithAuditErrorHandler(func(_ context.Context, e audit.Event, err error) {
			if !errors.Is(err, errBoom) {
				t.Errorf("handler error = %v", err)
			}
			lost = append(lost, e.Action)
		}))
	op := testOp()
	op.Tenant = "acme"
	req := testReq()
	var r approval.Request

	// A grant that cannot be recorded is refused and changes nothing.
	sink.set("approval.request", true)
	if _, err := m.Request(ctx, op, req); !errors.Is(err, errBoom) {
		t.Fatalf("request: error = %v", err)
	}
	if list := must[[]approval.Request](t)(m.List(ctx, approval.Filter{AllTenants: true})); len(list) != 0 {
		t.Fatalf("stored %d requests", len(list))
	}
	sink.set("approval.request", false)
	r = must[approval.Request](t)(m.Request(ctx, op, req))
	must[approval.Request](t)(m.Request(ctx, op, req)) // joined: no event

	sink.set("approval.decide", true)
	if _, err := m.Decide(ctx, r.ID, yes("lena")); !errors.Is(err, errBoom) {
		t.Fatalf("approve: error = %v", err)
	}
	if got := must[approval.Request](t)(m.Get(ctx, r.ID)); got.State != approval.Pending || len(got.Decisions) != 0 {
		t.Fatalf("after a lost approval: %s, %d votes", got.State, len(got.Decisions))
	}
	sink.set("approval.decide", false)
	if _, err := m.Decide(ctx, r.ID, yes("alice")); !errors.Is(err, approval.ErrSelfApproval) {
		t.Fatal(err)
	}
	must[approval.Request](t)(m.Decide(ctx, r.ID, yes("lena")))

	sink.set("approval.consume", true)
	if _, err := m.Consume(ctx, r.ID, op, testReq()); !errors.Is(err, errBoom) {
		t.Fatalf("consume: error = %v", err)
	}
	sink.set("approval.consume", false)
	if _, err := m.Consume(ctx, r.ID, testOp(), testReq()); !errors.Is(err, approval.ErrMismatch) {
		t.Fatal(err)
	}
	must[approval.Request](t)(m.Consume(ctx, r.ID, op, testReq()))

	// Taking authority away works without the audit trail.
	for _, action := range []string{"approval.decide", "approval.cancel", "approval.revoke"} {
		sink.set(action, true)
	}
	r = must[approval.Request](t)(m.Request(ctx, op, req))
	must[approval.Request](t)(m.Decide(ctx, r.ID, approval.Vote{Actor: "lena"}))
	r = must[approval.Request](t)(m.Request(ctx, op, req))
	must[approval.Request](t)(m.Cancel(ctx, r.ID, "alice"))
	r = must[approval.Request](t)(m.Request(ctx, op, req))
	sink.set("approval.decide", false)
	must[approval.Request](t)(m.Decide(ctx, r.ID, yes("lena")))
	must[approval.Request](t)(m.Revoke(ctx, r.ID, "liam"))

	want := []string{
		"approval.request", "approval.decide", "approval.consume",
		"approval.decide", "approval.cancel", "approval.revoke",
	}
	if !slices.Equal(lost, want) {
		t.Errorf("lost = %v, want %v", lost, want)
	}
	events := sink.Events()
	wantEvents := []string{
		"approval.request alice success",
		"approval.decide alice denied " + approval.ErrSelfApproval.Error(),
		"approval.decide lena success",
		"approval.consume alice denied " + approval.ErrMismatch.Error(),
		"approval.consume alice success",
		"approval.request alice success",
		"approval.request alice success",
		"approval.request alice success",
		"approval.decide lena success",
	}
	if got := summaries(events); !slices.Equal(got, wantEvents) {
		t.Errorf("events = %q, want %q", got, wantEvents)
	}
	first := events[0]
	if first.Target.Kind != "approval" || first.Details["tenant"] != "acme" || first.Details["digest"] == nil ||
		first.Details["parameters"] != nil {
		t.Errorf("event = %+v", first)
	}
}

func TestBus(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	bus := pubsub.New[approval.Change]()
	sub := bus.Subscribe(16)
	defer sub.Close()
	m := newManager(t, approval.NewMemoryStore(), approval.WithBus(bus))
	r := must[approval.Request](t)(m.Request(ctx, testOp(), testReq()))
	must[approval.Request](t)(m.Request(ctx, testOp(), testReq())) // joined: nothing changed
	must[approval.Request](t)(m.Decide(ctx, r.ID, yes("lena")))
	must[approval.Request](t)(m.Consume(ctx, r.ID, testOp(), testReq()))
	// A SQL-less Querier without AfterCommit publishes nothing.
	must[approval.Request](t)(m.RequestTx(ctx, nil, testOp(), testReq()))
	var got []approval.State
	for len(sub.C()) > 0 {
		c := <-sub.C()
		if c.ID != r.ID {
			t.Errorf("change for %q", c.ID)
		}
		got = append(got, c.State)
	}
	want := []approval.State{approval.Pending, approval.Approved, approval.Used}
	if !slices.Equal(got, want) {
		t.Errorf("changes = %v, want %v", got, want)
	}
}

type waited struct {
	r   approval.Request
	err error
}

func wait(ctx context.Context, m *approval.Manager, id string, timeout time.Duration) <-chan waited {
	done := make(chan waited, 1)
	go func() {
		r, err := m.Wait(ctx, id, timeout)
		done <- waited{r, err}
	}()
	synctest.Wait()
	return done
}

// TestWait runs in a synctest bubble, where the system clock is virtual.
func TestWait(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		store := approval.NewMemoryStore()
		m := newManager(t, store, approval.WithPollInterval(time.Minute))
		request := func(resource string, decideIn time.Duration) string {
			op, req := testOp(), testReq()
			op.Resource, req.DecideIn = resource, decideIn
			return must[approval.Request](t)(m.Request(ctx, op, req)).ID
		}
		check := func(done <-chan waited, state approval.State, want error, took time.Duration) {
			t.Helper()
			start := time.Now()
			got := <-done
			if !errors.Is(got.err, want) || got.r.State != state || time.Since(start) != took {
				t.Errorf("Wait = %s, %v after %s; want %s, %v after %s",
					got.r.State, got.err, time.Since(start), state, want, took)
			}
		}

		// A hint ends the wait at once.
		id := request("hint", time.Hour)
		done := wait(ctx, m, id, time.Hour)
		must[approval.Request](t)(m.Decide(ctx, id, yes("lena")))
		check(done, approval.Approved, nil, 0)
		// A request that is already decided returns at once.
		check(wait(ctx, m, id, time.Hour), approval.Approved, nil, 0)

		// A change by another process is found by polling.
		id = request("poll", time.Hour)
		done = wait(ctx, m, id, time.Hour)
		must[approval.Request](t)(newManager(t, store).Decide(ctx, id, yes("lena")))
		check(done, approval.Approved, nil, time.Minute)

		id = request("timeout", time.Hour)
		check(wait(ctx, m, id, 90*time.Second), approval.Pending, approval.ErrWaitTimeout, 90*time.Second)

		// Expiry is seen when it happens, not at the next poll.
		id = request("expiry", 90*time.Second)
		check(wait(ctx, m, id, time.Hour), approval.Expired, nil, 90*time.Second)

		id = request("context", time.Hour)
		cancelable, stop := context.WithCancel(ctx)
		done = wait(cancelable, m, id, time.Hour)
		stop()
		check(done, "", context.Canceled, 0)

		check(wait(ctx, m, "apr_missing", time.Hour), "", approval.ErrNotFound, 0)
		check(wait(ctx, m, id, 0), "", approval.ErrInvalidOption, 0)
	})
}

// TestAuditBestEffort covers what a requirement may allow without a record,
// and the events of policy changes.
func TestAuditBestEffort(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	sink := &failingSink{}
	lost := 0
	m := newManager(t, approval.NewMemoryStore(), approval.WithRecorder(audit.New(plainSink{sink})),
		approval.WithAuditErrorHandler(func(context.Context, audit.Event, error) { lost++ }))
	actions := []string{"approval.request", "approval.decide", "approval.consume", "approval.require", "approval.invalidate"}
	for _, a := range actions {
		sink.set(a, true)
	}
	req := testReq()
	req.AuditBestEffort = true
	r := must[approval.Request](t)(m.Request(ctx, testOp(), req))
	must[approval.Request](t)(m.Decide(ctx, r.ID, yes("lena")))
	must[approval.Request](t)(m.Consume(ctx, r.ID, testOp(), req))
	if lost != 3 {
		t.Errorf("lost = %d, want 3", lost)
	}

	for _, a := range actions {
		sink.set(a, false)
	}
	req = testReq()
	req.Steps[0].Count, req.Uses = 2, 2
	r = must[approval.Request](t)(m.Request(ctx, testOp(), req))
	must[approval.Request](t)(m.Decide(ctx, r.ID, yes("lena")))
	// A requirement that grants what was pending needs its record.
	sink.set("approval.require", true)
	if _, err := m.Request(ctx, testOp(), testReq()); !errors.Is(err, errBoom) {
		t.Fatalf("grant: error = %v", err)
	}
	if got := must[approval.Request](t)(m.Get(ctx, r.ID)); got.State != approval.Pending {
		t.Fatalf("state = %s", got.State)
	}
	sink.set("approval.require", false)
	must[approval.Request](t)(m.Request(ctx, testOp(), testReq()))
	// One that only asks for more is kept without it.
	req.Uses = 1
	sink.set("approval.require", true)
	if _, err := m.Consume(ctx, r.ID, testOp(), req); !errors.Is(err, approval.ErrInsufficient) {
		t.Fatalf("reopen: error = %v", err)
	}
	sink.Reset()
	sink.set("approval.require", false)
	must[approval.Request](t)(m.Decide(ctx, r.ID, yes("liam")))
	changed := req
	changed.Invalidation, changed.Permission = approval.InvalidateOnMaterialChange, "other"
	if _, err := m.Consume(ctx, r.ID, testOp(), changed); !errors.Is(err, approval.ErrInvalidated) {
		t.Fatalf("invalidate: error = %v", err)
	}
	want := []string{
		"approval.decide liam success", "approval.invalidate alice success",
		"approval.consume alice denied " + approval.ErrInvalidated.Error(),
	}
	if got := summaries(sink.Events()); !slices.Equal(got, want) {
		t.Errorf("events = %q, want %q", got, want)
	}
}

// racingStore fails the first saves as if another writer got in first.
type racingStore struct {
	approval.Store

	conflicts *int
	err       error
}

func (s racingStore) Save(ctx context.Context, r approval.Request, d *approval.Decision, h approval.Hook) error {
	if *s.conflicts > 0 {
		*s.conflicts--
		return s.err
	}
	return s.Store.Save(ctx, r, d, h)
}

// Consume and Request read again after a conflict and give up on other store
// errors, also when they have to change the requirement or end the request.
func TestPolicyChangeConflicts(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	two := testReq()
	two.Steps[0].Count = 2
	changed := testReq()
	changed.Invalidation, changed.Permission = approval.InvalidateOnMaterialChange, "other"

	approved := func(m *approval.Manager) approval.Request {
		r := must[approval.Request](t)(m.Request(ctx, testOp(), testReq()))
		return must[approval.Request](t)(m.Decide(ctx, r.ID, yes("lena")))
	}
	for name, current := range map[string]approval.Requirement{"adopt": two, "invalidate": changed} {
		for _, storeErr := range []error{approval.ErrConflict, errBoom} {
			racing := func() (*approval.Manager, *int, approval.Request) {
				conflicts := new(int)
				m := newManager(t, racingStore{Store: approval.NewMemoryStore(), conflicts: conflicts, err: storeErr})
				r := approved(m)
				*conflicts = 1
				return m, conflicts, r
			}
			retried := errors.Is(storeErr, approval.ErrConflict)

			m, conflicts, r := racing()
			_, err := m.Consume(ctx, r.ID, testOp(), current)
			ok := errors.Is(err, errBoom)
			if retried {
				ok = errors.Is(err, approval.ErrInsufficient) || errors.Is(err, approval.ErrInvalidated)
			}
			if !ok || *conflicts != 0 {
				t.Errorf("%s: consume with %v: %v", name, storeErr, err)
			}

			m, conflicts, _ = racing()
			got, err := m.Request(ctx, testOp(), current)
			ok = errors.Is(err, errBoom)
			if retried {
				ok = err == nil && got.State == approval.Pending
			}
			if !ok || *conflicts != 0 {
				t.Errorf("%s: request with %v: %s, %v", name, storeErr, got.State, err)
			}
		}
	}
}

// A store conflict must not carry a vote without a Step on to the next step.
func TestConflictKeepsStep(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	mem := approval.NewMemoryStore()
	other := newManager(t, mem)
	req := testReq()
	req.Steps = append(req.Steps, approval.Step{Approvers: "owners", Count: 1})
	r := must[approval.Request](t)(other.Request(ctx, testOp(), req))

	store := &overtakenStore{Store: mem, first: func() {
		must[approval.Request](t)(other.Decide(ctx, r.ID, yes("lena")))
	}}
	if _, err := newManager(t, store).Decide(ctx, r.ID, yes("liam")); !errors.Is(err, approval.ErrWrongStep) {
		t.Errorf("error = %v", err)
	}
	if got := must[approval.Request](t)(other.Get(ctx, r.ID)); got.State != approval.Pending || len(got.Decisions) != 1 {
		t.Errorf("%s with %d votes", got.State, len(got.Decisions))
	}
}

// overtakenStore lets another writer in before the first save.
type overtakenStore struct {
	approval.Store

	first func()
}

func (s *overtakenStore) Save(ctx context.Context, r approval.Request, d *approval.Decision, h approval.Hook) error {
	if s.first != nil {
		s.first()
		s.first = nil
		return approval.ErrConflict
	}
	return s.Store.Save(ctx, r, d, h)
}

// Somebody removed from the group they approved for can no longer reject.
func TestRemovedVoterCannotReject(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	member := true
	m, err := approval.New(approval.NewMemoryStore(), func(_ context.Context, actor, group string, _ approval.Operation) (bool, error) {
		return group == "leads" && (actor != "lena" || member), nil
	})
	if err != nil {
		t.Fatal(err)
	}
	req := testReq()
	req.Steps[0].Count = 2
	r := must[approval.Request](t)(m.Request(ctx, testOp(), req))
	must[approval.Request](t)(m.Decide(ctx, r.ID, yes("lena")))
	member = false
	if _, err := m.Decide(ctx, r.ID, approval.Vote{Actor: "lena"}); !errors.Is(err, approval.ErrNotApprover) {
		t.Errorf("error = %v", err)
	}
}

// A takeover that asks for more than the stored requirement needs its record,
// although the uses are capped.
func TestTakeoverNeedsAudit(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	more := testReq()
	more.Uses, more.ExcludeOwner = approval.MaxUses, true
	longer := testReq()
	longer.ValidFor, longer.ExcludeOwner = time.Hour, true
	fewer := testReq()
	fewer.AllowSelfApproval = true
	fewer.ExcludeOwner = true
	for name, req := range map[string]approval.Requirement{"uses": more, "validity": longer, "rules": fewer} {
		sink := &failingSink{}
		m := newManager(t, approval.NewMemoryStore(), approval.WithRecorder(audit.New(plainSink{sink})))
		r := must[approval.Request](t)(m.Request(ctx, testOp(), testReq()))
		want := must[approval.Request](t)(m.Decide(ctx, r.ID, yes("lena")))
		sink.set("approval.require", true)
		if _, err := m.Request(ctx, testOp(), req); !errors.Is(err, errBoom) {
			t.Errorf("%s: error = %v", name, err)
		}
		got := must[approval.Request](t)(m.Get(ctx, r.ID))
		if got.Version != want.Version || got.Requirement.ExcludeOwner {
			t.Errorf("%s: stored without its record", name)
		}
	}
}

func TestRefusedUsesAreRecorded(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	two := testReq()
	two.Steps[0].Count = 2
	changed := testReq()
	changed.Invalidation, changed.Permission = approval.InvalidateOnMaterialChange, "other"
	strict := testReq()
	strict.Invalidation, strict.Revision = approval.InvalidateOnAnyChange, "r1"
	denied := func(err error) string { return "approval.consume alice denied " + err.Error() }

	for name, inTx := range map[string]bool{"plain": false, "in a transaction": true} {
		sink := &audit.MemorySink{}
		m := newManager(t, approval.NewMemoryStore(), approval.WithRecorder(audit.New(sink)))
		consume := func(id string, req approval.Requirement, want error) {
			t.Helper()
			sink.Reset()
			var err error
			if inTx {
				_, err = m.ConsumeTx(ctx, nil, id, testOp(), req)
			} else {
				_, err = m.Consume(ctx, id, testOp(), req)
			}
			events := summaries(sink.Events())
			if !errors.Is(err, want) || len(events) == 0 || !strings.HasPrefix(events[len(events)-1], "approval.consume alice denied ") {
				t.Errorf("%s: %v, events %q, want %q", name, err, events, denied(want))
			}
		}
		approved := func(req approval.Requirement) string {
			r := must[approval.Request](t)(m.Request(ctx, testOp(), req))
			must[approval.Request](t)(m.Decide(ctx, r.ID, yes("lena")))
			return r.ID
		}
		consume("apr_missing", testReq(), approval.ErrNotFound)
		id := approved(testReq())
		consume(id, two, approval.ErrInsufficient)
		consume(id, two, approval.ErrNotApproved)
		must[approval.Request](t)(m.Decide(ctx, id, yes("liam")))
		consume(id, changed, approval.ErrInvalidated)
		consume(id, changed, approval.ErrInvalidated)
		consume(approved(strict), testReq(), approval.ErrInvalidRequirement)
	}
}

func TestRevocationEvents(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	sink := &audit.MemorySink{}
	m := newManager(t, approval.NewMemoryStore(), approval.WithRecorder(audit.New(sink)),
		approval.WithAdministrator(func(_ context.Context, actor string, op approval.Operation) (bool, error) {
			op.Parameters["replicas"] = 99 // a copy
			return actor == "root", nil
		}))
	r := must[approval.Request](t)(m.Request(ctx, testOp(), testReq()))
	byRoot := must[approval.Request](t)(m.Revoke(ctx, r.ID, "root"))
	revoked := must[approval.Request](t)(m.Get(ctx, r.ID))
	for name, x := range map[string]approval.Request{"stored": revoked, "returned": byRoot} {
		if digest, err := x.Operation.Digest(); err != nil || digest != x.Digest {
			t.Errorf("the administrator function changed the %s operation: %v", name, err)
		}
	}
	r = must[approval.Request](t)(m.Request(ctx, testOp(), testReq()))
	must[approval.Request](t)(m.Decide(ctx, r.ID, yes("lena")))
	must[approval.Request](t)(m.Revoke(ctx, r.ID, "liam"))
	events := summaries(sink.Events())
	if !slices.Contains(events, "approval.revoke root success administrator") ||
		!slices.Contains(events, "approval.revoke liam success") {
		t.Errorf("events = %q", events)
	}
}

func TestRequestSummary(t *testing.T) {
	t.Parallel()
	req := testReq()
	req.Uses, req.ValidFor, req.Scope = 5, time.Hour, "s\n1"
	r := must[approval.Request](t)(newManager(t, approval.NewMemoryStore()).Request(t.Context(), testOp(), req))
	got := must[string](t)(r.Summary())
	want := must[string](t)(testOp().Summary()) + "uses: 5\nvalid for: 1h0m0s\nscope: \"s\\n1\"\n"
	if got != want {
		t.Errorf("summary =\n%s\nwant\n%s", got, want)
	}
	if _, err := (approval.Request{}).Summary(); !errors.Is(err, approval.ErrInvalidOperation) {
		t.Errorf("error = %v", err)
	}
}

func TestStaleVoteIsRecorded(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	sink := &audit.MemorySink{}
	m := newManager(t, approval.NewMemoryStore(), approval.WithRecorder(audit.New(sink)))
	r := must[approval.Request](t)(m.Request(ctx, testOp(), testReq()))
	sink.Reset()
	v := yes("lena")
	v.Version = r.Version + 1
	if _, err := m.Decide(ctx, r.ID, v); !errors.Is(err, approval.ErrStaleVote) {
		t.Fatal(err)
	}
	want := []string{"approval.decide lena denied " + approval.ErrStaleVote.Error()}
	if got := summaries(sink.Events()); !slices.Equal(got, want) {
		t.Errorf("events = %q, want %q", got, want)
	}
}

// A row that the spending statement cannot read back is a refused use.
func TestCorruptUseIsRecorded(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	sink := &audit.MemorySink{}
	m := newManager(t, corruptStore{approval.NewMemoryStore()}, approval.WithRecorder(audit.New(sink)))
	r := must[approval.Request](t)(m.Request(ctx, testOp(), testReq()))
	must[approval.Request](t)(m.Decide(ctx, r.ID, yes("lena")))
	sink.Reset()
	if _, err := m.Consume(ctx, r.ID, testOp(), testReq()); !errors.Is(err, approval.ErrCorrupt) {
		t.Fatal(err)
	}
	want := []string{"approval.consume alice denied " + approval.ErrCorrupt.Error()}
	if got := summaries(sink.Events()); !slices.Equal(got, want) {
		t.Errorf("events = %q, want %q", got, want)
	}
}

type corruptStore struct{ approval.Store }

func (corruptStore) Consume(context.Context, approval.Consumption, approval.Hook) (approval.Request, bool, error) {
	return approval.Request{}, false, approval.ErrCorrupt
}
