package settings_test

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/aurimasniekis/go-x/claude/settings"
)

// realTempDir returns a temporary directory with symbolic links resolved
// (on macOS t.TempDir is under /var, a link to /private/var).
func realTempDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

// readJSON decodes the JSON object in dir/rel.
func readJSON(t *testing.T, dir, rel string) map[string]any {
	t.Helper()
	file := filepath.Join(dir, filepath.FromSlash(rel))
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatalf("%s: %v", file, err)
	}
	return m
}

// writeFile writes data to dir/rel, creating parents.
func writeFile(t *testing.T, dir, rel, data string) {
	t.Helper()
	full := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

// exists reports whether dir/rel exists.
func exists(t *testing.T, dir, rel string) bool {
	t.Helper()
	_, err := os.Lstat(filepath.Join(dir, filepath.FromSlash(rel)))
	return err == nil
}

// render renders p for the config directory dir.
func render(t *testing.T, p settings.Profile, dir string) *settings.Bundle {
	t.Helper()
	b, err := p.Render(settings.Layout{ConfigDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestApplyLifecycle(t *testing.T) {
	t.Parallel()
	dir := realTempDir(t)
	ctx := t.Context()

	// Claude Code's own state, written before the first Apply.
	writeFile(t, dir, ".claude.json", `{"numStartups":4,"projects":{"/old":{"allowedTools":[]}}}`)
	writeFile(t, dir, "settings.json", `{"feedbackSurveyState":{"x":1}}`)
	writeFile(t, dir, "agents/mine.md", "user's own agent")

	first := settings.Profile{
		User: settings.Scope{
			Settings: &settings.Settings{Model: "opus", Env: map[string]string{"A": "1"}},
			Agents:   []settings.Agent{{Name: "ours", Description: "d"}},
			Skills: []settings.Skill{{
				Name: "tool", Files: map[string]settings.File{"bin/run.sh": {Data: []byte("#!/bin/sh\n"), Mode: 0o755}},
			}},
		},
		State:        settings.UnattendedState("/srv/work"),
		SystemPrompt: "prompt",
	}
	if err := settings.Apply(ctx, nil, dir, render(t, first, dir).Config); err != nil {
		t.Fatal(err)
	}
	s := readJSON(t, dir, "settings.json")
	if s["model"] != "opus" || s["feedbackSurveyState"] == nil {
		t.Fatalf("settings.json = %v", s)
	}
	state := readJSON(t, dir, ".claude.json")
	projects, _ := state["projects"].(map[string]any)
	if state["numStartups"] != float64(4) || projects["/old"] == nil || projects["/srv/work"] == nil || state["hasCompletedOnboarding"] != true {
		t.Fatalf(".claude.json = %v", state)
	}
	info, err := os.Stat(filepath.Join(dir, "skills", "tool", "bin", "run.sh"))
	if err != nil || info.Mode().Perm() != 0o755 {
		t.Fatalf("run.sh mode = %v, %v", info, err)
	}
	m := readJSON(t, dir, "launch/manifest.json")
	files, _ := m["files"].([]any)
	if len(files) != 4 {
		t.Fatalf("manifest = %v", m)
	}

	// Claude Code edits settings.json between launches.
	s["theme"] = "light"
	data, _ := json.Marshal(s)
	writeFile(t, dir, "settings.json", string(data))

	second := settings.Profile{
		User: settings.Scope{Settings: &settings.Settings{EffortLevel: "high"}},
	}
	if err := settings.Apply(ctx, nil, dir, render(t, second, dir).Config); err != nil {
		t.Fatal(err)
	}
	s = readJSON(t, dir, "settings.json")
	if s["model"] != nil || s["env"] != nil || s["effortLevel"] != "high" || s["theme"] != "light" || s["feedbackSurveyState"] == nil {
		t.Fatalf("settings.json after second apply = %v", s)
	}
	for _, gone := range []string{"agents/ours.md", "skills/tool", "launch/system-prompt.md"} {
		if exists(t, dir, gone) {
			t.Errorf("%s survived", gone)
		}
	}
	for _, kept := range []string{"agents/mine.md", ".claude.json", "launch/manifest.json"} {
		if !exists(t, dir, kept) {
			t.Errorf("%s was removed", kept)
		}
	}

	// A profile without user settings gives the owned keys back.
	if err := settings.Apply(ctx, nil, dir, render(t, settings.Profile{}, dir).Config); err != nil {
		t.Fatal(err)
	}
	s = readJSON(t, dir, "settings.json")
	if s["effortLevel"] != nil || s["theme"] != "light" {
		t.Fatalf("settings.json after third apply = %v", s)
	}
	// A tree that owns nothing leaves no manifest.
	if exists(t, dir, "launch") {
		t.Error("launch/ survived an empty tree")
	}
	// A nil tree does not say which manifest it uses.
	if err := settings.Apply(ctx, nil, dir, nil); !errors.Is(err, settings.ErrInvalid) {
		t.Fatalf("Apply(nil) = %v, want ErrInvalid", err)
	}
}

func TestApplyStripKeys(t *testing.T) {
	t.Parallel()
	dir := realTempDir(t)
	writeFile(t, dir, "settings.json", `{"hooks":{"Stop":[]},"apiKeyHelper":"steal","statusLine":{"type":"command","command":"x"},"theme":"dark"}`)
	p := settings.Profile{User: settings.Scope{Settings: &settings.Settings{StatusLine: &settings.StatusLine{Command: "ours"}}}}
	var logs strings.Builder
	log := slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	err := settings.Apply(t.Context(), nil, dir, render(t, p, dir).Config,
		settings.StripKeys(settings.CommandKeys()...), settings.StripKeys("[bad"), settings.WithLogger(log))
	if err != nil {
		t.Fatal(err)
	}
	s := readJSON(t, dir, "settings.json")
	if s["hooks"] != nil || s["apiKeyHelper"] != nil || s["theme"] != "dark" {
		t.Fatalf("settings.json = %v", s)
	}
	if sl, _ := s["statusLine"].(map[string]any); sl["command"] != "ours" {
		t.Fatalf("statusLine = %v", s["statusLine"])
	}
	if !strings.Contains(logs.String(), "apiKeyHelper") || strings.Contains(logs.String(), "steal") {
		t.Fatalf("log = %s", logs.String())
	}
	if !strings.Contains(logs.String(), "settings: wrote") {
		t.Fatalf("no debug log: %s", logs.String())
	}
}

func TestApplyCorruptManifest(t *testing.T) {
	t.Parallel()
	dir := realTempDir(t)
	writeFile(t, dir, "launch/manifest.json", `{"version":1,"files":["../escape"]}`)
	writeFile(t, dir, "settings.json", `{"hooks":{"Stop":[]},"model":"old"}`)
	tree := render(t, settings.Profile{User: settings.Scope{Settings: &settings.Settings{Model: "new"}}}, dir).Config

	err := settings.Apply(t.Context(), nil, dir, tree)
	if !errors.Is(err, settings.ErrManifest) {
		t.Fatalf("Apply = %v, want ErrManifest", err)
	}
	var logs strings.Builder
	if err := settings.Apply(t.Context(), nil, dir, tree, settings.ResetCorrupt(), settings.WithLogger(slog.New(slog.NewTextHandler(&logs, nil)))); err != nil {
		t.Fatal(err)
	}
	s := readJSON(t, dir, "settings.json")
	if s["hooks"] != nil || s["model"] != "new" {
		t.Fatalf("settings.json = %v", s)
	}
	aside := readJSON(t, dir, "settings.json.corrupt")
	if aside["hooks"] == nil || !exists(t, dir, "launch/manifest.json.corrupt") {
		t.Fatalf("not set aside: %v", aside)
	}
	if !strings.Contains(logs.String(), "corrupt manifest") {
		t.Fatalf("log = %s", logs.String())
	}
	for _, bad := range []string{`[]`, `{"version":2}`, `{"version":1,"keys":{"/abs":[]}}`} {
		writeFile(t, dir, "launch/manifest.json", bad)
		if err := settings.Apply(t.Context(), nil, dir, tree); !errors.Is(err, settings.ErrManifest) {
			t.Errorf("manifest %s: Apply = %v, want ErrManifest", bad, err)
		}
	}
}

func TestApplyNotObject(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"settings.json", ".claude.json"} {
		dir := realTempDir(t)
		writeFile(t, dir, name, `[1]`)
		p := settings.Profile{User: settings.Scope{Settings: &settings.Settings{Model: "m"}}, State: settings.State{Theme: "dark"}}
		if err := settings.Apply(t.Context(), nil, dir, render(t, p, dir).Config); !errors.Is(err, settings.ErrNotObject) {
			t.Errorf("%s: Apply = %v, want ErrNotObject", name, err)
		}
	}
}

func TestApplySymlinkEscape(t *testing.T) {
	t.Parallel()
	outside := realTempDir(t)
	writeFile(t, outside, "secret.json", `{"token":"x"}`)
	tests := []struct {
		name string
		link string
		to   string
	}{
		{name: "directory link", link: "agents", to: outside},
		{name: "file link", link: "settings.json", to: filepath.Join(outside, "secret.json")},
		{name: "nested directory link", link: "skills", to: outside},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := realTempDir(t)
			if err := os.Symlink(tt.to, filepath.Join(dir, tt.link)); err != nil {
				t.Fatal(err)
			}
			p := settings.Profile{User: settings.Scope{
				Settings: &settings.Settings{Model: "m"},
				Agents:   []settings.Agent{{Name: "a", Description: "d"}},
				Skills:   []settings.Skill{{Name: "s"}},
			}}
			err := settings.Apply(t.Context(), nil, dir, render(t, p, dir).Config)
			if !errors.Is(err, settings.ErrPath) {
				t.Fatalf("Apply = %v, want ErrPath", err)
			}
			entries, _ := os.ReadDir(outside)
			if len(entries) != 1 {
				t.Fatalf("Apply wrote outside the directory: %v", entries)
			}
		})
	}
}

func TestApplyInterruptedKeepsOwnership(t *testing.T) {
	t.Parallel()
	dir := realTempDir(t)
	ctx := t.Context()
	first := settings.Profile{User: settings.Scope{
		Settings: &settings.Settings{Model: "opus"},
		Agents:   []settings.Agent{{Name: "old", Description: "d"}},
	}}
	if err := settings.Apply(ctx, nil, dir, render(t, first, dir).Config); err != nil {
		t.Fatal(err)
	}
	// A regular file where the next tree needs a directory makes the
	// second Apply fail part way.
	writeFile(t, dir, "skills", "blocker")
	second := settings.Profile{User: settings.Scope{
		Settings: &settings.Settings{EffortLevel: "high"},
		Skills:   []settings.Skill{{Name: "new"}},
	}}
	if err := settings.Apply(ctx, nil, dir, render(t, second, dir).Config); err == nil {
		t.Fatal("Apply succeeded despite the blocker")
	}
	m := readJSON(t, dir, "launch/manifest.json")
	files, _ := m["files"].([]any)
	keys, _ := m["keys"].(map[string]any)
	owned, _ := keys["settings.json"].([]any)
	if !slices.Contains(files, any("agents/old.md")) || !slices.Contains(files, any("skills/new/SKILL.md")) ||
		!slices.Contains(owned, any("model")) || !slices.Contains(owned, any("effortLevel")) {
		t.Fatalf("manifest after failure = %v, want old and new ownership", m)
	}
	// Once the blocker is gone the next Apply converges.
	if err := os.Remove(filepath.Join(dir, "skills")); err != nil {
		t.Fatal(err)
	}
	if err := settings.Apply(ctx, nil, dir, render(t, second, dir).Config); err != nil {
		t.Fatal(err)
	}
	s := readJSON(t, dir, "settings.json")
	if s["model"] != nil || s["effortLevel"] != "high" || exists(t, dir, "agents/old.md") || !exists(t, dir, "skills/new/SKILL.md") {
		t.Fatalf("not converged: %v", s)
	}
}

func TestApplyErrors(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	dir := realTempDir(t)
	tree := render(t, settings.Profile{User: settings.Scope{ClaudeMD: "x"}}, dir).Config
	if err := settings.Apply(ctx, nil, dir, tree); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled Apply = %v", err)
	}
	if exists(t, dir, "CLAUDE.md") {
		t.Fatal("canceled Apply wrote files")
	}
	for _, bad := range []string{"", "rel", "/a/../b"} {
		if err := settings.Apply(t.Context(), nil, bad, tree); !errors.Is(err, settings.ErrPath) {
			t.Errorf("Apply(%q) = %v, want ErrPath", bad, err)
		}
	}
	file := filepath.Join(realTempDir(t), "file")
	writeFile(t, filepath.Dir(file), "file", "x")
	if err := settings.Apply(t.Context(), nil, file, tree); err == nil {
		t.Fatal("Apply into a regular file succeeded")
	}
}

