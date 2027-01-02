package kubernetes

import (
	"fmt"
	"path"
	"strings"

	"github.com/aurimasniekis/go-x/workload/kubernetes/internal/seccomp"
)

// SeccompProfile returns the seccomp profile to install on the nodes of one
// architecture, "amd64" or "arm64", for [WithSeccompProfile]: the default
// profile of Docker for a container without capabilities, with the socketcall
// system call refused, so that no program of a Pod can open a vsock socket. It
// is in the format of the OCI runtime specification, which containerd reads.
// "podgate seccomp --arch amd64" writes the same. It returns
// [ErrInvalidOption] for another architecture.
//
// Without socketcall, 32-bit x86 programs that use it for their sockets have
// none: Go programs built for 386 among them.
func SeccompProfile(arch string) ([]byte, error) {
	content, err := seccomp.Profile(arch)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidOption, err)
	}
	return content, nil
}

// WithSeccompProfile runs workload Pods under a seccomp profile that is a file
// on their node, instead of the runtime's default one (RuntimeDefault). The path
// is relative to the seccomp directory of the kubelet, which is
// /var/lib/kubelet/seccomp where nothing else is set. Every node that a
// workload can be scheduled to must have the file; a Pod on one that does not
// have it does not start. Install what [SeccompProfile] returns for the node's
// architecture: the module cannot read the file, and judges what the profile
// refuses only by what the checks of each workload find.
func WithSeccompProfile(file string) Option {
	return func(c *config) error {
		if file == "" || file != path.Clean(file) || path.IsAbs(file) || file == ".." || strings.HasPrefix(file, "../") {
			return fmt.Errorf("%w: a seccomp profile is a clean path relative to the kubelet's seccomp directory", ErrInvalidOption)
		}
		c.seccomp = file
		return nil
	}
}
