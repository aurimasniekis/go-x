package hostexec

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"

	"github.com/aurimasniekis/go-x/hostexec/internal/script"
	"github.com/aurimasniekis/go-x/hostexec/internal/shquote"
)

// Engine is a container engine whose command-line client hostexec drives.
type Engine int

const (
	// EngineDocker is Docker, through the docker client.
	EngineDocker Engine = iota
	// EnginePodman is Podman, through the podman client.
	EnginePodman
)

// String returns the engine's client name: "docker" or "podman".
func (e Engine) String() string {
	switch e {
	case EngineDocker:
		return "docker"
	case EnginePodman:
		return "podman"
	default:
		return "Engine(" + strconv.Itoa(int(e)) + ")"
	}
}

type containerConfig struct {
	common     commonConfig
	user       string
	binary     string
	engineArgs []string
	engineHost *Host

	// Used by StartContainer only.
	name    string
	network string
	volumes []string
	runArgs []string
}

// containerOption applies to existing and started containers.
type containerOption func(cfg *containerConfig)

func (o containerOption) applyContainer(cfg *containerConfig) { o(cfg) }
func (o containerOption) applyStart(cfg *containerConfig)     { o(cfg) }

// startOption applies to StartContainer only.
type startOption func(cfg *containerConfig)

func (o startOption) applyStart(cfg *containerConfig) { o(cfg) }

// remoteOption applies to SSH and container Hosts.
type remoteOption struct {
	ssh       func(cfg *sshConfig)
	container func(cfg *containerConfig)
}

func (o remoteOption) applySSH(cfg *sshConfig)             { o.ssh(cfg) }
func (o remoteOption) applyContainer(cfg *containerConfig) { o.container(cfg) }
func (o remoteOption) applyStart(cfg *containerConfig)     { o.container(cfg) }

// WithUser sets the user programs run as: the login user over SSH (ssh
// -l) or the user of exec in a container (exec -u, a name or UID[:GID]).
// Files that the Host writes in a container belong to this user. The
// default is the ssh configuration's user, or the container's.
func WithUser(name string) RemoteOption {
	return remoteOption{
		ssh:       func(cfg *sshConfig) { cfg.user = name },
		container: func(cfg *containerConfig) { cfg.user = name },
	}
}

// WithEngineBinary sets the engine client program. The default is
// "docker" or "podman", looked up in the PATH of the engine's Host.
func WithEngineBinary(path string) ContainerOption {
	return containerOption(func(cfg *containerConfig) { cfg.binary = path })
}

// WithEngineArgs adds global options to every engine command, before the
// subcommand: for example "--context", "ctx" or "-H", "ssh://box" for
// docker, "--connection", "box" for podman.
func WithEngineArgs(args ...string) ContainerOption {
	args = slices.Clone(args)
	return containerOption(func(cfg *containerConfig) { cfg.engineArgs = append(cfg.engineArgs, args...) })
}

// WithEngineHost runs the engine client on h instead of this machine,
// for example on an SSH Host whose docker manages the container. Closing
// the container Host does not close h. A nil h means this machine.
func WithEngineHost(h *Host) ContainerOption {
	return containerOption(func(cfg *containerConfig) { cfg.engineHost = h })
}

// WithContainerName names a container started by [StartContainer] (run
// --name). Without it the engine picks a name and the Host uses the ID.
func WithContainerName(name string) StartOption {
	return startOption(func(cfg *containerConfig) { cfg.name = name })
}

// WithNetwork connects a container started by [StartContainer] to the
// named network (run --network), such as "none".
func WithNetwork(name string) StartOption {
	return startOption(func(cfg *containerConfig) { cfg.network = name })
}

// WithVolume mounts a volume into a container started by
// [StartContainer] (run -v spec), for example "/src:/work:ro".
func WithVolume(spec string) StartOption {
	return startOption(func(cfg *containerConfig) { cfg.volumes = append(cfg.volumes, spec) })
}

// WithRunArgs adds options to the run command of [StartContainer], after
// the ones the Host sets and before the image: for example "--memory",
// "1g". Values here are visible in the engine client's command line.
func WithRunArgs(args ...string) StartOption {
	args = slices.Clone(args)
	return startOption(func(cfg *containerConfig) { cfg.runArgs = append(cfg.runArgs, args...) })
}

