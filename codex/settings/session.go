package settings

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"strings"
	"time"
)

// Session is a Codex session found under CODEX_HOME/sessions.
type Session struct {
	// ID is the session ID, which "codex resume" takes.
	ID string
	// Path is the rollout file, relative to the file system given to
	// [FindSession].
	Path string
	// Started is when the session began.
	Started time.Time
	// CWD is the working directory the session ran in, if recorded.
	CWD string
}

// FindOption narrows [FindSession].
type FindOption func(*findOptions)

type findOptions struct{ cwd string }

// InDir only matches sessions whose recorded working directory is dir.
// Sessions that record none never match.
func InDir(dir string) FindOption { return func(o *findOptions) { o.cwd = dir } }

var rolloutRE = regexp.MustCompile(`^rollout-(\d{4}-\d{2}-\d{2}T\d{2}-\d{2}-\d{2})-([0-9A-Za-z-]{8,64})\.jsonl$`)

// FindSession returns the newest session that started at or after since.
// fsys is rooted at CODEX_HOME (os.DirFS(home)); sessions live in
// sessions/YYYY/MM/DD/rollout-<time>-<id>.jsonl. Codex picks its own
// session ID, so a launcher finds it here after starting Codex.
//
// A session's start comes from the first line of its file (the
// session_meta record), else from the file name, read as UTC. Files whose
// name does not look like a rollout are skipped. A rollout whose first
// line cannot be opened, is longer than 1 MiB or is not JSON is kept with
// its file-name time and no working directory (so [InDir] never matches
// it). It returns [ErrNoSession] when nothing matches, and wraps other
// file system errors, including a directory that vanishes mid-walk. A
// missing sessions directory is [ErrNoSession]. It is safe for concurrent use as far as fsys is.
func FindSession(fsys fs.FS, since time.Time, opts ...FindOption) (Session, error) {
	var o findOptions
	for _, opt := range opts {
		opt(&o)
	}
	var best Session
	found := false
	err := fs.WalkDir(fsys, "sessions", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if p == "sessions" && errors.Is(err, fs.ErrNotExist) {
				return fs.SkipAll
			}
			return err
		}
		if d.IsDir() || !rolloutRE.MatchString(d.Name()) {
			return nil
		}
		s, ok := readSession(fsys, p)
		if !ok || s.Started.Before(since) || (o.cwd != "" && s.CWD != o.cwd) {
			return nil
		}
		if !found || s.Started.After(best.Started) || (s.Started.Equal(best.Started) && s.Path > best.Path) {
			best, found = s, true
		}
		return nil
	})
	if err != nil {
		return Session{}, fmt.Errorf("settings: find session: %w", err)
	}
	if !found {
		return Session{}, ErrNoSession
	}
	return best, nil
}

// readSession reads the session of the rollout file p.
func readSession(fsys fs.FS, p string) (Session, bool) {
	m := rolloutRE.FindStringSubmatch(path.Base(p))
	s := Session{ID: m[2], Path: p}
	if t, err := time.Parse("2006-01-02T15-04-05", m[1]); err == nil {
		s.Started = t.UTC()
	}
	if f, err := fsys.Open(p); err == nil {
		defer func() { _ = f.Close() }()
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
		if sc.Scan() {
			applyMeta(&s, sc.Bytes())
		}
	}
	return s, !s.Started.IsZero()
}

// meta is the part of a rollout's first line that matters. Current files
// nest it in "payload"; older ones put it at the top.
type meta struct {
	ID        string `json:"id"`
	Timestamp string `json:"timestamp"`
	CWD       string `json:"cwd"`
	Payload   *meta  `json:"payload"`
}

func applyMeta(s *Session, line []byte) {
	var m meta
	if json.Unmarshal(line, &m) != nil {
		return
	}
	if m.Payload != nil {
		m = *m.Payload
	}
	if m.ID != "" && !strings.ContainsAny(m.ID, " /") {
		s.ID = m.ID
	}
	if t, err := time.Parse(time.RFC3339Nano, m.Timestamp); err == nil {
		s.Started = t.UTC()
	}
	s.CWD = m.CWD
}
