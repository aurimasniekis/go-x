package memory

import (
	"bytes"
	"fmt"
	"path"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Default limits. All of them can be changed with [WithLimits].
const (
	// DefaultNoteBytes is the default largest file, 1 MiB.
	DefaultNoteBytes = 1 << 20
	// DefaultCommitBytes is the default largest amount of new content in one
	// commit, 16 MiB.
	DefaultCommitBytes = 16 << 20
	// DefaultCollectionBytes is the default largest total size of a
	// collection's files, 64 MiB.
	DefaultCollectionBytes = 64 << 20
	// DefaultFiles is the default largest number of files in a collection.
	DefaultFiles = 5000
	// DefaultDepth is the default deepest directory nesting of a file.
	DefaultDepth = 4
	// DefaultMergeSteps is the default diff work one commit may spend on
	// line merges: about 16 million steps, the default budget of two
	// merges of large, heavily edited notes.
	DefaultMergeSteps = 1 << 24
)

// Limits bounds what a commit may contain. A zero field means its default; a
// negative field disables that limit. Over a limit, [Store.Commit] fails with
// an error wrapping [ErrTooLarge] that names the path or the total.
type Limits struct {
	// NoteBytes is the largest file in bytes (default [DefaultNoteBytes]).
	NoteBytes int64
	// CommitBytes is the largest total of file content one commit may
	// write (default [DefaultCommitBytes]).
	CommitBytes int64
	// CollectionBytes is the largest total size of a collection's files
	// after the commit (default [DefaultCollectionBytes]).
	CollectionBytes int64
	// Files is the largest number of files in a collection after the
	// commit (default [DefaultFiles]).
	Files int
	// Depth is the largest number of directories above a file (default
	// [DefaultDepth]); "a/b/c.md" has depth 2.
	Depth int
	// MergeSteps is the diff work, in steps, that one commit may spend on
	// line merges, shared by all of its files and retries (default
	// [DefaultMergeSteps]). A file whose merge would need more than is left
	// is not merged: the commit's version is kept as a conflict sibling.
	MergeSteps int
}

func (l Limits) withDefaults() Limits {
	if l.NoteBytes == 0 {
		l.NoteBytes = DefaultNoteBytes
	}
	if l.CommitBytes == 0 {
		l.CommitBytes = DefaultCommitBytes
	}
	if l.CollectionBytes == 0 {
		l.CollectionBytes = DefaultCollectionBytes
	}
	if l.Files == 0 {
		l.Files = DefaultFiles
	}
	if l.Depth == 0 {
		l.Depth = DefaultDepth
	}
	if l.MergeSteps == 0 {
		l.MergeSteps = DefaultMergeSteps
	}
	return l
}

// IndexFile is the name of the generated index note. It is never accepted
// from a commit: see [WithStoredIndex].
const IndexFile = "MEMORY.md"

// PolicyDir is the reserved directory for collection configuration. Only
// commits whose [Meta.Policy] is set may change files below it.
const PolicyDir = ".memory"

// harnessPath reports whether p is agent harness configuration or version
// control data, which never enters memory.
func harnessPath(p string) bool {
	for seg := range strings.SplitSeq(p, "/") {
		switch {
		case strings.HasPrefix(seg, ".git"),
			seg == ".claude", seg == ".codex", seg == ".agents", seg == ".mcp.json":
			return true
		}
	}
	return false
}

func pathErr(p, format string, args ...any) error {
	return fmt.Errorf("%w: %q: %s", ErrForbiddenPath, p, fmt.Sprintf(format, args...))
}

// checkPath validates a file path inside a collection.
func (s *Store) checkPath(p string, policy bool) error {
	if p == "" || len(p) > 1024 {
		return pathErr(p, "empty or longer than 1024 bytes")
	}
	if !utf8.ValidString(p) {
		return pathErr(p, "not UTF-8")
	}
	if path.Clean(p) != p || strings.HasPrefix(p, "/") || p == "." {
		return pathErr(p, "not a clean relative path")
	}
	for _, r := range p {
		switch {
		case r == '\\' || r == 0 || unicode.IsControl(r):
			return pathErr(p, "contains a control character or backslash")
		case unicode.In(r, unicode.Mn, unicode.Me, unicode.Cf):
			// Combining and format characters make two spellings of one
			// name (no Unicode normalization in the standard library).
			return pathErr(p, "contains a combining or invisible character")
		}
	}
	segs := strings.Split(p, "/")
	for _, seg := range segs {
		if seg == ".." || len(seg) > 255 {
			return pathErr(p, "segment %q", seg)
		}
	}
	if len(segs)-1 > s.limits.Depth && s.limits.Depth >= 0 {
		return pathErr(p, "deeper than %d directories", s.limits.Depth)
	}
	if harnessPath(p) {
		return pathErr(p, "harness configuration or version control data")
	}
	if segs[0] == PolicyDir {
		if !policy {
			return pathErr(p, "below %s/, which needs Meta.Policy", PolicyDir)
		}
	} else {
		for _, seg := range segs {
			if strings.HasPrefix(seg, ".") {
				return pathErr(p, "hidden file or directory")
			}
		}
	}
	for _, pat := range s.forbid {
		if globMatch(pat, p) {
			return pathErr(p, "matches forbidden pattern %q", pat)
		}
	}
	if len(s.exts) > 0 {
		ext := strings.ToLower(path.Ext(p))
		if !slices.Contains(s.exts, ext) {
			return pathErr(p, "extension %q not allowed", ext)
		}
	}
	return nil
}

// globMatch matches pat against p with [path.Match]; a pattern ending in "/"
// matches everything below a matching directory.
func globMatch(pat, p string) bool {
	if dir, ok := strings.CutSuffix(pat, "/"); ok {
		segs := strings.Split(p, "/")
		for i := 1; i < len(segs); i++ {
			if m, _ := path.Match(dir, strings.Join(segs[:i], "/")); m {
				return true
			}
		}
		return false
	}
	m, _ := path.Match(pat, p)
	return m
}

// checkContent validates file content.
func checkContent(p string, data []byte) error {
	if !utf8.Valid(data) {
		return fmt.Errorf("%w: %q", ErrInvalidContent, p)
	}
	if bytes.IndexByte(data, 0) >= 0 {
		return fmt.Errorf("%w: %q contains NUL", ErrInvalidContent, p)
	}
	return nil
}
