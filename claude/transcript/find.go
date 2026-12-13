package transcript

import (
	"errors"
	"fmt"
	"io/fs"
	"path"
	"strings"
)

// ErrNotFound is returned by [Find] when no transcript exists for the
// session.
var ErrNotFound = errors.New("transcript: session transcript not found")

// ErrInvalidName is returned by [Find] when the session ID or project key
// is not a single plain path element.
var ErrInvalidName = errors.New("transcript: invalid session id or project key")

// Find returns the path of the transcript of session sessionID inside
// fsys, an [fs.FS] rooted at the Claude Code config directory (for
// example os.DirFS of the directory CLAUDE_CONFIG_DIR points at). The
// path is slash separated and relative to that root:
// projects/<project key>/<sessionID>.jsonl.
//
// A non-empty projectKey (see settings.ProjectKey in claude/settings)
// looks only in that project's directory. An empty projectKey searches
// every project, where symlinked project directories are skipped; with a
// key, a symlinked project directory or transcript file is followed.
// When several projects hold the session, which happens when a session
// was resumed from another directory, the most recently modified file
// wins.
//
// Find returns an error wrapping [ErrNotFound] when there is no such
// file, and one wrapping [ErrInvalidName] when sessionID or projectKey
// is not a single path element.
func Find(fsys fs.FS, projectKey, sessionID string) (string, error) {
	if !element(sessionID) {
		return "", fmt.Errorf("%w: session id %q", ErrInvalidName, sessionID)
	}
	name := sessionID + ".jsonl"
	if projectKey != "" {
		if !element(projectKey) {
			return "", fmt.Errorf("%w: project key %q", ErrInvalidName, projectKey)
		}
		p := path.Join("projects", projectKey, name)
		info, err := fs.Stat(fsys, p)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf("transcript: stat %s: %w", p, err)
		}
		if err != nil || !info.Mode().IsRegular() {
			return "", fmt.Errorf("%w: %s", ErrNotFound, p)
		}
		return p, nil
	}
	dirs, err := fs.ReadDir(fsys, "projects")
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf("%w: no projects directory", ErrNotFound)
		}
		return "", fmt.Errorf("transcript: list projects: %w", err)
	}
	var best string
	var bestTime int64
	for _, d := range dirs {
		if !d.IsDir() {
			continue
		}
		p := path.Join("projects", d.Name(), name)
		info, err := fs.Stat(fsys, p)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		if t := info.ModTime().UnixNano(); best == "" || t > bestTime {
			best, bestTime = p, t
		}
	}
	if best == "" {
		return "", fmt.Errorf("%w: session %s", ErrNotFound, sessionID)
	}
	return best, nil
}

// element reports whether s is a single, plain path element.
func element(s string) bool {
	return s != "" && s != "." && s != ".." && !strings.ContainsAny(s, "/\\\x00")
}