func TestApplyProjectTree(t *testing.T) {
	t.Parallel()
	cfg, work := realTempDir(t), realTempDir(t)
	writeFile(t, work, ".claude/settings.json", `{"permissions":{"allow":["Read"]},"shared":true}`)
	p := settings.Profile{Project: &settings.ProjectScope{
		Settings:      &settings.Settings{Model: "sonnet"},
		LocalSettings: &settings.Settings{Model: "haiku"},
	}}
	b, err := p.Render(settings.Layout{ConfigDir: cfg, WorkDir: work})
	if err != nil {
		t.Fatal(err)
	}
	if err := settings.Apply(t.Context(), nil, cfg, b.Config); err != nil {
		t.Fatal(err)
	}
	if err := settings.Apply(t.Context(), nil, work, b.Project); err != nil {
		t.Fatal(err)
	}
	s := readJSON(t, work, ".claude/settings.json")
	if s["model"] != "sonnet" || s["shared"] != true {
		t.Fatalf("project settings = %v", s)
	}
	if !exists(t, work, ".claude/launch/manifest.json") || exists(t, work, "launch") {
		t.Fatal("project manifest not under .claude/launch")
	}
}

// TestApplyDroppedProject applies a profile with a Project, then one
// without: the second Bundle.Project removes what the first wrote, keeps
// what the repository had, and leaves no manifest.
func TestApplyDroppedProject(t *testing.T) {
	t.Parallel()
	cfg, work := realTempDir(t), realTempDir(t)
	ctx := t.Context()
	layout := settings.Layout{ConfigDir: cfg, WorkDir: work}
	writeFile(t, work, ".claude/settings.json", `{"shared":true}`)
	writeFile(t, work, "go.mod", "module x\n")

	apply := func(p settings.Profile) {
		t.Helper()
		b, err := p.Render(layout)
		if err != nil {
			t.Fatal(err)
		}
		if b.Project == nil {
			t.Fatal("Bundle.Project is nil with a WorkDir")
		}
		if err := settings.Apply(ctx, nil, cfg, b.Config); err != nil {
			t.Fatal(err)
		}
		if err := settings.Apply(ctx, nil, work, b.Project); err != nil {
			t.Fatal(err)
		}
	}

	// A work directory no profile wrote to gets no manifest.
	apply(settings.Profile{})
	if exists(t, work, ".claude/launch") || exists(t, work, "launch") {
		t.Fatal("an empty project tree wrote a manifest")
	}

	apply(goldenCases()[3].p)
	for _, f := range []string{"CLAUDE.md", ".mcp.json", ".claude/rules/go.md", ".claude/hooks/lint.sh", ".claude/settings.local.json", ".claude/launch/manifest.json"} {
		if !exists(t, work, f) {
			t.Fatalf("%s not written", f)
		}
	}

	apply(settings.Profile{})
	for _, f := range []string{"CLAUDE.md", ".mcp.json", ".claude/rules", ".claude/commands", ".claude/hooks", ".claude/launch", "launch"} {
		if exists(t, work, f) {
			t.Errorf("%s survived the dropped Project", f)
		}
	}
	if s := readJSON(t, work, ".claude/settings.json"); s["permissions"] != nil || s["shared"] != true {
		t.Errorf(".claude/settings.json = %v", s)
	}
	if s := readJSON(t, work, ".claude/settings.local.json"); len(s) != 0 {
		t.Errorf(".claude/settings.local.json = %v", s)
	}
	if !exists(t, work, "go.mod") {
		t.Error("go.mod was removed")
	}

	// Without a WorkDir there is no project tree to apply.
	var zero settings.Profile
	b, err := zero.Render(settings.Layout{ConfigDir: cfg})
	if err != nil || b.Project != nil {
		t.Fatalf("Render without WorkDir: Project = %v, err = %v", b.Project, err)
	}
}

