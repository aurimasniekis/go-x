package settings_test

import (
	"errors"
	"io/fs"
	"testing"
	"testing/fstest"
	"time"

	"github.com/aurimasniekis/go-x/codex/settings"
)

func TestFindSession(t *testing.T) {
	t.Parallel()
	const (
		idA = "0195a3c4-1111-7000-8000-aaaaaaaaaaaa"
		idB = "0195a3c4-2222-7000-8000-bbbbbbbbbbbb"
		idC = "0195a3c4-3333-7000-8000-cccccccccccc"
	)
	fsys := fstest.MapFS{
		"sessions/2026/12/13/rollout-2026-12-13T10-00-00-" + idA + ".jsonl": {Data: []byte(
			`{"timestamp":"2026-12-13T10:00:01.5Z","type":"session_meta","payload":{"id":"` + idA + `","timestamp":"2026-12-13T10:00:00Z","cwd":"/work/a"}}` + "\n{}\n")},
		"sessions/2026/12/13/rollout-2026-12-13T11-00-00-" + idB + ".jsonl": {Data: []byte(
			`{"id":"` + idB + `","timestamp":"2026-12-13T11:00:00Z","cwd":"/work/b"}` + "\n")},
		// No usable first line: the file name gives the ID and start.
		"sessions/2026/12/12/rollout-2026-12-12T09-30-00-" + idC + ".jsonl": {Data: []byte("not json\n")},
		"sessions/2026/12/13/notes.txt":                                     {Data: []byte("x")},
		"sessions/2026/12/13/rollout-bad.jsonl":                             {Data: []byte("x")},
	}
	at := func(s string) time.Time {
		tm, err := time.Parse(time.RFC3339, s)
		if err != nil {
			t.Fatal(err)
		}
		return tm
	}
	tests := []struct {
		name    string
		fsys    fstest.MapFS
		since   time.Time
		opts    []settings.FindOption
		wantID  string
		wantCWD string
		wantErr error
	}{
		{"newest wins", fsys, at("2026-12-01T00:00:00Z"), nil, idB, "/work/b", nil},
		{"since excludes older", fsys, at("2026-12-13T10:30:00Z"), nil, idB, "/work/b", nil},
		{"since after all", fsys, at("2026-12-14T00:00:00Z"), nil, "", "", settings.ErrNoSession},
		{"since equal is included", fsys, at("2026-12-13T11:00:00Z"), nil, idB, "/work/b", nil},
		{"in dir", fsys, at("2026-12-01T00:00:00Z"), []settings.FindOption{settings.InDir("/work/a")}, idA, "/work/a", nil},
		{"in dir without match", fsys, at("2026-12-01T00:00:00Z"), []settings.FindOption{settings.InDir("/nowhere")}, "", "", settings.ErrNoSession},
		{"file name fallback", fsys, at("2026-12-12T00:00:00Z"), []settings.FindOption{settings.InDir("")}, idB, "/work/b", nil},
		{
			"only fallback file",
			fstest.MapFS{"sessions/2026/12/12/rollout-2026-12-12T09-30-00-" + idC + ".jsonl": fsys["sessions/2026/12/12/rollout-2026-12-12T09-30-00-"+idC+".jsonl"]},
			at("2026-12-12T09:30:00Z"), nil, idC, "", nil,
		},
		{"no sessions dir", fstest.MapFS{"config.toml": {}}, time.Time{}, nil, "", "", settings.ErrNoSession},
		{"empty fs", fstest.MapFS{}, time.Time{}, nil, "", "", settings.ErrNoSession},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := settings.FindSession(tt.fsys, tt.since, tt.opts...)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("error = %v, want %v", err, tt.wantErr)
			}
			if err != nil {
				return
			}
			if got.ID != tt.wantID || got.CWD != tt.wantCWD || got.Path == "" || got.Started.IsZero() {
				t.Errorf("session = %+v, want ID %s CWD %q", got, tt.wantID, tt.wantCWD)
			}
		})
	}
}

// vanishFS reports a directory as gone when it is listed.
type vanishFS struct {
	fstest.MapFS
	dir string
}

func (v vanishFS) ReadDir(name string) ([]fs.DirEntry, error) {
	if name == v.dir {
		return nil, fs.ErrNotExist
	}
	return v.MapFS.ReadDir(name)
}

func TestFindSessionVanishedDirIsAnError(t *testing.T) {
	t.Parallel()
	const id = "0195a3c4-1111-7000-8000-aaaaaaaaaaaa"
	fsys := vanishFS{
		MapFS: fstest.MapFS{
			"sessions/2026/12/13/rollout-2026-12-13T10-00-00-" + id + ".jsonl": {Data: []byte("{}\n")},
			"sessions/2026/12/14/rollout-2026-12-14T10-00-00-" + id + ".jsonl": {Data: []byte("{}\n")},
		},
		dir: "sessions/2026/12/14",
	}
	_, err := settings.FindSession(fsys, time.Time{})
	if err == nil || errors.Is(err, settings.ErrNoSession) {
		t.Fatalf("FindSession error = %v, want a wrapped file system error", err)
	}
}

func TestFindSessionTieBreaksByPath(t *testing.T) {
	t.Parallel()
	fsys := fstest.MapFS{
		"sessions/2026/12/13/rollout-2026-12-13T10-00-00-aaaaaaaa-0000.jsonl": {Data: []byte("x")},
		"sessions/2026/12/13/rollout-2026-12-13T10-00-00-bbbbbbbb-0000.jsonl": {Data: []byte("x")},
	}
	got, err := settings.FindSession(fsys, time.Time{})
	if err != nil || got.ID != "bbbbbbbb-0000" {
		t.Fatalf("got %+v, %v", got, err)
	}
}
