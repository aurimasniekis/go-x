package dist

import (
	"debug/elf"
	"errors"
	"fmt"
	"io"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
)

// DefaultBaseURL is the public Claude Code release host (the same base is compiled into Claude Code itself).
const DefaultBaseURL = "https://downloads.claude.ai/claude-code-releases"

// The release channels.
const (
	ChannelLatest = "latest"
	ChannelStable = "stable"
)

// BinaryName is the Claude Code binary inside a release platform directory and a cached version directory.
const BinaryName = "claude"

// versionRe is a strict X.Y.Z: no leading zeros, no prefix, no pre-release or build suffix.
var versionRe = regexp.MustCompile(`^(0|[1-9][0-9]{0,5})\.(0|[1-9][0-9]{0,5})\.(0|[1-9][0-9]{0,5})$`)

// Errors returned by the package; match them with errors.Is.
var (
	// ErrInvalidVersion marks a value that is not a strict X.Y.Z version or a known channel.
	ErrInvalidVersion = errors.New("dist: invalid version")
	// ErrNotFound marks a version, or a platform build of it, the release host does not have.
	ErrNotFound = errors.New("dist: version not found on the release server")
	// ErrVerify marks a download or cached copy that failed verification (size, SHA-256, manifest, file type).
	ErrVerify = errors.New("dist: download failed verification")
	// ErrNoVersion marks a launch that found no usable version: the pointer is unreachable and nothing is cached.
	ErrNoVersion = errors.New("dist: no version is available")
	// ErrUnsupportedPlatform marks an operating system or architecture without Claude Code releases ([Platform]).
	ErrUnsupportedPlatform = errors.New("dist: unsupported platform")
	// ErrInvalidOption marks an invalid New argument or Option value.
	ErrInvalidOption = errors.New("dist: invalid option")
)

// Version is an exact Claude Code release version, "X.Y.Z" (see ValidVersion).
type Version string

// String returns the version text.
func (v Version) String() string { return string(v) }

// ValidVersion reports whether v is a strict X.Y.Z version (no leading zeros, prefix or suffix).
func ValidVersion(v string) bool { return versionRe.MatchString(v) }

// ValidChannel reports whether c is a known channel.
func ValidChannel(c string) bool { return c == ChannelLatest || c == ChannelStable }

// ValidTarget reports whether s is a channel or an exact version: the values a node default or a profile pin accept.
func ValidTarget(s string) bool { return ValidChannel(s) || ValidVersion(s) }

// CompareVersions orders two valid versions numerically and returns -1, 0 or 1. The result for an invalid version
// is unspecified.
func CompareVersions(a, b Version) int {
	pa, pb := parts(string(a)), parts(string(b))
	for i := range 3 {
		switch {
		case pa[i] < pb[i]:
			return -1
		case pa[i] > pb[i]:
			return 1
		}
	}
	return 0
}

func parts(v string) [3]int {
	var out [3]int
	for i, s := range strings.SplitN(v, ".", 3) {
		out[i], _ = strconv.Atoi(s)
	}
	return out
}

// Platform returns the release platform key of this node ("linux-x64", "linux-arm64-musl", "darwin-arm64", …).
func Platform() (string, error) { return platformFor(runtime.GOOS, runtime.GOARCH, "/") }

// platformFor maps GOOS/GOARCH to a release platform. root is where bin/sh is inspected for musl (tests use a
// temporary directory).
func platformFor(goos, goarch, root string) (string, error) {
	var arch string
	switch goarch {
	case "amd64":
		arch = "x64"
	case "arm64":
		arch = "arm64"
	default:
		return "", fmt.Errorf("%w: architecture %s", ErrUnsupportedPlatform, goarch)
	}
	switch goos {
	case "darwin":
		return "darwin-" + arch, nil
	case "linux":
		if isMusl(root) {
			return "linux-" + arch + "-musl", nil
		}
		return "linux-" + arch, nil
	}
	return "", fmt.Errorf("%w: operating system %s", ErrUnsupportedPlatform, goos)
}

// isMusl reports whether the system's C library is musl: the ELF interpreter (PT_INTERP) of root/bin/sh is musl's
// loader (ld-musl-<arch>.so.1). A loader file alone proves nothing: Debian's musl package installs one beside glibc.
// A /bin/sh that is not a dynamic ELF (a script, a static build, missing) counts as glibc.
func isMusl(root string) bool {
	f, err := elf.Open(filepath.Join(root, "bin", "sh"))
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	for _, p := range f.Progs {
		if p.Type != elf.PT_INTERP {
			continue
		}
		b, err := io.ReadAll(io.LimitReader(p.Open(), 4096))
		if err != nil {
			return false
		}
		return strings.HasPrefix(path.Base(strings.TrimRight(string(b), "\x00")), "ld-musl-")
	}
	return false
}