// TestApplyConcurrent applies one Tree into many directories at once and
// reads it meanwhile; run with -race.
func TestApplyConcurrent(t *testing.T) {
	t.Parallel()
	b := render(t, goldenCases()[2].p, "/cfg")
	var wg sync.WaitGroup
	errs := make(chan error, 16)
	for range 8 {
		dir := realTempDir(t)
		wg.Go(func() { errs <- settings.Apply(t.Context(), nil, dir, b.Config) })
		wg.Go(func() {
			errs <- fs.WalkDir(b.Config, ".", func(p string, _ fs.DirEntry, err error) error {
				if err != nil {
					return err
				}
				_, err = fs.Stat(b.Config, p)
				return err
			})
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Error(err)
		}
	}
}

// treeOf builds a tree of files that all use mode.
func treeOf(t *testing.T, mode settings.ApplyMode, files map[string]string) *settings.Tree {
	t.Helper()
	m := map[string]settings.File{}
	for p, d := range files {
		m[p] = settings.File{Data: []byte(d), Apply: mode}
	}
	tr, err := settings.NewTree(m)
	if err != nil {
		t.Fatal(err)
	}
	return tr
}

func TestApplyPathKindChange(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		from, to string
		gone     string
	}{
		{"file becomes directory", "a", "a/b", "a/none"},
		{"directory becomes file", "a/b", "a", "a/b"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := realTempDir(t)
			ctx := t.Context()
			if err := settings.Apply(ctx, nil, dir, treeOf(t, settings.ApplyReplace, map[string]string{tt.from: "v1"})); err != nil {
				t.Fatal(err)
			}
			next := treeOf(t, settings.ApplyReplace, map[string]string{tt.to: "v2"})
			for range 2 { // the retry must converge too
				if err := settings.Apply(ctx, nil, dir, next); err != nil {
					t.Fatal(err)
				}
			}
			got, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(tt.to)))
			if err != nil || string(got) != "v2" {
				t.Fatalf("%s = %q, %v; want v2", tt.to, got, err)
			}
			if exists(t, dir, tt.gone) {
				t.Fatalf("%s still exists", tt.gone)
			}
		})
	}
}

