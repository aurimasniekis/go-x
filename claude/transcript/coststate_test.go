package transcript_test

import (
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/claude/transcript"
)

const costStateLine = `{"type":"cost-state","sessionId":"00000000-0000-4000-8000-000000000001","totalCostUSD":0.017688999999999996,"totalAPIDuration":51,"totalAPIDurationWithoutRetries":26,"totalToolDuration":42,"totalLinesAdded":3,"totalLinesRemoved":0,"totalDuration":6849,"startTime":1797494934606,"modelUsage":{"claude-sonnet-5-5":{"inputTokens":7000,"outputTokens":350,"thinkingTokens":0,"cacheReadInputTokens":140,"cacheCreationInputTokens":70,"costUSD":0.017688999999999996}},"hasUnknownModelCost":false}`

func firstRecord(t *testing.T, line string) transcript.Record {
	t.Helper()
	for r, err := range transcript.NewScanner(strings.NewReader(line+"\n"), 0).All() {
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	t.Fatal("no record")
	return transcript.Record{}
}

func TestCostStateFixture(t *testing.T) {
	t.Parallel()
	u, err := transcript.SumUsage(transcript.NewScanner(fixture(t, "cost-state.jsonl"), 0).All())
	if err != nil {
		t.Fatal(err)
	}
	if u.CostUSD == nil || *u.CostUSD != 0.017688999999999996 || u.UnknownModelCost {
		t.Fatalf("cost %v unknown %v", u.CostUSD, u.UnknownModelCost)
	}
	folded := transcript.TokenCounts{Input: 6000, Output: 300, CacheCreation: 50, CacheRead: 100}
	if got := u.Models["claude-sonnet-5-5"]; got != folded {
		t.Fatalf("folded = %+v, want %+v", got, folded)
	}
	want := transcript.ModelUsage{
		Tokens:  transcript.TokenCounts{Input: 7000, Output: 350, CacheCreation: 70, CacheRead: 140},
		CostUSD: 0.017688999999999996,
	}
	if len(u.Reported) != 1 || u.Reported["claude-sonnet-5-5"] != want {
		t.Fatalf("reported = %+v, want %+v", u.Reported, want)
	}
}

func TestCostStateUnknownModelCost(t *testing.T) {
	t.Parallel()
	for name, line := range map[string]string{
		"new name": strings.Replace(costStateLine, `"hasUnknownModelCost":false`, `"hasUnknownModelCost":true`, 1),
		"old name": strings.Replace(costStateLine, `"hasUnknownModelCost":false`, `"unknownModelCost":true`, 1),
		"false":    costStateLine,
	} {
		r := firstRecord(t, line)
		if want := name != "false"; r.UnknownModelCost != want {
			t.Errorf("%s: UnknownModelCost = %v, want %v", name, r.UnknownModelCost, want)
		}
	}
}

func TestCostStateWrongTypes(t *testing.T) {
	t.Parallel()
	line := `{"type":"cost-state","modelUsage":{"a":{"inputTokens":"x","outputTokens":5,"thinkingTokens":[1],"cacheReadInputTokens":null,"cacheCreationInputTokens":-3,"costUSD":"1.5"},"b":7}}`
	r := firstRecord(t, line)
	if got := r.ModelUsage["a"]; got != (transcript.ModelUsage{Tokens: transcript.TokenCounts{Output: 5}}) {
		t.Fatalf("a = %+v", got)
	}
	if got, ok := r.ModelUsage["b"]; !ok || got != (transcript.ModelUsage{}) {
		t.Fatalf("b = %+v, %v", got, ok)
	}
	for _, l := range []string{`{"type":"cost-state","modelUsage":"x"}`, `{"type":"cost-state","modelUsage":[]}`, `{"type":"cost-state","modelUsage":{}}`, `{"type":"user"}`} {
		if m := firstRecord(t, l).ModelUsage; m != nil {
			t.Errorf("%s: ModelUsage = %v, want nil", l, m)
		}
	}
}

func TestCostStateSurvivesRestore(t *testing.T) {
	t.Parallel()
	msg := `{"type":"assistant","message":{"id":"m1","role":"assistant","model":"claude-sonnet-5-5","usage":{"input_tokens":10,"output_tokens":1}}}`
	var c transcript.UsageCounter
	c.Feed(firstRecord(t, msg))
	if c.Usage().Reported != nil {
		t.Fatal("Reported before any cost-state should be nil")
	}
	var restored transcript.UsageCounter
	restored.Restore(c.State())
	restored.Feed(firstRecord(t, costStateLine))
	var again transcript.UsageCounter
	again.Restore(restored.State())
	u := again.Usage()
	if u.Reported["claude-sonnet-5-5"].Tokens.Input != 7000 {
		t.Fatalf("reported = %+v", u.Reported)
	}
	if u.Models["claude-sonnet-5-5"].Input != 10 {
		t.Fatalf("folded = %+v", u.Models)
	}
	u.Reported["claude-sonnet-5-5"] = transcript.ModelUsage{}
	if again.Usage().Reported["claude-sonnet-5-5"].Tokens.Input != 7000 {
		t.Fatal("Usage shares the map with the counter")
	}
}
