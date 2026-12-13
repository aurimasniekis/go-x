package gemini

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/aurimasniekis/go-x/llm/core"
	"github.com/aurimasniekis/go-x/llm/core/coretest"
)

// feed runs the decoder over data, one line per chunk, and returns every
// event and the first error.
func feed(data []byte) ([]core.Event, error) {
	d := (&Client{}).newDecoder("m", nil, nil)
	var events []core.Event
	for chunk := range bytes.SplitSeq(data, []byte("\n")) {
		evs, err := d.chunk(chunk)
		events = append(events, evs...)
		if err != nil {
			return events, err
		}
	}
	evs, err := d.finish()
	return append(events, evs...), err
}

func FuzzDecoder(f *testing.F) {
	files, _ := filepath.Glob("testdata/stream_*.sse")
	for _, name := range files {
		raw, err := os.ReadFile(name)
		if err != nil {
			f.Fatal(err)
		}
		var lines [][]byte
		for line := range bytes.SplitSeq(raw, []byte("\n")) {
			if rest, ok := bytes.CutPrefix(line, []byte("data: ")); ok {
				lines = append(lines, rest)
			}
		}
		f.Add(bytes.Join(lines, []byte("\n")))
	}
	f.Add([]byte(`{"candidates":[{"content":{"parts":[{"functionCall":null,"text":null}]},"finishReason":"STOP"}]}`))
	f.Fuzz(func(t *testing.T, data []byte) {
		events, err := feed(data)
		if err != nil {
			return
		}
		if verr := coretest.ValidateEvents(events); verr != nil {
			t.Fatalf("a stream the decoder accepted is malformed: %v", verr)
		}
		if _, cerr := core.Collect(seqOf(events, nil)); cerr != nil {
			t.Fatalf("Collect rejects an accepted stream: %v", cerr)
		}
	})
}

func BenchmarkDecoder(b *testing.B) {
	raw, err := os.ReadFile("testdata/stream_thinking_text.sse")
	if err != nil {
		b.Fatal(err)
	}
	var lines [][]byte
	for line := range bytes.SplitSeq(raw, []byte("\n")) {
		if rest, ok := bytes.CutPrefix(line, []byte("data: ")); ok {
			lines = append(lines, rest)
		}
	}
	data := bytes.Join(lines, []byte("\n"))
	for b.Loop() {
		if _, err := feed(data); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkBuildRequest(b *testing.B) {
	req := &core.Request{
		Model:    "gemini-2.5-flash",
		System:   []core.Part{core.Text("You are terse.")},
		Messages: []core.Message{core.User("Hello"), core.Assistant("Hi"), core.User("Again")},
		Tools:    []core.Tool{{Name: "t", Description: "d"}},
	}
	for b.Loop() {
		if _, _, err := buildRequest(req); err != nil {
			b.Fatal(err)
		}
	}
}
