package bootstrap

import (
	"bytes"
	"crypto/sha256"
	"debug/buildinfo"
	"debug/elf"
	"io"
	"strconv"

	"github.com/aurimasniekis/go-x/workload/bootstrap/internal/identity"
	"github.com/aurimasniekis/go-x/workload/bootstrap/internal/manifest"
)

// Verify reads what the binary in the first size bytes of r is: its target from
// the ELF header and the build information, its version from the build
// information, its protocol, size and checksum. The Open of the result reads
// from r, which must stay readable and unchanged.
//
// It returns [ErrInvalidBinary] for anything but a static bootstrap binary of
// linux/amd64 or linux/arm64 built without cgo for the baseline of its
// architecture, and over 128 MiB, and [ErrTargetMismatch] when the ELF header
// and the build information name different architectures. It does not tell
// who built the file: a file can claim all of this.
//
// Verify reads r without a context: it is meant for local files and memory.
func Verify(r io.ReaderAt, size int64) (Artifact, error) {
	if r == nil || size <= 0 || size > manifest.MaxBinaryBytes {
		return Artifact{}, invalidBinary("size %d", size)
	}
	content := make([]byte, size)
	if _, err := io.ReadFull(io.NewSectionReader(r, 0, size), content); err != nil {
		return Artifact{}, invalidBinary("read: %v", err)
	}
	a, err := inspect(content)
	if err != nil {
		return Artifact{}, err
	}
	a.Open = func() (io.ReadCloser, error) { return io.NopCloser(io.NewSectionReader(r, 0, size)), nil }
	return a, nil
}

// inspect is Verify of content in memory. The Artifact has no Open.
func inspect(content []byte) (a Artifact, err error) {
	// The parsers of the standard library are not hardened against every input.
	defer func() {
		if p := recover(); p != nil {
			a, err = Artifact{}, invalidBinary("malformed file")
		}
	}()
	arch, err := staticArch(content)
	if err != nil {
		return Artifact{}, err
	}
	info, err := buildinfo.Read(bytes.NewReader(content))
	if err != nil {
		return Artifact{}, invalidBinary("build information: %v", err)
	}
	if info.Path != identity.CommandPath {
		return Artifact{}, invalidBinary("not the bootstrap command")
	}
	settings := map[string]string{}
	for _, s := range info.Settings {
		settings[s.Key] = s.Value
	}
	if got := settings["GOARCH"]; got != arch {
		return Artifact{}, mismatch(Target{OS: "linux", Arch: arch}, Target{OS: settings["GOOS"], Arch: got})
	}
	switch {
	case settings["GOOS"] != "linux":
		return Artifact{}, invalidBinary("not built for linux")
	case settings["CGO_ENABLED"] != "0":
		return Artifact{}, invalidBinary("not built without cgo")
	case arch == "amd64" && settings["GOAMD64"] != "v1",
		arch == "arm64" && settings["GOARM64"] != "v8.0":
		return Artifact{}, invalidBinary("not built for the baseline of %s", arch)
	}
	protocol, err := protocolOf(content)
	if err != nil {
		return Artifact{}, err
	}
	return Artifact{
		Target:   Target{OS: "linux", Arch: arch},
		Version:  identity.Version(info),
		Protocol: protocol,
		Size:     int64(len(content)),
		SHA256:   sha256.Sum256(content),
	}, nil
}

// staticArch returns the architecture of a static executable.
func staticArch(content []byte) (string, error) {
	f, err := elf.NewFile(bytes.NewReader(content))
	if err != nil {
		return "", invalidBinary("not an ELF file: %v", err)
	}
	if f.Type != elf.ET_EXEC || f.Class != elf.ELFCLASS64 || f.Data != elf.ELFDATA2LSB {
		return "", invalidBinary("not a 64-bit little-endian executable")
	}
	for _, p := range f.Progs {
		if p.Type == elf.PT_INTERP || p.Type == elf.PT_DYNAMIC {
			return "", invalidBinary("not static")
		}
	}
	switch f.Machine {
	case elf.EM_X86_64:
		return "amd64", nil
	case elf.EM_AARCH64:
		return "arm64", nil
	default:
		return "", invalidBinary("machine %s", f.Machine)
	}
}

// protocolOf finds the marker of the protocol.
func protocolOf(content []byte) (int, error) {
	found := 0
	prefix := []byte(identity.MarkerPrefix)
	for rest := content; ; {
		i := bytes.Index(rest, prefix)
		if i < 0 {
			break
		}
		rest = rest[i+len(prefix):]
		digits, _, ok := bytes.Cut(rest[:min(len(rest), 10)], []byte(">"))
		if !ok {
			continue
		}
		n, err := strconv.Atoi(string(digits))
		if err != nil || n <= 0 {
			continue
		}
		if found != 0 && found != n {
			return 0, invalidBinary("two protocols")
		}
		found = n
	}
	if found == 0 {
		return 0, invalidBinary("no protocol")
	}
	return found, nil
}
