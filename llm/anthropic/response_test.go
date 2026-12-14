package anthropic_test

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/llm/anthropic"
	"github.com/aurimasniekis/go-x/llm/core"
	"github.com/aurimasniekis/go-x/llm/core/coretest"
)

func readFixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// wantParts checks the kinds of the parts of the thinking-and-tool
// fixtures, shared by the Generate and Stream tests.
func checkThinkingToolResponse(t *testing.T, resp *core.Response) {
	t.Helper()
	kinds := make([]core.PartKind, len(resp.Parts))
	for i, p := range resp.Parts {
		kinds[i] = p.Kind
	}
	want := []core.PartKind{core.PartReasoning, core.PartSealed, core.PartSealed, core.PartText, core.PartSealed, core.PartSealed, core.PartToolCall}
	if len(kinds) != len(want) {
		t.Fatalf("part kinds = %v, want %v", kinds, want)
	}
	for i := range want {
		if kinds[i] != want[i] {
			t.Fatalf("part kinds = %v, want %v", kinds, want)
		}
	}
	if sig := resp.Parts[1].Sealed; sig.Family != "anthropic" || sig.Type != "signature" || !strings.HasPrefix(sig.Data, "EqoBsig") {
		t.Errorf("signature part = %+v", sig)
	}
	if red := resp.Parts[2].Sealed; red.Type != "redacted_thinking" || !strings.HasPrefix(red.Data, "EmwK") {
		t.Errorf("redacted part = %+v", red)
	}
	if got := resp.Parts[3].Text; !strings.HasPrefix(got, "Let me check") && got != "Checking now." {
		t.Errorf("text = %q", got)
	}
	for _, i := range []int{4, 5} {
		s := resp.Parts[i].Sealed
		if !json.Valid([]byte(s.Data)) || !strings.Contains(s.Data, `"type":`) && !strings.Contains(s.Data, `"type": `) {
			t.Errorf("raw block part %d = %+v, want the block JSON", i, s)
		}
	}
	if resp.Parts[4].Sealed.Type != "server_tool_use" || resp.Parts[5].Sealed.Type != "web_search_tool_result" {
		t.Errorf("raw block types = %q, %q", resp.Parts[4].Sealed.Type, resp.Parts[5].Sealed.Type)
	}
	var blk struct {
		Input struct {
			Query string `json:"query"`
		} `json:"input"`
	}
	if err := json.Unmarshal([]byte(resp.Parts[4].Sealed.Data), &blk); err != nil || blk.Input.Query != "paris weather" {
		t.Errorf("server_tool_use input = %q (%v)", blk.Input.Query, err)
	}
	calls := resp.ToolCalls()
	if len(calls) != 1 || calls[0].ID != "toolu_01" || calls[0].Name != "get_weather" {
		t.Fatalf("tool calls = %+v", calls)
	}
	var args struct{ City string }
	if err := calls[0].Decode(&args); err != nil || args.City != "Paris" {
		t.Errorf("arguments = %s (%v)", calls[0].Arguments, err)
	}
	if resp.Stop != core.StopToolUse {
		t.Errorf("stop = %q", resp.Stop)
	}
	u := resp.Usage
	if u.Input == nil || *u.Input != 100 || *u.Output != 45 || *u.CacheRead != 30 || u.InputIncludesCache || !u.OutputIncludesReasoning {
		t.Errorf("usage = %+v", u)
	}
	if err := coretest.ValidateEvents(nil); err == nil {
		t.Error("ValidateEvents accepted an empty stream")
	}
}

