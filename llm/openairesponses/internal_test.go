package openairesponses

import (
	"bytes"
	"encoding/json"
	"iter"
	"testing"

	"github.com/aurimasniekis/go-x/llm/core"
)

func TestFlexString(t *testing.T) {
	t.Parallel()
	var e wireError
	if err := json.Unmarshal([]byte(`{"code":429,"message":"m","type":null}`), &e); err != nil {
		t.Fatal(err)
	}
	if e.Code != "429" || e.Message != "m" || e.Type != "" {
		t.Errorf("error = %+v", e)
	}
	if err := json.Unmarshal([]byte(`{"code":true}`), &e); err != nil || e.Code != "true" {
		t.Errorf("code = %q, err %v, want the literal text", e.Code, err)
	}
}

func TestArgString(t *testing.T) {
	t.Parallel()
	tests := map[string]string{
		`"{\"a\":1}"`: `{"a":1}`,
		`{"a":1}`:     `{"a":1}`,
		`null`:        "",
		"":            "",
	}
	for in, want := range tests {
		if got := argString(json.RawMessage(in)); got != want {
			t.Errorf("argString(%s) = %q, want %q", in, got, want)
		}
	}
}

func TestKeyOutput(t *testing.T) {
	t.Parallel()
	if got := keyOutput(partKey("c", 12, 3)); got != 12 {
		t.Errorf("keyOutput = %d, want 12", got)
	}
}

func TestStreamToleratesMissingEvents(t *testing.T) {
	t.Parallel()
	// A server that sends no created event, no content_part.added and
	// arguments without an item.
	events := [][]byte{
		[]byte(`{"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"hi"}`),
		[]byte(`{"type":"response.function_call_arguments.delta","output_index":1,"delta":"{}"}`),
		[]byte(`{"type":"response.completed","response":{"status":"completed"}}`),
	}
	resp, err := core.Collect(feedAll(events))
	if err != nil {
		t.Fatal(err)
	}
	if resp.Text() != "hi" || len(resp.ToolCalls()) != 1 || resp.Stop != core.StopToolUse {
		t.Errorf("resp = %+v", resp)
	}
}

func TestStreamMessageItemWithoutPartEvents(t *testing.T) {
	t.Parallel()
	events := [][]byte{
		[]byte(`{"type":"response.output_item.done","output_index":0,"item":{"type":"message","content":[{"type":"output_text","text":"whole"},{"type":"refusal","refusal":"no"}]}}`),
		[]byte(`{"type":"response.completed","response":{"status":"completed"}}`),
	}
	resp, err := core.Collect(feedAll(events))
	if err != nil {
		t.Fatal(err)
	}
	if resp.Text() != "whole" || len(resp.Parts) != 2 || resp.Parts[1].Kind != core.PartRefusal {
		t.Errorf("parts = %+v", resp.Parts)
	}
}

func TestStreamRawReasoningText(t *testing.T) {
	t.Parallel()
	events := [][]byte{
		[]byte(`{"type":"response.reasoning_text.delta","output_index":0,"content_index":0,"delta":"hmm"}`),
		[]byte(`{"type":"response.reasoning_text.done","output_index":0,"content_index":0}`),
		[]byte(`{"type":"response.completed","response":{"status":"completed"}}`),
	}
	resp, err := core.Collect(feedAll(events))
	if err != nil {
		t.Fatal(err)
	}
	if r := resp.Parts[0].Reasoning; r == nil || r.Text != "hmm" || r.Summary {
		t.Errorf("parts = %+v, want raw (non-summary) reasoning", resp.Parts)
	}
}

// feedAll runs wire events through a translator and yields the events.
func feedAll(data [][]byte) iter.Seq2[core.Event, error] {
	return func(yield func(core.Event, error) bool) {
		tr := newTranslator(New(), "key", nil, nil)
		for _, d := range data {
			evs, done, err := tr.feed(d)
			for i := range evs {
				if !yield(evs[i], nil) {
					return
				}
			}
			if err != nil {
				yield(core.Event{}, err)
				return
			}
			if done {
				return
			}
		}
	}
}

// FuzzTranslator feeds arbitrary stream events to the translator: it must
// never panic, and what it yields must fold with core.Collect or fail with
// an error, never crash.
func FuzzTranslator(f *testing.F) {
	f.Add([]byte(`{"type":"response.created","response":{"id":"r"}}`))
	f.Add([]byte(`{"type":"response.output_item.done","output_index":3,"item":{"type":"reasoning","encrypted_content":"x"}}`))
	f.Add([]byte(`{"type":"response.function_call_arguments.delta","output_index":0,"delta":"{"}`))
	f.Add([]byte(`{"type":"response.reasoning_summary_text.delta","output_index":0,"summary_index":0,"delta":"s"}`))
	f.Add([]byte(`{"type":"response.completed","response":{"usage":{"input_tokens":1}}}`))
	f.Add([]byte(`{"type":"error","code":1,"message":{}}`))
	f.Add([]byte(`not json`))
	f.Fuzz(func(t *testing.T, data []byte) {
		lines := bytes.Split(data, []byte("\n"))
		_, _ = core.Collect(feedAll(append(lines, []byte(`{"type":"response.completed","response":{}}`))))
	})
}

// FuzzBuildBody checks that building a request body never panics and
// always yields valid JSON, whatever the text and sealed data.
func FuzzBuildBody(f *testing.F) {
	f.Add("hello", `{"type":"reasoning","encrypted_content":"x"}`)
	f.Add("<&>", "not json")
	f.Fuzz(func(t *testing.T, text, sealed string) {
		req := &core.Request{Model: "m", Messages: []core.Message{{Role: core.RoleAssistant, Parts: []core.Part{
			core.Text(text), {Kind: core.PartSealed, Sealed: &core.Sealed{Family: Family, Data: sealed}},
		}}}}
		body, _, err := New().buildBody(req, false)
		if err != nil {
			t.Skip()
		}
		if !json.Valid(body) {
			t.Fatalf("invalid JSON body: %s", body)
		}
	})
}
