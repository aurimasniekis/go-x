package ca_test

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/fsguard"
	"github.com/aurimasniekis/go-x/pki/ca"
	"github.com/aurimasniekis/go-x/pki/ca/catest"
)

func newDir(t *testing.T, path string) *ca.Dir {
	t.Helper()
	d, err := ca.NewDir(path)
	must(t, err)
	t.Cleanup(func() { must(t, d.Close()) })
	return d
}

func TestMemory(t *testing.T) {
	t.Parallel()
	catest.Run(t, func(*testing.T) ca.Store { return &ca.Memory{} })
}

func TestDir(t *testing.T) {
	t.Parallel()
	catest.Run(t, func(t *testing.T) ca.Store {
		t.Helper()
		return newDir(t, filepath.Join(t.TempDir(), "ca"))
	})
}

func TestDirSurvivesReopen(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "ca")
	sealer := catest.NewSealer()
	d := newDir(t, path)
	m, err := ca.New(d, sealer)
	must(t, err)
	first := create(t, m, "d", ca.Spec{})
	_, err = ca.NewDir(path)
	wantErr(t, err, fsguard.ErrLocked)
	must(t, d.Close())
	must(t, d.Close())

	_, _, err = d.Load(t.Context(), "d")
	wantErr(t, err, fs.ErrClosed)
	wantErr(t, d.Save(t.Context(), "d", nil, 0), fs.ErrClosed)
	_, err = d.Domains(t.Context())
	wantErr(t, err, fs.ErrClosed)

	// Files that are not documents are ignored.
	must(t, os.WriteFile(filepath.Join(path, "notes.txt"), nil, 0o600))
	must(t, os.WriteFile(filepath.Join(path, "zz.ca.json"), nil, 0o600))
	d = newDir(t, path)
	domains, err := d.Domains(t.Context())
	must(t, err)
	if len(domains) != 1 || domains[0] != "d" {
		t.Errorf("Domains = %q", domains)
	}
	m, err = ca.New(d, sealer)
	must(t, err)
	cert := certificate(t, m, "d", "a.test")
	must(t, verify(cert, first.Root, cert.Certificate[1:], "a.test", time.Now()))

	info, err := os.Stat(filepath.Join(path, "64.ca.json"))
	must(t, err)
	if info.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v", info.Mode())
	}
}

func TestDirErrors(t *testing.T) {
	t.Parallel()
	open := t.TempDir()
	must(t, os.Chmod(open, 0o755)) //nolint:gosec // the loose mode is the point
	_, err := ca.NewDir(open)
	wantErr(t, err, fsguard.ErrNotPrivate)

	path := filepath.Join(t.TempDir(), "ca")
	d := newDir(t, path)
	_, _, err = d.Load(t.Context(), "")
	wantErr(t, err, ca.ErrInvalidDomain)
	wantErr(t, d.Save(t.Context(), "", nil, 0), ca.ErrInvalidDomain)

	must(t, os.WriteFile(filepath.Join(path, "64.ca.json"), []byte("{"), 0o600))
	_, _, err = d.Load(t.Context(), "d")
	wantErr(t, err, ca.ErrCorrupt)
	wantErr(t, d.Save(t.Context(), "d", nil, 0), ca.ErrCorrupt)

	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	_, _, err = d.Load(canceled, "d")
	wantErr(t, err, context.Canceled)
	_, err = d.Domains(canceled)
	wantErr(t, err, context.Canceled)
	mem := ca.NewMemory()
	_, _, err = mem.Load(canceled, "d")
	wantErr(t, err, context.Canceled)
	wantErr(t, mem.Save(canceled, "d", nil, 0), context.Canceled)
	_, err = mem.Domains(canceled)
	wantErr(t, err, context.Canceled)
}
