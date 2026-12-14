package memory

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"
)

// WriteLegacyFiles replaces a collection's head with a revision holding
// files, without the checks of Commit: it makes the conflict siblings that
// versions before conflicts were rejected wrote.
func WriteLegacyFiles(tb testing.TB, s *Store, scope Scope, files map[string]string) {
	tb.Helper()
	ctx := context.Background()
	var fs []File
	for p, c := range files {
		sm := hashOf([]byte(c))
		if err := s.blobs.Put(ctx, scope, sm, []byte(c)); err != nil {
			tb.Fatal(err)
		}
		fs = append(fs, File{Path: p, Blob: hexOf(sm), Size: int64(len(c))})
	}
	slices.SortFunc(fs, func(a, b File) int { return strings.Compare(a.Path, b.Path) })
	snap := encodeSnapshot(fs)
	if err := s.blobs.Put(ctx, scope, hashOf(snap), snap); err != nil {
		tb.Fatal(err)
	}
	head, err := s.heads.Head(ctx, scope)
	if err != nil {
		tb.Fatal(err)
	}
	rev := encodeRevision(&Revision{Parent: head, Snapshot: hexOf(hashOf(snap)), At: s.now().UTC()})
	if err := s.blobs.Put(ctx, scope, hashOf(rev), rev); err != nil {
		tb.Fatal(err)
	}
	if err := s.heads.Swap(ctx, scope, head, hexOf(hashOf(rev))); err != nil {
		tb.Fatal(err)
	}
}

// SetDirChtimes makes d set modification times with fn.
func SetDirChtimes(d *Dir, fn func(name string, atime, mtime time.Time) error) { d.chtimes = fn }

// SetDirHook makes d call fn at named points inside Put ("put-checked": the
// object was missing, before it is written) and Delete: "tombstoned"
// (the object was renamed to its tombstone) and "checked" (its time was
// found old, just before the removal).
func SetDirHook(d *Dir, fn func(stage string)) { d.hook = fn }
