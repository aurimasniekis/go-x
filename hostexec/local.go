package hostexec

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

// startLocal starts the program on this machine in its own process group.
func (c *Cmd) startLocal(ctx context.Context, p prepared) error {
	if p.dir != "" {
		fi, err := os.Stat(p.dir)
		if err == nil && !fi.IsDir() {
			err = syscall.ENOTDIR
		}
		if err != nil {
			return &fs.PathError{Op: "chdir", Path: p.dir, Err: underlying(err)}
		}
	}
	env := localEnv(p)
	file, err := localLookPath(p.args[0], env)
	if err != nil {
		return err
	}
	ec := &exec.Cmd{
		Path:        file,
		Args:        p.args,
		Env:         env,
		Dir:         p.dir,
		SysProcAttr: procAttr(c.host.pdeathsig),
	}
	// Goroutines that copy the caller's Stdin and output start only once
	// the program is running: if Start fails, none ever touches the
	// caller's reader or writers.
	var afterStart []io.Closer
	var launch []func()
	defer func() {
		for _, f := range afterStart {
			_ = f.Close()
		}
	}()

	switch {
	case c.stdinUser != nil:
		ec.Stdin = c.stdinOther
		afterStart = append(afterStart, c.stdinOther)
		c.stdinUser.markReady()
		c.afterWait = append(c.afterWait, c.stdinUser)
	case c.Stdin != nil:
		if f, ok := c.Stdin.(*os.File); ok {
			ec.Stdin = f
			break
		}
		r, w, err := os.Pipe()
		if err != nil {
			return fmt.Errorf("hostexec: stdin: %w", err)
		}
		ec.Stdin = r
		afterStart = append(afterStart, r)
		c.afterWait = append(c.afterWait, w)
		src := c.Stdin
		launch = append(launch, func() {
			go func() {
				_, _ = io.Copy(w, src)
				_ = w.Close()
			}()
		})
	}

	if c.Stdout != nil || c.outOther != nil {
		stdout, err := c.localOutput(c.Stdout, c.outUser, c.outOther, &afterStart, &launch)
		if err != nil {
			return err
		}
		ec.Stdout = stdout
		if sameWriter(c.Stdout, c.Stderr) {
			ec.Stderr = stdout
		}
	}
	if ec.Stderr == nil && (c.Stderr != nil || c.errOther != nil) {
		stderr, err := c.localOutput(c.Stderr, c.errUser, c.errOther, &afterStart, &launch)
		if err != nil {
			return err
		}
		ec.Stderr = stderr
	}

	c.host.debug(ctx, "hostexec: start", slog.Any("args", p.args), slog.Any("env", envNames(p.env)), slog.Any("unset", p.unset))
	if err := ec.Start(); err != nil {
		return localStartErr(err)
	}
	for _, fn := range launch {
		fn()
	}
	pid := ec.Process.Pid
	c.signalFn = func(_ context.Context, _ string, sig os.Signal) error { return killGroup(pid, sig) }
	c.killFn = func() { _ = killGroup(pid, os.Kill) }
	go func() {
		err := ec.Wait()
		if err != nil {
			if _, ok := errors.AsType[*exec.ExitError](err); ok {
				code, sig := exitStatus(ec.ProcessState)
				err = &ExitError{Code: code, Signal: sig}
			} else {
				err = fmt.Errorf("hostexec: wait: %w", err)
			}
		}
		c.exitErr = err
		close(c.exited)
	}()
	return nil
}

// localOutput returns the file the program writes one output stream to:
// the pipe from StdoutPipe or StderrPipe (other), w itself if it is a
// file, or a new pipe with a copier to w, added to launch. w and other
// are not both nil.
func (c *Cmd) localOutput(w io.Writer, user, other *os.File, afterStart *[]io.Closer, launch *[]func()) (*os.File, error) {
	if other != nil {
		*afterStart = append(*afterStart, other)
		c.afterWait = append(c.afterWait, user)
		c.forceClose = append(c.forceClose, user)
		return other, nil
	}
	if f, ok := w.(*os.File); ok {
		return f, nil
	}
	r, pw, err := os.Pipe()
	if err != nil {
		return nil, fmt.Errorf("hostexec: output pipe: %w", err)
	}
	*afterStart = append(*afterStart, pw)
	c.forceClose = append(c.forceClose, r)
	c.afterWait = append(c.afterWait, r)
	*launch = append(*launch, func() {
		c.copyOut(func() error {
			_, err := io.Copy(w, r)
			if err != nil {
				return fmt.Errorf("hostexec: copy output: %w", err)
			}
			return nil
		})
	})
	return pw, nil
}

// underlying returns the error inside a *fs.PathError, or err.
func underlying(err error) error {
	if pe, ok := errors.AsType[*fs.PathError](err); ok {
		return pe.Err
	}
	return err
}

// localStartErr maps an exec start error to the package's errors.
func localStartErr(err error) error {
	if pe, ok := errors.AsType[*fs.PathError](err); ok {
		if pe.Op == "chdir" {
			return fmt.Errorf("hostexec: start: %w", pe)
		}
		if errors.Is(pe.Err, fs.ErrNotExist) {
			return fmt.Errorf("hostexec: start %s: %w", pe.Path, ErrNotFound)
		}
	}
	return fmt.Errorf("hostexec: start: %w", err)
}

// localEnv returns this process's environment without the unset names,
// followed by p.env. os/exec keeps the last of duplicate names.
func localEnv(p prepared) []string {
	env := os.Environ()
	out := make([]string, 0, len(env)+len(p.env))
	for _, kv := range env {
		name, _, _ := strings.Cut(kv, "=")
		if !slices.Contains(p.unset, name) {
			out = append(out, kv)
		}
	}
	return append(out, p.env...)
}

// localLookPath finds file in the PATH of env. Names with a slash are
// returned unchanged; starting them reports whether they exist. Unlike
// exec.LookPath it ignores relative PATH entries.
func localLookPath(file string, env []string) (string, error) {
	if strings.Contains(file, "/") {
		return file, nil
	}
	var pathVar string
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, "PATH="); ok {
			pathVar = v
		}
	}
	for _, dir := range filepath.SplitList(pathVar) {
		if !filepath.IsAbs(dir) {
			continue
		}
		p := filepath.Join(dir, file)
		if isExecutable(p) {
			return p, nil
		}
	}
	return "", fmt.Errorf("hostexec: %q in local PATH: %w", file, ErrNotFound)
}

func isExecutable(p string) bool {
	fi, err := os.Stat(p)
	return err == nil && fi.Mode().IsRegular() && fi.Mode().Perm()&0o111 != 0
}

// envNames returns the names of "NAME=value" entries, for logging.
func envNames(env []string) []string {
	names := make([]string, len(env))
	for i, kv := range env {
		names[i], _, _ = strings.Cut(kv, "=")
	}
	return names
}
