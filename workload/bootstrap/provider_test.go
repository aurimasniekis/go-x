package bootstrap_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"os"
	"testing"
	"testing/fstest"

	"github.com/aurimasniekis/go-x/workload/bootstrap"
	"github.com/aurimasniekis/go-x/workload/bootstrap/internal/manifest"
	"github.com/aurimasniekis/go-x/workload/isolation"
)

func checkContent(t *testing.T, a bootstrap.Artifact, want []byte) {
	t.Helper()
	for range 2 { // it can be opened again
		r, err := a.Open()
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(r)
		if err := errors.Join(err, r.Close()); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) || a.SHA256 != sha256.Sum256(want) {
			t.Fatal("content or checksum differs from the file")
		}
	}
}

func TestFromFS(t *testing.T) {
	t.Parallel()
	p, err := bootstrap.FromFS(os.DirFS(built(t)))
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		target bootstrap.Target
		arch   string // "" for ErrNoBinary
	}{
		{linux("amd64"), "amd64"},
		{bootstrap.Target{OS: "linux", Arch: "amd64", Variant: "v3"}, "amd64"},
		{linux("arm64"), "arm64"},
		{bootstrap.Target{OS: "linux", Arch: "arm64", Variant: "v8"}, "arm64"},
		{bootstrap.Target{OS: "linux", Arch: "arm64", Variant: "v8.2"}, "arm64"},
		{bootstrap.Target{OS: "linux", Arch: "arm64", Variant: "v9"}, "arm64"},
		{bootstrap.Target{OS: "linux", Arch: "arm64", Variant: "v7"}, ""},
		{bootstrap.Target{OS: "linux", Arch: "arm64", Variant: "v8.x"}, ""},
		{bootstrap.Target{OS: "linux", Arch: "amd64", Variant: "v8"}, ""},
		{bootstrap.Target{OS: "linux", Arch: "arm", Variant: "v7"}, ""},
		{linux("386"), ""},
		{linux("riscv64"), ""},
		{bootstrap.Target{OS: "windows", Arch: "amd64"}, ""},
		{bootstrap.Target{}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.target.String(), func(t *testing.T) {
			t.Parallel()
			a, err := p.Resolve(t.Context(), tt.target)
			if tt.arch == "" {
				if !errors.Is(err, bootstrap.ErrNoBinary) || a.Open != nil {
					t.Fatalf("Resolve = %+v, %v; want ErrNoBinary", a, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if a.Target != linux(tt.arch) {
				t.Errorf("target %s", a.Target)
			}
			checkContent(t, a, contentOf(t, tt.arch))
		})
	}

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := p.Resolve(ctx, linux("amd64")); !errors.Is(err, context.Canceled) {
		t.Errorf("Resolve with an ended context = %v", err)
	}
}

func TestFromFSRefuses(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		change func(t *testing.T, files fstest.MapFS, m *manifest.Manifest)
		want   error
	}{
		"changed byte": {func(_ *testing.T, f fstest.MapFS, m *manifest.Manifest) {
			d := f[m.Binaries[1].File].Data
			d[len(d)/2] ^= 1
		}, bootstrap.ErrChecksum},
		"truncated": {func(_ *testing.T, f fstest.MapFS, m *manifest.Manifest) {
			file := f[m.Binaries[0].File]
			file.Data = file.Data[:len(file.Data)-1]
		}, bootstrap.ErrChecksum},
		"longer": {func(_ *testing.T, f fstest.MapFS, m *manifest.Manifest) {
			file := f[m.Binaries[0].File]
			file.Data = append(file.Data, 0)
		}, bootstrap.ErrChecksum},
		"other checksum": {func(_ *testing.T, _ fstest.MapFS, m *manifest.Manifest) {
			m.Binaries[0].SHA256 = m.Binaries[1].SHA256
		}, bootstrap.ErrChecksum},
		"architectures swapped": {func(_ *testing.T, _ fstest.MapFS, m *manifest.Manifest) {
			m.Binaries[0].Arch, m.Binaries[1].Arch = m.Binaries[1].Arch, m.Binaries[0].Arch
		}, bootstrap.ErrTargetMismatch},
		"other operating system": {func(_ *testing.T, _ fstest.MapFS, m *manifest.Manifest) {
			m.Binaries[0].OS = "darwin"
		}, bootstrap.ErrTargetMismatch},
		"other version": {func(_ *testing.T, _ fstest.MapFS, m *manifest.Manifest) { m.Version = "v9.0.0" }, bootstrap.ErrInvalidBinary},
		"other protocol": {func(_ *testing.T, _ fstest.MapFS, m *manifest.Manifest) {
			m.Protocol = bootstrap.Protocol + 1
		}, bootstrap.ErrProtocol},
		"twice": {func(_ *testing.T, _ fstest.MapFS, m *manifest.Manifest) {
			m.Binaries = append(m.Binaries, m.Binaries[0])
		}, bootstrap.ErrInvalidBinary},
		"no binaries": {func(_ *testing.T, _ fstest.MapFS, m *manifest.Manifest) { m.Binaries = nil }, bootstrap.ErrInvalidBinary},
		"path": {func(_ *testing.T, _ fstest.MapFS, m *manifest.Manifest) {
			m.Binaries[0].File = "../" + m.Binaries[0].File
		}, bootstrap.ErrInvalidBinary},
		"size": {func(_ *testing.T, _ fstest.MapFS, m *manifest.Manifest) {
			m.Binaries[0].Size = manifest.MaxBinaryBytes + 1
		}, bootstrap.ErrInvalidBinary},
		"not a bootstrap": {func(_ *testing.T, f fstest.MapFS, m *manifest.Manifest) {
			f[m.Binaries[0].File].Data = []byte("#!/bin/sh\n")
			describe(m, 0, []byte("#!/bin/sh\n"))
		}, bootstrap.ErrInvalidBinary},
		"missing file": {func(_ *testing.T, f fstest.MapFS, m *manifest.Manifest) {
			delete(f, m.Binaries[0].File)
		}, os.ErrNotExist},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			files, m := directory(t)
			tt.change(t, files, &m)
			putManifest(t, files, m)
			p, err := bootstrap.FromFS(files)
			if !errors.Is(err, tt.want) || p != nil {
				t.Errorf("FromFS = %v, %v; want %v", p, err, tt.want)
			}
		})
	}
}

