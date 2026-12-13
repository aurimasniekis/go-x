package transcript_test

import (
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/claude/transcript"
)

// FuzzScanner checks that any bytes scan without panicking, that offsets
// stay inside the data on line boundaries, and that a limit tracker and
// usage fold accept whatever was decoded.
func FuzzScanner(f *testing.F) {
	f.Add("", int64(0), 100)
	f.Add("{\"type\":\"assistant\",\"message\":{\"id\":\"a\",\"usage\":{\"output_tokens\":1}}}\n", int64(0), 1000)
	f.Add("{\"apiError\":\"usage_limit_reached\",\"resetsAt\":1e400}\n{", int64(3), 8)
	f.Add("\r\n\n\n[1]\nnull\n", int64(-1), 4)
	f.Fuzz(func(t *testing.T, data string, from int64, maxLine int) {
		s := transcript.NewScanner(strings.NewReader(data), from, transcript.WithMaxLine(maxLine))
		var tr transcript.LimitTracker
		start := max(from, 0)
		if err := tr.Scan(s.All()); err != nil {
			t.Fatal(err)
		}
		off := s.Offset()
		if start <= int64(len(data)) {
			if off < start || off > int64(len(data)) {
				t.Fatalf("offset %d outside [%d, %d]", off, start, len(data))
			}
			if off > start && data[off-1] != '\n' {
				t.Fatalf("offset %d is not after a newline", off)
			}
		}
		if _, err := transcript.SumUsage(transcript.NewScanner(strings.NewReader(data), from).All()); err != nil {
			t.Fatal(err)
		}
	})
}
