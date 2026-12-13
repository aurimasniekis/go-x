package hostexec

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/aurimasniekis/go-x/hostexec/internal/script"
	"github.com/aurimasniekis/go-x/hostexec/internal/tarfs"
)

// File operations take absolute paths on the target. They return a
// *fs.PathError wrapping fs.ErrInvalid for a relative path, and
// ErrClosed after Close. Modes are applied exactly: the target's umask
// does not change them. Over SSH and in containers they run small
// POSIX shell scripts, one round trip each; containers run them as the
// container user ([WithUser]), so files are owned by that user.
//
// Errors are *fs.PathError values. Locally they wrap the os package's
// errors. On remote targets the scripts report fs.ErrNotExist,
// fs.ErrExist, syscall.ENOTDIR and syscall.EISDIR by exit code; a tool
// that fails with "Permission denied" or "Operation not permitted" gives
// syscall.EACCES or syscall.EPERM, both matching fs.ErrPermission; any
// other failure carries the last line of the tool's standard error and
// its [*ExitError]. An unreachable target gives a wrapped
// [*TransportError]. Permission checks done by the shell rather than by a
// tool are not recognized: a path below a directory the user cannot
// search looks missing (fs.ErrNotExist) to ReadFile and RealPath, where
// the local machine reports fs.ErrPermission.

// MkdirTemp creates a new directory, mode 0700, in dir and returns its
// path. An empty dir means the target's temporary directory: $TMPDIR, or
// /tmp. As in [os.MkdirTemp], the name is pattern with a random string
// added at the end, or in place of the last "*".
func (h *Host) MkdirTemp(ctx context.Context, dir, pattern string) (string, error) {
	if err := h.opCheck(); err != nil {
		return "", err
	}
	if dir != "" {
		if err := checkPath("mkdirtemp", dir); err != nil {
			return "", err
		}
		dir = path.Clean(dir)
	}
	if strings.ContainsAny(pattern, "/\x00") {
		return "", &fs.PathError{Op: "mkdirtemp", Path: pattern, Err: fs.ErrInvalid}
	}
	if h.drv == nil {
		name, err := os.MkdirTemp(dir, pattern)
		if err != nil {
			return "", fmt.Errorf("hostexec: %w", err)
		}
		return name, nil
	}
	prefix, suffix, found := strings.CutLast(pattern, "*")
	if !found {
		prefix, suffix = pattern, ""
	}
	for range 16 {
		name := prefix + strings.ToLower(rand.Text()[:12]) + suffix
		out, err := h.runOp(ctx, "mkdirtemp", path.Join(dir, name), script.MkdirTemp, nil, dir, name)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		return strings.TrimSuffix(string(out), "\n"), nil
	}
	return "", &fs.PathError{Op: "mkdirtemp", Path: path.Join(dir, pattern), Err: fs.ErrExist}
}

// MkdirAll creates the directory p and any missing parents, like
// [os.MkdirAll]. New directories get mode perm; parents also get owner
// write and search permission, so the path can be completed. Existing
// directories are left alone. A non-directory in the way is an error.
func (h *Host) MkdirAll(ctx context.Context, p string, perm fs.FileMode) error {
	p, err := h.opPath("mkdir", p)
	if err != nil {
		return err
	}
	perm = perm.Perm()
	if h.drv != nil {
		_, err := h.runOp(ctx, "mkdir", p, script.MkdirAll, nil, p, fmt.Sprintf("%03o", ^perm&0o777))
		return err
	}
	return mkdirAllExact(p, perm)
}

// WriteFile atomically replaces the file name with data, mode perm: it
// writes a temporary file in the same directory, then renames it over
// name. Readers see the old or the new content, never a mix. The parent
// directory must exist. The write is atomic but not durable: nothing is
// fsynced. The file ends up owned by the user that writes it.
func (h *Host) WriteFile(ctx context.Context, name string, data []byte, perm fs.FileMode) error {
	name, err := h.opPath("write", name)
	if err != nil {
		return err
	}
	perm = perm.Perm()
	if h.drv != nil {
		_, err := h.runOp(ctx, "write", name, script.WriteFile, bytes.NewReader(data),
			name, fmt.Sprintf("%04o", perm), strconv.Itoa(len(data)))
		return err
	}
	return writeFileLocal(name, data, perm)
}

