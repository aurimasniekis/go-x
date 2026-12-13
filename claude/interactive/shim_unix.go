//go:build unix

package interactive

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

// LaunchShim is the child side of [ShimSelf]. Call it from the host
// application's main when started as the shim, with the secrets file and the
// command that follow "--" in its arguments.
//
// It reads and deletes the file (and its directory, when empty), removes the
// variables the file names from the environment, adds the secrets, and
// replaces the process with argv. It returns only on failure, and never runs
// argv when the file cannot be read: a program that would start without its
// credentials is worse than one that does not start.
//
// Errors: [ErrInvalid] for an empty argv, wrapped read, parse and exec
// errors otherwise.
func LaunchShim(file string, argv []string) error {
	if len(argv) == 0 {
		return fmt.Errorf("%w: empty command", ErrInvalid)
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return fmt.Errorf("interactive: read secrets file: %w", err)
	}
	if err := os.Remove(file); err != nil {
		return fmt.Errorf("interactive: remove secrets file: %w", err)
	}
	_ = os.Remove(filepath.Dir(file))
	var f secretsFile
	if err := json.Unmarshal(data, &f); err != nil {
		return fmt.Errorf("interactive: parse secrets file: %w", err)
	}
	drop := map[string]bool{}
	for _, n := range f.Unset {
		drop[n] = true
	}
	for n := range f.Env {
		drop[n] = true
	}
	var environ []string
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if !drop[name] {
			environ = append(environ, kv)
		}
	}
	for n, v := range f.Env {
		environ = append(environ, n+"="+v)
	}
	bin, err := exec.LookPath(argv[0])
	if err != nil && !errors.Is(err, exec.ErrDot) {
		return fmt.Errorf("interactive: find %s: %w", argv[0], err)
	}
	if err := syscall.Exec(bin, argv, environ); err != nil {
		return fmt.Errorf("interactive: exec %s: %w", argv[0], err)
	}
	return nil
}
