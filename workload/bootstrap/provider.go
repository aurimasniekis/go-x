package bootstrap

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"slices"
	"strconv"
	"strings"

	"github.com/aurimasniekis/go-x/workload/bootstrap/internal/manifest"
)

// memory provides binaries it holds, one per architecture.
type memory struct{ artifacts map[string]Artifact }

// Resolve implements [BinaryProvider].
func (m memory) Resolve(ctx context.Context, t Target) (Artifact, error) {
	if err := ctx.Err(); err != nil {
		return Artifact{}, wrap("resolve "+t.String(), err)
	}
	a, ok := m.artifacts[t.Arch]
	if !ok || t.OS != "linux" || !runs(t.Arch, t.Variant) {
		return Artifact{}, fmt.Errorf("%w: %s", ErrNoBinary, t)
	}
	return a, nil
}

// runs reports whether a CPU of the variant runs a binary that was built for
// the baseline of arch. An unknown variant does not.
func runs(arch, variant string) bool {
	if variant == "" {
		return true
	}
	switch arch {
	case "amd64":
		return variant == "v1" || variant == "v2" || variant == "v3" || variant == "v4"
	case "arm64":
		major, minor, dotted := strings.Cut(variant, ".")
		if dotted {
			if _, err := strconv.ParseUint(minor, 10, 8); err != nil {
				return false
			}
		}
		return major == "v8" || major == "v9"
	}
	return false
}

// load verifies content that is to be delivered, and keeps it.
func load(content []byte) (Artifact, error) {
	a, err := inspect(content)
	if err != nil {
		return Artifact{}, err
	}
	if a.Protocol != Protocol {
		return Artifact{}, fmt.Errorf("%w: the binary speaks %d, this package %d", ErrProtocol, a.Protocol, Protocol)
	}
	a.Open = opener(content)
	return a, nil
}

// FromBytes provides the one binary b for targets of the architecture of t,
// which must be linux. It copies b. The errors are those of [Verify], and
// [ErrTargetMismatch] when b is not for t, and [ErrProtocol] for a binary of
// another protocol.
func FromBytes(t Target, b []byte) (BinaryProvider, error) {
	if len(b) > manifest.MaxBinaryBytes {
		return nil, invalidBinary("size %d", len(b))
	}
	a, err := load(bytes.Clone(b))
	if err != nil {
		return nil, err
	}
	if t.OS != a.Target.OS || t.Arch != a.Target.Arch || !runs(t.Arch, t.Variant) {
		return nil, mismatch(t, a.Target)
	}
	return memory{artifacts: map[string]Artifact{a.Target.Arch: a}}, nil
}

// FromFS provides the binaries of a directory that cmd/bootstrapbuild wrote,
// also one embedded with go:embed (pass the directory itself, see fs.Sub). It
// reads and checks every binary of the manifest at once and keeps them in
// memory, so a later change of the files has no effect.
//
// It returns [ErrChecksum] for a file that does not have the size and checksum
// of the manifest, [ErrTargetMismatch] for one that is not for the platform
// the manifest says, [ErrProtocol] for another protocol,
// [ErrInvalidBinary] for a manifest that cannot be used or a file that
// [Verify] refuses, and the errors of fsys. The manifest is not signed: it
// protects against damage and mixed-up files, not against whoever can write
// the directory.
//
// FromFS reads fsys without a context: it is meant for local and embedded
// files.
func FromFS(fsys fs.FS) (BinaryProvider, error) {
	m, err := readManifest(fsys)
	if err != nil {
		return nil, err
	}
	artifacts := map[string]Artifact{}
	for _, b := range m.Binaries {
		if !fs.ValidPath(b.File) || b.File == "." || strings.ContainsAny(b.File, "/\\") {
			return nil, invalidBinary("file name %q", b.File)
		}
		if b.Size <= 0 || b.Size > manifest.MaxBinaryBytes {
			return nil, invalidBinary("%s: size %d", b.File, b.Size)
		}
		content, err := readFile(fsys, b.File, b.Size)
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(content)
		if int64(len(content)) != b.Size || hex.EncodeToString(sum[:]) != b.SHA256 {
			return nil, fmt.Errorf("%w: %s", ErrChecksum, b.File)
		}
		a, err := load(content)
		if err != nil {
			return nil, wrap(b.File, err)
		}
		if want := (Target{OS: b.OS, Arch: b.Arch}); a.Target != want {
			return nil, wrap(b.File, mismatch(want, a.Target))
		}
		if a.Version != m.Version {
			return nil, invalidBinary("%s: version %q, manifest %q", b.File, a.Version, m.Version)
		}
		if _, dup := artifacts[b.Arch]; dup {
			return nil, invalidBinary("two binaries for %s", b.Arch)
		}
		artifacts[b.Arch] = a
	}
	return memory{artifacts: artifacts}, nil
}

func readManifest(fsys fs.FS) (manifest.Manifest, error) {
	var m manifest.Manifest
	if fsys == nil {
		return m, invalidBinary("no file system")
	}
	content, err := readFile(fsys, manifest.File, manifest.MaxBytes)
	if err != nil {
		return m, err
	}
	if len(content) > manifest.MaxBytes {
		return m, invalidBinary("manifest over %d bytes", manifest.MaxBytes)
	}
	if err := json.Unmarshal(content, &m); err != nil {
		return m, invalidBinary("manifest: %v", err)
	}
	switch {
	case m.Protocol != Protocol:
		return m, fmt.Errorf("%w: manifest has %d", ErrProtocol, m.Protocol)
	case len(m.Binaries) == 0:
		return m, invalidBinary("manifest without binaries")
	}
	return m, nil
}

// readFile reads at most limit bytes of a file, and one more to show that there
// is more.
func readFile(fsys fs.FS, name string, limit int64) (content []byte, err error) {
	f, err := fsys.Open(name)
	if err != nil {
		return nil, wrap("open "+name, err)
	}
	defer func() {
		if cerr := f.Close(); err == nil && cerr != nil {
			err = wrap("close "+name, cerr)
		}
	}()
	content, err = io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, wrap("read "+name, err)
	}
	return content, nil
}

type first []BinaryProvider

// Resolve implements [BinaryProvider].
func (f first) Resolve(ctx context.Context, t Target) (Artifact, error) {
	for _, p := range f {
		a, err := p.Resolve(ctx, t)
		if errors.Is(err, ErrNoBinary) {
			continue
		}
		if err != nil {
			return Artifact{}, wrap("resolve "+t.String(), err)
		}
		return a, nil
	}
	return Artifact{}, fmt.Errorf("%w: %s", ErrNoBinary, t)
}

// First asks the providers in turn and answers with the first binary. Only
// [ErrNoBinary] goes on to the next one: any other error is returned. Nil
// providers are left out, and without providers it returns [ErrNoBinary].
func First(providers ...BinaryProvider) BinaryProvider {
	return first(slices.DeleteFunc(slices.Clone(providers), func(p BinaryProvider) bool { return p == nil }))
}
