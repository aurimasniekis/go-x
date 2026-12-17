package transcript_test

import (
	"fmt"
	"strings"
	"testing/fstest"

	"github.com/aurimasniekis/go-x/claude/transcript"
)

// Find locates a session's transcript inside a Claude Code config
// directory. Pass the project key (settings.ProjectKey) when it is known;
// an empty key searches every project.
func ExampleFind() {
	// In real code: fsys := os.DirFS(configDir).
	fsys := fstest.MapFS{
		"projects/-srv-app/3f2a.jsonl": {Data: []byte("{}\n")},
	}
	path, err := transcript.Find(fsys, "", "3f2a")
	fmt.Println(path, err)
	// Output: projects/-srv-app/3f2a.jsonl <nil>
}

// A Scanner reads complete lines only, so its Offset can be stored and
// used to continue after Claude Code appended more records.
func ExampleScanner() {
	data := `{"type":"user","uuid":"1","message":{"role":"user","content":"hi"}}
{"type":"assistant","uuid":"2","message":{"role":"assistant","content":[{"type":"text","text":"hello"}]}}
{"type":"assistant","uuid":"3"`
	s := transcript.NewScanner(strings.NewReader(data), 0)
	for rec, err := range s.All() {
		if err != nil {
			fmt.Println("read failed:", err)
			return
		}
		fmt.Println(rec.Type, rec.Message.Text())
	}
	// The unfinished third line is not consumed; resume from here later.
	fmt.Println("offset", s.Offset(), "of", len(data))
	// Output:
	// user hi
	// assistant hello
	// offset 174 of 204
}

// SumUsage counts the last usage of every message, because a message
// that streams appears in the transcript several times.
func ExampleSumUsage() {
	data := `{"message":{"id":"m1","model":"model-a","usage":{"input_tokens":10,"output_tokens":1}}}
{"message":{"id":"m1","model":"model-a","usage":{"input_tokens":10,"output_tokens":25}}}
{"message":{"id":"m2","model":"model-a","usage":{"input_tokens":4,"output_tokens":6}},"totalCostUSD":0.02}
`
	usage, err := transcript.SumUsage(transcript.NewScanner(strings.NewReader(data), 0).All())
	if err != nil {
		fmt.Println(err)
		return
	}
	c := usage.Models["model-a"]
	fmt.Println("input", c.Input, "output", c.Output, "cost", *usage.CostUSD)
	// Output: input 14 output 31 cost 0.02
}

// A cost-state record carries Claude's own per-model totals. They are
// reported apart from the tokens folded from the messages.
func ExampleUsage_reported() {
	data := `{"message":{"id":"m1","model":"model-a","usage":{"input_tokens":10,"output_tokens":5}}}
{"type":"cost-state","totalCostUSD":0.5,"modelUsage":{"model-a":{"inputTokens":12,"outputTokens":6,"thinkingTokens":2,"costUSD":0.5}},"hasUnknownModelCost":false}
`
	usage, err := transcript.SumUsage(transcript.NewScanner(strings.NewReader(data), 0).All())
	if err != nil {
		fmt.Println(err)
		return
	}
	r := usage.Reported["model-a"]
	fmt.Println("folded input", usage.Models["model-a"].Input, "reported input", r.Tokens.Input, "thinking", r.Thinking, "cost", r.CostUSD)
	// Output: folded input 10 reported input 12 thinking 2 cost 0.5
}

// A LimitTracker turns records into the limit currently in effect.
// State and Restore carry it across a restart, next to the scanner offset.
func ExampleLimitTracker() {
	data := `{"type":"assistant","timestamp":"2026-01-02T10:00:00Z","message":{"role":"assistant","usage":{"output_tokens":5}}}
{"type":"assistant","timestamp":"2026-01-02T10:05:00Z","isApiErrorMessage":true,"apiError":"usage_limit_reached","rateLimitType":"five_hour","resetsAt":1767394800}
`
	var tracker transcript.LimitTracker
	if err := tracker.Scan(transcript.NewScanner(strings.NewReader(data), 0).All()); err != nil {
		fmt.Println(err)
		return
	}
	if l, ok := tracker.Limit(); ok {
		fmt.Println(l.Kind, "resets", l.ResetsAt.UTC().Format("2006-01-02 15:04"))
	}

	var after transcript.LimitTracker // for example in a restarted process
	after.Restore(tracker.State())
	_, ok := after.Limit()
	fmt.Println("restored", ok)
	// Output:
	// five_hour resets 2026-01-02 23:00
	// restored true
}

// Classify lets an application recognize limits that Claude Code does not
// mark itself, such as a message from an API gateway.
func ExampleLimitTracker_classify() {
	data := `{"type":"assistant","timestamp":"2026-01-02T10:05:00Z","message":{"role":"assistant","content":"Gateway quota exhausted (429)"}}
`
	tracker := transcript.LimitTracker{
		Classify: func(r transcript.Record) (string, bool) {
			if r.Message != nil && strings.Contains(r.Message.Text(), "(429)") {
				return "gateway", true
			}
			return "", false
		},
	}
	_ = tracker.Scan(transcript.NewScanner(strings.NewReader(data), 0).All())
	l, ok := tracker.Limit()
	fmt.Println(l.Kind, ok)
	// Output: gateway true
}