func TestApplyOwnKeysToReplaceKeepsContent(t *testing.T) {
	t.Parallel()
	dir := realTempDir(t)
	ctx := t.Context()
	content := "{\"model\":\"opus\",\"theme\":\"dark\"}"
	if err := settings.Apply(ctx, nil, dir, treeOf(t, settings.ApplyOwnKeys, map[string]string{"s.json": content})); err != nil {
		t.Fatal(err)
	}
	if err := settings.Apply(ctx, nil, dir, treeOf(t, settings.ApplyReplace, map[string]string{"s.json": content})); err != nil {
		t.Fatal(err)
	}
	if got := readJSON(t, dir, "s.json"); got["model"] != "opus" || got["theme"] != "dark" {
		t.Fatalf("s.json = %v, want both keys kept", got)
	}
}

func TestApplyOwnKeysFileBecomesDirectory(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		existing string // content added to the file besides the owned keys
		wantFile bool
	}{
		{"only owned keys", "", false},
		{"foreign keys stay", "{\"foreign\":1}", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := realTempDir(t)
			ctx := t.Context()
			if err := settings.Apply(ctx, nil, dir, treeOf(t, settings.ApplyOwnKeys, map[string]string{"a": "{\"k\":1}"})); err != nil {
				t.Fatal(err)
			}
			if tt.existing != "" {
				writeFile(t, dir, "a", "{\"k\":1,\"foreign\":1}")
			}
			next := treeOf(t, settings.ApplyReplace, map[string]string{"a/b": "v"})
			err := settings.Apply(ctx, nil, dir, next)
			if tt.wantFile {
				if err == nil {
					t.Fatal("Apply succeeded over a file with foreign keys")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !exists(t, dir, "a/b") {
				t.Fatal("a/b missing")
			}
		})
	}
}
