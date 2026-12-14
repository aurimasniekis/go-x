package tgmarkdown

import (
	"fmt"
	"runtime"
	"runtime/debug"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/telegram"
)

// hostileBodies are inputs that froze the web renderer (ADR-0082) or are known to be expensive for Markdown parsers.
// Each must render to valid Telegram messages in roughly linear time. scale multiplies every repeat count (scale 32 is
// the size this test was first written with), so TestHostileInputs can compare the cost of two sizes of the same input.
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
		"many images":               strings.Repeat("![](spaceman://attachment/att_0123456789abcdefghijklmnop)", n(10000)),
		"surrogates and controls":   strings.Repeat("😀\x00\x1b\u2028\xff\xfe🇱🇹e\u0301", n(20000)),
		"long line":                 strings.Repeat("x", n(500000)),
		"setext headings":           strings.Repeat("a\n=\n", n(30000)),
		"reference definitions":     strings.Repeat("[a]: <", n(20000)),
	}
}

// The test renders every input at two sizes, hostileSmall and hostileLarge times the base size. Linear cost grows
// by their ratio (16), n log n a little more, quadratic cost by 256. The bound is loose: memory effects (caches, page
// faults, race and coverage instrumentation) make the large input cost several times more per byte than the small
// one, and each size is measured up to hostileAttempts times, keeping the best. Cost is the CPU time of the test's
// own OS thread (see cpuTime), not wall-clock time, which under -race on a busy runner varies by far more than the
// bound; each size is repeated until its batch is long enough to clear the CPU clock's resolution.
const (
	hostileSmall     = 1
	hostileLarge     = 16
	hostileGrowth    = 60
	hostileMinTime   = 5 * time.Millisecond  // below this a batch is noise
	hostileBatchTime = 10 * time.Millisecond // each size is repeated until its batch takes this long
	hostileMaxReps   = 1024                  // repeat limit, for inputs too small to be worth timing
	hostileMaxTime   = 60 * time.Second      // absolute limit for the large input: nothing here may take minutes
	hostileAttempts  = 3
)

// TestHostileInputs renders each hostile input at two sizes and checks that the cost grows about linearly. It
// compares sizes instead of using a fixed time budget, so a slow or busy machine does not fail it, and it runs
// the cases one at a time so that they do not compete for CPU. The collector is paused while it measures.
func TestHostileInputs(t *testing.T) { //nolint:paralleltest // timed: must not compete with parallel tests
	o := Options{}
	// Garbage collection would add its cost to whichever run it lands in, so it is paused while measuring and run
	// before each timed render instead.
	defer debug.SetGCPercent(debug.SetGCPercent(-1))
	small, large := hostileBodies(hostileSmall), hostileBodies(hostileLarge)
	for name := range small {
		t.Run(name, func(t *testing.T) {
			runtime.LockOSThread() // per subtest: each runs in its own goroutine; see cpuTime
			defer runtime.UnlockOSThread()
			check := func(m Message) {
				if err := validateMessage(m, o); err != nil {
					t.Fatal(err)
				}
				for _, p := range m.Parts {
					FromEntities(p.Text, p.Entities)
				}
			}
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
				check(m)
				return took
			}
			// A single render is too fast to time (the thread's CPU clock ticks about once per millisecond, and race
			// instrumentation adds jitter), so each size is rendered reps times, enough for the batch to clear the
			// floor by a wide margin.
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
				if bestLarge > hostileMaxTime {
					t.Fatalf("%dx input took %v (limit %v)", hostileLarge, bestLarge, hostileMaxTime)
				}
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
	var ents []telegram.MessageEntity
	for i := range 5000 {
		ents = append(ents, telegram.MessageEntity{Type: []string{"bold", "italic", "code", "pre", "blockquote", "text_link", "url"}[i%7], Offset: i * 7 % 90000, Length: i%13 + 1, URL: "https://example.com"})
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
