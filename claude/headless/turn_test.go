package headless_test

import (
	"errors"
	"math"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/claude/headless"
	"github.com/aurimasniekis/go-x/claude/headless/headlesstest"
)

func streamDelta(text, parent string) string {
	p := "null"
	if parent != "" {
		p = `"` + parent + `"`
	}
	return `{"type":"stream_event","session_id":"s","parent_tool_use_id":` + p + `,"uuid":"u",` +
		`"event":{"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"` + text + `"}}}`
}

const thinkingAssistant = `{"type":"assistant","session_id":"s","parent_tool_use_id":null,"uuid":"u","message":{"id":"m","role":"assistant","model":"x",` +
	`"content":[{"type":"thinking","thinking":"hmm","signature":"sig"},{"type":"redacted_thinking","data":"zz"},{"type":"thinking","thinking":"ok"},{"type":"text","text":"Hello world"}],` +
	`"stop_reason":"end_turn","usage":{"input_tokens":1,"output_tokens":1}}}`

const compactBoundary = `{"type":"system","subtype":"compact_boundary","session_id":"s","uuid":"u","compact_metadata":{"trigger":"auto","pre_tokens":1000}}`

func costResult(total float64) string {
	return `{"type":"result","subtype":"success","is_error":false,"result":"done","session_id":"s","uuid":"u","total_cost_usd":` +
		strconv.FormatFloat(total, 'f', -1, 64) + `,"usage":{"input_tokens":1,"output_tokens":1}}`
}

