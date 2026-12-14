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

const (
	// secretStageTimeout bounds the staging Exec, which runs without the
	// caller's cancellation so that it never leaves a half-made file.
	secretStageTimeout = 30 * time.Second
	// secretCleanupTimeout bounds the best-effort removal of a secret file
	// after a failed Run.
	secretCleanupTimeout = 10 * time.Second
)

// secretReserved are names that change how the shell that loads the file
// behaves, or that it cannot set. They are refused so that a SecretEnv
// can never stop the cleanup or redirect the launcher.
func secretReserved(name string) bool {
	switch name {
	case "PATH", "IFS", "ENV", "BASH_ENV", "SHELL", "PS1", "PS2", "PS4", "PROMPT_COMMAND",
		"CDPATH", "GLOBIGNORE", "SHELLOPTS", "BASHOPTS", "POSIXLY_CORRECT", "UID", "EUID",
		"PPID", "OPTIND", "OPTARG", "LINENO", "PWD", "OLDPWD", "HISTFILE", "MAIL", "MAILPATH", "FCEDIT":
		return true
	}
	return false
}

var secretNameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// stageSecretScript runs on the terminal's machine: it sweeps (after 60
// minutes) stale folders of earlier killed runs, makes a private folder, copies stdin
// into a file in it and prints the file's path. A signal or a failure
// before the path is printed removes the folder again.
const stageSecretScript = `umask 077; t="${TMPDIR:-/tmp}"; ` +
	`find "$t" -maxdepth 1 -name 'herdr-secret.*' -mmin +60 -exec rm -rf {} + 2>/dev/null; ` +
	`d=$(mktemp -d "$t/herdr-secret.XXXXXX") || exit 1; trap 'rm -rf "$d"' EXIT HUP INT TERM; ` +
	`cat > "$d/env" || exit 1; printf %s "$d/env"; trap - EXIT`

// shQuote quotes s as one POSIX shell word.
func shQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// secretEnvFile renders secrets as shell "export" lines.
func secretEnvFile(secrets map[string]string) ([]byte, error) {
	var b strings.Builder
	for _, k := range slices.Sorted(maps.Keys(secrets)) {
		if secretReserved(k) {
			return nil, fmt.Errorf("core: terminal.run: %w: SecretEnv name %s changes the shell that loads it", ErrInvalid, k)
		}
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

// secretLine builds the shell line that opens the staged file on fd 3,
// deletes it, and only then sources it from the fd, so nothing the values
// set can stop the deletion. Nothing in the line is secret: it names the
// file only.
func secretLine(req RunRequest, path string) (string, error) {
	dir := path[:strings.LastIndexByte(path, '/')]
	load := "exec 3<" + shQuote(path) + " || exit 1; rm -rf " + shQuote(dir) + "; . /dev/fd/3 || exit 1; exec 3<&-; "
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
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), secretStageTimeout+time.Second)
	staged, err := c.Exec(sctx, ExecRequest{Line: stageSecretScript, On: req.On, Input: data, Timeout: secretStageTimeout})
	cancel()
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
	if err := ctx.Err(); err != nil {
		remove()
		return nil, fmt.Errorf("core: terminal.run: %w", err)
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
