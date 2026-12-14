package gitexec

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// ErrExists is returned by [Git.WorktreeAdd] when the path exists but is not
// a worktree of the repository. Nothing is overwritten.
var ErrExists = errors.New("gitexec: path exists and is not a worktree of the repository")

// RefusalCode says why [Git.WorktreeRemove] refused to remove a worktree.
type RefusalCode string

// Refusal codes of [RefusalError].
const (
	// RefuseInvalid is a malformed request: a relative or empty path or a bad commit ID.
	RefuseInvalid RefusalCode = "invalid"
	// RefuseOutside is a path that is a symlink or not a folder.
	RefuseOutside RefusalCode = "outside"
	// RefuseNotWorktree is a path that is not a linked worktree of the repository (or is its main folder).
	RefuseNotWorktree RefusalCode = "not_worktree"
	// RefuseLocked is a worktree that git has locked.
	RefuseLocked RefusalCode = "locked"
	// RefuseDirty is staged or changed tracked files, or files hidden from git status.
	RefuseDirty RefusalCode = "dirty"
	// RefuseUntracked is untracked files that are not ignored, or a repository inside the worktree.
	RefuseUntracked RefusalCode = "untracked"
	// RefuseUnpushed is a HEAD that the given remote tips do not contain, or no HEAD.
	RefuseUnpushed RefusalCode = "unpushed"
	// RefuseGit is a git failure, so the state of the worktree is not known.
	RefuseGit RefusalCode = "git_error"
	// RefuseUnsafeConfig is a repository whose configuration would run a
	// program; the error wraps the [*UnsafeConfigError].
	RefuseUnsafeConfig RefusalCode = "unsafe_config"
)

// RefusalError is why [Git.WorktreeRemove] left a worktree in place. The
// worktree is untouched.
type RefusalError struct {
	// Code classifies the refusal.
	Code RefusalCode
	// Reason is a sentence for people.
	Reason string
	// Err is the underlying error, if any (an [*UnsafeConfigError] or an
	// [*Error]).
	Err error
}

// Error returns "worktree not removed: <reason>".
func (e *RefusalError) Error() string { return "worktree not removed: " + e.Reason }

// Unwrap returns the underlying error, so errors.Is(err, ErrUnsafeConfig)
// works on a refusal.
func (e *RefusalError) Unwrap() error { return e.Err }

// refuseConfig turns a CheckConfig failure into a refusal.
func refuseConfig(err error) error {
	if errors.Is(err, ErrUnsafeConfig) {
		return &RefusalError{Code: RefuseUnsafeConfig, Reason: err.Error(), Err: err}
	}
	return &RefusalError{Code: RefuseGit, Reason: "git config: " + clipMiddle(err.Error(), 300), Err: err}
}

func refuse(code RefusalCode, format string, args ...any) error {
	return &RefusalError{Code: code, Reason: fmt.Sprintf(format, args...)}
}

// worktreeEntry is one block of "git worktree list --porcelain".
type worktreeEntry struct {
	path, branch string
	locked       bool
}

// listWorktrees returns repo's worktrees; the first is the main one.
func (g *Git) listWorktrees(ctx context.Context, repo string) ([]worktreeEntry, error) {
	out, err := g.Run(ctx, repo, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, err
	}
	var list []worktreeEntry
	sc := bufio.NewScanner(strings.NewReader(string(out)))
	for sc.Scan() {
		ln := sc.Text()
		switch {
		case strings.HasPrefix(ln, "worktree "):
			list = append(list, worktreeEntry{path: strings.TrimPrefix(ln, "worktree ")})
		case len(list) == 0:
		case strings.HasPrefix(ln, "branch "):
			list[len(list)-1].branch = strings.TrimPrefix(strings.TrimPrefix(ln, "branch "), "refs/heads/")
		case ln == "locked" || strings.HasPrefix(ln, "locked "):
			list[len(list)-1].locked = true
		}
	}
	return list, nil
}

func realPath(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return p
}

// sameDir reports whether the worktree path git printed is dir.
func sameDir(listed, dir, realDir string) bool {
	return listed == dir || listed == realDir || realPath(listed) == realDir
}