// WriteFS creates the directory dir holding a copy of fsys. dir must not
// exist ([fs.ErrExist]) and its parent must. The tree is assembled in a
// private sibling directory and renamed into place, so readers never see
// it partly written. Unlike [os.CopyFS], it never merges into an
// existing directory.
//
// Files keep their permission bits from fsys; a file without any (as in
// an fstest.MapFS entry with no Mode) gets 0600. Directories keep theirs
// if those include owner read, write and search; otherwise they get
// 0700. Anything other than regular files and directories, such as a
// symbolic link, fails with [fs.ErrInvalid] before anything is written.
func (h *Host) WriteFS(ctx context.Context, dir string, fsys fs.FS) error {
	dir, err := h.opPath("writefs", dir)
	if err != nil {
		return err
	}
	root, err := tarfs.RootMode(fsys)
	if err == nil {
		err = tarfs.Walk(fsys, func(tarfs.Entry) error { return nil })
	}
	if err != nil {
		if errors.Is(err, tarfs.ErrType) || errors.Is(err, tarfs.ErrName) {
			err = fmt.Errorf("%w: %w", err, fs.ErrInvalid)
		}
		return &fs.PathError{Op: "writefs", Path: dir, Err: err}
	}
	if h.drv == nil {
		return writeFSLocal(dir, fsys, root)
	}
	pr, pw := io.Pipe()
	genErr := make(chan error, 1)
	go func() {
		err := tarfs.Write(pw, fsys)
		genErr <- err
		pw.CloseWithError(err)
	}()
	_, err = h.runOp(ctx, "writefs", dir, script.WriteFS, pr, dir, fmt.Sprintf("%04o", root))
	_ = pr.Close() // stops the generator if the command ended early
	// A closed pipe only means the command stopped reading; anything else
	// is a real failure to produce the archive.
	if gerr := <-genErr; gerr != nil && !errors.Is(gerr, io.ErrClosedPipe) {
		if err == nil {
			// The target may have accepted a truncated archive.
			_ = h.RemoveAll(context.WithoutCancel(ctx), dir)
		}
		return &fs.PathError{Op: "writefs", Path: dir, Err: gerr}
	}
	return err
}

// ReadFile returns the content of the file name. A missing file gives
// [fs.ErrNotExist].
func (h *Host) ReadFile(ctx context.Context, name string) ([]byte, error) {
	name, err := h.opPath("read", name)
	if err != nil {
		return nil, err
	}
	if h.drv != nil {
		return h.runOp(ctx, "read", name, script.ReadFile, nil, name)
	}
	data, err := os.ReadFile(name)
	if err != nil {
		return nil, fmt.Errorf("hostexec: %w", err)
	}
	return data, nil
}

// RemoveAll removes p and everything below it, like [os.RemoveAll]. A
// missing p is not an error. It refuses to remove "/" ([fs.ErrInvalid]).
func (h *Host) RemoveAll(ctx context.Context, p string) error {
	p, err := h.opPath("removeall", p)
	if err != nil {
		return err
	}
	if p == "/" {
		return &fs.PathError{Op: "removeall", Path: p, Err: fs.ErrInvalid}
	}
	if h.drv != nil {
		_, err := h.runOp(ctx, "removeall", p, script.RemoveAll, nil, p)
		return err
	}
	if err := os.RemoveAll(p); err != nil {
		return fmt.Errorf("hostexec: %w", err)
	}
	return nil
}

// Remove removes the file, symbolic link or empty directory name. A
// missing name is not an error.
func (h *Host) Remove(ctx context.Context, name string) error {
	name, err := h.opPath("remove", name)
	if err != nil {
		return err
	}
	if h.drv != nil {
		_, err := h.runOp(ctx, "remove", name, script.Remove, nil, name)
		return err
	}
	if err := os.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("hostexec: %w", err)
	}
	return nil
}

