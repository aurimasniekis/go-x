//go:build unix

package hostexec

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"syscall"
)

// supported reports whether this platform can run programs.
const supported = true

// procAttr puts a local program in a process group of its own, so that
// signals reach its children too.
// A nonzero pdeathsig is applied where the platform supports it.
func procAttr(pdeathsig syscall.Signal) *syscall.SysProcAttr {
	attr := &syscall.SysProcAttr{Setpgid: true}
	setPdeathsig(attr, pdeathsig)
	return attr
}

// killGroup sends sig to the process group led by pid. It returns
// os.ErrProcessDone if the group no longer exists.
func killGroup(pid int, sig os.Signal) error {
	s, ok := sig.(syscall.Signal)
	if !ok {
		return fmt.Errorf("hostexec: signal %v: %w", sig, errors.ErrUnsupported)
	}
	if err := syscall.Kill(-pid, s); err != nil {
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return fmt.Errorf("hostexec: kill process group %d: %w", pid, err)
	}
	return nil
}

// signalName returns the portable name of one of the signals that every
// backend can send: HUP, INT, QUIT, KILL, USR1, USR2 and TERM.
func signalName(sig os.Signal) (string, bool) {
	s, ok := sig.(syscall.Signal)
	if !ok {
		return "", false
	}
	switch s { //nolint:exhaustive // only these signals are portable to every target
	case syscall.SIGHUP:
		return "HUP", true
	case syscall.SIGINT:
		return "INT", true
	case syscall.SIGQUIT:
		return "QUIT", true
	case syscall.SIGKILL:
		return "KILL", true
	case syscall.SIGUSR1:
		return "USR1", true
	case syscall.SIGUSR2:
		return "USR2", true
	case syscall.SIGTERM:
		return "TERM", true
	}
	return "", false
}

// exitStatus returns the exit code of a finished process and, if a signal
// killed it, the signal's name. A death by signal n gives code 128+n, as
// in a shell.
func exitStatus(ps *os.ProcessState) (code int, signal string) {
	ws, ok := ps.Sys().(syscall.WaitStatus)
	if !ok || !ws.Signaled() {
		return ps.ExitCode(), ""
	}
	sig := ws.Signal()
	if name, ok := signalName(sig); ok {
		signal = name
	} else {
		switch sig {
		case syscall.SIGABRT:
			signal = "ABRT"
		case syscall.SIGSEGV:
			signal = "SEGV"
		case syscall.SIGPIPE:
			signal = "PIPE"
		case syscall.SIGBUS:
			signal = "BUS"
		case syscall.SIGFPE:
			signal = "FPE"
		case syscall.SIGILL:
			signal = "ILL"
		case syscall.SIGALRM:
			signal = "ALRM"
		default:
			signal = strconv.Itoa(int(sig))
		}
	}
	return 128 + int(sig), signal
}
