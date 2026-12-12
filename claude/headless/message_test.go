package headless_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/claude/headless"
)

// decodeFile decodes every line of a fixture.
func decodeFile(t *testing.T, name string) []headless.Message {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name+".jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var out []headless.Message
	for line := range bytes.Lines(data) {
		line = bytes.TrimSuffix(line, []byte("\n"))
		m, err := headless.Decode(line)
		if err != nil {
			t.Fatalf("Decode(%s): %v", line, err)
		}
		if !bytes.Equal(m.Raw(), line) {
			t.Fatalf("Raw() = %s, want %s", m.Raw(), line)
		}
		out = append(out, m)
	}
	return out
}

func TestDecodeGolden(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob(filepath.Join("testdata", "*.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		name := strings.TrimSuffix(filepath.Base(file), ".jsonl")
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var b bytes.Buffer
			for _, m := range decodeFile(t, name) {
				body, err := json.Marshal(m)
				if err != nil {
					t.Fatal(err)
				}
				fmt.Fprintf(&b, "%T %s %s\n", m, m.Type(), body)
			}
			golden(t, filepath.Join("decode", name+".golden"), b.Bytes())
		})
	}
}

func TestDecodeSemantics(t *testing.T) {
	t.Parallel()

	ok := decodeFile(t, "success")
	init := as[*headless.SystemInit](t, ok[0])
	if !init.Has("interrupt_receipt_v1") || init.Has("nope") {
		t.Error("SystemInit.Has")
	}
	if v, err := init.Version(); err != nil || v.String() != "2.1.346" {
		t.Errorf("SystemInit.Version() = %v, %v", v, err)
	}
	if got := as[*headless.AssistantMessage](t, ok[1]).Text(); got != "2 + 2 = 4" {
		t.Errorf("Text() = %q", got)
	}
	res := as[*headless.Result](t, ok[2])
	if res.Err() != nil || res.RateLimited() || res.ModelUsage["claude-test-1"].CostUSD != 0.00123 {
		t.Errorf("success result = %+v", res)
	}

	tools := decodeFile(t, "tool_use")
	if uses := as[*headless.AssistantMessage](t, tools[1]).ToolUses(); len(uses) != 1 || uses[0].Name != "Bash" {
		t.Errorf("ToolUses() = %+v", uses)
	}
	if got := as[*headless.UserMessage](t, tools[2]).Text(); got != "" {
		t.Errorf("tool result Text() = %q", got)
	}

	maxTurns := as[*headless.Result](t, decodeFile(t, "error_max_turns")[1])
	var re *headless.ResultError
	if !errors.As(maxTurns.Err(), &re) || re.Subtype != headless.ResultErrorMaxTurns || re.Result != maxTurns {
		t.Errorf("Err() = %v", maxTurns.Err())
	}
	if got := re.Error(); got != "headless: error result: Reached maximum number of turns (3)" {
		t.Errorf("ResultError = %q", got)
	}

	limited := decodeFile(t, "rate_limited")
	if !as[*headless.Result](t, limited[3]).RateLimited() || as[*headless.AssistantMessage](t, limited[2]).Error != "rate_limit" {
		t.Error("rate limit not detected")
	}
	if got := as[*headless.Result](t, limited[3]).Err().Error(); got != "headless: error result: API Error: Rate limit reached" {
		t.Errorf("Err() = %q", got)
	}

	partial := decodeFile(t, "partial")
	var text strings.Builder
	for _, m := range partial {
		if d, ok := as[*headless.StreamEvent](t, m).TextDelta(); ok {
			text.WriteString(d)
		}
	}
	if text.String() != "Hello" {
		t.Errorf("TextDelta joined = %q", text.String())
	}
}

func TestResultErrorText(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		err  *headless.ResultError
		want string
	}{
		{"subtype", &headless.ResultError{Subtype: headless.ResultErrorDuringExecution, Result: &headless.Result{}}, "error_during_execution"},
		{"status", &headless.ResultError{Subtype: headless.ResultSuccess, APIErrorStatus: 500}, "API error (HTTP 500)"},
		{"nothing", &headless.ResultError{}, "unknown error"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := tt.err.Error(); got != "headless: error result: "+tt.want {
				t.Errorf("Error() = %q", got)
			}
		})
	}
}

func TestDecodeErrors(t *testing.T) {
	t.Parallel()
	for _, in := range []string{"", "   ", "[1,2]", "null", "not json", `{"type":`, `{"type":"user"} trailing`} {
		_, err := headless.Decode([]byte(in))
		var de *headless.DecodeError
		if !errors.As(err, &de) || string(de.Line) != in {
			t.Errorf("Decode(%q) error = %v, want *DecodeError", in, err)
		}
	}
}

