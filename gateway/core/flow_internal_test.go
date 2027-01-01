package gateway

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"
)

// This calls authorize alone: no watcher has a decision to repeat, so only
// the step in authorize can notice the change.
func TestAuthorizeDecidesAgainAfterAChange(t *testing.T) {
	t.Parallel()
	for _, allowsAfter := range []bool{true, false} {
		var (
			g     *Gateway
			calls []bool
		)
		g, err := New(WithDecider(DeciderFunc(func(_ context.Context, _ Operation, first bool) (Verdict, error) {
			calls = append(calls, first)
			if first {
				g.Invalidate()
				return Verdict{Allow: true, Reason: "old"}, nil
			}
			return Verdict{Allow: allowsAfter, Reason: "new"}, nil
		})))
		if err != nil {
			t.Fatal(err)
		}
		f, ref := g.open(t.Context(), Identity{ID: "a"}, g.beginAttempt())
		if ref != nil {
			t.Fatal(ref)
		}
		d, ref := g.authorize(f, Operation{FlowID: f.id})
		g.close(f)
		if !slices.Equal(calls, []bool{true, false}) || (ref == nil) != allowsAfter || d.verdict.Reason != "new" {
			t.Errorf("allows after %v: calls %v, refusal %v, verdict %+v", allowsAfter, calls, ref, d.verdict)
		}
		if now, _ := g.changes(); allowsAfter && d.generation != now {
			t.Errorf("generation %d, want %d", d.generation, now)
		}
	}
}

// A decision that keeps being outdated is given up on.
func TestAuthorizeGivesUpUnderConstantChange(t *testing.T) {
	t.Parallel()
	var g *Gateway
	g, err := New(WithDecider(DeciderFunc(func(context.Context, Operation, bool) (Verdict, error) {
		g.Invalidate()
		return Verdict{Allow: true}, nil
	})))
	if err != nil {
		t.Fatal(err)
	}
	f, ref := g.open(t.Context(), Identity{ID: "a"}, g.beginAttempt())
	if ref != nil {
		t.Fatal(ref)
	}
	defer g.close(f)
	if _, ref := g.authorize(f, Operation{}); ref == nil || ref.code != "decision_unavailable" {
		t.Errorf("refusal %+v", ref)
	}
}

// With every turn taken, only the sweep deadline can end the wait.
func TestRedecisionWithoutATurnIsCut(t *testing.T) {
	t.Parallel()
	g, err := New(WithSweepDeadline(time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	f, ref := g.open(t.Context(), Identity{ID: "a"}, g.beginAttempt())
	if ref != nil {
		t.Fatal(ref)
	}
	defer g.close(f)
	slots := g.sweepSlots()
	for range cap(slots) {
		slots <- struct{}{}
	}
	if g.redecide(f, &decision{}) || !errors.Is(context.Cause(f.ctx), errRevoked) {
		t.Errorf("not cut: %v", context.Cause(f.ctx))
	}
}

// An inspected connection can outlive its identity by the moment its timer
// takes to fire: no new flow opens in it.
func TestOpenRefusesAnExpiredIdentity(t *testing.T) {
	t.Parallel()
	g, err := New()
	if err != nil {
		t.Fatal(err)
	}
	f, ref := g.open(t.Context(), Identity{ID: "a", ExpiresAt: time.Now().Add(-time.Second)}, nil)
	if f != nil || ref == nil || ref.code != "identity_expired" {
		t.Errorf("flow %v, refusal %+v", f, ref)
	}
}
