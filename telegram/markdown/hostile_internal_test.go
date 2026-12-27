package markdown

import (
	"fmt"
	"os"
	"runtime"
	"runtime/debug"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/telegram/bot"
)

// The hostile-input tests check by default that every input renders validly, with no timing comparison: by time
// only against generous absolute limits (TestHostileInputs), and against regressions to superlinear cost by counting
// work (TestHostileAllocations). Comparing the cost of two sizes (TestHostileGrowth) is not reliable on shared,
// loaded CI runners, so it is opt-in with the environment variable GOX_TIMING_TESTS=1 and never runs under the race
// detector:
//
//	GOX_TIMING_TESTS=1 go test -run TestHostileGrowth ./telegram/markdown

// hostileBodies are inputs that froze the web renderer (ADR-0082) or are known to be expensive for Markdown parsers.
// Each must render to valid Telegram messages in roughly linear time. scale multiplies every repeat count (scale 32 is
// the size this test was first written with), so TestHostileGrowth can compare the cost of two sizes of the same input.
func hostileBodies(scale int) map[string]string {
	n := func(x int) int { return max(x*scale/32, 1) }
	lines := func(count int, f func(i int) string) string {
		var b strings.Builder
		for i := range n(count) {
			b.WriteString(f(i))
			b.WriteByte('\n')
		}
		return b.String()
	}
	return map[string]string{
		"nested lists by markers": strings.Repeat("- ", n(2000)) + "x",
		// The input size is quadratic in the nesting depth, so it does not grow with scale.
		"nested lists by indent":    lines(32000/scale, func(i int) string { return strings.Repeat(" ", i*2) + "- x" }),
		"nested quotes":             strings.Repeat(">", n(5000)) + " x",
		"nested quotes per line":    lines(3000, func(i int) string { return strings.Repeat("> ", i%40) + "x" }),
		"unmatched emphasis":        strings.Repeat("*a ", n(64000)),
		"unmatched emphasis lines":  strings.Repeat("*a\n", n(64000)),
		"unmatched underscores":     strings.Repeat("_a", n(60000)),
		"unmatched strike":          strings.Repeat("~~a ", n(30000)),
		"nested emphasis":           strings.Repeat("**", n(5000)) + "x" + strings.Repeat("**", n(5000)),
		"unclosed links":            strings.Repeat("[a](", n(30000)),
		"unclosed links paragraphs": strings.Repeat(strings.Repeat("[a](", n(250))+"\n\n", 120),
		"brackets":                  strings.Repeat("[", n(50000)) + strings.Repeat("]", n(50000)),
		"nested images":             strings.Repeat("![", n(20000)) + "x" + strings.Repeat("](u)", n(20000)),
		"backtick runs":             lines(400, func(i int) string { return strings.Repeat("`", i%50+1) + " a" }),
		"unclosed details":          strings.Repeat("<details><summary>s</summary>\n\n", n(3000)),
		"html comments":             strings.Repeat("<!-- a ", n(20000)),
		"html attributes":           "<a " + strings.Repeat(`b="c" `, n(20000)),
		"character references":      strings.Repeat("&amp;&#x1F600;&#0;&#xD800;&bogus;", n(10000)),
		"huge body":                 strings.Repeat("word ", n(400000)),
		"huge table columns":        "|" + strings.Repeat(" a |", n(2000)) + "\n|" + strings.Repeat("-|", n(2000)) + "\n" + strings.Repeat("|"+strings.Repeat(" b |", n(2000))+"\n", 20),
		"huge table rows":           "| a | b |\n|-|-|\n" + strings.Repeat("| x | y |\n", n(20000)),
		"many footnotes":            lines(4000, func(i int) string { return fmt.Sprintf("x[^%d]\n\n[^%d]: n", i, i) }),
		"many fences":               strings.Repeat("```\n", n(30000)),
		"many code blocks":          strings.Repeat("```mermaid\ngraph TD\n```\n", n(5000)),
		"many links":                strings.Repeat("[javascript](javascript:alert(1)) [tg](tg://x) [ok](https://example.com) ", n(3000)),
		"many images":               strings.Repeat("![](app://attachment/att_0123456789abcdefghijklmnop)", n(10000)),
		"surrogates and controls":   strings.Repeat("😀\x00\x1b\u2028\xff\xfe🇱🇹e\u0301", n(20000)),
		"long line":                 strings.Repeat("x", n(500000)),
		"setext headings":           strings.Repeat("a\n=\n", n(30000)),
		"reference definitions":     strings.Repeat("[a]: <", n(20000)),
	}
}