func TestFromFSRefusesManifest(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		files fstest.MapFS
		want  error
	}{
		"missing":   {fstest.MapFS{}, os.ErrNotExist},
		"not JSON":  {fstest.MapFS{manifest.File: {Data: []byte("{")}}, bootstrap.ErrInvalidBinary},
		"too large": {fstest.MapFS{manifest.File: {Data: make([]byte, manifest.MaxBytes+1)}}, bootstrap.ErrInvalidBinary},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := bootstrap.FromFS(tt.files); !errors.Is(err, tt.want) {
				t.Errorf("error = %v, want %v", err, tt.want)
			}
		})
	}
	if _, err := bootstrap.FromFS(nil); !errors.Is(err, bootstrap.ErrInvalidBinary) {
		t.Errorf("FromFS(nil) = %v", err)
	}
}

func TestFromBytes(t *testing.T) {
	t.Parallel()
	content := bytes.Clone(contentOf(t, "arm64"))
	p, err := bootstrap.FromBytes(bootstrap.Target{OS: "linux", Arch: "arm64", Variant: "v8"}, content)
	if err != nil {
		t.Fatal(err)
	}
	content[0] = 0 // the provider has its own copy
	a, err := p.Resolve(t.Context(), linux("arm64"))
	if err != nil {
		t.Fatal(err)
	}
	checkContent(t, a, contentOf(t, "arm64"))
	if _, err := p.Resolve(t.Context(), linux("amd64")); !errors.Is(err, bootstrap.ErrNoBinary) {
		t.Errorf("another architecture: %v", err)
	}

	for _, target := range []bootstrap.Target{
		linux("amd64"), {OS: "darwin", Arch: "arm64"}, {OS: "linux", Arch: "arm64", Variant: "v7"},
	} {
		if _, err := bootstrap.FromBytes(target, contentOf(t, "arm64")); !errors.Is(err, bootstrap.ErrTargetMismatch) {
			t.Errorf("FromBytes(%s) = %v, want ErrTargetMismatch", target, err)
		}
	}
	if _, err := bootstrap.FromBytes(linux("arm64"), []byte("no")); !errors.Is(err, bootstrap.ErrInvalidBinary) {
		t.Errorf("FromBytes of junk = %v", err)
	}
	older := bytes.ReplaceAll(contentOf(t, "arm64"), []byte("<go-x-bootstrap-protocol=1>"), []byte("<go-x-bootstrap-protocol=2>"))
	if _, err := bootstrap.FromBytes(linux("arm64"), older); !errors.Is(err, bootstrap.ErrProtocol) {
		t.Errorf("another protocol: %v", err)
	}
}

