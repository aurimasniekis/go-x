package approval_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/approval/core"
	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/clock"
)

var errBoom = errors.New("boom")

func resolver(_ context.Context, actor, _ string, _ approval.Operation) (bool, error) {
	return slices.Contains([]string{"alice", "lena", "liam"}, actor), nil
}

func testOp() approval.Operation {
	return approval.Operation{
		Requester: "alice", Action: "deploy", Resource: "service/api",
		Parameters: map[string]any{"replicas": 3},
	}
}

func testReq() approval.Requirement {
	return approval.Requirement{Steps: []approval.Step{{Approvers: "leads", Count: 1}}}
}

func yes(actor string) approval.Vote { return approval.Vote{Actor: actor, Approve: true} }

func newClock() *clock.Fake { return clock.NewFake(time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)) }

func newManager(t *testing.T, store approval.Store, opts ...approval.Option) *approval.Manager {
	t.Helper()
	m, err := approval.New(store, resolver, opts...)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func must[T any](t *testing.T) func(T, error) T {
	t.Helper()
	return func(v T, err error) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

// failingSink records events, except the actions it is told to fail.
type failingSink struct {
	audit.MemorySink

	mu   sync.Mutex
	fail map[string]bool
}

func (s *failingSink) set(action string, fail bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fail == nil {
		s.fail = map[string]bool{}
	}
	s.fail[action] = fail
}

func (s *failingSink) failing(action string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.fail[action]
}

// plainSink has no transaction method.
type plainSink struct{ s *failingSink }

func (p plainSink) Write(ctx context.Context, e audit.Event) error {
	if p.s.failing(e.Action) {
		return errBoom
	}
	return p.s.Write(ctx, e)
}

func summaries(events []audit.Event) []string {
	var out []string
	for i := range events {
		e := &events[i]
		s := e.Action + " " + e.Actor.ID + " " + string(e.Outcome)
		if e.Reason != "" {
			s += " " + e.Reason
		}
		out = append(out, s)
	}
	return out
}
