package core

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/aurimasniekis/go-x/herdr/core/internal/endpoint"
	"github.com/aurimasniekis/go-x/hostexec"
)

// DialCommand connects to a core through "herdr-core connect" run on
// host, speaking the protocol over the program's standard input and
// output: a container, an SSH host, or this machine (host nil). It is
// how herdr-core itself reaches other machines.
//
// The program is herdr-core from the target's PATH, else
// ~/.local/bin/herdr-core there, else hc from PATH; WithConnectCommand
// replaces the lookup. WithSession adds --session; WithConnectEnv runs
// the program through env(1).
//
// "herdr-core connect" starts a core on the target when none runs, and
// that core inherits the connect command's environment. WithNoAutostart
// refuses instead: DialCommand first resolves the session's endpoint on
// the target, as SocketPath does, and checks that something is there.
//
// The Client owns the program: Client.Close ends it.
//
// Errors: an error wrapping hostexec.ErrNotFound when herdr-core is not
// installed on the target; ErrNotRunning with WithNoAutostart and no
// endpoint; ErrInvalid for a bad session or connect environment entry;
// hostexec's errors starting the program (*hostexec.TransportError and
// others); and NewClient's errors.
func DialCommand(ctx context.Context, host *hostexec.Host, opts ...Option) (*Client, error) {
	o := newOptions(opts)
	if host == nil {
		host = hostexec.Local()
	}
	if o.session != "" {
		if _, err := endpoint.Session(o.session); err != nil {
			return nil, fmt.Errorf("core: dial command: %w: %w", ErrInvalid, err)
		}
	}
	for _, kv := range o.connectEnv {
		if name, _, ok := strings.Cut(kv, "="); !ok || name == "" || strings.ContainsAny(name, " \t\n") {
			return nil, fmt.Errorf("core: dial command: %w: connect environment entry %q is not NAME=value", ErrInvalid, kv)
		}
	}
	argv := o.connect
	if len(argv) == 0 {
		bin, err := findCore(ctx, host)
		if err != nil {
			return nil, err
		}
		argv = []string{bin, "connect"}
		if o.session != "" {
			argv = append(argv, "--session", o.session)
		}
	}
	if o.noAutostart {
		if err := probe(ctx, host, o); err != nil {
			return nil, err
		}
	}
	if len(o.connectEnv) > 0 {
		argv = append(append([]string{"env"}, o.connectEnv...), argv...)
	}
	conn, err := host.DialCommand(ctx, argv[0], argv[1:]...)
	if err != nil {
		return nil, fmt.Errorf("core: dial command on %s: %w", host, err)
	}
	return NewClient(ctx, conn, opts...)
}

// findCore looks up herdr-core on host as herdr-core's own remote line
// does, then hc.
func findCore(ctx context.Context, host *hostexec.Host) (string, error) {
	p, err := host.LookPath(ctx, "herdr-core")
	if err == nil {
		return p, nil
	}
	if !errors.Is(err, hostexec.ErrNotFound) {
		return "", fmt.Errorf("core: find herdr-core on %s: %w", host, err)
	}
	home, err := host.Command("sh", "-c", `printf %s "$HOME"`).Output(ctx)
	if err != nil {
		return "", fmt.Errorf("core: find herdr-core on %s: %w", host, err)
	}
	if len(home) > 0 {
		if p, err := host.LookPath(ctx, string(home)+"/.local/bin/herdr-core"); err == nil {
			return p, nil
		}
	}
	p, err = host.LookPath(ctx, "hc")
	if err != nil {
		return "", fmt.Errorf("core: find herdr-core on %s: %w", host, err)
	}
	return p, nil
}

// probeScript prints, NUL-separated, what endpoint resolution reads on
// the target.
const probeScript = `uid=$(id -u) || exit 1
d=0; [ -d "/run/user/$uid" ] && d=1
printf '%s\0' "${HOME-}" "${XDG_STATE_HOME-}" "${XDG_CONFIG_HOME-}" "${XDG_RUNTIME_DIR-}" "${HC_SOCKET-}" "${HC_SESSION-}" "$uid" "$d"`

// probe reports ErrNotRunning unless the session's endpoint exists on
// host. The connect environment overrides the target's.
func probe(ctx context.Context, host *hostexec.Host, o options) error {
	probeVars := []string{"HOME", "XDG_STATE_HOME", "XDG_CONFIG_HOME", "XDG_RUNTIME_DIR", "HC_SOCKET", "HC_SESSION"}
	out, err := host.Command("sh", "-c", probeScript).Output(ctx)
	if err != nil {
		return fmt.Errorf("core: probe %s: %w", host, err)
	}
	fields := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
	if len(fields) != len(probeVars)+2 {
		return fmt.Errorf("core: probe %s: %w: unexpected output", host, ErrProtocol)
	}
	vars := map[string]string{}
	for i, name := range probeVars {
		vars[name] = fields[i]
	}
	for _, kv := range o.connectEnv {
		name, value, _ := strings.Cut(kv, "=")
		vars[name] = value
	}
	uid, err := strconv.Atoi(fields[len(probeVars)])
	if err != nil {
		return fmt.Errorf("core: probe %s: %w: uid %q", host, ErrProtocol, fields[len(probeVars)])
	}
	runUser := fields[len(probeVars)+1] == "1"
	session := o.session
	if session == "" {
		session = vars["HC_SESSION"]
	}
	name, err := endpoint.Session(session)
	if err != nil {
		return fmt.Errorf("core: probe %s: %w: %w", host, ErrInvalid, err)
	}
	p, err := endpoint.Resolve(endpoint.Env{
		Lookup: func(k string) (string, bool) {
			v, ok := vars[k]
			return v, ok
		},
		UID:   uid,
		IsDir: func(string) bool { return runUser },
		ReadFile: func(path string) ([]byte, error) {
			return host.ReadFile(ctx, path)
		},
		MaxPath: 1 << 20, // the far side checks its own limit
	}, name)
	if err != nil {
		return fmt.Errorf("core: probe %s: %w", host, err)
	}
	check := host.Command("sh", "-c", `test -S "$1" || test -f "$1"`, "sh", p.Socket)
	if err := check.Run(ctx); err != nil {
		if _, ok := errors.AsType[*hostexec.ExitError](err); ok {
			return fmt.Errorf("core: %s on %s: %w", p.Socket, host, ErrNotRunning)
		}
		return fmt.Errorf("core: probe %s: %w", host, err)
	}
	return nil
}