// Docker returns a Host for the running Docker container named or
// identified by container. Programs run through docker exec, as the
// container's user unless [WithUser] says otherwise; the container needs
// /bin/sh and dd.
//
// It returns an error wrapping [fs.ErrInvalid] if container is empty,
// starts with '-' or contains whitespace or control characters. It does
// not contact the engine; see [Host.Connect].
func Docker(container string, opts ...ContainerOption) (*Host, error) {
	return newContainer(EngineDocker, container, opts)
}

// Podman is like [Docker] for a Podman container, through podman exec.
func Podman(container string, opts ...ContainerOption) (*Host, error) {
	return newContainer(EnginePodman, container, opts)
}

func newContainer(engine Engine, container string, opts []ContainerOption) (*Host, error) {
	if err := checkTarget(engine.String()+" container", container); err != nil {
		return nil, err
	}
	var cfg containerConfig
	for _, opt := range opts {
		if opt != nil {
			opt.applyContainer(&cfg)
		}
	}
	if err := cfg.fill(engine); err != nil {
		return nil, err
	}
	return newContainerHost(engine, container, cfg, false), nil
}

// fill applies the defaults for engine and checks the settings.
func (cfg *containerConfig) fill(engine Engine) error {
	if engine != EngineDocker && engine != EnginePodman {
		return invalid("engine " + engine.String())
	}
	if cfg.binary == "" {
		cfg.binary = engine.String()
	}
	if strings.HasPrefix(cfg.binary, "-") {
		return invalid(fmt.Sprintf("engine binary %q", cfg.binary))
	}
	if strings.HasPrefix(cfg.user, "-") || strings.ContainsFunc(cfg.user, isControl) {
		return invalid(fmt.Sprintf("user %q", cfg.user))
	}
	if cfg.engineHost == nil {
		cfg.engineHost = &Host{}
	}
	return nil
}

// redactRunArgs returns args with the values of -e and --env options
// replaced by their names, so a logged command line carries no secrets.
func redactRunArgs(args []string) []string {
	out := slices.Clone(args)
	redact := func(v string) string {
		if name, _, ok := strings.Cut(v, "="); ok {
			return name + "=<redacted>"
		}
		return v
	}
	for i, a := range out {
		switch {
		case (a == "-e" || a == "--env") && i+1 < len(out):
			out[i+1] = redact(out[i+1])
		case strings.HasPrefix(a, "--env="):
			out[i] = "--env=" + redact(a[len("--env="):])
		case strings.HasPrefix(a, "-e") && len(a) > 2 && a != "--env":
			out[i] = "-e" + redact(a[2:])
		}
	}
	return out
}

func newContainerHost(engine Engine, id string, cfg containerConfig, owned bool) *Host {
	d := &containerDriver{engine: engine, id: id, cfg: cfg, owned: owned}
	h := &Host{cfg: cfg.common, drv: d}
	d.host = h
	return h
}

// StartContainer starts a new container from image and returns a Host
// for it. Close removes the container. It runs
//
//	<engine> run -d --rm --init [--name N] [--network N] [-v V]... [args] IMAGE sleep infinity
//
// so the image needs a sleep that accepts "infinity" (GNU coreutils and
// BusyBox do), /bin/sh and dd. --init runs a minimal init as PID 1 that
// reaps processes and forwards signals. ctx bounds the start only.
//
// The Host's String is "docker:" or "podman:" followed by the name from
// [WithContainerName], or else by the first 12 characters of the
// container's ID.
//
// It returns an error wrapping [fs.ErrInvalid] for a bad image or option.
// If the engine client is missing, it returns a [*TransportError] with
// Op "start" that does not wrap [ErrNotFound], as [Docker] and [Podman]
// Hosts do: ErrNotFound means a program missing on the target. If the
// engine refuses to start the container, it returns the engine client's
// [*ExitError], whose Stderr holds the engine's message. If the engine
// runs on another Host ([WithEngineHost]), that Host's errors pass
// through.
func StartContainer(ctx context.Context, engine Engine, image string, opts ...StartOption) (*Host, error) {
	if err := checkTarget("image", image); err != nil {
		return nil, err
	}
	var cfg containerConfig
	for _, opt := range opts {
		if opt != nil {
			opt.applyStart(&cfg)
		}
	}
	if cfg.name != "" {
		if err := checkTarget("container name", cfg.name); err != nil {
			return nil, err
		}
	}
	if err := cfg.fill(engine); err != nil {
		return nil, err
	}
	args := slices.Concat(cfg.engineArgs, []string{"run", "-d", "--rm", "--init"})
	if cfg.name != "" {
		args = append(args, "--name", cfg.name)
	}
	if cfg.network != "" {
		args = append(args, "--network", cfg.network)
	}
	for _, v := range cfg.volumes {
		args = append(args, "-v", v)
	}
	args = slices.Concat(args, cfg.runArgs, []string{image, "sleep", "infinity"})
	if l := cfg.common.logger; l != nil {
		l.DebugContext(ctx, "hostexec: start container", slog.String("engine", engine.String()), slog.Any("args", redactRunArgs(args)))
	}
	out, err := cfg.engineOutput(ctx, args)
	if err != nil {
		if errors.Is(err, errClientNotFound) {
			err = &TransportError{Host: cfg.startName(engine), Op: "start", Err: err}
		}
		return nil, fmt.Errorf("hostexec: start %s container from %s: %w", engine, image, err)
	}
	id := strings.TrimSpace(string(out))
	if i := strings.LastIndexByte(id, '\n'); i >= 0 {
		id = strings.TrimSpace(id[i+1:]) // pull progress before the ID
	}
	if err := checkTarget("container ID", id); err != nil {
		return nil, fmt.Errorf("hostexec: start %s container from %s: %w", engine, image, err)
	}
	return newContainerHost(engine, id, cfg, true), nil
}

