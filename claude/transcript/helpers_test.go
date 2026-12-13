package transcript_test

import (
	"os"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/claude/transcript"
)

// lines joins JSON lines into transcript data, each with a newline.
func lines(l ...string) string { return strings.Join(l, "\n") + "\n" }

func fixture(t *testing.T, name string) *strings.Reader {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return strings.NewReader(string(b))
}

func stringReader(s string) *strings.Reader { return strings.NewReader(s) }

func scanAll(t *testing.T, s *transcript.Scanner) []transcript.Record {
	t.Helper()
	var out []transcript.Record
	for r, err := range s.All() {
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}
