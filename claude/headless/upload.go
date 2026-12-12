package headless

import (
	"context"
	"fmt"
	"io/fs"
	"log/slog"
	"path"
	"time"

	"github.com/aurimasniekis/go-x/hostexec"
)

// cleanupTimeout bounds the removal of temporary uploads.
const cleanupTimeout = time.Minute

// upload is one WithConfigFS or WithFiles.
type upload struct {
	fsys   fs.FS
	target string // absolute path on the target; "" for a temporary directory
	config bool   // WithConfigFS: the CLAUDE_CONFIG_DIR
	temp   bool   // target is a temporary directory made at start
}

// WithConfigFS copies fsys to the target as claude's configuration
// directory (CLAUDE_CONFIG_DIR): settings.json, CLAUDE.md, agents/,
// skills/ and so on. target is an absolute path on the target that must
// not exist yet (its parent must); the directory is left in place, so
// later runs can use it with WithConfigDir. Sessions are stored there,
// which resuming needs. An empty target means a new temporary directory,
// removed when claude exits, after which the session cannot be resumed.
//
// It conflicts with WithConfigDir. Only regular files and directories can
// be copied; see [hostexec.Host.WriteFS]. Upload errors are returned by
// Run, Query and Start.
func WithConfigFS(fsys fs.FS, target string) Option {
	return func(c *config) {
		if fsys == nil {
			c.invalid("nil file system for WithConfigFS")
			return
		}
		c.uploads = withoutConfig(c.uploads)
		c.uploads = append(c.uploads, upload{fsys: fsys, target: target, config: true})
	}
}

// withoutConfig drops an earlier WithConfigFS: the last one wins.
func withoutConfig(us []upload) []upload {
	out := us[:0:0]
	for _, u := range us {
		if !u.config {
			out = append(out, u)
		}
	}
	return out
}

// WithFiles copies fsys to target, an absolute path on the target that
// must not exist yet (its parent must). The directory is left in place.
// An empty target means a new temporary directory, removed when claude
// exits, in which claude runs unless WithDir is set; this is the way to
// give a remote claude a workspace. Repeated calls add uploads; with
// several empty targets claude runs in the first.
//
// Only regular files and directories can be copied; see
// [hostexec.Host.WriteFS]. Upload errors are returned by Run, Query and
// Start.
func WithFiles(target string, fsys fs.FS) Option {
	return func(c *config) {
		if fsys == nil {
			c.invalid("nil file system for WithFiles")
			return
		}
		c.uploads = append(c.uploads, upload{fsys: fsys, target: target})
	}
}

// uploadEnv applies uploads to the command: the configuration directory
// and the working directory.
func (c *config) uploadEnv(cmd *Command) error {
	dirSet := c.dir != ""
	for _, u := range c.uploads {
		if u.target == "" {
			return ErrNoTarget
		}
		switch {
		case u.config:
			cmd.Env = append(cmd.Env, "CLAUDE_CONFIG_DIR="+u.target)
		case u.temp && !dirSet:
			cmd.Dir, dirSet = u.target, true
		}
	}
	return nil
}

// uploadAll copies the uploads to the host, choosing temporary targets,
// and returns a function that removes the temporary ones. On failure it
// removes what it created.
func (c *config) uploadAll(ctx context.Context, log *slog.Logger) (func(), error) {
	if len(c.uploads) == 0 {
		return func() {}, nil
	}
	h := c.host
	if h == nil {
		h = hostexec.Local()
	}
	var temps, created []string
	remove := func(dirs []string) {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
		defer cancel()
		for _, d := range dirs {
			if err := h.RemoveAll(ctx, d); err != nil {
				log.WarnContext(ctx, "headless: remove upload", "dir", d, "error", err)
			}
		}
	}
	for i := range c.uploads {
		u := &c.uploads[i]
		if u.target == "" {
			tmp, err := h.MkdirTemp(ctx, "", "claude-headless-*")
			if err != nil {
				remove(append(temps, created...))
				return nil, fmt.Errorf("headless: upload: %w", err)
			}
			temps = append(temps, tmp)
			name := "files"
			if u.config {
				name = "config"
			}
			u.target, u.temp = path.Join(tmp, name), true
		}
		if err := h.WriteFS(ctx, u.target, u.fsys); err != nil {
			remove(append(temps, created...))
			return nil, fmt.Errorf("headless: upload: %w", err)
		}
		if !u.temp {
			created = append(created, u.target)
		}
	}
	return func() { remove(temps) }, nil
}
