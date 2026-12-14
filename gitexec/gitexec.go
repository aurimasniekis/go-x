package gitexec

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/aurimasniekis/go-x/redact"
)

// Sentinel errors. Match them with [errors.Is].
var (
	// ErrNotFound is returned by [New] when the git binary cannot be found.
	ErrNotFound = errors.New("gitexec: git not found")
	// ErrInvalidOption is returned by [New] for an option with an unusable value.
	ErrInvalidOption = errors.New("gitexec: invalid option")
	// ErrInvalidArgument is returned for a call argument git must not see:
	// an empty directory, an empty or option-like subcommand, an option-like
	// reference, a NUL byte or an invalid branch name.
	ErrInvalidArgument = errors.New("gitexec: invalid argument")
	// ErrClosed is returned by calls on a [Git] whose private home was removed
	// by [Git.Close].
	ErrClosed = errors.New("gitexec: closed")
)

// Defaults of the options of [New].
const (
	// DefaultKillDelay is how long a git that was sent SIGTERM gets to exit
	// before it is killed; see [WithKillDelay].
	DefaultKillDelay = 5 * time.Second
	// DefaultGuardTimeout bounds the git calls of the configuration guard;
	// see [WithGuardTimeout].
	DefaultGuardTimeout = 30 * time.Second
)

// maxStderr bounds the stderr kept in an [Error].
const maxStderr = 4096

// safeOpts are passed to every git call as -c options. They keep a
// repository's own files from running code or reaching further than the call
// asked: hooks and fsmonitor are off, the node's ignore and attributes files
// are not read, the ext and fd transports are never used, submodules are not
// recursed into and automatic housekeeping stays inside the call.
func safeOpts() []string {
	return []string{
		"core.hooksPath=/dev/null",
		"core.fsmonitor=false",
		"core.excludesFile=/dev/null",
		"core.attributesFile=/dev/null",
		"core.autocrlf=false",
		"protocol.ext.allow=never",
		"protocol.fd.allow=never",
		"transfer.fsckObjects=true",
		"commit.gpgSign=false",
		"tag.gpgSign=false",
		"gc.autoDetach=false",
		"maintenance.autoDetach=false",
		"submodule.recurse=false",
		"diff.ignoreSubmodules=all",
		"status.submoduleSummary=false",
		"fetch.recurseSubmodules=false",
		"push.recurseSubmodules=no",
		"advice.detachedHead=false",
		"init.defaultBranch=main",
		"merge.conflictStyle=merge",
	}
}

// forbiddenEnv lists the variables [WithEnv] refuses: each one moves git to
// another repository, index or object store, injects configuration or
// changes where git looks for its programs.
func forbiddenEnv() []string {
	return []string{
		"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES",
		"GIT_COMMON_DIR", "GIT_NAMESPACE", "GIT_PREFIX", "GIT_EXEC_PATH", "GIT_CEILING_DIRECTORIES", "GIT_DISCOVERY_ACROSS_FILESYSTEM",
		"GIT_NO_REPLACE_OBJECTS", "GIT_REPLACE_REF_BASE", "GIT_SHALLOW_FILE", "GIT_GRAFT_FILE", "GIT_TEMPLATE_DIR",
	}
}

