package diff3_test

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/llm/memory/internal/diff3"
)

func merge(tb testing.TB, o, a, b string) (string, bool) {
	tb.Helper()
	out, ok, err := diff3.Merge(tb.Context(), o, a, b, nil)
	if err != nil {
		tb.Fatalf("Merge: %v", err)
	}
	return out, ok
}

func match(tb testing.TB, a, b []int) []int {
	tb.Helper()
	m, err := diff3.Match(tb.Context(), a, b, nil)
	if err != nil {
		tb.Fatalf("Match: %v", err)
	}
	return m
}

// distinct returns n lines no other call with a different tag shares.
func distinct(tag string, n int) string {
	var sb strings.Builder
	for i := range n {
		fmt.Fprintf(&sb, "%s line %d\n", tag, i)
	}
	return sb.String()
}

// TestMergeBudget is the worst case: three versions that share no line
// make Myers' diff quadratic (about 80,000² steps here). The default budget
// stops it: the merge is reported as not clean after at most DefaultBudget
// counted steps. The check counts steps, not time, so it does not depend on
// the machine.
func TestMergeBudget(t *testing.T) {
	t.Parallel()
	const n = 80000
	o, a, b := distinct("o", n), distinct("a", n), distinct("b", n)
	budget := diff3.NewBudget(0)
	out, ok, err := diff3.Merge(t.Context(), o, a, b, budget)
	if err != nil || ok || out != "" {
		t.Fatalf("Merge = %d bytes, %v, %v; want not clean", len(out), ok, err)
	}
	if budget.Left() != 0 || budget.Used() > diff3.DefaultBudget {
		t.Fatalf("budget used %d, left %d; want it spent and at most %d", budget.Used(), budget.Left(), diff3.DefaultBudget)
	}
	ai := make([]int, n/2)
	bi := make([]int, n/2)
	for i := range ai {
		ai[i], bi[i] = i, -i-1
	}
	if _, err := diff3.Match(t.Context(), ai, bi, nil); !errors.Is(err, diff3.ErrBudget) {
		t.Fatalf("Match at the default budget: %v, want ErrBudget", err)
	}
	if _, err := diff3.Match(t.Context(), ai, bi, diff3.NewBudget(1000)); !errors.Is(err, diff3.ErrBudget) {
		t.Fatalf("Match over budget: %v, want ErrBudget", err)
	}
}

// TestBudgetShared: one budget bounds the total work of several merges, and
// the step count of a merge is deterministic.
func TestBudgetShared(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	o := distinct("o", 400)
	lines := strings.SplitAfter(o, "\n")
	for i := 0; i < 200; i += 2 {
		lines[i] = "head " + lines[i]
	}
	head := strings.Join(lines, "")
	mine := o + "appended\n"
	want := head + "appended\n"
	one := diff3.NewBudget(0)
	if got, ok, err := diff3.Merge(ctx, o, head, mine, one); err != nil || !ok || got != want {
		t.Fatalf("clean merge = %v, %v", ok, err)
	}
	u := one.Used()
	if u <= 0 {
		t.Fatalf("a merge with 100 changed lines used %d steps", u)
	}
	again := diff3.NewBudget(0)
	if _, _, _ = diff3.Merge(ctx, o, head, mine, again); again.Used() != u {
		t.Fatalf("second run used %d steps, first %d", again.Used(), u)
	}
	shared := diff3.NewBudget(u + u/2)
	if _, ok, err := diff3.Merge(ctx, o, head, mine, shared); err != nil || !ok {
		t.Fatalf("first merge on a shared budget: %v, %v", ok, err)
	}
	if _, ok, err := diff3.Merge(ctx, o, head, mine, shared); err != nil || ok {
		t.Fatalf("second merge past the shared budget: clean=%v, %v; want not clean", ok, err)
	}
	if shared.Left() != 0 {
		t.Fatalf("left = %d after running out", shared.Left())
	}
}

