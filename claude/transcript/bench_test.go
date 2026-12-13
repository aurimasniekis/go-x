package transcript_test

import (
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/claude/transcript"
)

func BenchmarkScanner(b *testing.B) {
	line := `{"type":"assistant","uuid":"a","sessionId":"s","timestamp":"2026-01-02T10:00:02Z","message":{"id":"m","role":"assistant","model":"model-a","content":[{"type":"text","text":"hello"}],"usage":{"input_tokens":1,"output_tokens":2}}}` + "\n"
	data := strings.Repeat(line, 1000)
	b.SetBytes(int64(len(data)))
	for b.Loop() {
		s := transcript.NewScanner(strings.NewReader(data), 0)
		n := 0
		for _, err := range s.All() {
			if err != nil {
				b.Fatal(err)
			}
			n++
		}
		if n != 1000 {
			b.Fatalf("n = %d", n)
		}
	}
}
