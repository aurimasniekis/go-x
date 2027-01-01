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
	"slices"
	"strings"
	"time"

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

// waitDelay is how long the output of a go command that has ended or was
// canceled may stay open, as when a process it started holds it.
const waitDelay = 10 * time.Second

// Run builds one static binary per architecture into o.Out and writes the
// manifest after them. The same sources, module versions and Go version give
// the same bytes, wherever they are.
//
// Of the GOFLAGS in the environment only -p is used. Canceling ctx stops the
// go command; Run returns at most ten seconds later.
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
	// GOFLAGS and GOEXPERIMENT replace those of the user and of "go env -w":
	// they must not be empty, or the latter count again. "," names no
	// experiment, so the toolchain keeps its defaults.
	env := append(os.Environ(), o.Env...)
	cmd.Env = slices.Concat(env, []string{
		"CGO_ENABLED=0", "GOOS=linux", "GOARCH=" + arch, "GOAMD64=v1", "GOARM64=v8.0",
		"GOFIPS140=off", "GOEXPERIMENT=,", "GOFLAGS=" + goflags(env),
	})
	cmd.WaitDelay = waitDelay
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%w: go build for %s: %w: %s", ErrBuild, arch, err, strings.TrimSpace(string(output)))
	}
	return nil
}

// goflags returns the GOFLAGS of a build: -trimpath, and the -p of env, which
// limits the load of the machine and does not change what is built.
func goflags(env []string) string {
	var user string
	for _, entry := range env {
		if value, ok := strings.CutPrefix(entry, "GOFLAGS="); ok {
			user = value // the last one counts
		}
	}
	flags := []string{"-trimpath"}
	for f := range strings.FieldsSeq(user) {
		if strings.HasPrefix(f, "-p=") || strings.HasPrefix(f, "--p=") {
			flags = append(flags, f)
		}
	}
	return strings.Join(flags, " ")
}

func writeManifest(dir string, m manifest.Manifest) (err error) {
	content, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return fmt.Errorf("%w: %w", ErrBuild, err)
	}
	// A new file with a name of its own: a link that somebody else put in dir
	// is not followed.
	f, err := os.CreateTemp(dir, "."+manifest.File+".*")
	if err != nil {
		return fmt.Errorf("%w: %w", ErrBuild, err)
	}
	defer func() {
		if err != nil {
			err = errors.Join(err, os.Remove(f.Name()))
		}
	}()
	_, err = f.Write(append(content, '\n'))
	if err := errors.Join(err, f.Chmod(0o644), f.Close()); err != nil {
		return fmt.Errorf("%w: %w", ErrBuild, err)
	}
	if err := os.Rename(f.Name(), filepath.Join(dir, manifest.File)); err != nil {
		return fmt.Errorf("%w: %w", ErrBuild, err)
	}
	return nil
}
