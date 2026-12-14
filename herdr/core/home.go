package core

import (
	"context"
	"fmt"
	"os"
	"path"
	"slices"
	"strings"

	"github.com/aurimasniekis/go-x/herdr/core/internal/endpoint"
	"github.com/aurimasniekis/go-x/hostexec"
)

// Home is an isolated herdr-core installation state: a session whose
// config, state and socket all live under Dir, apart from the user's own
// cores. Point a CLI (Home.CLI) or any program at it with Home.Env, start
// its core with CLI.StartServer, and connect with Home.Dial.
//
// Under Dir it uses config/ (XDG_CONFIG_HOME), state/ (XDG_STATE_HOME)
// and run/ (XDG_RUNTIME_DIR); the socket is run/herdr-core/SESSION.sock
// unless Socket is set. Keep Dir short: Unix socket paths are limited to
// about 100 bytes, checked against the limit of the machine the Home is
// on (see Paths and CLI). A Home is a plain value, safe to copy and
// share.
type Home struct {
	// Dir is an absolute directory on the target host.
	Dir string
	// Session is the hc session; it must not be "default" (nor empty),
	// so a Home never reaches the user's own core.
	Session string
	// Socket, when set, is where the core listens instead.
	Socket string
}

// HomePaths are the files of a Home.
type HomePaths struct {
	// Config is config.toml; Templates the folder of templates.
	Config    string
	Templates string
	// State is the session's state directory.
	State string
	// Socket is where its core listens.
	Socket string
}

func (h Home) vars() (map[string]string, error) {
	if !path.IsAbs(h.Dir) {
		return nil, fmt.Errorf("core: home: %w: dir %q is not absolute", ErrInvalid, h.Dir)
	}
	session, err := endpoint.Session(h.Session)
	if err != nil {
		return nil, fmt.Errorf("core: home: %w: %w", ErrInvalid, err)
	}
	if strings.TrimSpace(h.Session) == "" || session == "default" {
		return nil, fmt.Errorf("core: home: %w: session must be named and not \"default\"", ErrInvalid)
	}
	dir := strings.TrimRight(h.Dir, "/")
	v := map[string]string{
		"XDG_CONFIG_HOME": dir + "/config",
		"XDG_STATE_HOME":  dir + "/state",
		"XDG_RUNTIME_DIR": dir + "/run",
		"HC_SESSION":      session,
	}
	if h.Socket != "" {
		v["HC_SOCKET"] = h.Socket
	}
	return v, nil
}

// Paths returns the Home's files. It checks the socket path against
// this machine's limit (103 bytes on macOS and the BSDs, 107 on Linux):
// use it for a Home here. The methods that take a host (CLI, Write,
// WriteTemplate) check a Home on another host against that host
// instead.
//
// Errors: ErrInvalid when Dir is not absolute or Session is empty,
// "default" or not a folder name; ErrSocketPath when the socket path is
// too long for this machine.
func (h Home) Paths() (HomePaths, error) {
	return h.paths(endpoint.MaxSocketPath)
}

// pathsOn is Paths for a Home on host (nil means this machine). The
// length of a remote Home's socket path is left to the target: its
// operating system is not known here, and hc there checks the path
// against its own limit when it starts the core.
func (h Home) pathsOn(host *hostexec.Host) (HomePaths, error) {
	if isLocal(host) {
		return h.Paths()
	}
	return h.paths(noPathLimit)
}

// noPathLimit turns off the socket path length check, for paths that
// another machine checks.
const noPathLimit = 1 << 20

func isLocal(host *hostexec.Host) bool {
	return host == nil || host.String() == "local"
}

func (h Home) paths(maxPath int) (HomePaths, error) {
	v, err := h.vars()
	if err != nil {
		return HomePaths{}, err
	}
	p, err := endpoint.Resolve(endpoint.Env{
		Lookup: func(k string) (string, bool) {
			s, ok := v[k]
			return s, ok
		},
		MaxPath: maxPath,
	}, v["HC_SESSION"])
	if err != nil {
		return HomePaths{}, fmt.Errorf("core: home: %w: %w", ErrSocketPath, err)
	}
	return HomePaths{
		Config:    p.Config,
		Templates: path.Dir(p.Config) + "/templates",
		State:     p.State,
		Socket:    p.Socket,
	}, nil
}

