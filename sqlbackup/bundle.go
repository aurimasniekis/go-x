package sqlbackup

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

// Names of the entries of a bundle, in the order they are written.
const (
	entryManifest = "manifest.json"
	entryIndex    = "files.json"
	entryDatabase = "database"
	entryFiles    = "files/"
)

// File is an extra file to put in a bundle, such as a configuration file or
// a key that belongs to the data.
type File struct {
	// Name is where the file is restored to, as a slash-separated path
	// relative to the data directory (the directory of the database).
	Name string
	// Path is the file to read.
	Path string
}

type indexEntry struct {
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// validName reports whether name can be restored as an extra file: a clean
// relative path that does not use the names of restore's staging directory or
// safety copies.
func validName(name string) bool {
	if !fs.ValidPath(name) || name == "." || strings.ContainsAny(name, "\\:") {
		return false
	}
	return !strings.HasPrefix(name, stagingPrefix) && !strings.Contains(path.Base(name), safetyInfix)
}

// nameSet collects the names of the extra files of one bundle.
type nameSet map[string]bool

// add reports whether name can join the set: it is valid, new, and no name
// in the set is a directory of another.
func (s nameSet) add(name string) bool {
	if !validName(name) || s[name] {
		return false
	}
	for other := range s {
		if strings.HasPrefix(other, name+"/") || strings.HasPrefix(name, other+"/") {
			return false
		}
	}
	s[name] = true
	return true
}

// Bundle verifies the backup at backup and packs it, its manifest and the
// extra files into the new gzip-compressed tar archive dst, and returns the
// manifest. The archive appears under dst only when it is complete. The extra
// files must not change while Bundle runs. What crashed backups and bundles
// left in dst's directory is removed first, as [Manager.CreateIn] does.
//
// It returns the errors of [Manager.Verify], an error wrapping
// [ErrInvalidOption] for a File name that is not a clean relative path, is
// repeated or is a directory of another one, [ErrExists] when
// dst exists, [ErrBundle] when a file changed while it was read, and file
// system errors.
func (m *Manager) Bundle(ctx context.Context, backup, dst string, extra ...File) (Manifest, error) {
	names := make(nameSet, len(extra))
	for _, f := range extra {
		if !names.add(f.Name) {
			return Manifest{}, fmt.Errorf("%w: file name %q", ErrInvalidOption, f.Name)
		}
	}
	man, err := m.Verify(ctx, backup)
	if err != nil {
		return Manifest{}, err
	}
	index := make([]indexEntry, 0, len(extra))
	for _, f := range extra {
		size, sum, err := fileSum(ctx, f.Path)
		if err != nil {
			return Manifest{}, err
		}
		index = append(index, indexEntry{Name: f.Name, Size: size, SHA256: sum})
	}
	manData, err := encodeManifest(man)
	if err != nil {
		return Manifest{}, err
	}
	indexData, err := json.Marshal(index)
	if err != nil {
		return Manifest{}, fmt.Errorf("sqlbackup: encode index: %w", err)
	}
	if len(indexData) > maxManifest {
		return Manifest{}, fmt.Errorf("%w: too many files", ErrInvalidOption)
	}

	dir := filepath.Dir(dst)
	m.removeLeftovers(ctx, dir, partialPrefix)
	staging, done, err := m.newStaging(ctx, dir, partialPrefix)
	if err != nil {
		return Manifest{}, err
	}
	defer done()
	tmp := filepath.Join(staging, "bundle")

	at := time.UnixMilli(man.CreatedAt).UTC()
	err = writeNew(tmp, m.mode(), func(w io.Writer) error {
		gz := gzip.NewWriter(w)
		tw := tar.NewWriter(gz)
		add := func(name string, size int64, r io.Reader) (string, error) {
			hdr := &tar.Header{Typeflag: tar.TypeReg, Name: name, Size: size, Mode: int64(m.mode()), ModTime: at}
			if err := tw.WriteHeader(hdr); err != nil {
				return "", fmt.Errorf("sqlbackup: bundle %s: %w", name, err)
			}
			n, sum, err := copySum(ctx, tw, r)
			if errors.Is(err, tar.ErrWriteTooLong) || (err == nil && n != size) {
				return "", fmt.Errorf("%w: %s changed while it was read", ErrBundle, name)
			}
			return sum, err
		}
		addFile := func(name, src string, size int64, want string) error {
			f, err := os.Open(src)
			if err != nil {
				return fmt.Errorf("sqlbackup: %w", err)
			}
			defer func() { _ = f.Close() }()
			sum, err := add(name, size, f)
			if err == nil && sum != want {
				err = fmt.Errorf("%w: %s changed while it was read", ErrBundle, name)
			}
			return err
		}
		if _, err := add(entryManifest, int64(len(manData)), bytes.NewReader(manData)); err != nil {
			return err
		}
		if _, err := add(entryIndex, int64(len(indexData)), bytes.NewReader(indexData)); err != nil {
			return err
		}
		if err := addFile(entryDatabase, backup, man.Size, man.SHA256); err != nil {
			return err
		}
		for i, f := range extra {
			if err := addFile(entryFiles+f.Name, f.Path, index[i].Size, index[i].SHA256); err != nil {
				return err
			}
		}
		if err := tw.Close(); err != nil {
			return fmt.Errorf("sqlbackup: bundle: %w", err)
		}
		if err := gz.Close(); err != nil {
			return fmt.Errorf("sqlbackup: bundle: %w", err)
		}
		return nil
	})
	if err != nil {
		return Manifest{}, err
	}
	if err := publish(tmp, dst); err != nil {
		return Manifest{}, err
	}
	if err := syncDir(dir); err != nil {
		return Manifest{}, err
	}
	m.log().InfoContext(ctx, "sqlbackup: bundle written", "path", dst, "files", len(extra))
	return man, nil
}

// unpack extracts the bundle into staging: the database as
// staging/database with its manifest next to it, and the extra files as
// staging/files/<i>. It returns the index of the extra files.
func (m *Manager) unpack(ctx context.Context, bundle, staging string) ([]indexEntry, error) {
	f, err := os.Open(bundle)
	if err != nil {
		return nil, fmt.Errorf("sqlbackup: %w", err)
	}
	defer func() { _ = f.Close() }()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrBundle, err)
	}
	tr := tar.NewReader(gz)

	next := func(name string) (*tar.Header, error) {
		hdr, err := tr.Next()
		if err != nil {
			return nil, fmt.Errorf("%w: missing %s: %w", ErrBundle, name, err)
		}
		if hdr.Name != name || hdr.Typeflag != tar.TypeReg {
			return nil, fmt.Errorf("%w: entry %q, want %q", ErrBundle, hdr.Name, name)
		}
		return hdr, nil
	}
	small := func(name string) ([]byte, error) {
		hdr, err := next(name)
		if err != nil {
			return nil, err
		}
		if hdr.Size > maxManifest {
			return nil, fmt.Errorf("%w: %s is too large", ErrBundle, name)
		}
		data, err := io.ReadAll(tr)
		if err != nil {
			return nil, fmt.Errorf("%w: %s: %w", ErrBundle, name, err)
		}
		return data, nil
	}
	extract := func(name, dst string, size int64, sum string) error {
		hdr, err := next(name)
		if err != nil {
			return err
		}
		if hdr.Size != size {
			return fmt.Errorf("%w: %s has size %d, want %d", ErrMismatch, name, hdr.Size, size)
		}
		return writeNew(dst, m.mode(), func(w io.Writer) error {
			_, got, err := copySum(ctx, w, tr)
			if err != nil {
				if ctx.Err() != nil {
					return err
				}
				return fmt.Errorf("%w: %s: %w", ErrBundle, name, err)
			}
			if got != sum {
				return fmt.Errorf("%w: %s: SHA-256 differs", ErrMismatch, name)
			}
			return nil
		})
	}

	manData, err := small(entryManifest)
	if err != nil {
		return nil, err
	}
	man, err := parseManifest(manData)
	if err != nil {
		return nil, err
	}
	indexData, err := small(entryIndex)
	if err != nil {
		return nil, err
	}
	var index []indexEntry
	if err := json.Unmarshal(indexData, &index); err != nil {
		return nil, fmt.Errorf("%w: %s: %w", ErrBundle, entryIndex, err)
	}
	db := filepath.Join(staging, entryDatabase)
	if err := extract(entryDatabase, db, man.Size, man.SHA256); err != nil {
		return nil, err
	}
	if err := os.WriteFile(ManifestPath(db), manData, m.mode()); err != nil {
		return nil, fmt.Errorf("sqlbackup: %w", err)
	}
	if err := os.Mkdir(filepath.Join(staging, "files"), 0o700); err != nil {
		return nil, fmt.Errorf("sqlbackup: %w", err)
	}
	names := make(nameSet, len(index))
	for i, e := range index {
		if !names.add(e.Name) {
			return nil, fmt.Errorf("%w: file name %q", ErrBundle, e.Name)
		}
		if err := extract(entryFiles+e.Name, stagedFile(staging, i), e.Size, e.SHA256); err != nil {
			return nil, err
		}
	}
	if _, err := tr.Next(); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%w: unexpected data after the last file", ErrBundle)
	}
	// Reading to the end makes gzip check its own checksum.
	if _, err := io.Copy(io.Discard, contextReader{ctx: ctx, r: gz}); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrBundle, err)
	}
	return index, nil
}
