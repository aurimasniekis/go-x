package docker

import (
	"context"
	"slices"
	"strconv"
	"strings"

	"github.com/aurimasniekis/go-x/workload/isolation"
)

// version is a release of the engine.
type version struct {
	major, minor, patch int
	pre                 bool // a pre-release, which is older than its release
}

// parseVersion reads "major.minor.patch" with whatever follows.
func parseVersion(s string) (version, bool) {
	var v version
	s, _, _ = strings.Cut(s, "+")
	s, suffix, _ := strings.Cut(s, "-")
	v.pre = strings.HasPrefix(suffix, "rc") || strings.HasPrefix(suffix, "beta")
	parts := strings.Split(s, ".")
	if len(parts) != 3 {
		return version{}, false
	}
	for i, field := range []*int{&v.major, &v.minor, &v.patch} {
		n, err := strconv.ParseUint(parts[i], 10, 16)
		if err != nil {
			return version{}, false
		}
		*field = int(n)
	}
	return v, true
}

// atLeast reports whether v is min or newer.
func (v version) atLeast(minimum version) bool {
	have := []int{v.major, v.minor, v.patch}
	want := []int{minimum.major, minimum.minor, minimum.patch}
	if c := slices.Compare(have, want); c != 0 {
		return c > 0
	}
	return !v.pre || minimum.pre
}

func (v version) String() string {
	return strconv.Itoa(v.major) + "." + strconv.Itoa(v.minor) + "." + strconv.Itoa(v.patch)
}

// engine is what the platform knows of the engine it talks to.
type engine struct {
	id, name, serverVersion string
	version                 version
	versionKnown            bool
	os, arch                string // arch as GOARCH; empty when not supported
	rootless, desktop, vm   bool
	seccomp                 bool // the engine and its kernel have seccomp
	ownSeccomp              bool // its default profile is not the one it was built with
	pids, memory, swap      bool // what the engine can limit
	// kernel, runtime and security are kept for identity.
	kernel, runtime, security string
}

// identity changes when the engine is another one, or when something that a
// preflight rests on has changed.
func (e engine) identity() string {
	return strings.Join([]string{
		e.id, e.name, e.serverVersion, e.kernel, e.runtime, e.security,
		strconv.FormatBool(e.pids), strconv.FormatBool(e.memory), strconv.FormatBool(e.swap),
	}, "\x00")
}

func (e engine) String() string {
	kind := "rootful"
	switch {
	case e.desktop:
		kind = "desktop"
	case e.rootless:
		kind = "rootless"
	}
	v := "unknown version"
	if e.versionKnown {
		v = e.version.String()
	}
	return "docker " + v + " " + kind
}

// ownSeccompNote says what happens to a default profile of the engine.
const ownSeccompNote = "the engine has its own default seccomp profile, which the workloads do not get: " +
	"they run with the platform's copy of Docker's default, which may allow more"

func (p *Platform) engine(ctx context.Context) (engine, error) {
	var info engineInfo
	if err := p.api.get(ctx, "/info", nil, &info); err != nil {
		return engine{}, err
	}
	options := slices.Sorted(slices.Values(info.SecurityOptions))
	e := engine{
		id: info.ID, name: info.Name, serverVersion: info.ServerVersion, os: info.OSType,
		kernel: info.KernelVersion, runtime: info.DefaultRuntime, security: strings.Join(options, ";"),
		pids: info.PidsLimit, memory: info.MemoryLimit, swap: info.SwapLimit,
	}
	e.version, e.versionKnown = parseVersion(info.ServerVersion)
	switch info.Architecture {
	case "x86_64", "amd64":
		e.arch = "amd64"
	case "aarch64", "arm64":
		e.arch = "arm64"
	}
	for _, o := range info.SecurityOptions {
		switch {
		case o == "name=rootless":
			e.rootless = true
		case strings.HasPrefix(o, "name=seccomp,"):
			// Whatever the engine's default profile is: the platform
			// passes its own.
			e.seccomp = true
			e.ownSeccomp = !strings.Contains(o, "profile=builtin") && !strings.Contains(o, "profile=default")
		}
	}
	kernel := strings.ToLower(info.KernelVersion)
	e.desktop = strings.Contains(info.OperatingSystem, "Docker Desktop")
	e.vm = e.desktop || strings.Contains(kernel, "linuxkit") || strings.Contains(kernel, "microsoft")
	return e, nil
}

// support is the state of the engine in the matrix of the README.
func (p *Platform) support(e engine) isolation.Support {
	switch {
	case e.os != "linux" || e.arch == "":
		return isolation.Unsupported
	case !e.versionKnown || !e.version.atLeast(p.minimum):
		return isolation.Incompatible
	case e.vm:
		return isolation.Experimental
	default:
		return isolation.Unverified
	}
}

// Capabilities reports the engine and what it can be expected to do, from
// what it says about itself. It creates nothing; nothing here is evidence of
// isolation.
func (p *Platform) Capabilities(ctx context.Context) (isolation.Capabilities, error) {
	e, err := p.engine(ctx)
	if err != nil {
		return isolation.Capabilities{}, err
	}
	c := isolation.Capabilities{
		Platform: e.String(),
		Version:  clean(e.serverVersion),
		Support:  p.support(e),
		Features: map[string]bool{
			"network.isolated": e.versionKnown && e.version.atLeast(version{major: 28}),
			"rootless":         e.rootless,
			"virtual_machine":  e.vm,
			"seccomp":          e.seccomp,
			"limit.processes":  e.pids,
			"limit.memory":     e.memory,
		},
	}
	if !e.seccomp {
		c.Notes = append(c.Notes, "the engine has no seccomp: it is refused")
	}
	if e.ownSeccomp {
		c.Notes = append(c.Notes, ownSeccompNote)
	}
	if !e.pids {
		c.Notes = append(c.Notes, "the engine cannot limit the number of processes of a workload")
	}
	return c, nil
}