func TestContentBlocksMarshal(t *testing.T) {
	t.Parallel()
	blocks := []headless.ContentBlock{
		headless.TextBlock{Text: "hi"},
		headless.ThinkingBlock{Thinking: "hmm"},
		headless.RedactedThinkingBlock{Data: "x"},
		headless.ToolUseBlock{ID: "t", Name: "Bash", Input: json.RawMessage(`{}`)},
		headless.ToolResultBlock{ToolUseID: "t", Content: json.RawMessage(`"ok"`), IsError: true},
		headless.ServerToolUseBlock{ID: "s", Name: "web_search"},
		headless.ServerToolResultBlock{Type: "web_search_tool_result", ToolUseID: "s"},
		headless.ImageBlock{Source: headless.Base64Source("image/png", []byte{1, 2, 3})},
		headless.DocumentBlock{Source: headless.Source{Type: "url", URL: "https://example.com/a.pdf"}, Title: "A"},
		headless.UnknownBlock{Type: "future"},
		headless.UnknownBlock{Type: "future", Raw: json.RawMessage(`{"type":"future","x":1}`)},
	}
	got, err := json.Marshal(blocks)
	if err != nil {
		t.Fatal(err)
	}
	want := `[{"type":"text","text":"hi"},{"type":"thinking","thinking":"hmm"},{"type":"redacted_thinking","data":"x"},` +
		`{"type":"tool_use","id":"t","name":"Bash","input":{}},{"type":"tool_result","tool_use_id":"t","content":"ok","is_error":true},` +
		`{"type":"server_tool_use","id":"s","name":"web_search"},{"type":"web_search_tool_result","tool_use_id":"s"},` +
		`{"type":"image","source":{"type":"base64","media_type":"image/png","data":"AQID"}},` +
		`{"type":"document","source":{"type":"url","url":"https://example.com/a.pdf"},"title":"A"},` +
		`{"type":"future"},{"type":"future","x":1}]`
	if string(got) != want {
		t.Errorf("Marshal =\n%s\nwant\n%s", got, want)
	}
	for _, b := range blocks {
		if b.BlockType() == "" {
			t.Errorf("%T has no BlockType", b)
		}
	}
}

func FuzzDecode(f *testing.F) {
	files, _ := filepath.Glob(filepath.Join("testdata", "*.jsonl"))
	for _, file := range files {
		data, _ := os.ReadFile(file)
		for line := range bytes.Lines(data) {
			f.Add(bytes.TrimSuffix(line, []byte("\n")))
		}
	}
	f.Add([]byte(`{}`))
	f.Fuzz(func(t *testing.T, line []byte) {
		m, err := headless.Decode(line)
		if err != nil {
			var de *headless.DecodeError
			if !errors.As(err, &de) || m != nil {
				t.Fatalf("Decode error %v is not a *DecodeError", err)
			}
			return
		}
		if !bytes.Equal(m.Raw(), line) {
			t.Fatalf("Raw() = %q, want %q", m.Raw(), line)
		}
		if _, err := json.Marshal(m); err != nil {
			t.Fatalf("Marshal(%T): %v", m, err)
		}
	})
}

func FuzzContentBlocks(f *testing.F) {
	f.Add([]byte(`"just text"`))
	f.Add([]byte(`[{"type":"text","text":"a"},{"type":"tool_use","id":"1","name":"x","input":{}},{"type":"x_tool_result"}]`))
	f.Add([]byte(`[{"type":"image","source":{"type":"base64"}},{"type":"text","text":1},null,7]`))
	f.Fuzz(func(t *testing.T, content []byte) {
		line := append([]byte(`{"type":"assistant","message":{"content":`), content...)
		line = append(line, "}}"...)
		m, err := headless.Decode(line)
		if err != nil {
			return
		}
		if a, ok := m.(*headless.AssistantMessage); ok {
			_ = a.Text()
			if _, err := json.Marshal(a.Content); err != nil {
				t.Fatalf("Marshal(%s): %v", content, err)
			}
		}
	})
}

// as returns m as a T, failing the test if it is not one.
func as[T headless.Message](t *testing.T, m headless.Message) T {
	t.Helper()
	v, ok := m.(T)
	if !ok {
		t.Fatalf("message is %T, want %T", m, v)
	}
	return v
}