// WorktreeAdd gives the repository at repo a linked worktree at path, an
// absolute folder, on the branch. A missing branch is created from base
// (an empty base means HEAD); an existing one is checked out as it is. A
// folder that already is a worktree of repo is reused as it is and nil is
// returned. Nothing is ever reset, forced or overwritten: any other existing
// path is [ErrExists]. Missing parent folders are created with mode 0700.
//
// It returns [ErrInvalidArgument] for a relative path or a branch that fails
// [ValidBranch], and the errors of [Git.Run] otherwise.
func (g *Git) WorktreeAdd(ctx context.Context, repo, path, branch, base string) error {
	if err := checkArgs(repo, []string{"worktree"}); err != nil {
		return err
	}
	if !filepath.IsAbs(path) || strings.ContainsRune(path, 0) {
		return fmt.Errorf("%w: worktree path must be absolute", ErrInvalidArgument)
	}
	if !ValidBranch(branch) {
		return fmt.Errorf("%w: bad branch name", ErrInvalidArgument)
	}
	if base == "" {
		base = "HEAD"
	}
	if !validRev(base) {
		return fmt.Errorf("%w: bad base", ErrInvalidArgument)
	}
	path = filepath.Clean(path)
	list, err := g.listWorktrees(ctx, repo)
	if err != nil {
		return err
	}
	realDir := path
	if r, err := filepath.EvalSymlinks(filepath.Dir(path)); err == nil {
		realDir = filepath.Join(r, filepath.Base(path))
	}
	for i, e := range list {
		if i > 0 && (e.path == path || e.path == realDir) {
			return nil
		}
	}
	if _, err := os.Lstat(path); err == nil {
		return fmt.Errorf("%w: %s", ErrExists, filepath.Base(path))
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("gitexec: %w", err)
	}
	if _, err := g.Run(ctx, repo, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch); err == nil {
		_, err = g.Run(ctx, repo, "worktree", "add", path, branch)
		return err
	}
	_, err = g.Run(ctx, repo, "worktree", "add", "-b", branch, path, base)
	return err
}

// RemoveOption configures [Git.WorktreeRemove].
type RemoveOption func(*removeConfig)

type removeConfig struct {
	checkTips bool
	tips      []string
}

// RequireReachableFrom makes the removal refuse a worktree whose HEAD is not
// contained in at least one of the given commits (the tips of the remote's
// branches, as the caller fetched them): work the remote does not have is
// never removed. A tip that is not a full commit ID refuses with
// [RefuseInvalid]; no tips at all refuses with [RefuseUnpushed]. A repository
// with info/grafts is refused too, because grafts rewrite history for git.
func RequireReachableFrom(tips ...string) RemoveOption {
	return func(c *removeConfig) { c.checkTips, c.tips = true, append(c.tips, tips...) }
}

// strictOpts are the configuration values the removal's checks never take
// from the repository: full stat comparison, case-sensitive names and file
// modes, and no commit-graph file, which can make a commit look like an
// ancestor of another without reading it.
func strictOpts() []string {
	return []string{"core.trustctime=true", "core.checkStat=default", "core.ignoreCase=false", "core.fileMode=true", "core.commitGraph=false"}
}

