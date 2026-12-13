//go:build !unix

package hostexec

import (
	"errors"
	"os"
	"syscall"
)

// supported reports whether this platform can run programs. hostexec
// supports Unix only for now.
const supported = false

func procAttr(syscall.Signal) *syscall.SysProcAttr { return nil }

func killGroup(int, os.Signal) error { return errors.ErrUnsupported }

func signalName(os.Signal) (string, bool) { return "", false }

func exitStatus(ps *os.ProcessState) (code int, signal string) { return ps.ExitCode(), "" }
