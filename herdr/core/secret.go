package core

import (
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"
)

// secretCleanupTimeout bounds the best-effort removal of a secret file
// after a failed Run.
const secretCleanupTimeout = 10 * time.Second

var secretNameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// stageSecretScript runs on the terminal's machine: it makes a private
// folder, copies stdin into a file in it and prints the file's path.
const stageSecretScript = `umask 077; d=$(mktemp -d "${TMPDIR:-/tmp}/herdr-secret.XXXXXX") || exit 1; ` +
	`if cat > "$d/env"; then printf %s "$d/env"; else rm -rf "$d"; exit 1; fi`

// shQuote quotes s as one POSIX shell word.
func shQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// secretEnvFile renders secrets as shell "export" lines.
func secretEnvFile(secrets map[string]string) ([]byte, error) {
	var b strings.Builder
	for _, k := range slices.Sorted(maps.Keys(secrets)) {
		if !secretNameRE.MatchString(k) {
			return nil, fmt.Errorf("core: terminal.run: %w: SecretEnv name %q is not a valid variable name", ErrInvalid, k)
		}
		if strings.ContainsRune(secrets[k], 0) {
			return nil, fmt.Errorf("core: terminal.run: %w: SecretEnv %s contains a NUL byte", ErrInvalid, k)
		}
		b.WriteString("export " + k + "=" + shQuote(secrets[k]) + "\n")
	}
	return []byte(b.String()), nil
}

// secretLine builds the shell line that loads the staged file, deletes
// it, and then runs the program. Nothing in it is secret: it names the
// file only.
func secretLine(req RunRequest, path string) (string, error) {
	dir := path[:strings.LastIndexByte(path, '/')]
	load := ". " + shQuote(path) + " || exit 1; rm -f " + shQuote(path) + "; rmdir " + shQuote(dir) + " 2>/dev/null; "
	switch {
	case req.Line != "":
		return load + req.Line, nil
	case len(req.Argv) > 0:
		words := make([]string, len(req.Argv))
		for i, a := range req.Argv {
			words[i] = shQuote(a)
		}
		return load + "exec " + strings.Join(words, " "), nil
	default:
		return load + `exec "${SHELL:-/bin/sh}"`, nil
	}
}

// runWithSecrets stages req.SecretEnv in a 0600 file on the terminal's
// machine, runs the program through a line that loads and deletes it, and
// removes the file again when the core does not start the program.
func (c *Client) runWithSecrets(ctx context.Context, req RunRequest, p runParams) (*RunResult, error) {
	if len(req.Argv) > 0 && req.Line != "" {
		return nil, fmt.Errorf("core: terminal.run: %w: SecretEnv takes Argv or Line, not both", ErrInvalid)
	}
	for k := range req.SecretEnv {
		if _, dup := req.Env[k]; dup {
			return nil, fmt.Errorf("core: terminal.run: %w: %s is in both Env and SecretEnv", ErrInvalid, k)
		}
	}
	data, err := secretEnvFile(req.SecretEnv)
	if err != nil {
		return nil, err
	}
	staged, err := c.Exec(ctx, ExecRequest{Line: stageSecretScript, On: req.On, Input: data, Timeout: secretCleanupTimeout})
	if err != nil {
		return nil, fmt.Errorf("core: terminal.run: staging SecretEnv: %w", err)
	}
	path := string(staged.Stdout)
	if staged.Code == nil || *staged.Code != 0 || !strings.HasPrefix(path, "/") || strings.ContainsAny(path, "\n\x00") {
		return nil, fmt.Errorf("core: terminal.run: staging SecretEnv: %w: the machine could not create the file", ErrInvalid)
	}
	remove := func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), secretCleanupTimeout)
		defer cancel()
		dir := path[:strings.LastIndexByte(path, '/')]
		if _, err := c.Exec(ctx, ExecRequest{Argv: []string{"rm", "-rf", dir}, On: req.On, Timeout: secretCleanupTimeout}); err != nil {
			c.log.Debug("core: removing staged secret file failed", "error", err)
		}
	}
	line, err := secretLine(req, path)
	if err != nil {
		remove()
		return nil, err
	}
	p.Argv, p.Line = nil, line
	var r RunResult
	if err := c.do(ctx, "terminal.run", p, &r); err != nil {
		remove()
		return nil, err
	}
	return &r, nil
}