// RealPath returns p with every symbolic link resolved, as an absolute
// path on the target (on macOS, "/tmp" becomes "/private/tmp"). A missing
// p gives [fs.ErrNotExist].
func (h *Host) RealPath(ctx context.Context, p string) (string, error) {
	p, err := h.opPath("realpath", p)
	if err != nil {
		return "", err
	}
	if h.drv != nil {
		out, err := h.runOp(ctx, "realpath", p, script.RealPath, nil, p)
		if err != nil {
			return "", err
		}
		return strings.TrimSuffix(string(out), "\n"), nil
	}
	resolved, err := filepath.EvalSymlinks(p)
	if err != nil {
		return "", fmt.Errorf("hostexec: %w", err)
	}
	return resolved, nil
}

// LookPath returns the absolute path of the executable file in the
// target's PATH, as programs started by the Host see it (including
// [WithEnv]). A file containing a slash is checked as is. Relative PATH
// entries are ignored. It returns an error wrapping [ErrNotFound] if
// there is no such executable. Non-interactive SSH sessions often have a
// minimal PATH, so tools installed under the home directory may need a
// fallback path.
func (h *Host) LookPath(ctx context.Context, file string) (string, error) {
	if err := h.opCheck(); err != nil {
		return "", err
	}
	if file == "" || strings.IndexByte(file, 0) >= 0 {
		return "", invalid("empty or NUL in file name")
	}
	if h.drv != nil {
		out, err := h.runOp(ctx, "lookpath", file, script.LookPath, nil, file)
		if errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf("hostexec: %q on %s: %w", file, h, ErrNotFound)
		}
		if err != nil {
			return "", err
		}
		return strings.TrimSuffix(string(out), "\n"), nil
	}
	p := prepared{env: h.cfg.env, unset: h.cfg.unset}
	if strings.Contains(file, "/") {
		if !isExecutable(file) {
			return "", fmt.Errorf("hostexec: %q: %w", file, ErrNotFound)
		}
		return file, nil
	}
	return localLookPath(file, localEnv(p))
}

// opCheck reports whether file operations can run.
func (h *Host) opCheck() error {
	if !supported {
		return fmt.Errorf("hostexec: file operations on this platform: %w", errors.ErrUnsupported)
	}
	return h.checkOpen()
}

// opPath checks the Host and p, and returns p cleaned.
func (h *Host) opPath(op, p string) (string, error) {
	if err := h.opCheck(); err != nil {
		return "", err
	}
	if err := checkPath(op, p); err != nil {
		return "", err
	}
	return path.Clean(p), nil
}

// runOp runs a file-operation script on the target and maps its exit
// codes to errors.
func (h *Host) runOp(ctx context.Context, op, p, text string, stdin io.Reader, args ...string) ([]byte, error) {
	cmd := h.Command("/bin/sh", append([]string{"-c", text, "hostexec"}, args...)...)
	cmd.Dir = "/"
	cmd.Stdin = stdin
	out, err := cmd.Output(ctx)
	if err == nil {
		return out, nil
	}
	ee, ok := errors.AsType[*ExitError](err)
	if !ok {
		return nil, &fs.PathError{Op: op, Path: p, Err: err}
	}
	var cause error
	switch ee.Code {
	case script.ExitNotExist:
		cause = fs.ErrNotExist
	case script.ExitExist:
		cause = fs.ErrExist
	case script.ExitNotDir:
		cause = syscall.ENOTDIR
	case script.ExitIsDir:
		cause = syscall.EISDIR
	default:
		cause = toolCause(lastLines(string(ee.Stderr), 3), ee)
	}
	return nil, &fs.PathError{Op: op, Path: p, Err: cause}
}

// toolCause classifies a failure that a tool reported as msg, the last
// lines of its standard error. The scripts run the tools with LC_ALL=C, so
// the C library's messages for EACCES and EPERM are in English and the
// same on glibc, musl, BusyBox and the BSDs.
func toolCause(msg string, ee *ExitError) error {
	switch {
	case msg == "":
		return ee
	case strings.Contains(msg, "Permission denied"):
		return &toolError{msg: msg, err: syscall.EACCES}
	case strings.Contains(msg, "Operation not permitted"):
		return &toolError{msg: msg, err: syscall.EPERM}
	}
	return fmt.Errorf("%s: %w", msg, ee)
}

