package transcript_test

import (
	"encoding/json"
	"math"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/claude/transcript"
)

func TestWithMaxLineHuge(t *testing.T) {
	t.Parallel()
	for _, n := range []int{math.MaxInt, math.MaxInt - 1} {
		s := transcript.NewScanner(stringReader(lines(`{"type":"user"}`)), 0, transcript.WithMaxLine(n))
		recs := scanAll(t, s)
		if len(recs) != 1 || s.Skipped() != 0 {
			t.Fatalf("maxLine %d: records %d skipped %d", n, len(recs), s.Skipped())
		}
	}
}

func TestMaxLineCRLFSameAsLF(t *testing.T) {
	t.Parallel()
	line := `{"type":"user"}` // 15 bytes
	for _, nl := range []string{"\n", "\r\n"} {
		s := transcript.NewScanner(stringReader(line+nl), 0, transcript.WithMaxLine(len(line)))
		if recs := scanAll(t, s); len(recs) != 1 || s.Skipped() != 0 {
			t.Fatalf("%q at the cap: records %d skipped %d", nl, len(recs), s.Skipped())
		}
		s = transcript.NewScanner(stringReader(line+nl), 0, transcript.WithMaxLine(len(line)-1))
		if recs := scanAll(t, s); len(recs) != 0 || s.Skipped() != 1 {
			t.Fatalf("%q over the cap: records %d skipped %d", nl, len(recs), s.Skipped())
		}
	}
}

func TestUsageCounterStateRestore(t *testing.T) {
	t.Parallel()
	first := `{"type":"assistant","totalCostUSD":1.5,"message":{"id":"m1","role":"assistant","model":"a","usage":{"input_tokens":10,"output_tokens":5}}}`
	second := `{"type":"assistant","unknownModelCost":true,"message":{"id":"m1","role":"assistant","model":"a","usage":{"input_tokens":10,"output_tokens":9}}}`
	anon := `{"type":"assistant","message":{"role":"assistant","model":"b","usage":{"input_tokens":2}}}`
	data := lines(first, anon, second)
	var before transcript.UsageCounter
	s := transcript.NewScanner(stringReader(data), 0, transcript.WithMaxBytes(1))
	_ = before.Scan(s.All())
	_ = before.Scan(s.All())
	blob, err := json.Marshal(before.State())
	if err != nil {
		t.Fatal(err)
	}
	var st transcript.UsageState
	if err := json.Unmarshal(blob, &st); err != nil {
		t.Fatal(err)
	}
	var after transcript.UsageCounter
	after.Restore(st)
	s2 := transcript.NewScanner(stringReader(data), s.Offset())
	if err := after.Scan(s2.All()); err != nil {
		t.Fatal(err)
	}
	whole, _ := transcript.SumUsage(transcript.NewScanner(stringReader(data), 0).All())
	got := after.Usage()
	if got.Models["a"] != whole.Models["a"] || got.Models["a"].Output != 9 || got.Models["b"].Input != 2 {
		t.Fatalf("restored = %+v, whole = %+v", got.Models, whole.Models)
	}
	if got.CostUSD == nil || *got.CostUSD != 1.5 || !got.UnknownModelCost {
		t.Fatalf("cost/unknown lost: %+v", got)
	}
	// State shares nothing with the counter.
	st2 := after.State()
	st2.Anonymous["b"] = transcript.TokenCounts{}
	*st2.CostUSD = 99
	if after.Usage().Models["b"].Input != 2 || *after.Usage().CostUSD != 1.5 {
		t.Fatal("State shares memory with the counter")
	}
}

func TestLenientDecoding(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		line string
		want func(transcript.Record) bool
	}{
		{"origin string", `{"type":"user","origin":"auto-continuation"}`, func(r transcript.Record) bool { return r.Origin != nil && r.Origin.Kind == "auto-continuation" }},
		{"origin number", `{"type":"user","origin":5}`, func(r transcript.Record) bool { return r.Origin == nil && r.Type == "user" }},
		{"float token count", `{"message":{"usage":{"output_tokens":5.0}}}`, func(r transcript.Record) bool { return r.Message.Usage.Output == 5 }},
		{"fraction token count", `{"message":{"usage":{"output_tokens":5.5,"input_tokens":"x"}}}`, func(r transcript.Record) bool { return r.Message.Usage.Output == 5 && r.Message.Usage.Input == 0 }},
		{"message string", `{"type":"user","message":"hi"}`, func(r transcript.Record) bool { return r.Message == nil && r.Type == "user" }},
		{"usage string", `{"message":{"id":"m","usage":"none"}}`, func(r transcript.Record) bool { return r.Message.ID == "m" && r.Message.Usage == nil }},
		{"typed junk", `{"type":7,"uuid":true,"isApiErrorMessage":"yes","totalCostUSD":"x","sessionId":"s"}`, func(r transcript.Record) bool {
			return r.Type == "" && r.SessionID == "s" && !r.IsAPIErrorMessage && r.CostUSD == nil
		}},
		{"cost null", `{"totalCostUSD":null}`, func(r transcript.Record) bool { return r.CostUSD == nil }},
		{"cost zero", `{"totalCostUSD":0}`, func(r transcript.Record) bool { return r.CostUSD != nil && *r.CostUSD == 0 }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := transcript.NewScanner(stringReader(lines(tt.line)), 0)
			recs := scanAll(t, s)
			if len(recs) != 1 || s.Skipped() != 0 || !tt.want(recs[0]) {
				t.Fatalf("records %d skipped %d: %+v", len(recs), s.Skipped(), recs)
			}
		})
	}
}

func TestNullAndNonObjectSkipped(t *testing.T) {
	t.Parallel()
	s := transcript.NewScanner(stringReader(lines("null", "5", `"s"`, "[1]")), 0)
	if recs := scanAll(t, s); len(recs) != 0 || s.Skipped() != 4 {
		t.Fatalf("records %d skipped %d", len(recs), s.Skipped())
	}
}

func TestLimitDoesNotShareTimePointers(t *testing.T) {
	t.Parallel()
	rec := transcript.Record{APIError: "usage_limit_reached", ResetsAt: new(time.Unix(1000, 0).UTC())}
	var tr transcript.LimitTracker
	tr.Feed(rec)
	*rec.ResetsAt = time.Unix(5, 0)
	l, _ := tr.Limit()
	if l.ResetsAt.Unix() != 1000 {
		t.Fatal("tracker shares the record's pointer")
	}
	*l.ResetsAt = time.Unix(6, 0)
	st := tr.State()
	if st.Limit.ResetsAt.Unix() != 1000 {
		t.Fatal("Limit shares the tracker's pointer")
	}
	*st.Limit.ResetsAt = time.Unix(7, 0)
	if l2, _ := tr.Limit(); l2.ResetsAt.Unix() != 1000 {
		t.Fatal("State shares the tracker's pointer")
	}
	var other transcript.LimitTracker
	other.Restore(st)
	*st.Limit.ResetsAt = time.Unix(8, 0)
	if l3, _ := other.Limit(); l3.ResetsAt.Unix() != 7 {
		t.Fatal("Restore shares the state's pointer")
	}
}