// engineOutput runs the engine client with args on the engine's Host and
// returns its output. A missing client wraps errClientNotFound instead of
// ErrNotFound, as for exec (see transportStartErr).
func (cfg *containerConfig) engineOutput(ctx context.Context, args []string) ([]byte, error) {
	out, err := cfg.engineHost.Command(cfg.binary, args...).Output(ctx)
	if errors.Is(err, ErrNotFound) {
		return out, fmt.Errorf("%s: %w", cfg.binary, errClientNotFound)
	}
	return out, err
}

// startName names a container that StartContainer has not started yet:
// the engine and the requested name, if any, plus the engine's Host.
func (cfg *containerConfig) startName(engine Engine) string {
	s := engine.String()
	if cfg.name != "" {
		s += ":" + cfg.name
	}
	if cfg.engineHost.drv != nil {
		s += "@" + cfg.engineHost.String()
	}
	return s
}

// containerDriver runs commands through "<engine> exec".
type containerDriver struct {
	engine Engine
	id     string
	cfg    containerConfig
	owned  bool // started by StartContainer: Close removes it
	host   *Host
}

func (d *containerDriver) name() string {
	id := d.id
	switch {
	case d.owned && d.cfg.name != "":
		id = d.cfg.name // the engine returned the full ID
	case d.owned && len(id) > 12:
		id = id[:12]
	}
	s := d.engine.String() + ":" + id
	if d.cfg.engineHost.drv != nil {
		s += "@" + d.cfg.engineHost.String()
	}
	return s
}

// execArgs returns the engine arguments up to and including the
// container, for exec.
func (d *containerDriver) execArgs() []string {
	a := slices.Concat(d.cfg.engineArgs, []string{"exec", "-i"})
	if d.cfg.user != "" {
		a = append(a, "-u", d.cfg.user)
	}
	return append(a, d.id)
}

func (d *containerDriver) transport(context.Context) (*Cmd, error) {
	args := append(d.execArgs(), "/bin/sh", "-c", script.Bootstrap)
	return d.cfg.engineHost.Command(d.cfg.binary, args...), nil
}

func (d *containerDriver) connect(ctx context.Context) error {
	return d.host.Command("true").Run(ctx)
}

func (d *containerDriver) close() error {
	if !d.owned {
		return nil
	}
	args := slices.Concat(d.cfg.engineArgs, []string{"rm", "-f", d.id})
	if _, err := d.cfg.engineOutput(context.Background(), args); err != nil {
		if errors.Is(err, errClientNotFound) {
			err = &TransportError{Host: d.name(), Op: "close", Err: err}
		}
		return fmt.Errorf("hostexec: remove %s: %w", d.name(), err)
	}
	return nil
}

func (d *containerDriver) via() (string, error) {
	if d.cfg.engineHost.drv != nil {
		return "", fmt.Errorf("hostexec: via for %s: engine runs on another host: %w", d.name(), errors.ErrUnsupported)
	}
	return shquote.Join(slices.Concat([]string{d.cfg.binary}, d.execArgs(), []string{"/bin/sh", "-c"})), nil
}

func (d *containerDriver) dialUnix(context.Context, string) (*Conn, error) {
	return nil, fmt.Errorf("hostexec: DialUnix on %s (use DialCommand with a stdio bridge): %w", d.name(), errors.ErrUnsupported)
}

func (d *containerDriver) classify(string) error { return nil }
