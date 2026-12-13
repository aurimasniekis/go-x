// Package hostexec runs programs, writes files and reaches Unix sockets on
// this machine, over SSH, or in Docker and Podman containers, through the
// system's own ssh, docker and podman binaries. It uses the standard
// library only.
//
// # Hosts
//
// A [Host] is where programs run. The zero Host and [Local] are this
// machine; [SSH] reaches a server; [Docker] and [Podman] enter an existing
// container; [StartContainer] starts a throwaway one that [Host.Close]
// removes. Every Host has the same methods, so code written against a Host
// works on all of them:
//
//   - [Host.Command] returns a [Cmd], modeled on os/exec: Run, Output,
//     CombinedOutput, Start and Wait, pipes, cancellation through the
//     context with [Cmd.CancelSignal] and [Cmd.WaitDelay], and
//     [Cmd.Signal] to the program's process group.
//   - [Host.MkdirTemp], [Host.MkdirAll], [Host.WriteFile], [Host.WriteFS],
//     [Host.ReadFile], [Host.Remove], [Host.RemoveAll], [Host.RealPath] and
//     [Host.LookPath] work on the target's file system with exact modes.
//     [Host.WriteFS] copies an fs.FS into a new directory atomically.
//   - [Host.DialCommand] and [Host.DialUnix] return a net.Conn, to a
//     program's stdio or to a Unix socket on the target.
//   - [Host.Via] returns the shell command line that reaches the target,
//     for tools that take one.
//
// Options configure Hosts: [WithEnv], [WithUnset], [WithDir] and
// [WithLogger] for every Host, [WithParentDeathSignal] for local Hosts
// (Linux only, a no-op elsewhere), SSH options such as [WithPort] and
// [WithIdentityFile], container options such as [WithUser] and
// [WithEngineHost]. Each option's type ([Option], [LocalOption],
// [SSHOption], [ContainerOption], [StartOption], [RemoteOption]) says
// which constructors accept it.
//
// # Environment and secrets
//
// Environment values never appear on a command line, on this machine or
// the target. On remote targets the program is started by a small,
// data-free bootstrap shell command; the arguments, environment and
// working directory follow on the transport's standard input, ahead of the
// program's own input. Arguments are visible to other users of the target,
// so secrets belong in [Cmd.Env].
//
// # Errors
//
// A program that ran and failed returns an [*ExitError] with its exit code.
// A failure to reach the target (ssh could not connect or authenticate,
// the container is gone, the client is missing) returns a
// [*TransportError]; [ErrAuth] and [ErrHostKey] identify common SSH
// causes. A TransportError never matches an ExitError in errors.As, but
// an SSH connection that breaks after the program started is reported by
// ssh as exit status 255, an [*ExitError] (see [Cmd.Wait]). A missing
// program wraps [ErrNotFound], file operations wrap the io/fs errors
// (fs.ErrNotExist, fs.ErrExist, fs.ErrInvalid, fs.ErrPermission), and a
// closed Host returns [ErrClosed].
//
// # Zero values and concurrency
//
// The zero Host is the local machine, ready to use. A Host is safe for
// concurrent use; SSH Hosts share one multiplexed connection among all
// concurrent commands. A [Cmd] is used by one goroutine, except that
// [Cmd.Signal] may be called while another goroutine waits. A [Conn] allows
// one reader and one writer at a time.
//
// hostexec runs programs on Unix systems only; elsewhere starting a
// program, and so every remote operation, returns errors.ErrUnsupported.
package hostexec
