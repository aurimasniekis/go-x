package transcript

import (
	"encoding/json"
	"testing"
	"time"
)

func TestParseReset(t *testing.T) {
	t.Parallel()
	want := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	tests := []struct {
		name string
		raw  string
		want *time.Time
	}{
		{name: "empty"},
		{name: "null", raw: "null"},
		{name: "seconds", raw: "1767323045", want: &want},
		{name: "milliseconds", raw: "1767323045000", want: &want},
		{name: "rfc3339", raw: `"2026-01-02T03:04:05Z"`, want: &want},
		{name: "bad string", raw: `"tomorrow"`},
		{name: "negative", raw: "-4"},
		{name: "object", raw: "{}"},
		{name: "huge", raw: "1e300"},
		{name: "far future ms", raw: "1e15"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := parseReset(json.RawMessage(tc.raw))
			switch {
			case tc.want == nil && got != nil:
				t.Fatalf("got %v, want nil", got)
			case tc.want != nil && (got == nil || !got.Equal(*tc.want)):
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestMessageTextOddContent(t *testing.T) {
	t.Parallel()
	for _, c := range []string{``, `42`, `[{"type":"tool_use","name":"x"}]`, `{"a":1}`} {
		m := &Message{Content: json.RawMessage(c)}
		if got := m.Text(); got != "" {
			t.Errorf("Text(%s) = %q, want empty", c, got)
		}
	}
	var nilMsg *Message
	if nilMsg.Text() != "" {
		t.Error("nil message Text not empty")
	}
}
