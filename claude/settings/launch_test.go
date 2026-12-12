package settings_test

import (
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/claude/settings"
)

func TestLaunchEnviron(t *testing.T) {
	t.Parallel()
	l := settings.Launch{
		Env:       map[string]string{"CLAUDE_CONFIG_DIR": "/cfg", "B": "env"},
		SecretEnv: map[string]string{"B": "secret", "ANTHROPIC_API_KEY": "k"},
		Unset:     []string{"CLAUDECODE"},
	}
	base := []string{"PATH=/bin", "CLAUDECODE=1", "CLAUDE_CONFIG_DIR=/old", "HOME=/h", "B=base"}
	got := l.Environ(base)
	want := []string{"PATH=/bin", "HOME=/h", "ANTHROPIC_API_KEY=k", "B=secret", "CLAUDE_CONFIG_DIR=/cfg"}
	if !slices.Equal(got, want) {
		t.Fatalf("Environ = %q, want %q", got, want)
	}
	if base[1] != "CLAUDECODE=1" {
		t.Fatal("Environ modified base")
	}
}

func TestLaunchCommand(t *testing.T) {
	t.Parallel()
	l := settings.Launch{
		Args:      []string{"--settings", "/cfg/launch/settings.json"},
		Env:       map[string]string{"A": "1"},
		SecretEnv: map[string]string{"S": "2"},
		Unset:     []string{"CLAUDECODE"},
	}
	cmd := l.Command(nil, "claude", "-p", "--", "hi")
	if want := []string{"claude", "--settings", "/cfg/launch/settings.json", "-p", "--", "hi"}; !slices.Equal(cmd.Args, want) {
		t.Fatalf("Args = %q, want %q", cmd.Args, want)
	}
	if !slices.Equal(cmd.Env, []string{"A=1", "S=2"}) || !slices.Equal(cmd.Unset, []string{"CLAUDECODE"}) {
		t.Fatalf("Env = %q, Unset = %q", cmd.Env, cmd.Unset)
	}
	if len(l.Args) != 2 {
		t.Fatal("Command modified Args")
	}
}

func TestLaunchString(t *testing.T) {
	t.Parallel()
	l := settings.Launch{
		Args:      []string{"--append-system-prompt-file", "/a b"},
		Env:       map[string]string{"A": "1", "B": "2"},
		SecretEnv: map[string]string{"TOKEN": "hunter2", "KEY": "k"},
		Unset:     []string{"CLAUDECODE"},
	}
	want := "settings.Launch{Args:[--append-system-prompt-file '/a b'] Env:[A=1 B=2] SecretEnv:[KEY=<redacted> TOKEN=<redacted>] Unset:[CLAUDECODE]}"
	for _, got := range []string{l.String(), fmt.Sprintf("%v", l), fmt.Sprintf("%#v", l)} {
		if got != want {
			t.Errorf("String = %s, want %s", got, want)
		}
	}
}

func TestAuthRedacted(t *testing.T) {
	t.Parallel()
	a := settings.Auth{AuthToken: "hunter2", BaseURL: "https://gateway.example"}
	var logged strings.Builder
	slog.New(slog.NewTextHandler(&logged, nil)).Info("auth", "auth", a)
	for _, s := range []string{a.String(), fmt.Sprintf("%v", a), fmt.Sprintf("%#v", a), fmt.Sprintf("%+v", a), logged.String()} {
		if strings.Contains(s, "hunter2") || strings.Contains(s, "gateway") {
			t.Errorf("secret in %q", s)
		}
	}
	if a.String() != "settings.Auth{AuthToken:<redacted> BaseURL:<redacted>}" {
		t.Errorf("String = %s", a.String())
	}
}

func TestShellQuote(t *testing.T) {
	t.Parallel()
	tests := map[string]string{
		"":              "''",
		"plain/path.sh": "plain/path.sh",
		"a b":           "'a b'",
		"it's":          `'it'\''s'`,
		"$HOME":         "'$HOME'",
		"--flag=x,y":    "--flag=x,y",
	}
	for in, want := range tests {
		if got := settings.ShellQuote(in); got != want {
			t.Errorf("ShellQuote(%q) = %s, want %s", in, got, want)
		}
	}
}
