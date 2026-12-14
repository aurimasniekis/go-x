package hostexec

import (
	"log/slog"
	"slices"
	"syscall"
)

// LocalOption configures a Host created by [Local].
type LocalOption interface {
	applyLocal(cfg *localConfig)
}

// SSHOption configures a Host created by [SSH].
type SSHOption interface {
	applySSH(cfg *sshConfig)
}

// StartOption configures a container started by [StartContainer]. Every
// [ContainerOption] is also a StartOption.
type StartOption interface {
	applyStart(cfg *containerConfig)
}

// ContainerOption configures a Host created by [Docker], [Podman] or
// [StartContainer].
type ContainerOption interface {
	StartOption
	applyContainer(cfg *containerConfig)
}

// RemoteOption configures a Host on any backend except the local one.
type RemoteOption interface {
	SSHOption
	ContainerOption
}

// Option configures a Host on any backend.
type Option interface {
	LocalOption
	RemoteOption
}

// commonConfig holds the settings every backend shares.
type commonConfig struct {
	logger *slog.Logger
	env    []string
	unset  []string
	dir    string
}

type localConfig struct {
	common commonConfig
	// pdeathsig is the parent-death signal; zero means none.
	pdeathsig syscall.Signal
}

// localOption is a LocalOption that changes localConfig.
type localOption func(cfg *localConfig)

func (o localOption) applyLocal(cfg *localConfig) { o(cfg) }

// commonOption is an Option that changes commonConfig.
type commonOption func(cfg *commonConfig)

func (o commonOption) applyLocal(cfg *localConfig)         { o(&cfg.common) }
func (o commonOption) applySSH(cfg *sshConfig)             { o(&cfg.common) }
func (o commonOption) applyContainer(cfg *containerConfig) { o(&cfg.common) }
func (o commonOption) applyStart(cfg *containerConfig)     { o(&cfg.common) }

// WithParentDeathSignal asks the kernel to send sig to every program the
// local Host starts when the parent process that started it dies, so that
// children do not outlive a crashed or killed parent. It is a [LocalOption]
// and has no effect on remote Hosts.
//
// It is implemented with Linux's PR_SET_PDEATHSIG (SysProcAttr.Pdeathsig)
// and is a documented no-op on every other platform, where the program is
// started without a parent-death signal. A zero sig, the default, sets
// none.
//
// Caveat: the kernel ties the signal to the operating-system thread that
// created the child, not to the process. If the Go runtime later retires
// that thread, the signal is delivered although the parent is still
// running. hostexec does not lock the thread, because a thread that stays
// locked forever would leak; programs that need a strict guarantee should
// start commands from a goroutine that called runtime.LockOSThread and
// keep it locked for the life of the process.
func WithParentDeathSignal(sig syscall.Signal) LocalOption {
	return localOption(func(cfg *localConfig) { cfg.pdeathsig = sig })
}

// WithLogger sets the logger for debug records about what the Host runs:
// the transport command line (ssh or engine arguments), the program's
// arguments and the names, never the values, of the environment variables
// it sets. A nil logger, the default, keeps the Host silent.
func WithLogger(l *slog.Logger) Option {
	return commonOption(func(cfg *commonConfig) { cfg.logger = l })
}

// WithEnv adds "NAME=value" entries to the environment of every program
// the Host runs, before each [Cmd.Env]; a name set in both takes the
// value from Cmd.Env. Values are handled like Cmd.Env values: they never
// appear on a command line. Repeated calls add to the list.
func WithEnv(kv ...string) Option {
	kv = slices.Clone(kv)
	return commonOption(func(cfg *commonConfig) { cfg.env = append(cfg.env, kv...) })
}

// WithUnset removes the named variables from the environment that every
// program inherits on the target, like [Cmd.Unset]. Names are exact; there
// are no patterns. Repeated calls add to the list.
func WithUnset(names ...string) Option {
	names = slices.Clone(names)
	return commonOption(func(cfg *commonConfig) { cfg.unset = append(cfg.unset, names...) })
}

// WithDir sets the default working directory, an absolute path on the
// target, for programs whose [Cmd.Dir] is empty. Without it, local
// programs start in the current directory of this process, SSH programs in
// the login directory (usually the home directory) and container programs
// in the image's working directory.
func WithDir(dir string) Option {
	return commonOption(func(cfg *commonConfig) { cfg.dir = dir })
}
