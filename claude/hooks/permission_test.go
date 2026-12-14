package hooks_test

import (
	"encoding/json"
	"testing"

	"github.com/aurimasniekis/go-x/claude/hooks"
)

func decisionOf(t *testing.T, out hooks.HookOutput) map[string]any {
	t.Helper()
	var hs struct {
		Event    string         `json:"hookEventName"`
		Decision map[string]any `json:"decision"`
	}
	if err := json.Unmarshal(out.HookSpecific, &hs); err != nil {
		t.Fatal(err)
	}
	if hs.Event != "PermissionRequest" {
		t.Fatalf("event = %q", hs.Event)
	}
	return hs.Decision
}

func TestAllowPermissionWithRules(t *testing.T) {
	t.Parallel()
	out := hooks.AllowPermissionWith(nil, hooks.AllowRules(hooks.PermissionRule{ToolName: "Bash", RuleContent: "go test:*"}))
	got, _ := json.Marshal(decisionOf(t, out))
	want := `{"behavior":"allow","updatedPermissions":[{"behavior":"allow","destination":"session","rules":[{"ruleContent":"go test:*","toolName":"Bash"}],"type":"addRules"}]}`
	if string(got) != want {
		t.Fatalf("got  %s\nwant %s", got, want)
	}
}

func TestAllowPermissionWithInputAndDefaultDestination(t *testing.T) {
	t.Parallel()
	out := hooks.AllowPermissionWith(json.RawMessage(`{"command":"ls"}`),
		hooks.PermissionUpdate{Type: "setMode", Mode: "acceptEdits"})
	d := decisionOf(t, out)
	if d["behavior"] != "allow" {
		t.Fatalf("behavior = %v", d["behavior"])
	}
	if in, _ := d["updatedInput"].(map[string]any); in["command"] != "ls" {
		t.Fatalf("updatedInput = %v", d["updatedInput"])
	}
	ups, _ := d["updatedPermissions"].([]any)
	if len(ups) != 1 {
		t.Fatalf("updates = %v", ups)
	}
	u, _ := ups[0].(map[string]any)
	if u["destination"] != "session" || u["mode"] != "acceptEdits" {
		t.Fatalf("update = %v", u)
	}
}

func TestAllowPermissionWithNothingMatchesAllowPermission(t *testing.T) {
	t.Parallel()
	if got, want := string(hooks.AllowPermissionWith(nil).HookSpecific), string(hooks.AllowPermission().HookSpecific); got != want {
		t.Fatalf("got %s want %s", got, want)
	}
}

func TestAllowPermissionWithInvalidInputDenies(t *testing.T) {
	t.Parallel()
	out := hooks.AllowPermissionWith(json.RawMessage("{"), hooks.AllowRules(hooks.PermissionRule{ToolName: "Bash"}))
	if d := decisionOf(t, out); d["behavior"] != "deny" || d["message"] != "hooks: invalid updatedInput" || d["updatedPermissions"] != nil {
		t.Fatalf("decision = %v", d)
	}
}