// TestHostileInputs renders every input once at hostileBase and checks that the result is valid and that no input
// takes anywhere near minutes. The limits are absolute and generous: on a shared CI runner under -race and coverage
// the slowest input takes a few seconds, so they only catch a parser that hangs. Regressions that make the cost grow
// faster than the input are caught by TestHostileAllocations, which counts work instead of timing it, and by
// TestHostileGrowth, which compares sizes and only runs when GOX_TIMING_TESTS=1.
const (
	hostileBase       = 32               // the size every input is rendered at by default
	hostileInputLimit = 60 * time.Second // per input
	hostileSetLimit   = 5 * time.Minute  // for the whole set
)

func TestHostileInputs(t *testing.T) { //nolint:paralleltest // timed: must not compete with parallel tests
	o := Options{}
	bodies := hostileBodies(hostileBase)
	var total time.Duration
	for name, body := range bodies {
		t.Run(name, func(t *testing.T) {
			start := time.Now()
			m := Parse(body).Render(o)
			took := time.Since(start)
			total += took
			checkHostile(t, m, o)
			if took > hostileInputLimit {
				t.Fatalf("took %v (limit %v)", took, hostileInputLimit)
			}
		})
	}
	if total > hostileSetLimit {
		t.Fatalf("all inputs took %v (limit %v)", total, hostileSetLimit)
	}
}

// checkHostile checks that m is a valid message for o and that its entities convert back to Markdown.
func checkHostile(tb testing.TB, m Message, o Options) {
	tb.Helper()
	if err := validateMessage(m, o); err != nil {
		tb.Fatal(err)
	}
	for _, p := range m.Parts {
		FromEntities(p.Text, p.Entities)
	}
}

// allocatedBytes returns the bytes of heap memory allocated while f runs. Callers must not run in parallel with
// other tests, whose allocations would count too.
func allocatedBytes(f func()) uint64 {
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	f()
	runtime.ReadMemStats(&after)
	return after.TotalAlloc - before.TotalAlloc
}

// TestHostileAllocations guards the regressions fixed for unmatched emphasis lines and many footnotes by counting
// work, which unlike time does not depend on the machine. Merging text nodes pairwise copied the growing paragraph
// for every line: 16000 lines of "*a" allocated about 400 MiB, quadratic in the line count, where linear work
// allocates about 11 MiB (35 MiB under -race, whose sync.Pool drops entries at random).
func TestHostileAllocations(t *testing.T) { //nolint:paralleltest // counts the process's allocations
	t.Run("unmatched emphasis lines", func(t *testing.T) {
		const lines, limit = 40000, 512 << 20 // linear: ~30 MiB, ~90 MiB under -race; quadratic: ~2.5 GiB
		body := strings.Repeat("*a\n", lines)
		var m Message
		got := allocatedBytes(func() { m = Parse(body).Render(Options{}) })
		checkHostile(t, m, Options{})
		if got > limit {
			t.Fatalf("rendering %d lines allocated %d MiB (limit %d MiB)", lines, got>>20, limit>>20)
		}
	})
	for _, tc := range []struct {
		name, body string
		limit      uint64 // about five times what linear work allocates
	}{
		{"wide table with short rows", table(600, 600, "x"), 16 << 20},
		{"text between tags", strings.Repeat("x<b> ", 20000), 64 << 20},
		{"long destination of many links", "[a]: http://" + strings.Repeat("x", 60000) + "\n\n" + strings.Repeat("[a]\n\n", 12000), 96 << 20},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var m Message
			got := allocatedBytes(func() { m = Parse(tc.body).Render(Options{}) })
			checkHostile(t, m, Options{})
			if got > tc.limit {
				t.Fatalf("rendering %d bytes allocated %d MiB (limit %d MiB)", len(tc.body), got>>20, tc.limit>>20)
			}
			t.Logf("%d KiB", got>>10)
		})
	}
	t.Run("many footnotes", func(t *testing.T) {
		// goldmark is quadratic in footnote definitions, so Parse keeps Limits.Footnotes of them and escapes the rest.
		const defs = 4000
		var b strings.Builder
		for i := range defs {
			fmt.Fprintf(&b, "x[^%d]\n\n[^%d]: n\n", i, i)
		}
		doc := Parse(b.String())
		if got, want := len(doc.Footnotes), 256; got != want { // the default Limits.Footnotes
			t.Fatalf("%d definitions kept %d footnotes, want %d", defs, got, want)
		}
		checkHostile(t, doc.Render(Options{}), Options{})
	})
}