// WorktreeRemove removes the linked worktree at path of the repository at
// repo, or refuses with a [*RefusalError] and leaves everything as it was.
// It removes only what loses nothing: the worktree must be one of repo's
// linked worktrees (never the main folder), not locked, with nothing staged,
// changed or untracked (ignore rules are read from the tree's committed
// .gitignore files only), no tracked file hidden from git status, and no git
// repository inside. With [RequireReachableFrom] its HEAD must also be on the
// remote. It never forces: git's own "worktree remove" is the last check,
// followed by "worktree prune". The branch is kept.
//
// If the removal succeeded but the prune failed, the returned error wraps
// the [*Error] of the prune and the worktree is gone. Other git failures are
// refusals with [RefuseGit]; a repository or worktree configuration that
// would run a program is a refusal with [RefuseUnsafeConfig] (its Unwrap
// matches [ErrUnsafeConfig]).
func (g *Git) WorktreeRemove(ctx context.Context, repo, path string, opts ...RemoveOption) error {
	var rc removeConfig
	for _, o := range opts {
		o(&rc)
	}
	if repo == "" || !filepath.IsAbs(path) || strings.ContainsRune(path, 0) {
		return refuse(RefuseInvalid, "the repository folder is empty or the worktree path is not absolute")
	}
	path = filepath.Clean(path)
	if fi, err := os.Lstat(path); err != nil {
		return refuse(RefuseNotWorktree, "%s is not there", filepath.Base(path))
	} else if fi.Mode()&fs.ModeSymlink != 0 || !fi.IsDir() {
		return refuse(RefuseOutside, "%s is a symlink or not a folder", filepath.Base(path))
	}
	realDir, err := filepath.EvalSymlinks(path)
	if err != nil {
		return refuse(RefuseOutside, "%s does not resolve", filepath.Base(path))
	}
	list, err := g.listWorktrees(ctx, repo)
	if errors.Is(err, ErrUnsafeConfig) {
		return refuseConfig(err)
	} else if err != nil {
		return refuse(RefuseGit, "git worktree list: %s", clipMiddle(err.Error(), 300))
	}
	var found *worktreeEntry
	for i, e := range list {
		if i > 0 && sameDir(e.path, path, realDir) {
			found = &list[i]
			break
		}
	}
	if found == nil {
		return refuse(RefuseNotWorktree, "%s is not a linked worktree of this repository", filepath.Base(path))
	}
	if found.locked {
		return refuse(RefuseLocked, "git has %s locked", filepath.Base(path))
	}
	// The worktree's own configuration is checked once; the commands below
	// run without the per-call guard.
	if err := g.CheckConfig(ctx, realDir); err != nil {
		return refuseConfig(err)
	}
	if err := g.cleanTree(ctx, realDir); err != nil {
		return err
	}
	head, err := g.strict(ctx, realDir, nil, "rev-parse", "--verify", "--quiet", "HEAD^{commit}")
	if head = strings.TrimSpace(head); err != nil || head == "" {
		return refuse(RefuseUnpushed, "the worktree has no commit checked out")
	}
	if rc.checkTips {
		if err := g.checkReachable(ctx, repo, head, rc.tips); err != nil {
			return err
		}
	}
	// Right before the removal: the folder is still the one checked and HEAD
	// has not moved.
	if fi, err := os.Lstat(path); err != nil || fi.Mode()&fs.ModeSymlink != 0 || !fi.IsDir() || realPath(path) != realDir {
		return refuse(RefuseOutside, "%s changed during the removal", filepath.Base(path))
	}
	if again, err := g.strict(ctx, realDir, nil, "rev-parse", "--verify", "--quiet", "HEAD^{commit}"); err != nil || strings.TrimSpace(again) != head {
		return refuse(RefuseUnpushed, "HEAD moved during the removal")
	}
	// Never --force: git refuses an unclean or locked worktree by itself.
	if _, err := g.exec(ctx, repo, execOpts{}, "worktree", "remove", realDir); err != nil {
		return refuse(RefuseGit, "git worktree remove: %s", clipMiddle(err.Error(), 300))
	}
	if _, err := g.exec(ctx, repo, execOpts{}, "worktree", "prune"); err != nil {
		return fmt.Errorf("gitexec: the worktree was removed but git worktree prune failed: %w", err)
	}
	return nil
}

func (g *Git) checkReachable(ctx context.Context, repo, head string, tips []string) error {
	if len(tips) == 0 {
		return refuse(RefuseUnpushed, "the remote has no branches")
	}
	args := []string{"rev-list", "-n", "1", head, "--not"}
	seen := map[string]bool{}
	for _, t := range tips {
		if !isObjectID(t) {
			return refuse(RefuseInvalid, "a remote tip is not a full commit ID")
		}
		if !seen[t] {
			seen[t] = true
			args = append(args, t)
		}
	}
	if err := g.CheckConfig(ctx, repo); err != nil {
		return refuseConfig(err)
	}
	common, err := g.strict(ctx, repo, nil, "rev-parse", "--git-common-dir")
	if common = strings.TrimSpace(common); err != nil || common == "" {
		return refuse(RefuseGit, "git rev-parse: the repository's git folder is not known")
	}
	if !filepath.IsAbs(common) {
		common = filepath.Join(repo, common)
	}
	if _, err := os.Lstat(filepath.Join(common, "info", "grafts")); !errors.Is(err, fs.ErrNotExist) {
		return refuse(RefuseUnpushed, "the repository has grafts (info/grafts), so its history can't be trusted")
	}
	ahead, err := g.strict(ctx, repo, nil, args...)
	if err != nil {
		return refuse(RefuseGit, "git rev-list: %s", clipMiddle(err.Error(), 300))
	}
	if strings.TrimSpace(ahead) != "" {
		return refuse(RefuseUnpushed, "HEAD %s has commits the remote's branches do not have", short(head))
	}
	return nil
}

