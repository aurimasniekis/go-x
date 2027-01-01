// Package build compiles the bootstrap binaries with fixed flags.
package build

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/aurimasniekis/go-x/workload/bootstrap"
	"github.com/aurimasniekis/go-x/workload/bootstrap/internal/identity"
	"github.com/aurimasniekis/go-x/workload/bootstrap/internal/manifest"
)

// Arches are the architectures that are built.
func Arches() []string { return []string{"amd64", "arm64"} }

// Options says where to build from and to.
type Options struct {
	Out string   // directory for the binaries and the manifest
	Dir string   // a directory of a Go module that requires this one; "" is the current one
	Env []string // added to the environment of the go command
}

// ErrBuild reports that the go command failed or built something unexpected.
var ErrBuild = errors.New("bootstrap: build failed")

// Run builds one static binary per architecture into o.Out and writes the
// manifest after them. The same sources, module versions and Go version give
// the same bytes, wherever they are.
func Run(ctx context.Context, o Options) (err error) {
	out, err := filepath.Abs(o.Out)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrBuild, err)
	}
	if err := os.MkdirAll(out, 0o755); err != nil { //nolint:gosec // public binaries
		return fmt.Errorf("%w: %w", ErrBuild, err)
	}
	// A manifest of an earlier build must not outlive a build that fails.
	if err := os.Remove(filepath.Join(out, manifest.File)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%w: %w", ErrBuild, err)
	}
	m := manifest.Manifest{Protocol: bootstrap.Protocol}
	for _, arch := range Arches() {
		name := "bootstrap-linux-" + arch
		path := filepath.Join(out, name)
		if err := compile(ctx, o, arch, path); err != nil {
			return err
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("%w: %w", ErrBuild, err)
		}
		provider, err := bootstrap.FromBytes(bootstrap.Target{OS: "linux", Arch: arch}, content)
		if err != nil {
			return fmt.Errorf("%w: %s: %w", ErrBuild, name, err)
		}
		a, err := provider.Resolve(ctx, bootstrap.Target{OS: "linux", Arch: arch})
		if err != nil {
			return fmt.Errorf("%w: %s: %w", ErrBuild, name, err)
		}
		sum := sha256.Sum256(content)
		m.Version = a.Version
		m.Binaries = append(m.Binaries, manifest.Binary{
			OS: "linux", Arch: arch, File: name, Size: a.Size, SHA256: hex.EncodeToString(sum[:]),
		})
	}
	return writeManifest(out, m)
}

func compile(ctx context.Context, o Options, arch, out string) error {
	cmd := exec.CommandContext(ctx, "go", "build", "-trimpath", "-buildvcs=false", "-buildmode=exe",
		"-ldflags=-s -w -buildid=", "-o", out, identity.CommandPath)
	cmd.Dir = o.Dir
	// GOFLAGS replaces that of the user and of "go env -w": it must not be
	// empty, or the latter counts again.
	cmd.Env = append(append(os.Environ(), o.Env...),
		"CGO_ENABLED=0", "GOOS=linux", "GOARCH="+arch, "GOAMD64=v1", "GOARM64=v8.0",
		"GOFIPS140=off", "GOFLAGS=-trimpath")
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%w: go build for %s: %w: %s", ErrBuild, arch, err, strings.TrimSpace(string(output)))
	}
	return nil
}

func writeManifest(dir string, m manifest.Manifest) error {
	content, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return fmt.Errorf("%w: %w", ErrBuild, err)
	}
	temp := filepath.Join(dir, "."+manifest.File+".tmp")
	if err := os.WriteFile(temp, append(content, '\n'), 0o644); err != nil { //nolint:gosec // public
		return fmt.Errorf("%w: %w", ErrBuild, err)
	}
	if err := os.Rename(temp, filepath.Join(dir, manifest.File)); err != nil {
		return fmt.Errorf("%w: %w", ErrBuild, err)
	}
	return nil
}
