package settings_test

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/aurimasniekis/go-x/claude/settings"
)

func TestHooksAdd(t *testing.T) {
	t.Parallel()
	h := settings.Hooks{}
	lint := settings.Hook{Type: settings.HookCommand, Command: "lint"}
	h.Add(settings.HookPostToolUse, "Edit|Write", lint)
	h.Add(settings.HookPostToolUse, "Edit|Write", lint, settings.Hook{Type: settings.HookCommand, Command: "fmt"})
	h.Add(settings.HookPostToolUse, "Bash", lint)
	groups := h[settings.HookPostToolUse]
	if len(groups) != 2 {
		t.Fatalf("groups = %d, want 2", len(groups))
	}
	if groups[0].Matcher != "Edit|Write" || len(groups[0].Hooks) != 2 || groups[0].Hooks[1].Command != "fmt" {
		t.Fatalf("first group = %+v", groups[0])
	}
	if groups[1].Matcher != "Bash" || len(groups[1].Hooks) != 1 {
		t.Fatalf("second group = %+v", groups[1])
	}
}

func TestHooksAddCopies(t *testing.T) {
	t.Parallel()
	h := settings.Hooks{}
	hk := settings.Hook{Type: settings.HookCommand, Command: "run", Args: []string{"a"}}
	h.Add(settings.HookStop, "", hk)
	hk.Args[0] = "changed"
	if got := h[settings.HookStop][0].Hooks[0].Args[0]; got != "a" {
		t.Fatalf("Add kept a reference to the caller's slice: %q", got)
	}
}

func TestHooksAddNilPanics(t *testing.T) {
	t.Parallel()
	defer func() {
		if recover() == nil {
			t.Fatal("Add on nil Hooks did not panic")
		}
	}()
	var h settings.Hooks
	h.Add(settings.HookStop, "", settings.Hook{Type: settings.HookCommand, Command: "x"})
}

func TestHooksJSON(t *testing.T) {
	t.Parallel()
	in := `{"PreToolUse":[{"matcher":"Bash","future":1,"hooks":[{"type":"command","command":"a; b","newField":"x"}]}],"Unknown":[{"hooks":[]}]}`
	var h settings.Hooks
	if err := json.Unmarshal([]byte(in), &h); err != nil {
		t.Fatal(err)
	}
	g := h[settings.HookPreToolUse][0]
	if g.Matcher != "Bash" || string(g.Extra["future"]) != "1" || string(g.Hooks[0].Extra["newField"]) != `"x"` {
		t.Fatalf("decoded %+v", g)
	}
	out, err := json.Marshal(h)
	if err != nil {
		t.Fatal(err)
	}
	want := `{"PreToolUse":[{"future":1,"hooks":[{"command":"a; b","newField":"x","type":"command"}],"matcher":"Bash"}],"Unknown":[{"hooks":[]}]}`
	if string(out) != want {
		t.Fatalf("Marshal =\n%s\nwant\n%s", out, want)
	}
	var bad settings.Hooks
	if err := json.Unmarshal([]byte(`{"Stop":[{"hooks":[1]}]}`), &bad); !errors.Is(err, settings.ErrSyntax) {
		t.Fatalf("Unmarshal bad hook = %v, want ErrSyntax", err)
	}
	if err := json.Unmarshal([]byte(`{"Stop":[1]}`), &bad); !errors.Is(err, settings.ErrSyntax) {
		t.Fatalf("Unmarshal bad group = %v, want ErrSyntax", err)
	}
}

func TestKnownHookEvents(t *testing.T) {
	t.Parallel()
	events := settings.KnownHookEvents()
	if len(events) != 35 {
		t.Fatalf("KnownHookEvents has %d events, want 35", len(events))
	}
	seen := map[settings.HookEvent]bool{}
	for _, e := range events {
		if seen[e] {
			t.Fatalf("duplicate event %q", e)
		}
		seen[e] = true
	}
	events[0] = "changed"
	if settings.KnownHookEvents()[0] != settings.HookSessionStart {
		t.Fatal("KnownHookEvents shares its slice")
	}
}
