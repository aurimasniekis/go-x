package revisions_test

import (
	"slices"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/policy/revisions"
)

func wantDone(tb testing.TB, c revisions.Convergence, done, expired bool) {
	tb.Helper()
	if c.Done() != done || c.Expired() != expired {
		tb.Fatalf("Done = %t, Expired = %t; want %t, %t (%+v)", c.Done(), c.Expired(), done, expired, c)
	}
}

// A follower that loses its reports can still load, and so confirm the old
// revision, until the activation: it is silent only a maximum age after that.
func TestSilentOnlyAfterActivation(t *testing.T) {
	t.Parallel()
	s, _, clk := newFollowed(t)
	first := publish(t, s, "rules", "v1")
	report(t, s, serving("a", first)) // MaxAge of a minute
	clk.Advance(55 * time.Second)     // it still loads, its reports are lost
	second := publish(t, s, "rules", "v2")
	for _, step := range []time.Duration{6 * time.Second, 54 * time.Second} { // up to the maximum age
		clk.Advance(step)
		c := wantGroups(t, s, "rules", second.Sequence, groups{behind: "a"})
		wantDone(t, c, false, false)
	}
	clk.Advance(time.Millisecond)
	c := wantGroups(t, s, "rules", second.Sequence, groups{silent: "a"})
	wantDone(t, c, false, true)
}

// Done counts what silent followers said last, until they are forgotten.
func TestDoneAndSilentFollowers(t *testing.T) {
	t.Parallel()
	s, _, clk := newFollowed(t)
	first := publish(t, s, "rules", "v1")
	second := publish(t, s, "rules", "v2")
	busy := serving("busy", second)
	busy.Pending = 3
	report(t, s, busy)
	report(t, s, serving("new", second))

	c := wantGroups(t, s, "rules", second.Sequence, groups{applied: "new", behind: "busy"})
	wantDone(t, c, false, false) // open work of a follower that is heard of

	clk.Advance(2 * time.Minute)
	c = wantGroups(t, s, "rules", second.Sequence, groups{silent: "busy,new"})
	wantDone(t, c, false, true) // its work may still run

	busy.Pending = 0
	report(t, s, busy)
	c = wantGroups(t, s, "rules", second.Sequence, groups{applied: "busy", silent: "new"})
	wantDone(t, c, true, true) // new is silent, and had applied

	report(t, s, serving("old", first))
	clk.Advance(2 * time.Minute)
	c = wantGroups(t, s, "rules", second.Sequence, groups{silent: "busy,new,old"})
	wantDone(t, c, false, true) // old never said that it applied
	if err := s.Forget(t.Context(), "rules", "old"); err != nil {
		t.Fatal(err)
	}
	c = wantGroups(t, s, "rules", second.Sequence, groups{silent: "busy,new"})
	wantDone(t, c, true, true)
}

// Right after an activation, a follower that confirmed it and then missed a
// report is listed as behind, and its report still counts.
func TestDoneStaleReport(t *testing.T) {
	t.Parallel()
	s, _, clk := newFollowed(t)
	head := publish(t, s, "rules", "v1")
	brief := serving("a", head)
	brief.MaxAge = time.Second
	clk.Advance(-2 * time.Second) // the report is older than the maximum age
	report(t, s, brief)
	clk.Advance(2 * time.Second) // the activation is not
	c := wantGroups(t, s, "rules", head.Sequence, groups{behind: "a"})
	wantDone(t, c, true, true)
}

// Without a follower to say so, nothing is done.
func TestDoneNeedsEvidence(t *testing.T) {
	t.Parallel()
	s, _, clk := newFollowed(t, revisions.WithMaxFollowers(2))
	var zero revisions.Convergence
	wantDone(t, zero, false, false)
	head := publish(t, s, "rules", "v1")
	c := wantGroups(t, s, "rules", head.Sequence, groups{})
	wantDone(t, c, false, false)

	report(t, s, serving("a", head))
	c = wantGroups(t, s, "rules", head.Sequence, groups{applied: "a"})
	wantDone(t, c, true, true)
	if c.LimitReached {
		t.Fatal("limit reached with one of two")
	}

	// A full name can hide a follower whose report was refused.
	report(t, s, serving("b", head))
	c = wantGroups(t, s, "rules", head.Sequence, groups{applied: "a,b"})
	wantDone(t, c, false, false)
	if !c.LimitReached {
		t.Fatal("limit not reported")
	}
	clk.Advance(time.Hour)
	c = wantGroups(t, s, "rules", head.Sequence, groups{silent: "a,b"})
	wantDone(t, c, false, false)
}

func TestMissing(t *testing.T) {
	t.Parallel()
	s, _, clk := newFollowed(t)
	head := publish(t, s, "rules", "v1")
	report(t, s, serving("a", head))
	report(t, s, serving("b", head))
	clk.Advance(time.Hour)
	report(t, s, serving("a", head))
	c := wantGroups(t, s, "rules", head.Sequence, groups{applied: "a", silent: "b"})
	if got := c.Missing("d", "b", "a", "c"); !slices.Equal(got, []string{"d", "c"}) {
		t.Fatalf("missing %q", got)
	}
	if got := c.Missing("a", "b"); got != nil {
		t.Fatalf("missing %q", got)
	}
	var zero revisions.Convergence
	if got := zero.Missing("a"); !slices.Equal(got, []string{"a"}) {
		t.Fatalf("missing %q", got)
	}
}

// What a follower says failed is stored without control characters.
func TestReportErrorIsPrintable(t *testing.T) {
	t.Parallel()
	s, _, _ := newFollowed(t)
	head := publish(t, s, "rules", "v1")
	f := serving("a", head)
	f.Error = "x\r\n\tforged\x00\x1b[2J\xc2\x85é" // the pair is U+0085, a C1 control
	report(t, s, f)
	c := wantGroups(t, s, "rules", head.Sequence, groups{applied: "a"})
	if got, want := c.Applied[0].Error, "x   forged  [2J é"; got != want {
		t.Fatalf("stored %q, want %q", got, want)
	}
}
