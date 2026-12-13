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
	t.Run("deny terminal prompts skips allowed tools", func(t *testing.T) {
		t.Parallel()
		p := settings.Unattended(nil, settings.DenyTerminalPrompts("EnterPlanMode"))
		if got := p.Session.Permissions.Deny; len(got) != 1 || got[0] != "AskUserQuestion" {
			t.Fatalf("deny = %v", got)
		}
	})
	t.Run("code mode env in the profile seeds the state at render", func(t *testing.T) {
		t.Parallel()
		p := settings.MergeProfiles(settings.Unattended(nil), settings.Profile{Env: map[string]string{settings.CodeModeEnv: "true"}})
		b, err := p.Render(settings.Layout{ConfigDir: "/srv/cfg"})
		if err != nil {
			t.Fatal(err)
		}
		data, err := b.Config.ReadFile(".claude.json")
		if err != nil {
			t.Fatal(err)
		}
		st, err := settings.ParseState(data)
		if err != nil || st.CodeModeCaveatsAccepted == nil || !*st.CodeModeCaveatsAccepted ||
			st.CodeModeAutoModeCaveatAccepted == nil || !*st.CodeModeAutoModeCaveatAccepted {
			t.Fatalf("state = %s, %v", data, err)
		}
		if p.State.CodeModeCaveatsAccepted != nil {
			t.Fatal("Render must not change the profile")
		}
	})
	t.Run("env setup keeps other keys", func(t *testing.T) {
		t.Parallel()
		st, err := settings.ParseState([]byte(`{"autoModeEnvSetup":{"dismissed":true,"shown":3}}`))
		if err != nil {
			t.Fatal(err)
		}
		out, _ := json.Marshal(st)
		if string(out) != `{"autoModeEnvSetup":{"dismissed":true,"shown":3}}` {
			t.Fatalf("state = %s", out)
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
	if e := (&settings.StatusLine{}).Wrap("/bin/wrap"); e.Command != "" {
		t.Fatalf("empty command wrapped: %q", e.Command)
	}
	var none *settings.StatusLine
	if none.Wrap("x") != nil {
		t.Fatal("nil Wrap must be nil")
	}
}