// Git runs the git command line with a hardened environment.
//
// Every call builds the environment from scratch (no inherited GIT_*
// variables, no system or global configuration, no prompts), passes options
// that disable hooks, fsmonitor and submodule recursion, and, inside an
// existing repository, first refuses repository configuration that would run
// a program ([Git.CheckConfig]). That makes it safe to run in repositories
// that an untrusted agent can write to, .git included. A git that outlives
// its context is stopped with SIGTERM first, so it can remove its lock files,
// and killed after the kill delay. Git runs in its own process group and the
// signals go to the whole group, so its children (ssh, filters, remote
// helpers) are stopped with it.
//
// The checks run before git starts. An agent that keeps writing the
// repository while git runs can still change files after they were checked;
// run git only while no untrusted process works in the repository when that
// matters.
//
// HOME and XDG_CONFIG_HOME point at an empty private directory (created by
// [New] unless [WithHome] names one), never at the repository: files planted
// in a checkout (.gitconfig, .ssh, .netrc) are not read by git, ssh or
// credential tools. Call [Git.Close] to remove that directory; calls after it
// return [ErrClosed].
//
// The guard of repository configuration is a denylist of keys that run
// programs: it is defense in depth. The protection that does not depend on
// knowing every key is the set of forced -c options and the scrubbed
// environment.
//
// A Git is immutable after [New] (but for Close) and safe for concurrent use. The zero value
// is not usable: create it with [New].
type Git struct {
	bin           string
	name, email   string
	killDelay     time.Duration
	guardTimeout  time.Duration
	env           []string
	now           func() time.Time
	red           *redact.Redactor
	allowGitlinks bool
	home          string // HOME and XDG_CONFIG_HOME of every call
	ownsHome      bool   // home was created by New and is removed by Close
	closed        atomic.Bool
}

// Option configures [New].
type Option func(*Git) error

// WithIdentity sets the author and committer of commits made through the
// returned Git. Without it git refuses to commit. Both values are required
// and must not contain NUL or newline characters; otherwise [New] returns
// [ErrInvalidOption].
func WithIdentity(name, email string) Option {
	return func(g *Git) error {
		if name == "" || email == "" || strings.ContainsAny(name+email, "\x00\n\r") {
			return fmt.Errorf("%w: identity needs a name and an email without control characters", ErrInvalidOption)
		}
		g.name, g.email = name, email
		return nil
	}
}

// WithKillDelay sets how long a git whose context ended, and that was sent
// SIGTERM, gets to exit before it is killed. The delay also bounds how long a
// grandchild that keeps the output pipes open can block the call. The default
// is [DefaultKillDelay]; d must be positive, otherwise [New] returns
// [ErrInvalidOption].
func WithKillDelay(d time.Duration) Option {
	return func(g *Git) error {
		if d <= 0 {
			return fmt.Errorf("%w: kill delay must be positive", ErrInvalidOption)
		}
		g.killDelay = d
		return nil
	}
}

// WithGuardTimeout bounds the git calls the guard makes before a command
// (configuration listing, submodule check): a FIFO named by an include in the
// repository's configuration would block git for ever. The default is
// [DefaultGuardTimeout]; d must be positive, otherwise [New] returns
// [ErrInvalidOption].
func WithGuardTimeout(d time.Duration) Option {
	return func(g *Git) error {
		if d <= 0 {
			return fmt.Errorf("%w: guard timeout must be positive", ErrInvalidOption)
		}
		g.guardTimeout = d
		return nil
	}
}

// WithHome sets the directory used as HOME and XDG_CONFIG_HOME instead of a
// private empty one created by [New]. Use it to give git, ssh or a
// credential helper a prepared configuration. The directory must be absolute
// and must not be writable by the untrusted party; [Git.Close] does not
// remove it. A relative or empty dir is [ErrInvalidOption].
func WithHome(dir string) Option {
	return func(g *Git) error {
		if !filepath.IsAbs(dir) || strings.ContainsRune(dir, 0) {
			return fmt.Errorf("%w: home must be an absolute path", ErrInvalidOption)
		}
		g.home, g.ownsHome = dir, false
		return nil
	}
}

