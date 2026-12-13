package transcript_test

import (
	"errors"
	"iter"
	"testing"

	"github.com/aurimasniekis/go-x/claude/transcript"
)

func TestSumUsage(t *testing.T) {
	t.Parallel()
	u, err := transcript.SumUsage(transcript.NewScanner(fixture(t, "usage.jsonl"), 0).All())
	if err != nil {
		t.Fatal(err)
	}
	// msg_1 streamed twice: only its last usage counts.
	a := u.Models["model-a"]
	want := transcript.TokenCounts{Input: 100, Output: 40, CacheCreation: 50, CacheRead: 10}
	if a != want {
		t.Fatalf("model-a = %+v, want %+v", a, want)
	}
	b := u.Models["model-b"]
	if b.Input != 20 || b.Output != 5 || b.CacheRead != 150 {
		t.Fatalf("model-b = %+v", b)
	}
	if u.CostUSD == nil || *u.CostUSD != 0.0123 || u.UnknownModelCost {
		t.Fatalf("cost = %v unknown %v", u.CostUSD, u.UnknownModelCost)
	}
	if got := u.Total().Total(); got != 100+40+50+10+20+5+150 {
		t.Fatalf("Total = %d", got)
	}
}

func TestSumUsageEdgeCases(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		data      string
		wantModel string
		wantOut   int64
		wantCost  bool
		wantUnk   bool
	}{
		{
			name:      "no id counts every record",
			data:      lines(`{"message":{"model":"m","usage":{"output_tokens":3}}}`, `{"message":{"model":"m","usage":{"output_tokens":4}}}`),
			wantModel: "m", wantOut: 7,
		},
		{
			name:      "no model is counted under empty name",
			data:      lines(`{"message":{"id":"x","usage":{"output_tokens":2}}}`),
			wantModel: "", wantOut: 2,
		},
		{
			name:      "unknown model cost flag and last cost wins",
			data:      lines(`{"totalCostUSD":1.5}`, `{"totalCostUSD":2.5,"unknownModelCost":true}`),
			wantModel: "m", wantOut: 0, wantCost: true, wantUnk: true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			u, err := transcript.SumUsage(scanSeq(t, tc.data))
			if err != nil {
				t.Fatal(err)
			}
			if got := u.Models[tc.wantModel].Output; got != tc.wantOut {
				t.Fatalf("output = %d, want %d", got, tc.wantOut)
			}
			if (u.CostUSD != nil) != tc.wantCost || u.UnknownModelCost != tc.wantUnk {
				t.Fatalf("cost %v unknown %v", u.CostUSD, u.UnknownModelCost)
			}
			if tc.wantCost && *u.CostUSD != 2.5 {
				t.Fatalf("cost = %v, want 2.5", *u.CostUSD)
			}
		})
	}
}

func TestSumUsageError(t *testing.T) {
	t.Parallel()
	boom := errors.New("boom")
	seq := func(yield func(transcript.Record, error) bool) {
		r := transcript.Record{Message: &transcript.Message{ID: "a", Model: "m", Usage: &transcript.TokenCounts{Output: 9}}}
		if yield(r, nil) {
			yield(transcript.Record{}, boom)
		}
	}
	u, err := transcript.SumUsage(seq)
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	if u.Models["m"].Output != 9 {
		t.Fatalf("partial usage = %+v", u.Models)
	}
}

func scanSeq(t *testing.T, data string) iter.Seq2[transcript.Record, error] {
	t.Helper()
	return transcript.NewScanner(stringReader(data), 0).All()
}
