package gitexec

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
)

// Errors of the repository helpers. Match them with [errors.Is].
var (
	// ErrRefNotFound is returned by [Git.RevParse] for a reference that names
	// no commit.
	ErrRefNotFound = errors.New("gitexec: reference not found")
	// ErrTooLarge is returned by [Git.Bundle] for a bundle over the size limit.
	ErrTooLarge = errors.New("gitexec: bundle is too large")
	// ErrMissingBase is returned by [Git.Unbundle] for a bundle that builds on
	// commits the repository does not have.
	ErrMissingBase = errors.New("gitexec: the repository lacks the bundle's base commits")
)

func revArgs(dir string, revs ...string) error {
	if err := checkArgs(dir, []string{"rev-parse"}); err != nil {
		return err
	}
	for _, r := range revs {
		if !validRev(r) {
			return fmt.Errorf("%w: bad reference", ErrInvalidArgument)
		}
	}
	return nil
}

// RevParse returns the full ID of the commit that ref names. It returns
// [ErrRefNotFound] when ref names no commit, [ErrInvalidArgument] for an
// option-like or empty ref and an [*Error] when git fails otherwise.
func (g *Git) RevParse(ctx context.Context, dir, ref string) (string, error) {
	if err := revArgs(dir, ref); err != nil {
		return "", err
	}
	out, err := g.Run(ctx, dir, "rev-parse", "--verify", "--quiet", ref+"^{commit}")
	if err != nil {
		var ge *Error
		if errors.As(err, &ge) && ge.Op == "rev-parse" && ge.ExitCode == 1 && ge.Stderr == "" {
			return "", fmt.Errorf("%w: %s", ErrRefNotFound, ref)
		}
		return "", err
	}
	return strings.TrimSpace(string(out)), nil
}

// IsAncestor reports whether commit a is an ancestor of (or equal to) b. An
// unknown commit or any other git failure is an error, not "false".
func (g *Git) IsAncestor(ctx context.Context, dir, a, b string) (bool, error) {
	if err := revArgs(dir, a, b); err != nil {
		return false, err
	}
	_, err := g.Run(ctx, dir, "merge-base", "--is-ancestor", a, b)
	if err == nil {
		return true, nil
	}
	var ge *Error
	if errors.As(err, &ge) && ge.ExitCode == 1 {
		return false, nil
	}
	return false, err
}

// Count returns the number of commits in b that are not in a; an empty a
// counts every commit of b. Git's failure (an unknown object, say) is an
// error, never 0.
func (g *Git) Count(ctx context.Context, dir, a, b string) (int, error) {
	if err := revArgs(dir, b); err != nil {
		return 0, err
	}
	spec := b
	if a != "" {
		if !validRev(a) {
			return 0, fmt.Errorf("%w: bad reference", ErrInvalidArgument)
		}
		spec = a + ".." + b
	}
	out, err := g.Run(ctx, dir, "rev-list", "--count", spec)
	if err != nil {
		return 0, err
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		return 0, fmt.Errorf("gitexec: unexpected rev-list output: %w", err)
	}
	return n, nil
}

// Bundle packs the commits of ref that are not in base (an empty base packs
// all of them) and returns the bundle's bytes. A maxBytes above zero limits
// the size: a bigger bundle is [ErrTooLarge]. The bundle goes through a
// temporary file in the system's temporary folder, which is removed again;
// git writes the whole bundle there before the size is checked, so maxBytes
// bounds the memory used but not the disk space or time git needs.
func (g *Git) Bundle(ctx context.Context, dir, base, ref string, maxBytes int64) ([]byte, error) {
	if err := revArgs(dir, ref); err != nil {
		return nil, err
	}
	if base != "" && !validRev(base) {
		return nil, fmt.Errorf("%w: bad reference", ErrInvalidArgument)
	}
	f, err := os.CreateTemp("", "gitexec-*.bundle")
	if err != nil {
		return nil, fmt.Errorf("gitexec: %w", err)
	}
	path := f.Name()
	_ = f.Close()
	defer func() { _ = os.Remove(path) }()
	args := []string{"bundle", "create", "--quiet", path, ref}
	if base != "" {
		args = append(args, "^"+base)
	}
	if _, err := g.Run(ctx, dir, args...); err != nil {
		return nil, err
	}
	fi, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("gitexec: %w", err)
	}
	if maxBytes > 0 && fi.Size() > maxBytes {
		return nil, fmt.Errorf("%w: %d bytes, limit %d", ErrTooLarge, fi.Size(), maxBytes)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("gitexec: %w", err)
	}
	return b, nil
}

// Unbundle verifies a bundle against the repository, fetches its ref into
// the reference target (forced) and returns the commit that target now names.
// A bundle whose base commits the repository lacks is [ErrMissingBase]; an
// invalid bundle is an [*Error]. ref and target must be plain names without
// glob, range or revision syntax ("*", ":", "^", "~", "?", "[", "\\", "..",
// "@{"), and target a full "refs/..." name, otherwise [ErrInvalidArgument].
// The bundle goes through a temporary file in
// the system's temporary folder, which is removed again.
func (g *Git) Unbundle(ctx context.Context, dir string, bundle []byte, ref, target string) (string, error) {
	if err := revArgs(dir, ref, target); err != nil {
		return "", err
	}
	if !plainRef(ref) || !strings.HasPrefix(target, "refs/") || !plainRef(target) {
		return "", fmt.Errorf("%w: ref must be a plain name and target a full refs/ name", ErrInvalidArgument)
	}
	f, err := os.CreateTemp("", "gitexec-*.bundle")
	if err != nil {
		return "", fmt.Errorf("gitexec: %w", err)
	}
	path := f.Name()
	defer func() { _ = os.Remove(path) }()
	if _, err := f.Write(bundle); err != nil {
		_ = f.Close()
		return "", fmt.Errorf("gitexec: %w", err)
	}
	if err := f.Close(); err != nil {
		return "", fmt.Errorf("gitexec: %w", err)
	}
	if _, err := g.Run(ctx, dir, "bundle", "verify", path); err != nil {
		var ge *Error
		if errors.As(err, &ge) && strings.Contains(ge.Stderr, "prerequisite") {
			return "", ErrMissingBase
		}
		return "", fmt.Errorf("invalid bundle: %w", err)
	}
	if _, err := g.Run(ctx, dir, "fetch", "--quiet", "--no-tags", path, "+"+ref+":"+target); err != nil {
		return "", err
	}
	return g.RevParse(ctx, dir, target)
}
