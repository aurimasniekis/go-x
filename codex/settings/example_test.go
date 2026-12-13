package settings_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing/fstest"
	"time"

	"github.com/aurimasniekis/go-x/codex/settings"
)

// Render turns a profile into a launch: the command line starts with the
// binary and carries the configuration as -c overrides. Credentials never
// appear in it.
func ExampleRender() {
	b, err := settings.Render(settings.Profile{
		Model: "gpt-5",
		MCPServers: map[string]settings.MCPServer{
			"tools": {Command: "/usr/local/bin/tools", Args: []string{"serve"}},
		},
		Auth: settings.Auth{APIKey: "sk-example"},
	}, settings.Layout{Home: "/srv/codex"})
	if err != nil {
		fmt.Println(err)
		return
	}
	l := b.Launch()
	for _, a := range l.Argv {
		fmt.Println(a)
	}
	fmt.Println(l.Env["CODEX_HOME"])
	for _, f := range l.Files {
		fmt.Printf("%s %04o\n", f.Path, f.Mode)
	}
	// Output:
	// codex
	// -c
	// mcp_servers.tools.command="/usr/local/bin/tools"
	// -c
	// mcp_servers.tools.args=["serve"]
	// -c
	// features.shell_snapshot=false
	// -m
	// gpt-5
	// /srv/codex
	// auth.json 0600
}

// Apply writes the files of a bundle into CODEX_HOME; credentials get
// mode 0600.
func ExampleApply() {
	dir, err := os.MkdirTemp("", "codex-home")
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = os.RemoveAll(dir) }()

	b, err := settings.Render(settings.Profile{
		Auth: settings.Auth{APIKey: "sk-example"},
		Skills: []settings.Skill{{
			Name: "review", Description: "Review a diff", Body: "Read the diff first.",
		}},
	}, settings.Layout{Home: dir})
	if err != nil {
		fmt.Println(err)
		return
	}
	if err := settings.Apply(context.Background(), dir, b); err != nil {
		fmt.Println(err)
		return
	}
	fi, _ := os.Stat(filepath.Join(dir, "auth.json"))
	fmt.Println(fi.Mode().Perm())
	skill, _ := os.ReadFile(filepath.Join(dir, "skills", "review", "SKILL.md"))
	fmt.Print(string(skill))
	// Output:
	// -rw-------
	// ---
	// name: "review"
	// description: "Review a diff"
	// ---
	//
	// Read the diff first.
}

// FindSession finds the session Codex started after a launch, so a
// launcher can resume it later with "codex resume <id>".
func ExampleFindSession() {
	home := fstest.MapFS{
		"sessions/2026/12/13/rollout-2026-12-13T10-00-00-0195a3c4-1111-7000-8000-aaaaaaaaaaaa.jsonl": {
			Data: []byte(`{"type":"session_meta","payload":{"id":"0195a3c4-1111-7000-8000-aaaaaaaaaaaa","timestamp":"2026-12-13T10:00:00Z","cwd":"/work"}}` + "\n"),
		},
	}
	launchedAt := time.Date(2026, 12, 13, 9, 59, 0, 0, time.UTC)
	s, err := settings.FindSession(home, launchedAt, settings.InDir("/work"))
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(s.ID)
	// Output: 0195a3c4-1111-7000-8000-aaaaaaaaaaaa
}