// fakeClock advances by step on each call.
func fakeClock(step time.Duration) func() time.Time {
	t := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	return func() time.Time {
		t = t.Add(step)
		return t
	}
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func TestReadTurn(t *testing.T) {
	t.Parallel()
	_, s := start(t, headlesstest.Script{
		headlesstest.Handshake(),
		headlesstest.Expect("user"),
		headlesstest.Emit(
			headlesstest.Init(headlesstest.SessionID),
			streamDelta("sub", "toolu_1"), // a subagent's text is not the first text
			streamDelta("Hel", ""), streamDelta("lo ", ""), streamDelta("world", ""),
			compactBoundary,
			thinkingAssistant,
			costResult(0.002),
		),
		headlesstest.Expect("user"),
		headlesstest.Emit(streamDelta("again", ""), headlesstest.Assistant("again"), costResult(0.005)),
		headlesstest.WaitEOF(),
	}, headless.WithClock(fakeClock(time.Second)))

	if _, err := s.SendText(t.Context(), "one"); err != nil {
		t.Fatal(err)
	}
	var seen []string
	tr, err := s.ReadTurn(t.Context(), headless.TurnMatch(func(streamed string) bool {
		seen = append(seen, streamed)
		return strings.HasPrefix(streamed, "Hello ")
	}))
	if err != nil {
		t.Fatal(err)
	}
	// Clock reads: start 1s, first text 2s, match 3s, result 4s.
	st := tr.Stats
	if !st.HasFirstText || st.FirstText != time.Second {
		t.Errorf("FirstText = %v, %v", st.FirstText, st.HasFirstText)
	}
	if !st.Matched || st.Match != 2*time.Second {
		t.Errorf("Match = %v, %v", st.Match, st.Matched)
	}
	if st.Total != 3*time.Second || st.FirstText >= st.Match || st.Match >= st.Total {
		t.Errorf("Total = %v, ordering broken: %+v", st.Total, st)
	}
	if !st.Compacted {
		t.Error("compact boundary not flagged")
	}
	if strings.Join(seen, "|") != "Hel|Hello " {
		t.Errorf("predicate saw %q", seen)
	}
	if tr.Text != "Hello world" || strings.Join(tr.Thinking, ",") != "hmm,ok" {
		t.Errorf("Text = %q, Thinking = %q", tr.Text, tr.Thinking)
	}
	if tr.Result == nil || !near(tr.Result.TotalCostUSD, 0.002) || !near(tr.Result.TurnCostUSD, 0.002) {
		t.Fatalf("first result = %+v", tr.Result)
	}
	if len(tr.Messages) != 8 {
		t.Errorf("%d messages", len(tr.Messages))
	}
	a, ok := tr.Messages[6].(*headless.AssistantMessage)
	if !ok || a.RedactedThinking() != 1 {
		t.Errorf("RedactedThinking = %d", a.RedactedThinking())
	}

	// Second turn: cumulative 0.005 costs 0.003 on its own; no compaction.
	if _, err := s.SendText(t.Context(), "two"); err != nil {
		t.Fatal(err)
	}
	tr, err = s.ReadTurn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if !near(tr.Result.TotalCostUSD, 0.005) || !near(tr.Result.TurnCostUSD, 0.003) {
		t.Errorf("second result total %v, turn %v", tr.Result.TotalCostUSD, tr.Result.TurnCostUSD)
	}
	if tr.Stats.Compacted || tr.Stats.Matched {
		t.Errorf("stats = %+v", tr.Stats)
	}
}

func TestTurnCostPerTurnCLI(t *testing.T) {
	t.Parallel()
	_, s := start(t, headlesstest.Script{
		headlesstest.Handshake(),
		headlesstest.Expect("user"), headlesstest.Emit(costResult(0.004)),
		headlesstest.Expect("user"), headlesstest.Emit(costResult(0.001)),
		headlesstest.WaitEOF(),
	})
	for _, want := range []float64{0.004, 0.001} {
		res, err := s.Ask(t.Context(), "q")
		if err != nil || !near(res.TurnCostUSD, want) {
			t.Fatalf("TurnCostUSD = %v, %v; want %v", res.TurnCostUSD, err, want)
		}
	}
}

func TestReadTurnNoDeltasAndErrors(t *testing.T) {
	t.Parallel()
	_, s := start(t, headlesstest.Script{
		headlesstest.Handshake(),
		headlesstest.Expect("user"),
		headlesstest.Emit(headlesstest.ErrorResult(headless.ResultErrorMaxTurns, "limit")),
		headlesstest.Expect("user"),
		headlesstest.Exit(0),
	}, headless.WithClock(fakeClock(time.Millisecond)))
	if _, err := s.SendText(t.Context(), "one"); err != nil {
		t.Fatal(err)
	}
	tr, err := s.ReadTurn(t.Context(), headless.TurnStart(time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)))
	var re *headless.ResultError
	if !errors.As(err, &re) || tr.Result == nil || tr.Stats.HasFirstText || tr.Stats.Total == 0 {
		t.Fatalf("ReadTurn = %+v, %v", tr, err)
	}
	if _, err := s.SendText(t.Context(), "two"); err != nil {
		t.Fatal(err)
	}
	tr, err = s.ReadTurn(t.Context())
	if err == nil || tr == nil || tr.Result != nil || tr.Stats.Total != 0 {
		t.Fatalf("ReadTurn after exit = %+v, %v", tr, err)
	}
}

func TestContextBreakdown(t *testing.T) {
	t.Parallel()
	raw := `{"categories":[{"name":"System prompt","tokens":3000,"color":"purple"},{"name":"Free space","tokens":190000,"color":"gray","isDeferred":true}],` +
		`"totalTokens":10000,"maxTokens":200000,"rawMaxTokens":200000,"percentage":5,"model":"claude-test","gridRows":[]}`
	_, s := start(t, headlesstest.Script{
		headlesstest.Handshake(),
		headlesstest.Expect("control_request:get_context_usage"), headlesstest.Respond(raw),
		headlesstest.WaitEOF(),
	})
	b, err := s.ContextBreakdown(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(b.Categories) != 2 || b.Categories[0].Name != "System prompt" || b.Categories[0].Tokens != 3000 || !b.Categories[1].Deferred ||
		b.TotalTokens != 10000 || b.MaxTokens != 200000 || b.Percentage != 5 || b.Model != "claude-test" || !strings.Contains(string(b.Raw), "gridRows") {
		t.Fatalf("ContextBreakdown = %+v", b)
	}
}
