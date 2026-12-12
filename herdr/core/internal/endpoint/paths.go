// Package endpoint resolves where a herdr-core core listens, exactly as hc
// does, and speaks the hc-tcp1 loopback handshake. It reads no global
// state: callers pass the environment in.
package endpoint

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode"
)

// Errors returned by this package.
var (
	// ErrSession reports a session name that cannot be a folder name.
	ErrSession = errors.New("endpoint: invalid session name")
	// ErrTooLong reports a socket path longer than the system allows.
	ErrTooLong = errors.New("endpoint: socket path too long")
	// ErrRecord reports an unusable hc-tcp1 endpoint record.
	ErrRecord = errors.New("endpoint: bad hc-tcp1 record")
	// ErrHandshake reports a failed loopback handshake.
	ErrHandshake = errors.New("endpoint: loopback handshake failed")
)

// holderID is the length of the holder id hc appends to the holder
// socket path, plus its separator.
const holderID = 8

// Env is the environment a path is resolved in.
type Env struct {
	// Lookup reads an environment variable.
	Lookup func(string) (string, bool)
	// UID is the user id, for /run/user/UID.
	UID int
	// IsDir reports whether a path is a directory.
	IsDir func(string) bool
	// ReadFile reads a file; any error means the config is ignored, as hc
	// ignores an unreadable config.
	ReadFile func(string) ([]byte, error)
	// MaxPath is the longest Unix socket path; zero means MaxSocketPath.
	MaxPath int
}

// Paths are a session's files.
type Paths struct {
	Session string
	// Socket is where the core listens: a Unix socket, or an hc-tcp1
	// record.
	Socket string
	// Holder is the holder socket beside it.
	Holder string
	// State is the session's state directory.
	State string
	// Config is the config.toml hc reads.
	Config string
}

// Session returns the session name hc uses for raw: trimmed, "default"
// when empty. It returns ErrSession for ".", "..", control characters and
// any of / \ : * ? " < > |.
func Session(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if name == "" {
		return "default", nil
	}
	if name == "." || name == ".." || strings.ContainsFunc(name, func(r rune) bool {
		return unicode.IsControl(r) || strings.ContainsRune(`/\:*?"<>|`, r)
	}) {
		return "", fmt.Errorf("%w: %q can't be a folder name", ErrSession, name)
	}
	return name, nil
}

func (e Env) get(name string) string {
	if e.Lookup == nil {
		return ""
	}
	v, _ := e.Lookup(name)
	return v
}

// xdg returns the variable, or fallback when it is unset or empty.
func (e Env) xdg(name, fallback string) string {
	if v := e.get(name); v != "" {
		return v
	}
	return fallback
}

// Resolve returns the paths of session (already checked with Session)
// in the order hc uses: HC_SOCKET, the config's socket, then
// $XDG_RUNTIME_DIR/herdr-core, /run/user/UID/herdr-core when that
// directory exists, else the state directory.
func Resolve(env Env, session string) (Paths, error) {
	home := env.get("HOME")
	if home == "" {
		home = "/"
	}
	state := join(env.xdg("XDG_STATE_HOME", join(home, ".local/state")), "herdr-core", session)
	config := join(env.xdg("XDG_CONFIG_HOME", join(home, ".config")), "herdr-core", "config.toml")
	p := Paths{Session: session, State: state, Config: config}

	chosen := env.get("HC_SOCKET")
	if chosen == "" && env.ReadFile != nil {
		if text, err := env.ReadFile(config); err == nil {
			chosen, _ = ConfigSocket(text)
		}
	}
	if chosen != "" {
		p.Socket, p.Holder = chosen, withExtension(chosen, "holder.sock")
	} else {
		run := state
		if r := env.get("XDG_RUNTIME_DIR"); r != "" {
			run = join(r, "herdr-core")
		} else if user := "/run/user/" + strconv.Itoa(env.UID); env.IsDir != nil && env.IsDir(user) {
			run = join(user, "herdr-core")
		}
		p.Socket = join(run, session+".sock")
		p.Holder = join(run, session+".holder.sock")
	}
	maxPath := env.MaxPath
	if maxPath == 0 {
		maxPath = MaxSocketPath
	}
	longest := len(p.Holder) + 1 + holderID
	if max(len(p.Socket), longest) > maxPath {
		return Paths{}, fmt.Errorf("%w: %d bytes for session %q, this system allows %d", ErrTooLong, max(len(p.Socket), longest), session, maxPath)
	}
	return p, nil
}

// join appends parts like Rust's PathBuf::join, without cleaning the
// path, so lengths match what hc checks.
func join(base string, parts ...string) string {
	for _, part := range parts {
		switch {
		case strings.HasPrefix(part, "/"):
			base = part
		case base == "" || strings.HasSuffix(base, "/"):
			base += part
		default:
			base += "/" + part
		}
	}
	return base
}

// withExtension is Rust's Path::with_extension: the file name's last
// extension is replaced, or ext is added when it has none.
func withExtension(path, ext string) string {
	i := strings.LastIndexByte(path, '/')
	dir, name := path[:i+1], path[i+1:]
	if name == "" || name == "." || name == ".." {
		return path
	}
	if i := strings.LastIndexByte(name, '.'); i > 0 {
		name = name[:i]
	}
	return dir + name + "." + ext
}
