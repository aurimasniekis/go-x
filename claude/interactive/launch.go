package interactive

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"path"
	"slices"
	"sort"
	"strings"

	"github.com/aurimasniekis/go-x/claude/settings"
)

// Shim says how secret environment variables reach Claude Code without
// passing through the core, which stores a terminal's environment in plain
// text. The zero Shim is [ShimPOSIX].
type Shim struct {
	self []string
}

// ShimPOSIX delivers secrets through /bin/sh: the secrets go into a file only
// the owner can read, which a small shell command sources and deletes before
// it starts Claude Code. It works on any host with a POSIX shell and needs
// nothing installed there. The file's path is in the terminal's argv; its
// content is not.
func ShimPOSIX() Shim { return Shim{} }

// ShimSelf delivers secrets through the host application's own binary:
// the terminal runs argv, then the secrets file, "--" and the Claude Code
// command, and that program must call [LaunchShim] with the file and the
// command. Nothing is parsed by a shell, but argv[0] must exist on the
// terminal's machine. Without argv it is the zero Shim, [ShimPOSIX].
func ShimSelf(argv ...string) Shim { return Shim{self: slices.Clone(argv)} }

// posixShim is the shell command of [ShimPOSIX]. The EXIT trap removes the
// file and its directory when sourcing it (or anything before the exec)
// fails; a successful exec skips the trap, and the explicit removal before it
// has already run. The names that change how the shell finds rm are refused
// in SecretEnv (see reservedName), and command -p looks rm up in the
// system's default path regardless.
const posixShim = `set -e; f=$1; shift; trap 'command -p rm -f -- "$f"; command -p rmdir -- "${f%/*}" 2>/dev/null || :' EXIT; . "$f"; command -p rm -f -- "$f"; command -p rmdir -- "${f%/*}" 2>/dev/null || :; exec env "$@"`

// reservedName reports whether name is one of the variables a sourced
// secrets file must not set (the POSIX shim only; the self shim parses no shell): the ones a POSIX shell (dash, bash) treats specially or refuses to assign, so
// that a secret cannot change how the shim finds its tools or make it fail
// half-way.
func reservedName(name string) bool {
	switch name {
	case "PATH", "IFS", "ENV", "PS1", "PS2", "PS4", "PPID", "UID", "EUID", "GID", "EGID",
		"SHELLOPTS", "BASHOPTS", "BASH_ENV", "OPTIND", "OPTARG", "LINENO", "PWD", "OLDPWD",
		"CDPATH", "MAIL", "MAILPATH", "MAILCHECK", "HISTFILE":
		return true
	}
	return false
}

// secretsFile is what the self shim reads.
type secretsFile struct {
	Env   map[string]string `json:"env"`
	Unset []string          `json:"unset,omitempty"`
}

// launchArgv builds the command a terminal runs and, when secrets are
// involved, the file content to deliver.
type plan struct {
	argv    []string
	env     map[string]string
	secrets []byte // nil when there is nothing secret
}