// WithEnv adds environment variables ("KEY=value") to every call, for example
// SSH_AUTH_SOCK or GIT_SSH_COMMAND. They are chosen by the program, never by
// untrusted data, and win over the defaults. HOME and XDG_CONFIG_HOME (use
// [WithHome]) and PATH are refused too. Variables that would
// redirect git to another repository or index, inject configuration or move
// its programs (GIT_DIR, GIT_WORK_TREE, GIT_INDEX_FILE, GIT_OBJECT_DIRECTORY,
// GIT_CONFIG_*, GIT_EXEC_PATH and similar) are refused, as is anything that
// is not a KEY=value pair: [New] returns [ErrInvalidOption].
func WithEnv(kv ...string) Option {
	return func(g *Git) error {
		for _, e := range kv {
			k, _, ok := strings.Cut(e, "=")
			up := strings.ToUpper(k)
			if !ok || k == "" || strings.ContainsAny(e, "\x00") || up == "HOME" || up == "XDG_CONFIG_HOME" || up == "PATH" ||
				slices.Contains(forbiddenEnv(), up) || strings.HasPrefix(up, "GIT_CONFIG") {
				return fmt.Errorf("%w: environment entry for %q is not allowed", ErrInvalidOption, k)
			}
		}
		g.env = append(g.env, kv...)
		return nil
	}
}

// WithClock sets the source of "now" used to age index locks in
// [Git.ClearStaleIndexLock]. The default is [time.Now]. A nil f is
// [ErrInvalidOption].
func WithClock(f func() time.Time) Option {
	return func(g *Git) error {
		if f == nil {
			return fmt.Errorf("%w: clock is nil", ErrInvalidOption)
		}
		g.now = f
		return nil
	}
}

// WithRedactor applies r to the stderr kept in an [Error], on top of the
// built-in removal of URL credentials, query strings and fragments. A nil r
// is [ErrInvalidOption].
func WithRedactor(r *redact.Redactor) Option {
	return func(g *Git) error {
		if r == nil {
			return fmt.Errorf("%w: redactor is nil", ErrInvalidOption)
		}
		g.red = r
		return nil
	}
}

// WithAllowGitlinks turns off the gitlink check of [Git.Run]. By default Run
// refuses, before any command that reads the work tree, a repository whose
// index records a gitlink (a submodule or an embedded repository) with
// [ErrGitlink]: for a populated gitlink git starts a child git in that
// folder (add -A runs its clean filters, for example) with that repository's
// own configuration, which the guard never saw, so an untrusted agent could
// make git run a program. Allow gitlinks only when the repository is trusted
// to hold none, or the nested repositories are written by nobody untrusted.
// [Git.Gitlinks] stays available for an explicit check.
func WithAllowGitlinks() Option {
	return func(g *Git) error { g.allowGitlinks = true; return nil }
}

// New returns a Git that runs the given git binary. An empty bin means
// "git" from PATH. It returns [ErrNotFound] (wrapped) when the binary cannot
// be found and [ErrInvalidOption] for an unusable option.
func New(bin string, opts ...Option) (*Git, error) {
	if bin == "" {
		bin = "git"
	}
	p, err := exec.LookPath(bin)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrNotFound, err)
	}
	g := &Git{bin: p, killDelay: DefaultKillDelay, guardTimeout: DefaultGuardTimeout, now: time.Now}
	for _, o := range opts {
		if o == nil {
			continue
		}
		if err := o(g); err != nil {
			return nil, err
		}
	}
	if g.home == "" {
		h, err := os.MkdirTemp("", "gitexec-home-")
		if err != nil {
			return nil, fmt.Errorf("gitexec: create home: %w", err)
		}
		g.home, g.ownsHome = h, true
	}
	return g, nil
}

// Close removes the private home directory that [New] created. It is a no-op
// with [WithHome]. It does not stop running calls; call it when none is in
// flight. It is safe to call more than once and from several goroutines; a
// call that starts after it returns [ErrClosed]. It does local file I/O only,
// which is why it takes no context.
func (g *Git) Close() error {
	if !g.ownsHome || !g.closed.CompareAndSwap(false, true) {
		return nil
	}
	if err := os.RemoveAll(g.home); err != nil {
		return fmt.Errorf("gitexec: %w", err)
	}
	return nil
}

