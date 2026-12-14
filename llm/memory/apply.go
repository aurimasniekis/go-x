package memory

import (
	"fmt"
	"maps"
	"slices"
	"strings"
)

// ConflictError is the error [Store.Commit] returns, wrapping [ErrConflict],
// when files changed since the commit's changes were based on them. It
// carries what the writer needs to re-read, redo its change and try again.
// No content is in it.
type ConflictError struct {
	// Revision is the head the conflicts were found against.
	Revision string
	// Conflicts lists the rejected paths, sorted.
	Conflicts []PathConflict
}

// PathConflict is one path of a [ConflictError].
type PathConflict struct {
	// Path is the file the commit tried to change.
	Path string
	// Version is the file's current version at [ConflictError.Revision]: its
	// content hash, as in [File.Blob], or [Absent] when it does not exist.
	// Use it as [Change.Base] to redo the change on top of that version.
	Version string
}

// Error implements error.
func (e *ConflictError) Error() string {
	var b strings.Builder
	b.WriteString(ErrConflict.Error())
	b.WriteString(": ")
	for i, c := range e.Conflicts {
		if i > 0 {
			b.WriteString(", ")
		}
		if i == 5 {
			fmt.Fprintf(&b, "and %d more", len(e.Conflicts)-i)
			break
		}
		fmt.Fprintf(&b, "%q", c.Path)
	}
	b.WriteString(" changed since it was read")
	if e.Revision != "" {
		b.WriteString(" (head " + e.Revision[:min(len(e.Revision), 12)] + ")")
	}
	return b.String()
}

// Is reports whether target is [ErrConflict].
func (e *ConflictError) Is(target error) bool { return target == ErrConflict }

// mergeResult is the collection a commit produces: its files, and content
// the store generated while building it (the stored index).
type mergeResult struct {
	files map[string]File
	blobs map[sum][]byte
}

// apply puts prep (made from base) onto head, file by file, like a push that
// is accepted only when nothing it touches has changed: each change names
// the version it was made from (its Base, or the file in the base revision),
// and a path whose current version is another one conflicts. Nothing is
// merged: the commit either applies completely or returns a [ConflictError]
// naming every stale path.
func (s *Store) apply(base map[string]File, baseGone bool, head map[string]File, headRev string, prep []prepared) (map[string]File, error) {
	out := maps.Clone(head)
	var conflicts []PathConflict
	for i := range prep {
		c := &prep[i]
		exp, expOK := base[c.path]
		switch {
		case c.base == Absent:
			exp, expOK = File{}, false
		case c.base != "":
			exp, expOK = File{Path: c.path, Blob: c.base}, true
		}
		cur, curOK := head[c.path]
		put := c.op == OpPut
		sf := File{Path: c.path, Blob: hexOf(c.sum), Size: int64(len(c.data))}
		switch {
		case baseGone && c.base == "" && !put && curOK:
			// The base revision is gone, so whether the file changed since
			// it was read is unknown: refuse rather than drop it silently.
			conflicts = append(conflicts, PathConflict{Path: c.path, Version: cur.Blob})
			continue
		case put == expOK && (!put || exp.Blob == sf.Blob):
			continue // the change leaves the file as it was read
		case put == curOK && (!put || cur.Blob == sf.Blob):
			continue // the head already has this result
		case curOK != expOK || (curOK && cur.Blob != exp.Blob):
			v := Absent
			if curOK {
				v = cur.Blob
			}
			conflicts = append(conflicts, PathConflict{Path: c.path, Version: v})
			continue
		}
		if !expOK && put && siblingOf(c.path) != "" {
			return nil, pathErr(c.path, "names of the form stem~name are reserved for conflict siblings written by earlier versions")
		}
		if put {
			out[c.path] = sf
		} else {
			delete(out, c.path)
		}
	}
	if len(conflicts) > 0 {
		slices.SortFunc(conflicts, func(a, b PathConflict) int { return strings.Compare(a.Path, b.Path) })
		return nil, &ConflictError{Revision: headRev, Conflicts: conflicts}
	}
	return out, nil
}
