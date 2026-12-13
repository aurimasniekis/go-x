package transcript_test

import (
	"testing"

	"github.com/aurimasniekis/go-x/claude/transcript"
)

func TestUsageCounterAcrossScans(t *testing.T) {
	t.Parallel()
	first := `{"type":"assistant","message":{"id":"m1","role":"assistant","model":"model-a","usage":{"input_tokens":10,"output_tokens":1}}}`
	second := `{"type":"assistant","message":{"id":"m1","role":"assistant","model":"model-a","usage":{"input_tokens":10,"output_tokens":7}}}`
	data := lines(first, second)
	var c transcript.UsageCounter
	s := transcript.NewScanner(stringReader(data), 0, transcript.WithMaxBytes(1))
	for range 3 { // one record per scan
		if err := c.Scan(s.All()); err != nil {
			t.Fatal(err)
		}
	}
	if s.Offset() != int64(len(data)) {
		t.Fatalf("offset %d, want %d", s.Offset(), len(data))
	}
	got := c.Usage().Models["model-a"]
	want := transcript.TokenCounts{Input: 10, Output: 7}
	if got != want {
		t.Fatalf("model-a = %+v, want %+v", got, want)
	}
	whole, err := transcript.SumUsage(transcript.NewScanner(stringReader(data), 0).All())
	if err != nil {
		t.Fatal(err)
	}
	if whole.Models["model-a"] != want {
		t.Fatalf("whole = %+v", whole.Models["model-a"])
	}
}

func TestUsageCounterIgnoresZeroUsage(t *testing.T) {
	t.Parallel()
	var c transcript.UsageCounter
	if err := c.Scan(transcript.NewScanner(stringReader(lines(zeroUse)), 0).All()); err != nil {
		t.Fatal(err)
	}
	if n := len(c.Usage().Models); n != 0 {
		t.Fatalf("models = %d, want 0", n)
	}
}

func TestUsageCounterSnapshotIsIndependent(t *testing.T) {
	t.Parallel()
	var c transcript.UsageCounter
	c.Feed(transcript.Record{Message: &transcript.Message{ID: "a", Model: "m", Usage: &transcript.TokenCounts{Input: 1}}})
	u := c.Usage()
	u.Models["m"] = transcript.TokenCounts{}
	if c.Usage().Models["m"].Input != 1 {
		t.Fatal("Usage shares state with the counter")
	}
}