func TestMergeCanceled(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, _, err := diff3.Merge(ctx, "a\nb\n", "a\nB\n", "A\nb\n", nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("Merge with a canceled context: %v", err)
	}
	// A canceled context is noticed inside a long diff too.
	ctx, cancel = context.WithCancel(t.Context())
	cancel()
	ai, bi := make([]int, 5000), make([]int, 5000)
	for i := range ai {
		ai[i], bi[i] = i, -i-1
	}
	if _, err := diff3.Match(ctx, ai, bi, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("Match with a canceled context: %v", err)
	}
}

// TestMergeLargeNoteWithinBudget makes sure the budget does not refuse
// ordinary merges of a note at the default 1 MiB limit: many scattered,
// disjoint edits on both sides still merge cleanly.
func TestMergeLargeNoteWithinBudget(t *testing.T) {
	t.Parallel()
	const n = 120000
	base := make([]string, n)
	for i := range base {
		base[i] = fmt.Sprintf("%d\n", i)
	}
	a, b := slices.Clone(base), slices.Clone(base)
	for i := 0; i < n; i += n / 200 {
		a[i] = "A\n"
		b[i+n/400] = "B\n"
	}
	o := strings.Join(base, "")
	got, ok := merge(t, o, strings.Join(a, ""), strings.Join(b, ""))
	if !ok || strings.Count(got, "A\n") != 200 || strings.Count(got, "B\n") != 200 {
		t.Fatalf("large merge: clean %v, %d A, %d B", ok, strings.Count(got, "A\n"), strings.Count(got, "B\n"))
	}
}

func TestMerge(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		o, a, b string
		want    string
		clean   bool
	}{
		{"unchanged", "x\n", "x\n", "x\n", "x\n", true},
		{"only a", "x\ny\n", "x\nA\n", "x\ny\n", "x\nA\n", true},
		{"only b", "x\ny\n", "x\ny\n", "B\ny\n", "B\ny\n", true},
		{"same change", "x\n", "y\n", "y\n", "y\n", true},
		{"disjoint", "1\n2\n3\n4\n5\n", "one\n2\n3\n4\n5\n", "1\n2\n3\n4\nfive\n", "one\n2\n3\n4\nfive\n", true},
		{"appends conflict", "a\n", "a\nb\n", "a\nc\n", "", false},
		{"append and prepend", "m\n", "m\nend\n", "start\nm\n", "start\nm\nend\n", true},
		{"same line edited", "a\nb\nc\n", "a\nB1\nc\n", "a\nB2\nc\n", "", false},
		{"delete and edit elsewhere", "a\nb\nc\nd\n", "a\nc\nd\n", "a\nb\nc\nD\n", "a\nc\nD\n", true},
		{"no trailing newline", "a\nm\nb", "a\nm\nB", "A\nm\nb", "A\nm\nB", true},
		{"adjacent edits conflict", "a\nb", "a\nB", "A\nb", "", false},
		{"empty base inserts", "", "x\n", "y\n", "", false},
		{"empty base same", "", "x\n", "x\n", "x\n", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, clean := merge(t, tt.o, tt.a, tt.b)
			if clean != tt.clean || got != tt.want {
				t.Fatalf("Merge = %q, %v; want %q, %v", got, clean, tt.want, tt.clean)
			}
		})
	}
}

func TestMatchIsCommonSubsequence(t *testing.T) {
	t.Parallel()
	r := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // deterministic test data
	for range 500 {
		a := randSeq(r, r.IntN(40))
		b := randSeq(r, r.IntN(40))
		m := match(t, a, b)
		last := -1
		n := 0
		for i, j := range m {
			if j < 0 {
				continue
			}
			if j <= last || a[i] != b[j] {
				t.Fatalf("bad match %v for %v %v", m, a, b)
			}
			last = j
			n++
		}
		if want := lcsLen(a, b); n != want {
			t.Fatalf("match length %d, LCS %d for %v %v", n, want, a, b)
		}
	}
}

