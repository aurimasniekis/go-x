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
	seccomp                 bool // the built-in filter applies by default
}

// identity changes when the engine is another one or another version.
func (e engine) identity() string { return e.id + "\x00" + e.name + "\x00" + e.serverVersion }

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

func (p *Platform) engine(ctx context.Context) (engine, error) {
	var info engineInfo
	if err := p.api.get(ctx, "/info", nil, &info); err != nil {
		return engine{}, err
	}
	e := engine{id: info.ID, name: info.Name, serverVersion: info.ServerVersion, os: info.OSType}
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
			e.seccomp = strings.HasSuffix(o, "profile=builtin") || strings.HasSuffix(o, "profile=default")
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
			"seccomp.builtin":  e.seccomp,
		},
	}
	if !e.seccomp {
		c.Notes = append(c.Notes, "the engine has no built-in seccomp profile: vsock is not blocked")
	}
	return c, nil
}