func short(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

// strict runs git for the removal's checks with strictOpts, without the
// per-call configuration guard.
func (g *Git) strict(ctx context.Context, dir string, env []string, args ...string) (string, error) {
	out, err := g.exec(ctx, dir, execOpts{opts: strictOpts(), env: env}, args...)
	return string(out), err
}

// cleanTree refuses a worktree with anything of its own that removing the
// folder would lose: staged changes, tracked files whose content differs
// from HEAD (hashed, never judged by stat data), tracked files hidden from
// git status (assume-unchanged, skip-worktree, sparse checkout), untracked
// files (judged by the tree's .gitignore files only: the repository's
// info/exclude and core.excludesFile are agent-writable and ignored here),
// and a git repository anywhere below the top.
func (g *Git) cleanTree(ctx context.Context, dir string) error {
	gitErr := func(op string, err error) error {
		return refuse(RefuseGit, "git %s: %s", op, clipMiddle(err.Error(), 300))
	}
	staged, err := g.strict(ctx, dir, nil, "diff-index", "--cached", "--name-only", "-z", "HEAD", "--")
	if err != nil {
		return gitErr("diff-index", err)
	}
	if p := firstPath(staged); p != "" {
		return refuse(RefuseDirty, "staged changes, e.g. %s", p)
	}
	// A fresh index read from HEAD holds no stat data, so git hashes every
	// file instead of trusting cached stat data that same-second edits or
	// configuration can make match.
	tmp, err := os.MkdirTemp("", "gitexec-idx-")
	if err != nil {
		return refuse(RefuseGit, "a temporary index: %s", err.Error())
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	env := []string{"GIT_INDEX_FILE=" + filepath.Join(tmp, "index")}
	for _, args := range [][]string{{"read-tree", "HEAD"}, {"update-index", "-q", "--refresh"}} {
		if _, err := g.strict(ctx, dir, env, args...); err != nil {
			return gitErr(args[0], err)
		}
	}
	changed, err := g.strict(ctx, dir, env, "diff-files", "--name-only", "-z", "--")
	if err != nil {
		return gitErr("diff-files", err)
	}
	if p := firstPath(changed); p != "" {
		return refuse(RefuseDirty, "changed files, e.g. %s", p)
	}
	tagged, err := g.strict(ctx, dir, nil, "ls-files", "-v", "-z")
	if err != nil {
		return gitErr("ls-files", err)
	}
	for e := range strings.SplitSeq(tagged, "\x00") {
		if len(e) > 2 && (e[0] == 'S' || (e[0] >= 'a' && e[0] <= 'z')) {
			return refuse(RefuseDirty, "%s is hidden from git status (assume-unchanged, skip-worktree or sparse checkout)", e[2:])
		}
	}
	others, err := g.strict(ctx, dir, nil, "ls-files", "-z", "--others", "--exclude-per-directory=.gitignore")
	if err != nil {
		return gitErr("ls-files", err)
	}
	var untracked []string
	for p := range strings.SplitSeq(others, "\x00") {
		if p != "" {
			untracked = append(untracked, p)
		}
	}
	// An untracked .gitignore can ignore itself and everything beside it:
	// only committed ones may hide files.
	ignored, err := g.strict(ctx, dir, nil, "ls-files", "-z", "--others", "--ignored", "--exclude-per-directory=.gitignore")
	if err != nil {
		return gitErr("ls-files", err)
	}
	for p := range strings.SplitSeq(ignored, "\x00") {
		if p != "" && filepath.Base(p) == ".gitignore" {
			untracked = append(untracked, p)
		}
	}
	if len(untracked) > 0 {
		return refuse(RefuseUntracked, "%d untracked file(s), e.g. %s", len(untracked), strings.Join(untracked[:min(len(untracked), 5)], ", "))
	}
	var nested string
	werr := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("walking the worktree: %w", err)
		}
		if d.Name() == ".git" && p != filepath.Join(dir, ".git") {
			nested = p[len(dir)+1:]
			return fs.SkipAll
		}
		return nil
	})
	if werr != nil {
		return refuse(RefuseGit, "reading the worktree: %s", clipMiddle(werr.Error(), 300))
	}
	if nested != "" {
		return refuse(RefuseUntracked, "a git repository inside the worktree (%s) may hold work of its own", nested)
	}
	return nil
}

// firstPath is the first path of a NUL-separated git list, or "".
func firstPath(out string) string {
	for p := range strings.SplitSeq(out, "\x00") {
		if p != "" {
			return p
		}
	}
	return ""
}