// mkdirAllExact is os.MkdirAll with exact modes.
func mkdirAllExact(p string, perm fs.FileMode) error {
	fi, err := os.Stat(p)
	if err == nil {
		if fi.IsDir() {
			return nil
		}
		return &fs.PathError{Op: "mkdir", Path: p, Err: syscall.ENOTDIR}
	}
	if parent := filepath.Dir(p); parent != p {
		if err := mkdirAllExact(parent, perm|0o300); err != nil {
			return err
		}
	}
	if err := os.Mkdir(p, perm); err != nil {
		if errors.Is(err, fs.ErrExist) {
			if fi, serr := os.Stat(p); serr == nil && fi.IsDir() {
				return nil // created concurrently
			}
		}
		return fmt.Errorf("hostexec: %w", err)
	}
	if err := os.Chmod(p, perm); err != nil {
		return fmt.Errorf("hostexec: %w", err)
	}
	return nil
}

// writeFileLocal replaces name atomically through a temporary sibling.
func writeFileLocal(name string, data []byte, perm fs.FileMode) (err error) {
	if fi, err := os.Stat(name); err == nil && fi.IsDir() {
		return &fs.PathError{Op: "write", Path: name, Err: syscall.EISDIR}
	}
	f, err := os.CreateTemp(filepath.Dir(name), ".hostexec-*")
	if err != nil {
		return fmt.Errorf("hostexec: %w", err)
	}
	defer func() {
		if err != nil {
			_ = f.Close()
			_ = os.Remove(f.Name())
		}
	}()
	if _, err := f.Write(data); err != nil {
		return fmt.Errorf("hostexec: %w", err)
	}
	if err := f.Chmod(perm); err != nil {
		return fmt.Errorf("hostexec: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("hostexec: %w", err)
	}
	if err := os.Rename(f.Name(), name); err != nil {
		return fmt.Errorf("hostexec: %w", err)
	}
	return nil
}

// writeFSLocal copies fsys into a temporary sibling of dir, then renames
// it into place.
func writeFSLocal(dir string, fsys fs.FS, root fs.FileMode) (err error) {
	if _, err := os.Lstat(dir); err == nil {
		return &fs.PathError{Op: "writefs", Path: dir, Err: fs.ErrExist}
	}
	tmp, err := os.MkdirTemp(filepath.Dir(dir), ".hostexec-")
	if err != nil {
		return fmt.Errorf("hostexec: %w", err)
	}
	defer func() {
		if err != nil {
			_ = os.RemoveAll(tmp)
		}
	}()
	err = tarfs.Walk(fsys, func(e tarfs.Entry) error {
		target := filepath.Join(tmp, filepath.FromSlash(e.Name))
		if e.Dir {
			if err := os.Mkdir(target, e.Mode); err != nil {
				return err //nolint:wrapcheck // wrapped below with the operation
			}
			return os.Chmod(target, e.Mode)
		}
		return copyLocal(fsys, e, target)
	})
	if err != nil {
		return &fs.PathError{Op: "writefs", Path: dir, Err: err}
	}
	if err := os.Chmod(tmp, root); err != nil {
		return fmt.Errorf("hostexec: %w", err)
	}
	if _, err := os.Lstat(dir); err == nil {
		return &fs.PathError{Op: "writefs", Path: dir, Err: fs.ErrExist}
	}
	if err := os.Rename(tmp, dir); err != nil {
		if errors.Is(err, fs.ErrExist) || errors.Is(err, syscall.ENOTEMPTY) {
			return &fs.PathError{Op: "writefs", Path: dir, Err: fs.ErrExist}
		}
		return fmt.Errorf("hostexec: %w", err)
	}
	return nil
}

// copyLocal copies one regular file from fsys to target.
func copyLocal(fsys fs.FS, e tarfs.Entry, target string) error {
	src, err := fsys.Open(e.Name)
	if err != nil {
		return err //nolint:wrapcheck // wrapped by the caller with the operation
	}
	defer func() { _ = src.Close() }()
	dst, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, e.Mode)
	if err != nil {
		return err //nolint:wrapcheck // wrapped by the caller with the operation
	}
	if _, err := io.Copy(dst, src); err != nil {
		_ = dst.Close()
		return err //nolint:wrapcheck // wrapped by the caller with the operation
	}
	if err := dst.Chmod(e.Mode); err != nil {
		_ = dst.Close()
		return err //nolint:wrapcheck // wrapped by the caller with the operation
	}
	return dst.Close() //nolint:wrapcheck // wrapped by the caller with the operation
}