func (c *Client) plan(s Spec, id string) (plan, error) {
	l := s.Launch
	for name := range l.Env {
		if !validEnvName(name) {
			return plan{}, fmt.Errorf("%w: environment name %q", ErrInvalid, name)
		}
	}
	if len(l.SecretEnv) > 0 && c.secretsDir != "" && !path.IsAbs(c.secretsDir) {
		return plan{}, fmt.Errorf("%w: secrets directory %q is not absolute", ErrInvalid, c.secretsDir)
	}
	for name, v := range l.SecretEnv {
		if strings.ContainsRune(v, 0) {
			return plan{}, fmt.Errorf("%w: secret %q contains a NUL byte", ErrInvalid, name)
		}
		if !validEnvName(name) {
			return plan{}, fmt.Errorf("%w: secret environment name %q", ErrInvalid, name)
		}
		if len(c.shim.self) == 0 && reservedName(name) {
			return plan{}, fmt.Errorf("%w: secret environment name %q is special to the shell that delivers it", ErrInvalid, name)
		}
	}
	var unset []string
	for _, name := range l.Unset {
		if !validEnvName(name) {
			return plan{}, fmt.Errorf("%w: unset name %q", ErrInvalid, name)
		}
		if _, ok := l.Env[name]; ok {
			continue
		}
		if _, ok := l.SecretEnv[name]; ok {
			continue
		}
		unset = append(unset, name)
	}
	sort.Strings(unset)

	if strings.Contains(c.binary, "=") && (len(l.SecretEnv) > 0 || len(unset) > 0) {
		return plan{}, fmt.Errorf("%w: binary %q contains '=' and env(1) would read it as an assignment", ErrInvalid, c.binary)
	}
	claude := []string{c.binary}
	claude = append(claude, l.Args...)
	if s.Resume {
		claude = append(claude, "--resume", id)
	} else {
		claude = append(claude, "--session-id", id)
	}
	if s.Prompt != "" {
		claude = append(claude, "--", s.Prompt)
	}

	p := plan{env: l.Env}
	var envArgs []string
	for _, name := range unset {
		envArgs = append(envArgs, "-u", name)
	}
	switch {
	case len(l.SecretEnv) == 0 && len(unset) == 0:
		p.argv = claude
	case len(l.SecretEnv) == 0:
		p.argv = append(append([]string{"env"}, envArgs...), claude...)
	case len(c.shim.self) > 0:
		data, err := json.Marshal(secretsFile{Env: l.SecretEnv, Unset: unset})
		if err != nil {
			return plan{}, fmt.Errorf("interactive: encode secrets: %w", err)
		}
		p.secrets = data
		p.argv = append(slices.Clone(c.shim.self), "\x00file", "--")
		p.argv = append(p.argv, claude...)
	default:
		names := make([]string, 0, len(l.SecretEnv))
		for name := range l.SecretEnv {
			names = append(names, name)
		}
		sort.Strings(names)
		var b strings.Builder
		for _, name := range names {
			fmt.Fprintf(&b, "export %s=%s\n", name, settings.ShellQuote(l.SecretEnv[name]))
		}
		p.secrets = []byte(b.String())
		p.argv = []string{"/bin/sh", "-c", posixShim, "sh", "\x00file"}
		p.argv = append(p.argv, envArgs...)
		p.argv = append(p.argv, claude...)
	}
	return p, nil
}

// deliver writes the secrets file on the host and puts its path into argv.
// It returns the directory to remove if the terminal fails to start.
func (c *Client) deliver(ctx context.Context, p *plan) (dir string, err error) {
	if p.secrets == nil {
		return "", nil
	}
	dir, err = c.host.MkdirTemp(ctx, c.secretsDir, secretsPattern)
	if err != nil {
		return "", fmt.Errorf("interactive: create secrets directory: %w", err)
	}
	file := path.Join(dir, "env")
	if err := c.host.WriteFile(ctx, file, p.secrets, 0o600); err != nil {
		_ = c.host.RemoveAll(context.WithoutCancel(ctx), dir)
		return "", fmt.Errorf("interactive: write secrets file: %w", err)
	}
	for i, a := range p.argv {
		if a == "\x00file" {
			p.argv[i] = file
		}
	}
	return dir, nil
}

func validEnvName(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		switch {
		case r == '_', r >= 'A' && r <= 'Z', r >= 'a' && r <= 'z':
		case r >= '0' && r <= '9' && i > 0:
		default:
			return false
		}
	}
	return true
}

// validSessionID reports whether s is a UUID in its 36-character form.
func validSessionID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i := range len(s) {
		switch c := s[i]; {
		case i == 8 || i == 13 || i == 18 || i == 23:
			if c != '-' {
				return false
			}
		case c >= '0' && c <= '9', c >= 'a' && c <= 'f', c >= 'A' && c <= 'F':
		default:
			return false
		}
	}
	return true
}

// newSessionID returns a random version 4 UUID.
func newSessionID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("interactive: session id: %w", err)
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:]), nil
}
