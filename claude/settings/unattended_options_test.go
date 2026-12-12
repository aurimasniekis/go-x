package settings_test

import (
	"encoding/json"
	"testing"

	"github.com/aurimasniekis/go-x/claude/settings"
)

func TestUnattendedOptions(t *testing.T) {
	t.Parallel()
	t.Run("deny terminal prompts", func(t *testing.T) {
		t.Parallel()
		p := settings.Unattended(nil, settings.DenyTerminalPrompts())
		out, _ := json.Marshal(p.Session)
		want := `{"permissions":{"deny":["AskUserQuestion","EnterPlanMode"],"denyInsteadOfPrompting":true},"tui":"default"}`
		if string(out) != want {
			t.Fatalf("session = %s", out)
		}
		u := settings.Unattended(nil, settings.DenyTerminalPrompts(), settings.InUserSettings())
		if u.Session != nil || len(u.User.Settings.Permissions.Deny) != 2 {
			t.Fatalf("user settings = %+v", u.User.Settings)
		}
	})
	t.Run("code mode", func(t *testing.T) {
		t.Parallel()
		p := settings.Unattended(nil, settings.CodeMode())
		if p.Env[settings.CodeModeEnv] != "1" || p.State.CodeModeCaveatsAccepted == nil || !*p.State.CodeModeCaveatsAccepted ||
			p.State.CodeModeAutoModeCaveatAccepted == nil || !*p.State.CodeModeAutoModeCaveatAccepted {
			t.Fatalf("code mode profile = %+v", p)
		}
		if _, ok := settings.Unattended(nil).Env[settings.CodeModeEnv]; ok {
			t.Fatal("code mode must be opt-in")
		}
	})
	t.Run("env setup seed merges", func(t *testing.T) {
		t.Parallel()
		p := settings.MergeProfiles(settings.Unattended(nil), settings.Profile{State: settings.State{AutoModeEnvSetup: &settings.AutoModeEnvSetup{}}})
		out, _ := json.Marshal(p.State)
		want := `{"autoModeEnvSetup":{"dismissed":true},"hasCompletedOnboarding":true,"lspRecommendationDisabled":true,"theme":"dark"}`
		if string(out) != want {
			t.Fatalf("state = %s", out)
		}
		back, err := settings.ParseState(out)
		if err != nil || back.AutoModeEnvSetup == nil || !*back.AutoModeEnvSetup.Dismissed {
			t.Fatalf("round trip: %+v, %v", back, err)
		}
	})
}

func TestStatusLineWrap(t *testing.T) {
	t.Parallel()
	pad := 2
	l := &settings.StatusLine{Command: "show --fast 'x y'", Padding: &pad}
	w := l.Wrap("/bin/wrap", "-q")
	if w.Command != "/bin/wrap -q 'show --fast '\\''x y'\\'''" || l.Command != "show --fast 'x y'" || *w.Padding != 2 {
		t.Fatalf("Wrap = %q (orig %q)", w.Command, l.Command)
	}
	if w.Padding == l.Padding {
		t.Fatal("Wrap must copy")
	}
	if same := l.Wrap(); same.Command != l.Command {
		t.Fatalf("empty wrapper changed command: %q", same.Command)
	}
	var none *settings.StatusLine
	if none.Wrap("x") != nil {
		t.Fatal("nil Wrap must be nil")
	}
}
