package hooks_test

import (
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/claude/hooks"
)

func TestSanitizeStatus(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		in   string
		want hooks.StatusSnapshot
		ok   bool
	}{
		{
			"full", `{"session_id":"s","cwd":"/w","version":"1.2","model":{"id":"m-id","display_name":"Model"},
			"output_style":{"name":"default"},"transcript_path":"/secret","prompt":"leak",
			"cost":{"total_cost_usd":1.5,"total_duration_ms":2000,"total_lines_added":3,"total_lines_removed":1},
			"context_window":{"used_percentage":42.5}}`,
			hooks.StatusSnapshot{
				SessionID: "s", Model: "Model", CWD: "/w", Version: "1.2", OutputStyle: "default",
				CostUSD: 1.5, DurationMS: 2000, LinesAdded: 3, LinesRemoved: 1, ContextUsedPercent: 42.5,
			},
			true,
		},
		{"model id fallback", `{"session_id":"s","model":{"id":"m-id"}}`, hooks.StatusSnapshot{SessionID: "s", Model: "m-id"}, true},
		{
			"clamps", `{"session_id":"s","cost":{"total_cost_usd":-1,"total_lines_added":-5},"context_window":{"used_percentage":900}}`,
			hooks.StatusSnapshot{SessionID: "s", ContextUsedPercent: 100},
			true,
		},
		{"control characters", "{\"session_id\":\"s\",\"cwd\":\"/a\\tb\\nc\"}", hooks.StatusSnapshot{SessionID: "s", CWD: "/abc"}, true},
		{"no session", `{"cwd":"/w"}`, hooks.StatusSnapshot{}, false},
		{"not json", `nope`, hooks.StatusSnapshot{}, false},
		{"array", `[1]`, hooks.StatusSnapshot{}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, ok := hooks.SanitizeStatus([]byte(tc.in))
			if ok != tc.ok || got != tc.want {
				t.Errorf("got %+v, %v; want %+v, %v", got, ok, tc.want, tc.ok)
			}
		})
	}
}

func TestSanitizeStopFailure(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		in   string
		want hooks.StopFailure
		ok   bool
	}{
		{"ok", `{"hook_event_name":"StopFailure","session_id":"s","error":"rate_limit"}`, hooks.StopFailure{Error: "rate_limit", SessionID: "s"}, true},
		{"other event", `{"hook_event_name":"Stop","session_id":"s","error":"x"}`, hooks.StopFailure{}, false},
		{"no error", `{"hook_event_name":"StopFailure","session_id":"s"}`, hooks.StopFailure{SessionID: "s"}, false},
		{"not json", `}`, hooks.StopFailure{}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, ok := hooks.SanitizeStopFailure([]byte(tc.in))
			if ok != tc.ok || got != tc.want {
				t.Errorf("got %+v, %v; want %+v, %v", got, ok, tc.want, tc.ok)
			}
		})
	}
}

func TestSanitizeCutsLongStrings(t *testing.T) {
	t.Parallel()
	got, ok := hooks.SanitizeStatus([]byte(`{"session_id":"s","cwd":"` + strings.Repeat("é", 1000) + `"}`))
	if !ok || len(got.CWD) > 512 || len(got.CWD) < 510 {
		t.Errorf("cwd length = %d", len(got.CWD))
	}
}

func FuzzSanitizeStatus(f *testing.F) {
	f.Add([]byte(`{"session_id":"s","model":{"id":"m"},"cost":{"total_cost_usd":1e999}}`))
	f.Add([]byte(`[]`))
	f.Fuzz(func(t *testing.T, b []byte) {
		got, ok := hooks.SanitizeStatus(b)
		if ok && (got.SessionID == "" || got.ContextUsedPercent < 0 || got.ContextUsedPercent > 100 || len(got.CWD) > 512) {
			t.Fatalf("invariant broken: %+v", got)
		}
	})
}

func FuzzSanitizeStopFailure(f *testing.F) {
	f.Add([]byte(`{"hook_event_name":"StopFailure","error":"x"}`))
	f.Fuzz(func(t *testing.T, b []byte) {
		got, ok := hooks.SanitizeStopFailure(b)
		if ok && (got.Error == "" || len(got.Error) > 512) {
			t.Fatalf("invariant broken: %+v", got)
		}
	})
}
