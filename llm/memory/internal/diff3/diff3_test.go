package diff3_test

import (
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/llm/memory/internal/diff3"
)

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
			got, clean := diff3.Merge(tt.o, tt.a, tt.b)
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
		m := diff3.Match(a, b)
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
		if got, ok := diff3.Merge(o, a, o); !ok || got != a {
			t.Fatalf("unchanged b: %q", got)
		}
		if got, ok := diff3.Merge(o, o, b); !ok || got != b {
			t.Fatalf("unchanged a: %q", got)
		}
		ab, ok1 := diff3.Merge(o, a, b)
		ba, ok2 := diff3.Merge(o, b, a)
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
		got, clean := diff3.Merge(o, a, b)
		if !clean {
			return
		}
		if a == o && got != b {
			t.Fatalf("unchanged a: got %q want %q", got, b)
		}
		if b == o && got != a {
			t.Fatalf("unchanged b: got %q want %q", got, a)
		}
		ba, ok := diff3.Merge(o, b, a)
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
		if _, ok := diff3.Merge(o, a, c); !ok {
			b.Fatal("conflict")
		}
	}
}