// provider answers every request with the same.
type provider struct {
	artifact bootstrap.Artifact
	err      error
}

func (p provider) Resolve(context.Context, bootstrap.Target) (bootstrap.Artifact, error) {
	return p.artifact, p.err
}

func TestFirst(t *testing.T) {
	t.Parallel()
	failure := errors.New("no route")
	found := provider{artifact: bootstrap.Artifact{Version: "v1"}}
	lacks := provider{err: bootstrap.ErrNoBinary}
	tests := map[string]struct {
		providers []bootstrap.BinaryProvider
		version   string
		err       error
	}{
		"none":         {nil, "", bootstrap.ErrNoBinary},
		"all lack":     {[]bootstrap.BinaryProvider{lacks, lacks}, "", bootstrap.ErrNoBinary},
		"second":       {[]bootstrap.BinaryProvider{lacks, nil, found}, "v1", nil},
		"error stops":  {[]bootstrap.BinaryProvider{provider{err: failure}, found}, "", failure},
		"first answer": {[]bootstrap.BinaryProvider{found, provider{err: failure}}, "v1", nil},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			a, err := bootstrap.First(tt.providers...).Resolve(t.Context(), linux("amd64"))
			if !errors.Is(err, tt.err) || a.Version != tt.version {
				t.Errorf("Resolve = %q, %v; want %q, %v", a.Version, err, tt.version, tt.err)
			}
		})
	}
}

func TestInjection(t *testing.T) {
	t.Parallel()
	p, err := bootstrap.FromFS(os.DirFS(built(t)))
	if err != nil {
		t.Fatal(err)
	}
	injection := bootstrap.Injection(p, "/run/bootstrap/bin")
	if injection.Path != "/run/bootstrap/bin" || injection.Copy || injection.Mode != 0o555 {
		t.Errorf("injection = %+v", injection)
	}
	// The platform of the image decides, whatever this machine is.
	for _, arch := range []string{"amd64", "arm64"} {
		blob, err := injection.Open(t.Context(), isolation.Target{OS: "linux", Arch: arch})
		if err != nil {
			t.Fatal(err)
		}
		var got bytes.Buffer
		if err := blob.Transfer(&got); err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got.Bytes(), contentOf(t, arch)) {
			t.Errorf("%s: another binary", arch)
		}
	}

	amd, err := p.Resolve(t.Context(), linux("amd64"))
	if err != nil {
		t.Fatal(err)
	}
	broken := errors.New("disk")
	refusals := map[string]struct {
		provider bootstrap.BinaryProvider
		want     error
	}{
		"no provider":        {nil, bootstrap.ErrNoBinary},
		"no binary":          {bootstrap.First(), bootstrap.ErrNoBinary},
		"wrong architecture": {provider{artifact: amd}, bootstrap.ErrTargetMismatch},
		"wrong system": {provider{artifact: bootstrap.Artifact{
			Target: bootstrap.Target{OS: "darwin", Arch: "arm64"},
		}}, bootstrap.ErrTargetMismatch},
		"no content": {provider{artifact: bootstrap.Artifact{Target: linux("arm64")}}, bootstrap.ErrInvalidBinary},
		"open fails": {provider{artifact: bootstrap.Artifact{
			Target: linux("arm64"), Open: func() (io.ReadCloser, error) { return nil, broken },
		}}, broken},
	}
	for name, tt := range refusals {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := bootstrap.Injection(tt.provider, "/b").Open(t.Context(), isolation.Target{OS: "linux", Arch: "arm64"})
			if !errors.Is(err, tt.want) {
				t.Errorf("error = %v, want %v", err, tt.want)
			}
		})
	}
}
