package settings

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"strconv"
	"strings"
	"syscall"

	"github.com/aurimasniekis/go-x/hostexec"
)

// maxProjectKey is the longest key Claude Code uses as is.
const maxProjectKey = 200

// ProjectKey returns the name of the directory under
// $CLAUDE_CONFIG_DIR/projects where Claude Code keeps the transcripts
// and auto memory of the project at path: every character that is not an
// ASCII letter or digit becomes "-", so "/srv/my app" is "-srv-my-app".
// A key longer than 200 characters is cut to 200 and followed by "-" and
// a short hash of the whole path.
//
// path should be the real absolute path of the project root (see
// [ProjectRoot] and [State.ResolvePaths]). The rule is not documented by
// Claude Code; it was observed in 2.1.346 and may change.
func ProjectKey(path string) string {
	b := make([]byte, 0, len(path))
	for _, r := range path {
		if isAlnum(r) && r < 0x80 {
			b = append(b, byte(r))
			continue
		}
		b = append(b, '-')
		if r > 0xFFFF {
			b = append(b, '-') // JavaScript counts a surrogate pair as two characters.
		}
	}
	if len(b) <= maxProjectKey {
		return string(b)
	}
	return string(b[:maxProjectKey]) + "-" + strconv.FormatUint(uint64(jsHash(path)), 36)
}

// jsHash is the 32-bit string hash Claude Code appends to long keys:
// h = h*31 + unit, over UTF-16 code units, as an absolute value.
func jsHash(s string) uint32 {
	var h int32
	add := func(u uint16) { h = h<<5 - h + int32(u) }
	for _, r := range s {
		if r > 0xFFFF {
			r -= 0x10000
			add(uint16(0xD800 + r>>10))
			add(uint16(0xDC00 + r&0x3FF))
			continue
		}
		add(uint16(r))
	}
	if h < 0 {
		return uint32(-int64(h))
	}
	return uint32(h)
}

// ProjectRoot returns the directory whose [ProjectKey] Claude Code uses
// for a session started in dir. It walks up from dir to the first
// directory that has a .git: that directory is the root, or, when its
// .git is a file pointing into a main checkout's .git/worktrees (a
// linked git worktree), the main checkout. A .git directory or a
// submodule's .git file gives the directory itself. When no parent has
// a .git, the result is dir.
//
// h is the target, nil for this machine. It returns the context's
// error if ctx ends, and any read failure other than a missing .git or
// a .git that is a directory (a transport or permission error, for
// example) wrapped, because a guessed root would give a wrong key.
func ProjectRoot(ctx context.Context, h *hostexec.Host, dir string) (string, error) {
	h = hostOrLocal(h)
	for cur := cleanSlashPath(dir); ; {
		root, found, err := checkoutRoot(ctx, h, cur)
		if err != nil {
			return "", fmt.Errorf("settings: project root %s: %w", dir, err)
		}
		if found {
			return root, nil
		}
		if err := context.Cause(ctx); err != nil {
			return "", fmt.Errorf("settings: project root %s: %w", dir, err)
		}
		parent := path.Dir(cur)
		if parent == cur {
			return dir, nil
		}
		cur = parent
	}
}

// checkoutRoot reports whether dir holds a .git and, if so, the project
// root it implies.
func checkoutRoot(ctx context.Context, h *hostexec.Host, dir string) (root string, found bool, err error) {
	data, err := h.ReadFile(ctx, strings.TrimRight(dir, "/")+"/.git")
	switch {
	case err == nil:
	case errors.Is(err, syscall.EISDIR):
		return dir, true, nil
	case errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR):
		return "", false, nil
	default:
		return "", false, err
	}
	line, _, _ := strings.Cut(strings.TrimSpace(string(data)), "\n")
	gitdir, ok := strings.CutPrefix(line, "gitdir:")
	if !ok {
		return dir, true, nil
	}
	gitdir = strings.TrimSpace(gitdir)
	if !strings.HasPrefix(gitdir, "/") {
		gitdir = strings.TrimRight(dir, "/") + "/" + gitdir
	}
	gitdir = cleanSlashPath(gitdir)
	if i := strings.LastIndex(gitdir, "/.git/worktrees/"); i > 0 && !strings.Contains(gitdir[i+len("/.git/worktrees/"):], "/") {
		return gitdir[:i], true, nil
	}
	return dir, true, nil
}

// cleanSlashPath resolves "." and ".." elements of an absolute
// slash-separated path without touching a file system.
func cleanSlashPath(p string) string {
	var out []string
	for e := range strings.SplitSeq(p, "/") {
		switch e {
		case "", ".":
		case "..":
			if len(out) > 0 {
				out = out[:len(out)-1]
			}
		default:
			out = append(out, e)
		}
	}
	return "/" + strings.Join(out, "/")
}