func randSeq(r *rand.Rand, n int) []int {
	s := make([]int, n)
	for i := range s {
		s[i] = r.IntN(4)
	}
	return s
}

func lcsLen(a, b []int) int {
	dp := make([][]int, len(a)+1)
	for i := range dp {
		dp[i] = make([]int, len(b)+1)
	}
	for i := range slices.Backward(a) {
		for j := range slices.Backward(b) {
			if a[i] == b[j] {
				dp[i][j] = dp[i+1][j+1] + 1
			} else {
				dp[i][j] = max(dp[i+1][j], dp[i][j+1])
			}
		}
	}
	return dp[0][0]
}

// TestMergeProperties checks that a merge with an unchanged side is the other
// side and that disjoint edits commute and keep every edited line.
func TestMergeProperties(t *testing.T) {
	t.Parallel()
	r := rand.New(rand.NewPCG(3, 4)) //nolint:gosec // deterministic test data
	for range 300 {
		base := make([]string, 10+r.IntN(20))
		for i := range base {
			base[i] = "line " + string(rune('a'+i%26)) + strings.Repeat("x", i) + "\n"
		}
		o := strings.Join(base, "")
		a := edit(r, base, 0, len(base)/2-1, "A")
		b := edit(r, base, len(base)/2+1, len(base), "B")
		if got, ok := merge(t, o, a, o); !ok || got != a {
			t.Fatalf("unchanged b: %q", got)
		}
		if got, ok := merge(t, o, o, b); !ok || got != b {
			t.Fatalf("unchanged a: %q", got)
		}
		ab, ok1 := merge(t, o, a, b)
		ba, ok2 := merge(t, o, b, a)
		if !ok1 || !ok2 || ab != ba {
			t.Fatalf("disjoint edits: %v %v\n%q\n%q", ok1, ok2, ab, ba)
		}
		for _, side := range []string{a, b} {
			for _, l := range diff3.Lines(side) {
				if !strings.Contains(o, l) && !strings.Contains(ab, l) {
					t.Fatalf("line %q lost in %q", l, ab)
				}
			}
		}
	}
}

func edit(r *rand.Rand, base []string, lo, hi int, tag string) string {
	out := append([]string(nil), base...)
	i := lo + r.IntN(max(1, hi-lo))
	switch r.IntN(3) {
	case 0:
		out[i] = tag + " changed\n"
	case 1:
		out = append(out[:i], out[i+1:]...)
	default:
		out = append(out[:i], append([]string{tag + " inserted\n"}, out[i:]...)...)
	}
	return strings.Join(out, "")
}

func FuzzMerge(f *testing.F) {
	f.Add("a\nb\nc\n", "a\nB\nc\n", "a\nb\nC\n")
	f.Add("", "x", "y")
	f.Fuzz(func(t *testing.T, o, a, b string) {
		got, clean := merge(t, o, a, b)
		if !clean {
			return
		}
		if a == o && got != b {
			t.Fatalf("unchanged a: got %q want %q", got, b)
		}
		if b == o && got != a {
			t.Fatalf("unchanged b: got %q want %q", got, a)
		}
		ba, ok := merge(t, o, b, a)
		if !ok || ba != got {
			t.Fatalf("not symmetric: %q vs %q (%v)", got, ba, ok)
		}
	})
}

func BenchmarkMerge(b *testing.B) {
	var sb strings.Builder
	for i := range 5000 {
		sb.WriteString("line ")
		sb.WriteString(strings.Repeat("y", i%50))
		sb.WriteString("\n")
	}
	o := sb.String()
	a := "head\n" + o
	c := o + "tail\n"
	for b.Loop() {
		if _, ok := merge(b, o, a, c); !ok {
			b.Fatal("conflict")
		}
	}
}
