package settings_test

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/aurimasniekis/go-x/claude/settings"
)

func TestUnattendedState(t *testing.T) {
	t.Parallel()
	out, err := json.Marshal(settings.UnattendedState("/srv/work", "/srv/memory"))
	if err != nil {
		t.Fatal(err)
	}
	want := `{"autoModeEnvSetup":{"dismissed":true},"hasCompletedOnboarding":true,"lspRecommendationDisabled":true,"projects":{"/srv/memory":{"hasTrustDialogAccepted":true},"/srv/work":{"hasTrustDialogAccepted":true}},"theme":"dark"}`
	if string(out) != want {
		t.Fatalf("UnattendedState = %s", out)
	}
	if s := settings.UnattendedState(); s.Projects != nil {
		t.Fatalf("no trusted dirs: Projects = %v", s.Projects)
	}
}

func TestParseState(t *testing.T) {
	t.Parallel()
	in := `{"numStartups":3,"projects":{"/w":{"hasTrustDialogAccepted":true,"mcpServers":{}}},"codeModeCaveatsAcceptedV1":true,"codeModeAutoModeCaveatAcceptedV1":false}`
	s, err := settings.ParseState([]byte(in))
	if err != nil {
		t.Fatal(err)
	}
	if !*s.CodeModeCaveatsAccepted || *s.CodeModeAutoModeCaveatAccepted || string(s.Projects["/w"].Extra["mcpServers"]) != "{}" {
		t.Fatalf("decoded %+v", s)
	}
	out, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	if !jsonEqual(t, out, []byte(in)) {
		t.Fatalf("round trip = %s", out)
	}
	for _, bad := range []string{`[]`, `{"projects":{"/w":1}}`} {
		if _, err := settings.ParseState([]byte(bad)); !errors.Is(err, settings.ErrSyntax) {
			t.Errorf("ParseState(%s) = %v, want ErrSyntax", bad, err)
		}
	}
}

func TestStateResolvePaths(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "real"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "real"), filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	want, err := filepath.EvalSymlinks(filepath.Join(dir, "real"))
	if err != nil {
		t.Fatal(err)
	}
	s := settings.UnattendedState(filepath.Join(dir, "link"))
	s.Projects[filepath.Join(dir, "link")] = settings.ProjectState{
		HasTrustDialogAccepted: new(true),
		Extra:                  map[string]json.RawMessage{"k": json.RawMessage(`1`)},
	}
	got, err := s.ResolvePaths(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Projects) != 1 || got.Projects[want].HasTrustDialogAccepted == nil || string(got.Projects[want].Extra["k"]) != "1" {
		t.Fatalf("Projects = %v, want key %s", got.Projects, want)
	}
	if _, ok := s.Projects[filepath.Join(dir, "link")]; !ok {
		t.Fatal("ResolvePaths modified its receiver")
	}
	missing := settings.UnattendedState(filepath.Join(dir, "missing"))
	if _, err := missing.ResolvePaths(t.Context(), nil); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("missing dir: %v, want fs.ErrNotExist", err)
	}
	empty, err := settings.State{Theme: "light"}.ResolvePaths(t.Context(), nil)
	if err != nil || empty.Theme != "light" {
		t.Fatalf("no projects: %+v, %v", empty, err)
	}
}