// Error is a failed git call.
type Error struct {
	// Op is the git subcommand ("commit", "worktree", ...).
	Op string
	// ExitCode is git's exit status, or -1 when git did not exit by itself
	// (it could not start, or was stopped by a signal).
	ExitCode int
	// Stderr is the end of git's standard error, with URL credentials and
	// anything the configured redactor knows removed. A long output keeps
	// its beginning and its end, where the cause usually is.
	Stderr string
	// Err is the underlying error: an [*exec.ExitError], a start failure or,
	// when the context ended, the context's error joined with it.
	Err error
}

// Error returns "git <op>: <cause>: <stderr>".
func (e *Error) Error() string {
	s := "git " + e.Op + ": " + e.Err.Error()
	if e.Stderr != "" {
		s += ": " + e.Stderr
	}
	return s
}

// Unwrap returns the underlying error, so errors.Is(err, context.Canceled)
// works for a call stopped by its context.
func (e *Error) Unwrap() error { return e.Err }

// Run runs git in dir with the given arguments and returns its standard
// output. The first argument must be a git subcommand: a leading option
// (-c, -C, --git-dir, ...) is refused with [ErrInvalidArgument], because
// options before the subcommand could add configuration or move git.
//
// Inside an existing repository the repository's configuration is checked
// first and git is not run when it would execute a configured program: Run
// then returns an error matching [ErrUnsafeConfig]. The subcommands init,
// clone, config and version skip that check; config is bounded by the guard
// timeout ([WithGuardTimeout]) because an include in the configuration can
// block git.
//
// A failing git returns an [*Error]; the output read so far is returned too.
// Run is safe for concurrent use; git calls in one repository still contend
// for its lock files like any other git.
func (g *Git) Run(ctx context.Context, dir string, args ...string) ([]byte, error) {
	return g.RunInput(ctx, dir, nil, args...)
}

// RunInput is [Git.Run] with the given standard input.
func (g *Git) RunInput(ctx context.Context, dir string, stdin []byte, args ...string) ([]byte, error) {
	if err := checkArgs(dir, args); err != nil {
		return nil, err
	}
	if args[0] == "config" {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, g.guardTimeout)
		defer cancel()
	}
	if guarded(args[0]) {
		if err := g.guard(ctx, dir, args[0]); err != nil {
			return nil, err
		}
	}
	return g.exec(ctx, dir, execOpts{stdin: stdin}, args...)
}

func checkArgs(dir string, args []string) error {
	switch {
	case dir == "" || strings.ContainsRune(dir, 0):
		return fmt.Errorf("%w: directory is empty or has a NUL byte", ErrInvalidArgument)
	case len(args) == 0 || args[0] == "":
		return fmt.Errorf("%w: no git subcommand", ErrInvalidArgument)
	case strings.HasPrefix(args[0], "-") && args[0] != "--version":
		return fmt.Errorf("%w: %q is an option, not a subcommand", ErrInvalidArgument, args[0])
	}
	for _, a := range args {
		if strings.ContainsRune(a, 0) {
			return fmt.Errorf("%w: argument has a NUL byte", ErrInvalidArgument)
		}
	}
	return nil
}

// guarded reports whether a subcommand works inside an existing repository
// and so needs its configuration checked first.
func guarded(sub string) bool {
	switch sub {
	case "init", "clone", "config", "--version", "version":
		return false
	}
	return true
}

// treeless lists the subcommands that never read the work tree, so a gitlink
// there cannot make git step into a nested repository.
func treeless(sub string) bool {
	switch sub {
	case "rev-parse", "merge-base", "merge-tree", "commit-tree", "update-ref", "rev-list", "ls-tree", "ls-files", "cat-file",
		"show", "log", "bundle", "fetch", "push", "worktree", "for-each-ref", "symbolic-ref":
		return true
	}
	return false
}

// guard runs the checks before a guarded subcommand: the configuration and,
// unless [WithAllowGitlinks], the index.
func (g *Git) guard(ctx context.Context, dir, sub string) error {
	gctx, cancel := context.WithTimeout(ctx, g.guardTimeout)
	defer cancel()
	if err := g.checkConfig(gctx, dir); err != nil {
		return err
	}
	if !g.allowGitlinks && !treeless(sub) {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			return g.gitlinks(gctx, dir)
		}
	}
	return nil
}

