package memory

import "time"

// SetDirChtimes makes d set modification times with fn.
func SetDirChtimes(d *Dir, fn func(name string, atime, mtime time.Time) error) { d.chtimes = fn }

// SetDirHook makes d call fn at named points inside Put ("put-checked": the
// object was missing, before it is written) and Delete: "tombstoned"
// (the object was renamed to its tombstone) and "checked" (its time was
// found old, just before the removal).
func SetDirHook(d *Dir, fn func(stage string)) { d.hook = fn }