// TestHostileGrowth renders each hostile input at two sizes and checks that the cost grows about linearly. Timing
// ratios are not reliable on shared, loaded CI runners, so it only runs with GOX_TIMING_TESTS=1, and never under the
// race detector, whose instrumentation makes large inputs cost several times more per byte than small ones. Linear cost grows by the size ratio (16), n log n a little more, quadratic cost by 256. The bound is loose: memory
// effects (caches, page faults) make the large input cost more per byte than the small one, and each size is
// measured up to hostileAttempts times, keeping the best. Cost is the CPU time of the test's own OS thread (see
// cpuTime), not wall-clock time; each size is repeated until its batch is long enough to clear the CPU clock's
// resolution. The cases run one at a time so that they do not compete for CPU, and the collector is paused while
// they are measured.
const (
	hostileSmall     = 1
	hostileLarge     = 16
	hostileGrowth    = 60
	hostileMinTime   = 5 * time.Millisecond  // below this a batch is noise
	hostileBatchTime = 10 * time.Millisecond // each size is repeated until its batch takes this long
	hostileMaxReps   = 1024                  // repeat limit, for inputs too small to be worth timing
	hostileAttempts  = 3
)

func TestHostileGrowth(t *testing.T) { //nolint:paralleltest // timed: must not compete with parallel tests
	if os.Getenv("GOX_TIMING_TESTS") != "1" {
		t.Skip("timing comparison; set GOX_TIMING_TESTS=1 to run it")
	}
	if raceEnabled {
		t.Skip("timing comparison; not run under the race detector")
	}
	o := Options{}
	// Garbage collection would add its cost to whichever run it lands in, so it is paused while measuring and run
	// before each timed render instead.
	defer debug.SetGCPercent(debug.SetGCPercent(-1))
	small, large := hostileBodies(hostileSmall), hostileBodies(hostileLarge)
	for name := range small {
		t.Run(name, func(t *testing.T) {
			runtime.LockOSThread() // per subtest: each runs in its own goroutine; see cpuTime
			defer runtime.UnlockOSThread()
			// batch returns the CPU time of reps renders of body. A collection is run before the timed part, and
			// none is due inside it because the collector is paused.
			batch := func(body string, reps int) time.Duration {
				runtime.GC()
				start := cpuTime()
				var m Message
				for range reps {
					m = Parse(body).Render(o)
				}
				took := cpuTime() - start
				checkHostile(t, m, o)
				return took
			}
			// A single render is too fast to time (the thread's CPU clock ticks about once per millisecond), so each
			// size is rendered reps times, enough for the batch to clear the floor by a wide margin.
			calibrate := func(body string) int {
				reps := 1
				for reps < hostileMaxReps && batch(body, reps) < hostileBatchTime {
					reps *= 2
				}
				return reps
			}
			smallReps, largeReps := calibrate(small[name]), calibrate(large[name])
			bestSmall, bestLarge := time.Duration(1<<62), time.Duration(1<<62)
			for range hostileAttempts {
				smallBatch, largeBatch := batch(small[name], smallReps), batch(large[name], largeReps)
				if smallBatch < hostileMinTime || largeBatch < hostileMinTime {
					return // too fast to compare, even repeated hostileMaxReps times
				}
				bestSmall = min(bestSmall, smallBatch/time.Duration(smallReps))
				bestLarge = min(bestLarge, largeBatch/time.Duration(largeReps))
				if testing.Verbose() {
					t.Logf("%s: %dx%d small %v, %dx%d large %v", name, smallReps, hostileSmall, bestSmall, largeReps, hostileLarge, bestLarge)
				}
				if bestLarge <= hostileGrowth*bestSmall {
					return
				}
			}
			t.Fatalf("cost grows superlinearly: %dx input took %v, %dx took %v (ratio %.1f, linear is %d, limit %d)",
				hostileLarge, bestLarge, hostileSmall, bestSmall, float64(bestLarge)/float64(bestSmall), hostileLarge/hostileSmall, hostileGrowth)
		})
	}
}

// checkRich checks a rich message against the limits that Rich promises to keep.
func TestHostileMarkdownInbound(t *testing.T) {
	t.Parallel()
	text := strings.Repeat("a😀\n", 30000)
	var ents []bot.MessageEntity
	for i := range 5000 {
		ents = append(ents, bot.MessageEntity{Type: []string{"bold", "italic", "code", "pre", "blockquote", "text_link", "url"}[i%7], Offset: i * 7 % 90000, Length: i%13 + 1, URL: "https://example.com"})
	}
	start := time.Now()
	md := FromEntities(text, ents)
	if took := time.Since(start); took > 20*time.Second {
		t.Fatalf("took %v", took)
	}
	if md == "" {
		t.Fatal("empty")
	}
	Parse(md).Render(Options{})
}