// execOpts are the per-call extras of exec.
type execOpts struct {
	stdin []byte
	// env is added after the defaults and WithEnv; only fixed switches of
	// this package, never caller data.
	env []string
	// opts are extra -c options, "key=value".
	opts []string
}

// exec runs git without any guard check.
func (g *Git) exec(ctx context.Context, dir string, o execOpts, args ...string) ([]byte, error) {
	if g.closed.Load() {
		return nil, ErrClosed
	}
	full := make([]string, 0, 2*(len(safeOpts())+len(o.opts))+len(args))
	for _, c := range append(safeOpts(), o.opts...) {
		full = append(full, "-c", c)
	}
	full = append(full, args...)
	cmd := exec.CommandContext(ctx, g.bin, full...) //nolint:gosec // the binary is chosen by the program; arguments are validated by the callers
	cmd.Dir = dir
	cmd.Env = g.environ(dir, o.env)
	// SIGTERM first so git removes its lock files; a grandchild holding the
	// pipes open must not block Wait for ever.
	// Own process group: signals reach git's children too.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
	}
	cmd.WaitDelay = g.killDelay
	if o.stdin != nil {
		cmd.Stdin = bytes.NewReader(o.stdin)
	}
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	if err != nil && ctx.Err() != nil && cmd.Process != nil {
		// Git has exited or was killed after the delay; whatever of its group
		// ignored SIGTERM goes now. A call that ended without error skips
		// this (the group id could be reused) and so does one whose process
		// never started (a context that ended before Start).
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	if err != nil {
		return out.Bytes(), g.newError(ctx, args[0], err, errb.String())
	}
	return out.Bytes(), nil
}

// environ builds the environment of a git call from scratch.
func (g *Git) environ(dir string, extra []string) []string {
	ceiling := ""
	if abs, err := filepath.Abs(dir); err == nil {
		// git looks for a repository in dir and never above it: a folder
		// without .git must not make git work in a parent repository.
		ceiling = "GIT_CEILING_DIRECTORIES=" + filepath.Dir(abs)
	}
	env := []string{
		"PATH=" + safePath(os.Getenv("PATH")), "HOME=" + g.home, "XDG_CONFIG_HOME=" + g.home, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_TERMINAL_PROMPT=0", "LC_ALL=C", "GIT_NO_REPLACE_OBJECTS=1", "GIT_NO_LAZY_FETCH=1", "GIT_EDITOR=:", "GIT_PAGER=cat",
	}
	if ceiling != "" {
		env = append(env, ceiling)
	}
	if g.name != "" {
		env = append(env, "GIT_AUTHOR_NAME="+g.name, "GIT_AUTHOR_EMAIL="+g.email, "GIT_COMMITTER_NAME="+g.name, "GIT_COMMITTER_EMAIL="+g.email)
	}
	env = append(env, g.env...)
	return append(env, extra...)
}

// safePath drops the empty and relative entries of a PATH: git's own lookup
// (ssh, gpg, remote helpers) treats them as the current directory, which is
// the untrusted repository.
func safePath(p string) string {
	var keep []string
	for e := range strings.SplitSeq(p, string(os.PathListSeparator)) {
		if filepath.IsAbs(e) {
			keep = append(keep, e)
		}
	}
	return strings.Join(keep, string(os.PathListSeparator))
}

func (g *Git) newError(ctx context.Context, op string, err error, stderr string) *Error {
	code := -1
	if ee, ok := errors.AsType[*exec.ExitError](err); ok {
		code = ee.ExitCode()
	}
	if cerr := ctx.Err(); cerr != nil {
		err = fmt.Errorf("%w: %w", cerr, err)
	}
	msg := redactText(strings.TrimSpace(stderr))
	if g.red != nil {
		msg = g.red.Text(msg)
	}
	return &Error{Op: op, ExitCode: code, Stderr: clipMiddle(msg, maxStderr), Err: err}
}
