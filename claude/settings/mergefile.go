package settings

import (
	"context"
	"fmt"

	"github.com/aurimasniekis/go-x/claude/settings/internal/jsonobj"
	"github.com/aurimasniekis/go-x/hostexec"
)

// MergeFile deep-merges patch into the JSON object in the file name of
// the directory dir on host h (nil means this machine), creating the file
// (mode 0o600) when it is missing. Use it for files that Claude Code also
// writes and that no [Profile] part generates, such as extra keys of
// .claude.json for the launch's own config directory.
//
// Objects merge recursively, any other value, arrays included, replaces
// the existing one, and every key patch does not mention is kept,
// unknown ones too. The file is replaced atomically. MergeFile does not
// use or change the ownership manifest of [Apply], so it can run before
// or after it; it never removes keys. To remove keys a profile no longer
// sets, give the file to [Apply] as [ApplyOwnKeys].
//
// patch is encoded with encoding/json and must encode to an object, or
// MergeFile returns an error wrapping [ErrNotObject], as it does when the
// existing file is not a JSON object. dir must be an absolute, clean slash
// path and name a clean relative one that is not reserved for the
// manifest, or the error wraps [ErrPath], as it does when the file
// resolves outside dir through a symbolic link. Other file operation
// errors from hostexec are wrapped. It checks ctx once before it starts.
// It must not run concurrently with [Apply] or MergeFile on the same
// file.
func MergeFile(ctx context.Context, h *hostexec.Host, dir, name string, patch any) error {
	if !validAbsPath(dir) {
		return fmt.Errorf("%w: merge: %q is not a clean absolute path", ErrPath, dir)
	}
	if !validRelPath(name) || name == defaultManifest || name == projectManifest {
		return fmt.Errorf("%w: merge: %q is not a clean relative path, or is reserved", ErrPath, name)
	}
	data, err := jsonobj.Encode(patch)
	if err != nil {
		return fmt.Errorf("settings: merge %s: %w", name, err)
	}
	if _, err := jsonobj.Object(data); err != nil {
		return fmt.Errorf("%w: merge %s: patch: %w", ErrNotObject, name, err)
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("settings: merge: %w", err)
	}
	h = hostOrLocal(h)
	if err := h.MkdirAll(ctx, dir, 0o700); err != nil {
		return fmt.Errorf("settings: merge: %w", err)
	}
	root, err := h.RealPath(ctx, dir)
	if err != nil {
		return fmt.Errorf("settings: merge: %w", err)
	}
	w := &applier{h: h, root: root, opts: &applyOptions{}, dirs: map[string]bool{".": true}}
	return w.mergeObject(ctx, name, File{Data: data, Mode: 0o600})
}