func TestGenerateThinkingAndTools(t *testing.T) {
	t.Parallel()
	rec := &recorder{}
	_, opts := serve(t, func(w http.ResponseWriter, r *http.Request) {
		rec.record(r)
		w.Header().Set("anthropic-ratelimit-requests-limit", "50")
		w.Header().Set("anthropic-ratelimit-requests-remaining", "49")
		w.Header().Set("anthropic-ratelimit-requests-reset", "2026-12-13T10:00:00Z")
		w.Header().Set("anthropic-ratelimit-tokens-remaining", "9000")
		_, _ = w.Write([]byte(readFixture(t, "message_thinking_tool.json")))
	})
	c := anthropic.New(opts...)
	resp, err := c.Generate(t.Context(), userReq("weather"))
	if err != nil {
		t.Fatal(err)
	}
	checkThinkingToolResponse(t, resp)
	if resp.ID != "msg_01Fixture" || resp.Model != "claude-test" || resp.Usage.CacheWrite == nil || *resp.Usage.CacheWrite != 20 {
		t.Errorf("response = %+v", resp)
	}
	if len(resp.Raw) == 0 || !strings.Contains(string(resp.Raw), "citations") {
		t.Error("Raw does not hold the response body")
	}
	rl := resp.RateLimits
	if rl == nil || *rl.RequestsLimit != 50 || *rl.RequestsRemaining != 49 || *rl.TokensRemaining != 9000 || rl.TokensLimit != nil ||
		!rl.RequestsReset.Equal(time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)) {
		t.Errorf("RateLimits = %+v", rl)
	}

	// Replaying the reply as history reproduces the blocks, so thinking
	// signatures and server tool blocks survive a round trip.
	next := userReq("again")
	next.Messages = append([]core.Message{core.User("weather"), resp.Message(), {Role: core.RoleTool, Parts: []core.Part{core.ToolResultText("toolu_01", "18C", false)}}}, next.Messages...)
	if _, err := c.Generate(t.Context(), next); err != nil {
		t.Fatal(err)
	}
	body, _ := rec.last(t)
	var sent struct {
		Messages []struct {
			Role    string
			Content []map[string]any
		}
	}
	if err := json.Unmarshal(body, &sent); err != nil {
		t.Fatal(err)
	}
	var types []string
	for _, b := range sent.Messages[1].Content {
		typ, _ := b["type"].(string)
		types = append(types, typ)
	}
	if got := strings.Join(types, ","); got != "thinking,redacted_thinking,text,server_tool_use,web_search_tool_result,tool_use" {
		t.Errorf("replayed block types = %s", got)
	}
	if sent.Messages[1].Content[0]["signature"] != "EqoBsignature" {
		t.Errorf("signature not replayed: %v", sent.Messages[1].Content[0])
	}
}

func TestGenerateMalformed(t *testing.T) {
	t.Parallel()
	for name, body := range map[string]string{
		"not_json":      "<html>proxy</html>",
		"bad_block":     `{"content":[42],"stop_reason":"end_turn"}`,
		"unknown_stop":  `{"content":[],"stop_reason":"brand_new"}`,
		"no_usage":      `{"content":[{"type":"text","text":"x"}],"stop_reason":"end_turn"}`,
		"stop_sequence": `{"content":[{"type":"text","text":"x"}],"stop_reason":"stop_sequence","stop_sequence":"END"}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, opts := serve(t, jsonReply(&recorder{}, body))
			resp, err := anthropic.New(opts...).Generate(t.Context(), userReq("x"))
			switch name {
			case "not_json", "bad_block":
				if err == nil || !errorsIs(err, core.ErrProtocol) {
					t.Errorf("error = %v, want protocol", err)
				}
			case "unknown_stop":
				if err != nil || resp.Stop != core.StopUnknown {
					t.Errorf("stop = %v, err = %v, want unknown", resp, err)
				}
			case "no_usage":
				if err != nil || resp.Usage.Input != nil || resp.Usage.OutputIncludesReasoning {
					t.Errorf("usage = %+v, err = %v, want nothing reported", resp.Usage, err)
				}
			case "stop_sequence":
				if err != nil || resp.Stop != core.StopSequence || resp.StopSequence != "END" {
					t.Errorf("stop = %q %q, err = %v", resp.Stop, resp.StopSequence, err)
				}
			}
		})
	}
}