// Env returns the "NAME=value" entries that point hc at the Home on
// this machine: XDG_CONFIG_HOME, XDG_STATE_HOME, XDG_RUNTIME_DIR,
// HC_SESSION and HC_SOCKET. Use them with Unset, for example through
// hostexec.WithEnv and hostexec.WithUnset, or WithConnectEnv. For a Home
// on another host, take CLI(host).Env instead.
//
// Errors: those of Paths.
func (h Home) Env() ([]string, error) {
	return h.envOn(nil)
}

func (h Home) envOn(host *hostexec.Host) ([]string, error) {
	v, err := h.vars()
	if err != nil {
		return nil, err
	}
	p, err := h.pathsOn(host)
	if err != nil {
		return nil, err
	}
	return []string{
		"XDG_CONFIG_HOME=" + v["XDG_CONFIG_HOME"],
		"XDG_STATE_HOME=" + v["XDG_STATE_HOME"],
		"XDG_RUNTIME_DIR=" + v["XDG_RUNTIME_DIR"],
		"HC_SESSION=" + v["HC_SESSION"],
		"HC_SOCKET=" + p.Socket,
	}, nil
}

// Unset returns the variables to remove so a program started for the
// Home does not reach the user's own core: HC_TERMINAL_ID,
// HC_TERMINAL_SOCKET, HC_SESSION and HC_SOCKET, plus every other HC_*
// variable in this process's environment, sorted. The Home's own HC_*
// values (Env) are applied after the removal, so they are kept. The
// environment is read when Unset is called; variables set on another
// host are only removed when they are in the fixed list. Safe for
// concurrent use.
func (Home) Unset() []string {
	names := []string{"HC_TERMINAL_ID", "HC_TERMINAL_SOCKET", "HC_SESSION", "HC_SOCKET"}
	for _, kv := range os.Environ() {
		if name, _, ok := strings.Cut(kv, "="); ok && strings.HasPrefix(name, "HC_") && name != "HC_" {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
}

// CLI returns a CLI for the Home on host (nil means this machine). Its
// Env holds the Home's variables, as Env returns them; pass them to
// DialCommand with WithConnectEnv to connect to a Home on another host.
//
// Errors: those of Paths, except that the socket path of a Home on
// another host is not checked here: hc on that host checks it against
// its own limit, so CLI.StartServer fails there when it is too long.
func (h Home) CLI(host *hostexec.Host) (CLI, error) {
	env, err := h.envOn(host)
	if err != nil {
		return CLI{}, err
	}
	return CLI{Host: host, Env: env, Unset: h.Unset()}, nil
}

// Dial connects to the Home's core on this machine; see DialSocket. It
// never starts one: use CLI.StartServer first.
//
// Errors: those of Paths and DialSocket.
func (h Home) Dial(ctx context.Context, opts ...Option) (*Client, error) {
	p, err := h.Paths()
	if err != nil {
		return nil, err
	}
	return DialSocket(ctx, p.Socket, opts...)
}

// Write writes cfg as the Home's config.toml on host (nil means this
// machine), making the directories with mode 0700; the file gets 0600.
//
// Errors: those of CLI and Config.MarshalText, and host's errors.
func (h Home) Write(ctx context.Context, host *hostexec.Host, cfg Config) error {
	p, err := h.pathsOn(host)
	if err != nil {
		return err
	}
	text, err := cfg.MarshalText()
	if err != nil {
		return err
	}
	return writeHostFile(ctx, host, p.Config, text)
}

// WriteTemplate writes t as templates/NAME.md beside the Home's config
// on host (nil means this machine).
//
// Errors: ErrInvalid for a name ValidTemplateName rejects; those of
// CLI and Template.MarshalText, and host's errors.
func (h Home) WriteTemplate(ctx context.Context, host *hostexec.Host, t Template) error {
	if !ValidTemplateName(t.Name) {
		return fmt.Errorf("core: template %q: %w: bad name", t.Name, ErrInvalid)
	}
	p, err := h.pathsOn(host)
	if err != nil {
		return err
	}
	text, err := t.MarshalText()
	if err != nil {
		return err
	}
	return writeHostFile(ctx, host, p.Templates+"/"+t.Name+".md", text)
}

func writeHostFile(ctx context.Context, host *hostexec.Host, name string, data []byte) error {
	if host == nil {
		host = hostexec.Local()
	}
	if err := host.MkdirAll(ctx, path.Dir(name), 0o700); err != nil {
		return fmt.Errorf("core: write %s: %w", name, err)
	}
	if err := host.WriteFile(ctx, name, data, 0o600); err != nil {
		return fmt.Errorf("core: write %s: %w", name, err)
	}
	return nil
}
