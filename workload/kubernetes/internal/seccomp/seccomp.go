// Package seccomp makes the seccomp profile of a workload Pod.
//
// default.json is the default profile of Docker, unchanged, as released in the
// Go module github.com/moby/profiles/seccomp (Apache-2.0, see LICENSE), and the
// same file that workload/docker brings. A test fails where the two differ. To
// take a newer release, copy its files and update the two constants.
//
// A kubelet cannot take that file: containerd reads a Localhost profile in the
// format of the OCI runtime specification, which has no rules that depend on
// the architecture or a capability. [Profile] resolves those as Docker does for
// a container without capabilities.
package seccomp

import (
	"crypto/sha256"
	_ "embed" // the profile
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
)

// Release names where default.json is from, and SHA256 is its digest.
const (
	Release = "github.com/moby/profiles/seccomp v0.3.0"
	SHA256  = "6416b47770785a41ac59073cdc77d9fe98517df2799dc83ef207e622de3053f6"
)

//go:embed default.json
var source []byte

// errnoNoSys is ENOSYS, which says that a system call does not exist.
const errnoNoSys = 38

// multiplexed is the system call through which 32-bit x86 programs can ask for
// sockets. Its arguments are in memory, where seccomp cannot look, so Docker's
// profile lets it open a socket of any family, vsock included.
const multiplexed = "socketcall"

var (
	// ErrArch is an architecture without a profile.
	ErrArch    = errors.New("seccomp: the architecture is not amd64 or arm64")
	errChanged = errors.New("seccomp: the profile is not that of " + Release)
	errUnknown = errors.New("seccomp: the profile has a condition that is not understood")
)

type condition struct {
	Arches    []string `json:"arches,omitempty"`
	Caps      []string `json:"caps,omitempty"`
	MinKernel string   `json:"minKernel,omitempty"`
}

type argument struct {
	Index    uint   `json:"index"`
	Value    uint64 `json:"value"`
	ValueTwo uint64 `json:"valueTwo,omitempty"`
	Op       string `json:"op"`
}

type rule struct {
	Names    []string   `json:"names"`
	Action   string     `json:"action"`
	ErrnoRet *uint      `json:"errnoRet,omitempty"`
	Args     []argument `json:"args,omitempty"`
	Includes *condition `json:"includes,omitempty"`
	Excludes *condition `json:"excludes,omitempty"`
	Comment  string     `json:"comment,omitempty"`
}

type profile struct {
	DefaultAction   string   `json:"defaultAction"`
	DefaultErrnoRet *uint    `json:"defaultErrnoRet,omitempty"`
	Architectures   []string `json:"architectures"`
	Syscalls        []rule   `json:"syscalls"`
}

// Profile returns the profile for the nodes of one architecture, "amd64" or
// "arm64": Docker's default profile for a container without capabilities, with
// socketcall answering ENOSYS.
func Profile(arch string) ([]byte, error) {
	architectures := map[string][]string{
		"amd64": {"SCMP_ARCH_X86_64", "SCMP_ARCH_X86", "SCMP_ARCH_X32"},
		"arm64": {"SCMP_ARCH_AARCH64", "SCMP_ARCH_ARM"},
	}[arch]
	if architectures == nil {
		return nil, ErrArch
	}
	sum := sha256.Sum256(source)
	if hex.EncodeToString(sum[:]) != SHA256 {
		return nil, errChanged
	}
	var in profile
	if err := json.Unmarshal(source, &in); err != nil {
		return nil, fmt.Errorf("seccomp: %w", err)
	}
	out := profile{DefaultAction: in.DefaultAction, DefaultErrnoRet: in.DefaultErrnoRet, Architectures: architectures}
	for _, r := range in.Syscalls {
		keep, err := applies(r, arch)
		if err != nil {
			return nil, err
		}
		r.Names = slices.DeleteFunc(r.Names, func(n string) bool { return n == multiplexed })
		if !keep || len(r.Names) == 0 {
			continue
		}
		r.Includes, r.Excludes, r.Comment = nil, nil, ""
		out.Syscalls = append(out.Syscalls, r)
	}
	errno := uint(errnoNoSys)
	out.Syscalls = append(out.Syscalls, rule{Names: []string{multiplexed}, Action: "SCMP_ACT_ERRNO", ErrnoRet: &errno})
	content, err := json.MarshalIndent(out, "", "\t")
	if err != nil {
		return nil, fmt.Errorf("seccomp: %w", err)
	}
	return append(content, '\n'), nil
}

// applies reports whether a rule holds on arch for a container without
// capabilities.
func applies(r rule, arch string) (bool, error) {
	if e := r.Excludes; e != nil {
		// It excludes nothing by capability, as the container has none.
		if e.MinKernel != "" {
			return false, errUnknown
		}
		if slices.Contains(e.Arches, arch) {
			return false, nil
		}
	}
	if i := r.Includes; i != nil {
		// A minimum kernel is taken as met: the only one is 4.8, which every
		// kernel that runs a supported Kubernetes has.
		if i.MinKernel != "" && i.MinKernel != "4.8" {
			return false, errUnknown
		}
		if len(i.Caps) != 0 || len(i.Arches) != 0 && !slices.Contains(i.Arches, arch) {
			return false, nil
		}
	}
	return true, nil
}
