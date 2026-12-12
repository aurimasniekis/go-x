package hostexec

import (
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"
)

// prepared is a validated Cmd merged with its Host's defaults.
type prepared struct {
	args  []string
	env   []string // the Host's entries, then the Cmd's
	unset []string // names to remove that env does not set again
	dir   string
}

func (c *Cmd) prepare() (prepared, error) {
	h := c.host
	if len(c.Args) == 0 || c.Args[0] == "" {
		return prepared{}, invalid("empty program name")
	}
	if strings.HasPrefix(c.Args[0], "-") {
		return prepared{}, invalid(fmt.Sprintf("program name %q starts with '-'", c.Args[0]))
	}
	for _, a := range c.Args {
		if strings.IndexByte(a, 0) >= 0 {
			return prepared{}, invalid("argument contains NUL")
		}
	}
	env := slices.Concat(h.cfg.env, c.Env)
	set := make(map[string]bool, len(env))
	for _, kv := range env {
		name, value, ok := strings.Cut(kv, "=")
		if !ok {
			return prepared{}, invalid(fmt.Sprintf("environment entry %q has no '='", name))
		}
		if err := checkName(name); err != nil {
			return prepared{}, err
		}
		if strings.IndexByte(value, 0) >= 0 {
			return prepared{}, invalid(fmt.Sprintf("value of %s contains NUL", name))
		}
		set[name] = true
	}
	var unset []string
	for _, name := range slices.Concat(h.cfg.unset, c.Unset) {
		if err := checkName(name); err != nil {
			return prepared{}, err
		}
		if !set[name] && !slices.Contains(unset, name) {
			unset = append(unset, name)
		}
	}
	dir := c.Dir
	if dir == "" {
		dir = h.cfg.dir
	}
	if dir != "" {
		if err := checkPath("chdir", dir); err != nil {
			return prepared{}, err
		}
	}
	return prepared{args: c.Args, env: env, unset: unset, dir: dir}, nil
}

// checkName reports whether name is a portable environment variable name
// that does not collide with the wrapper's own variables.
func checkName(name string) error {
	if name == "" || strings.HasPrefix(name, "_hx_") {
		return invalid(fmt.Sprintf("bad environment variable name %q", name))
	}
	for i := range len(name) {
		c := name[i]
		switch {
		case c == '_', 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z':
		case '0' <= c && c <= '9' && i > 0:
		default:
			return invalid(fmt.Sprintf("bad environment variable name %q", name))
		}
	}
	return nil
}

// checkPath reports whether p is an absolute path without NUL bytes.
func checkPath(op, p string) error {
	if !path.IsAbs(p) || strings.IndexByte(p, 0) >= 0 {
		return &fs.PathError{Op: op, Path: p, Err: fs.ErrInvalid}
	}
	return nil
}

func invalid(what string) error {
	return fmt.Errorf("hostexec: %s: %w", what, fs.ErrInvalid)
}
