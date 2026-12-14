package settings

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"slices"
	"strings"
)

// manifestPath is the manifest [Apply] keeps inside CODEX_HOME.
const manifestPath = "launch/manifest.json"

const manifestVersion = 1

type manifest struct {
	Version int      `json:"version"`
	Files   []string `json:"files"`
}

func validFSPath(p string) bool { return fs.ValidPath(p) }

// Apply writes the files of b into the directory root (CODEX_HOME),
// creating it with mode 0700 if needed. It is local file I/O and takes
// ctx only to stop between files.
//
//   - Each file is written atomically (a temporary file, then a rename)
//     and gets exactly its mode, whatever the umask: auth.json is 0600.
//   - Files an earlier Apply wrote that b no longer has are removed, with
//     the directories that leaves empty. Files Apply never wrote are never
//     touched, except the ones the profile asks to clear: with
//     [Auth.Clear], auth.json and auth.lock.
//   - shell_snapshots is always removed whole, since earlier launches
//     without the shell snapshot override left the run's environment
//     there.
//   - Ownership is recorded in launch/manifest.json, written before any
//     change (naming old and new files) and narrowed after, so an
//     interrupted Apply never leaves a file the next one cannot remove. A
//     bundle that owns nothing leaves no manifest.
//
// Every operation is confined to root: a path or symbolic link that
// leads out of it gives an error wrapping [ErrPath]. root must be an
// absolute, clean path, else [ErrPath] too. An unreadable manifest gives
// [ErrManifest]. Other errors wrap the operating system's. Apply must not
// run concurrently on the same root.
func Apply(ctx context.Context, root string, b Bundle) error {
	if !validAbs(root) {
		return fmt.Errorf("%w: apply: %q is not a clean absolute path", ErrPath, root)
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("settings: apply: %w", err)
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return fmt.Errorf("settings: apply: %w", err)
	}
	r, err := os.OpenRoot(root)
	if err != nil {
		return fmt.Errorf("settings: apply: %w", err)
	}
	defer func() { _ = r.Close() }()

	old, err := readManifest(r)
	if err != nil {
		return err
	}
	var next manifest
	next.Version = manifestVersion
	for _, f := range b.files {
		if !validRel(f.Path) {
			return fmt.Errorf("%w: apply: file path %q", ErrInvalid, f.Path)
		}
		next.Files = append(next.Files, f.Path)
	}
	slices.Sort(next.Files)
	union := manifest{Version: manifestVersion, Files: slices.Compact(slices.Sorted(slices.Values(append(slices.Clone(old.Files), next.Files...))))}
	if len(union.Files) > 0 {
		if err := writeManifest(r, union); err != nil {
			return err
		}
	}

	for _, f := range b.files {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("settings: apply: %w", err)
		}
		if err := writeFile(r, f); err != nil {
			return err
		}
	}
	for _, p := range old.Files {
		if slices.Contains(next.Files, p) {
			continue
		}
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("settings: apply: %w", err)
		}
		if err := removeFile(r, p); err != nil {
			return err
		}
	}
	for _, p := range b.remove {
		if slices.Contains(next.Files, p) {
			continue
		}
		if err := removeFile(r, p); err != nil {
			return err
		}
	}
	for _, d := range b.removeDirs {
		if err := r.RemoveAll(d); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return wrapErr("remove "+d, err)
		}
	}
	if len(next.Files) == 0 {
		if len(union.Files) == 0 {
			return nil
		}
		return removeFile(r, manifestPath)
	}
	return writeManifest(r, next)
}

// wrapErr wraps an os.Root error, marking escapes as [ErrPath].
func wrapErr(what string, err error) error {
	if strings.Contains(err.Error(), "escapes") {
		return fmt.Errorf("%w: apply: %s: %w", ErrPath, what, err)
	}
	return fmt.Errorf("settings: apply: %s: %w", what, err)
}

func readManifest(r *os.Root) (manifest, error) {
	data, err := r.ReadFile(manifestPath)
	if errors.Is(err, fs.ErrNotExist) {
		return manifest{}, nil
	}
	if err != nil {
		return manifest{}, wrapErr("read manifest", err)
	}
	var m manifest
	if json.Unmarshal(data, &m) != nil || m.Version != manifestVersion {
		return manifest{}, fmt.Errorf("%w: %s", ErrManifest, manifestPath)
	}
	for _, p := range m.Files {
		if !validRel(p) {
			return manifest{}, fmt.Errorf("%w: %s names %q", ErrManifest, manifestPath, p)
		}
	}
	return m, nil
}

func writeManifest(r *os.Root, m manifest) error {
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return fmt.Errorf("settings: apply: manifest: %w", err)
	}
	return writeFile(r, File{Path: manifestPath, Data: append(data, '\n'), Mode: 0o600})
}

// writeFile writes f atomically with exactly its mode.
func writeFile(r *os.Root, f File) error {
	if dir := path.Dir(f.Path); dir != "." {
		if err := r.MkdirAll(dir, 0o700); err != nil {
			return wrapErr("mkdir "+dir, err)
		}
	}
	mode := fs.FileMode(f.Mode).Perm()
	var nonce [8]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return wrapErr("write "+f.Path, err)
	}
	// A hidden, random name that O_EXCL refuses to reuse, so a user file
	// or a managed file next to f is never touched.
	tmp := path.Join(path.Dir(f.Path), "."+path.Base(f.Path)+"."+hex.EncodeToString(nonce[:])+".tmp")
	w, err := r.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return wrapErr("write "+f.Path, err)
	}
	_, err = w.Write(f.Data)
	if cerr := w.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = r.Chmod(tmp, mode)
	}
	if err == nil {
		err = r.Rename(tmp, f.Path)
	}
	if err != nil {
		_ = r.Remove(tmp)
		return wrapErr("write "+f.Path, err)
	}
	return nil
}

// removeFile removes rel, then the directories it leaves empty.
func removeFile(r *os.Root, rel string) error {
	err := r.Remove(rel)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return wrapErr("remove "+rel, err)
	}
	// Removing a directory that is not empty fails; that ends the walk.
	for dir := path.Dir(rel); dir != "." && r.Remove(dir) == nil; dir = path.Dir(dir) {
	}
	return nil
}
