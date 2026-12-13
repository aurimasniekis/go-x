package keyring

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

// maxKEKFileSize bounds how much of a key file is read: a base64 KEK is 44
// characters, so anything larger is not a key file.
const maxKEKFileSize = 1024

// LoadKEK reads a key-encryption key from the file at path, which holds
// the base64 text [ParseKEK] reads (as [WriteKEKFile] writes it). It
// refuses a file that is not a regular file (symbolic links to one are
// followed), whose permission bits give any access to group or others
// (mode & 0077 != 0, so 0600 and 0400 pass), that is owned by neither the
// effective user nor root, or that is larger than 1 KiB. A FIFO or device
// is refused without being opened.
//
// The mode and owner checks are Unix-only: on other platforms (Windows
// reports every file as 0666) they are skipped and access control lists
// are not checked, so protect the file with the operating system's own
// means there. This is local file I/O, so it takes no context.
//
// It returns an error wrapping [ErrKEKFile] for those cases and for read
// errors (a missing file also satisfies errors.Is(err, fs.ErrNotExist)),
// and an error wrapping [ErrInvalidKEK] when the contents are not base64
// of [KEKSize] bytes or are all zero. Errors name the path, never the
// contents. Pass the result to [NewLocalWrapper]. It is safe for
// concurrent use.
func LoadKEK(path string) ([]byte, error) {
	// Stat first so that a FIFO is refused instead of blocking in open.
	pre, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrKEKFile, err)
	}
	if !pre.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: %s is not a regular file", ErrKEKFile, path)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrKEKFile, err)
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrKEKFile, err)
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%w: %s is not a regular file", ErrKEKFile, path)
	}
	if !kekOwnerOK(fi) {
		return nil, fmt.Errorf("%w: %s is owned by another user", ErrKEKFile, path)
	}
	if perm := fi.Mode().Perm(); kekCheckPerm(perm) {
		return nil, fmt.Errorf("%w: %s has mode %04o; it must not be accessible by group or others (chmod 600)", ErrKEKFile, path, perm)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxKEKFileSize+1))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrKEKFile, err)
	}
	if len(data) > maxKEKFileSize {
		return nil, fmt.Errorf("%w: %s is larger than %d bytes", ErrKEKFile, path, maxKEKFileSize)
	}
	kek, err := ParseKEK(string(data))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return kek, nil
}

// LoadKEKEnv reads a key-encryption key from the environment variable
// name, as base64 text [ParseKEK] reads. It returns an error wrapping
// [ErrKEKNotSet] when the variable is unset or empty, and one wrapping
// [ErrInvalidKEK] when its value is not base64 of [KEKSize] bytes or is
// all zero; errors name the variable, never its value. Prefer a key file
// ([LoadKEK]) where possible: environment variables leak into child
// processes, crash dumps and process listings. It is safe for concurrent
// use.
func LoadKEKEnv(name string) ([]byte, error) {
	v := os.Getenv(name)
	if v == "" {
		return nil, fmt.Errorf("%w: %s is empty or unset", ErrKEKNotSet, name)
	}
	kek, err := ParseKEK(v)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	return kek, nil
}

// WriteKEKFile creates the file at path with mode 0600 holding kek in the form [LoadKEK] reads (base64 and a newline), then syncs it.
// It never overwrites: an existing file is an error, so that a KEK in use
// cannot be replaced by accident. Missing parent directories are not
// created. The file appears complete or not at all (it is written to a
// temporary file in the same directory and linked into place). This is
// local file I/O, so it takes no context.
//
// It returns an error wrapping [ErrInvalidKEK] when kek is not [KEKSize]
// bytes or is all zero, and one wrapping [ErrKEKFile] when the file cannot
// be created or written (an existing file also satisfies
// errors.Is(err, fs.ErrExist)). It is safe for concurrent use; of several
// calls for one path exactly one succeeds.
func WriteKEKFile(path string, kek []byte) error {
	if len(kek) != KEKSize {
		return fmt.Errorf("%w: %d bytes, want %d", ErrInvalidKEK, len(kek), KEKSize)
	}
	if bytes.Equal(kek, make([]byte, KEKSize)) {
		return fmt.Errorf("%w: all zero", ErrInvalidKEK)
	}
	// Write a private temporary file next to path, then link it into place:
	// the link fails if path exists and readers never see a partial file.
	tmp, err := os.CreateTemp(filepath.Dir(path), ".kek-*") // mode 0600
	if err != nil {
		return fmt.Errorf("%w: %w", ErrKEKFile, err)
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	_, err = tmp.WriteString(EncodeKEK(kek) + "\n")
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Link(tmp.Name(), path)
		if err == nil {
			// Make the new directory entry durable too (best effort: the
			// file is complete and linked either way).
			_ = syncDir(filepath.Dir(path))
		}
	}
	if err != nil {
		return fmt.Errorf("%w: %w", ErrKEKFile, err)
	}
	return nil
}

// DevKEKFile returns the development key-encryption key stored at path,
// creating the file (and missing parent directories, mode 0700) with a
// new random KEK if it does not exist. It exists so that a program can
// start without configuration on a developer's machine; the key lives
// next to the data it protects, so it gives no protection against anyone
// who can read the data directory. Do not use it in production: call
// [LoadKEK] or [LoadKEKEnv] there, which fail when the key is missing
// instead of generating one.
//
// An existing file is read as [LoadKEK] does, with the same errors. It
// returns an error wrapping [ErrKEKFile] when the key cannot be created.
// Concurrent callers (also in other processes) end up with the same key:
// the loser of the creation race reads the winner's file. It is safe for
// concurrent use.
func DevKEKFile(path string) ([]byte, error) {
	kek, err := LoadKEK(path)
	if !errors.Is(err, fs.ErrNotExist) {
		return kek, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrKEKFile, err)
	}
	kek = GenerateKEK()
	switch err := WriteKEKFile(path, kek); {
	case err == nil:
		return kek, nil
	case errors.Is(err, fs.ErrExist):
		return LoadKEK(path) // another caller created it first
	default:
		return nil, err
	}
}
