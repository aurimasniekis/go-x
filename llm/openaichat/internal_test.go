package openaichat

import (
	"encoding/json"
	"testing"

	"github.com/aurimasniekis/go-x/llm/core"
)

func TestPerMillion(t *testing.T) {
	t.Parallel()
	tests := []struct {
		in   string
		want core.Rate
		ok   bool
	}{
		{"0.000003", "3", true},
		{"0.0000003", "0.3", true},
		{"0.00000375", "3.75", true},
		{"0.0000000015", "0.0015", true},
		{"0", "0", true},
		{"1", "1000000", true},
		{"0.5", "500000", true},
		{" 0.000002 ", "2", true},
		{"", "", false},
		{"-1", "", false},
		{"1e-6", "", false},
		{"abc", "", false},
		{"1.2.3", "", false},
	}
	for _, tt := range tests {
		got, ok := perMillion(tt.in)
		if got != tt.want || ok != tt.ok {
			t.Errorf("perMillion(%q) = %q, %v; want %q, %v", tt.in, got, ok, tt.want, tt.ok)
		}
	}
}

func TestEffortForBudget(t *testing.T) {
	t.Parallel()
	for budget, want := range map[int]core.Effort{
		1: core.EffortMinimal, 512: core.EffortMinimal, 513: core.EffortLow, 4096: core.EffortLow,
		4097: core.EffortMedium, 16384: core.EffortMedium, 16385: core.EffortHigh,
	} {
		if got := effortForBudget(budget); got != want {
			t.Errorf("effortForBudget(%d) = %q, want %q", budget, got, want)
		}
	}
}

// FuzzStreamChunk feeds arbitrary payloads to the chunk decoder: it must
// never panic, and whatever events it returns for valid payloads must keep
// part indices consecutive.
func FuzzStreamChunk(f *testing.F) {
	for _, seed := range []string{
		`{"id":"a","choices":[{"index":0,"delta":{"content":"hi"}}]}`,
		`{"id":"a","choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"c","function":{"name":"f","arguments":"{"}}]}}]}`,
		`{"id":"a","choices":[{"index":0,"delta":{"reasoning_content":"r"},"finish_reason":"stop"}],"usage":{"prompt_tokens":1}}`,
		`{"error":{"message":"x"}}`,
		`{"choices":[]}`,
		`[]`, `null`, `{"choices":[{"delta":{"content":[1,2]}}]}`,
	} {
		f.Add(seed, seed)
	}
	c, err := New(WithBaseURL("http://localhost"))
	if err != nil {
		f.Fatal(err)
	}
	f.Fuzz(func(t *testing.T, a, b string) {
		s := &streamState{content: -1}
		first := &chunkContext{}
		next := 0
		for _, data := range []string{a, b} {
			evs, _ := c.chunk(s, []byte(data), "", first)
			for i := range evs {
				ev := &evs[i]
				if ev.Kind == core.EventPartStart {
					if ev.Index != next {
						t.Fatalf("part_start index %d, want %d", ev.Index, next)
					}
					next++
				}
				if len(ev.Raw) > 0 && !json.Valid(ev.Raw) {
					t.Fatalf("Raw is not valid JSON: %q", ev.Raw)
				}
			}
		}
	})
}
