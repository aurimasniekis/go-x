package settings

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"path"
	"slices"
	"strings"

	"github.com/aurimasniekis/go-x/claude/settings/internal/jsonobj"
	"github.com/aurimasniekis/go-x/hostexec"
)

// ApplyOption changes how [Apply] writes a tree.
type ApplyOption func(*applyOptions)

// applyOptions holds the ApplyOption settings.
type applyOptions struct {
	strip        []string
	log          *slog.Logger
	resetCorrupt bool
}

// StripKeys removes top-level keys that match one of the path.Match
// patterns from every [ApplyOwnKeys] file, unless the file sets them
// itself. Use it with [CommandKeys] so that keys which run commands can
// only come from the profile, not from a session that edited
// settings.json between launches. Removals are logged (names only) at
// warning level. A malformed pattern matches nothing.
func StripKeys(patterns ...string) ApplyOption {
	return func(o *applyOptions) { o.strip = append(o.strip, patterns...) }
}

// WithLogger logs what Apply does to l: writes and removals at debug
// level, stripped keys and a reset manifest at warning level. Values are
// never logged. By default Apply is silent.
func WithLogger(l *slog.Logger) ApplyOption {
	return func(o *applyOptions) { o.log = l }
}

// ResetCorrupt makes Apply recover from a corrupt manifest instead of
// failing with [ErrManifest]: the manifest is copied to
// "<manifest>.corrupt", and each [ApplyOwnKeys] file of the tree is
// copied to "<file>.corrupt" and started afresh, since nobody can tell
// which of its keys an earlier Apply set. Files the old manifest named
// are no longer known and stay.
func ResetCorrupt() ApplyOption {
	return func(o *applyOptions) { o.resetCorrupt = true }
}

// manifest records what Apply owns in a directory.
type manifest struct {
	Version int                 `json:"version"`
	Files   []string            `json:"files"`
	Keys    map[string][]string `json:"keys"`
}

// empty reports whether m owns nothing.
func (m *manifest) empty() bool {
	return len(m.Files) == 0 && len(m.Keys) == 0
}

// manifestVersion is the manifest format Apply writes and reads.
const manifestVersion = 1

// Apply writes t into the directory dir on host h (nil means this
// machine), creating dir if needed:
//
//   - [ApplyReplace] files are written whole, atomically, with their mode.
//   - [ApplyMergeObject] files are deep-merged into the JSON object
//     already there ([ErrNotObject] if it is not one).
//   - [ApplyOwnKeys] files set their top-level keys in the JSON object
//     already there, and remove keys an earlier Apply set that t no
//     longer has. Other keys stay.
//   - Files an earlier Apply wrote that t no longer has are removed, with
//     directories left empty by that; owned keys of settings files t no
//     longer has are removed from them. Files and keys Apply never wrote
//     are never touched.
//
// Ownership is recorded in a manifest in dir (launch/manifest.json for a
// config tree, .claude/launch/manifest.json for a project tree). It is
// written before any change, naming everything old and new, and narrowed
// to t after, so an interrupted Apply never leaves an owned file or key
// that the next Apply cannot remove. A tree that owns nothing leaves no
// manifest: applying an empty tree removes the old one, and into a
// directory without one it writes nothing. A manifest that cannot be
// read gives [ErrManifest], unless [ResetCorrupt] is given.
//
// The tree says which manifest it uses, so apply each tree of a
// [Bundle] to its own directory. A nil t gives an error wrapping
// [ErrInvalid]: it would not say whether it is a config or a project
// tree. Use an empty tree, such as the Bundle.Project of a profile
// without a Project, to remove what an earlier Apply wrote.
//
// Every path is checked against the real path of dir before use: a
// symbolic link that leads out of dir gives an error wrapping [ErrPath],
// on every kind of host. dir must be an absolute, clean slash path
// ([ErrPath] otherwise). File operation errors from hostexec are
// wrapped. Apply checks ctx between files and returns its error, wrapped,
// once it is done. Apply must not run concurrently on the same dir.
func Apply(ctx context.Context, h *hostexec.Host, dir string, t *Tree, opts ...ApplyOption) error {
	var o applyOptions
	for _, opt := range opts {
		opt(&o)
	}
	if !validAbsPath(dir) {
		return fmt.Errorf("%w: apply: %q is not a clean absolute path", ErrPath, dir)
	}
	if t == nil {
		return fmt.Errorf("%w: apply: nil tree (Bundle.Project is nil when Layout has no WorkDir)", ErrInvalid)
	}
	manifestPath := t.manifest
	if manifestPath == "" {
		manifestPath = defaultManifest
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("settings: apply: %w", err)
	}
	h = hostOrLocal(h)
	if err := h.MkdirAll(ctx, dir, 0o700); err != nil {
		return fmt.Errorf("settings: apply: %w", err)
	}
	root, err := h.RealPath(ctx, dir)
	if err != nil {
		return fmt.Errorf("settings: apply: %w", err)
	}
	w := &applier{h: h, root: root, opts: &o, dirs: map[string]bool{".": true}}

	old, haveManifest, err := w.readManifest(ctx, manifestPath, t)
	if err != nil {
		return err
	}
	next := manifest{Version: manifestVersion, Keys: map[string][]string{}}
	ownKeys := map[string]map[string]json.RawMessage{}
	for p, f := range t.All() {
		switch f.Apply {
		case ApplyReplace:
			next.Files = append(next.Files, p)
		case ApplyOwnKeys:
			obj, _ := jsonobj.Object(f.Data) // checked by NewTree
			ownKeys[p] = obj
			next.Keys[p] = sortedKeys(obj)
		case ApplyMergeObject:
		}
	}
	union := manifest{Version: manifestVersion, Files: appendUnique(slices.Clone(old.Files), next.Files), Keys: map[string][]string{}}
	slices.Sort(union.Files)
	for _, m := range []manifest{old, next} {
		for p, keys := range m.Keys {
			union.Keys[p] = appendUnique(union.Keys[p], keys)
			slices.Sort(union.Keys[p])
		}
	}
	if !union.empty() {
		if err := w.writeManifest(ctx, manifestPath, union); err != nil {
			return err
		}
		haveManifest = true
	}

	// An old file whose path is now a directory of the new tree (or the
	// reverse) would make the writes fail on every retry, so it goes first.
	removed := map[string]bool{}
	for _, p := range old.Files {
		if _, kept := t.file(p); kept || !conflicts(t, p) {
			continue
		}
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("settings: apply: %w", err)
		}
		if err := w.remove(ctx, p); err != nil {
			return err
		}
		removed[p] = true
	}
	for _, p := range sortedKeys(old.Keys) {
		if _, kept := t.file(p); kept || !conflicts(t, p) {
			continue
		}
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("settings: apply: %w", err)
		}
		if err := w.dropKeys(ctx, p, old.Keys[p]); err != nil {
			return err
		}
		if err := w.removeIfEmptyObject(ctx, p); err != nil {
			return err
		}
		removed[p] = true
	}

	for p, f := range t.All() {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("settings: apply: %w", err)
		}
		var err error
		switch f.Apply {
		case ApplyReplace:
			err = w.write(ctx, p, f.Data, f.Mode)
		case ApplyMergeObject:
			err = w.mergeObject(ctx, p, f)
		case ApplyOwnKeys:
			err = w.ownKeys(ctx, p, f, ownKeys[p], old.Keys[p])
		}
		if err != nil {
			return err
		}
	}

	for _, p := range old.Files {
		if _, kept := t.file(p); kept || removed[p] {
			continue
		}
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("settings: apply: %w", err)
		}
		if err := w.remove(ctx, p); err != nil {
			return err
		}
	}
	for _, p := range sortedKeys(old.Keys) {
		// A path the tree still writes was just rewritten: as ApplyOwnKeys
		// it dropped the keys it no longer owns, as ApplyReplace or
		// ApplyMergeObject its content is the new tree's and must stay.
		if _, kept := t.file(p); kept || removed[p] {
			continue
		}
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("settings: apply: %w", err)
		}
		if err := w.dropKeys(ctx, p, old.Keys[p]); err != nil {
			return err
		}
	}
	if next.empty() {
		if !haveManifest {
			return nil
		}
		return w.remove(ctx, manifestPath)
	}
	return w.writeManifest(ctx, manifestPath, next)
}

// applier carries the state of one Apply.
type applier struct {
	h    *hostexec.Host
	root string // real path of the directory
	opts *applyOptions
	dirs map[string]bool // relative directories checked to be inside root
}

// full returns the target path of rel.
func (w *applier) full(rel string) string {
	if rel == "." {
		return w.root
	}
	return path.Join(w.root, rel)
}

// inside reports whether p is root or below it.
func (w *applier) inside(p string) bool {
	return p == w.root || strings.HasPrefix(p, strings.TrimSuffix(w.root, "/")+"/")
}

// checkDir makes sure the relative directory rel resolves inside root,
// creating it (mode 0o700) one level at a time when create is true. It
// returns an error wrapping fs.ErrNotExist when rel is missing and
// create is false.
func (w *applier) checkDir(ctx context.Context, rel string, create bool) error {
	if w.dirs[rel] {
		return nil
	}
	if err := w.checkDir(ctx, path.Dir(rel), create); err != nil {
		return err
	}
	full := w.full(rel)
	resolved, err := w.h.RealPath(ctx, full)
	if errors.Is(err, fs.ErrNotExist) && create {
		if err := w.h.MkdirAll(ctx, full, 0o700); err != nil {
			return fmt.Errorf("settings: apply: %w", err)
		}
		resolved, err = w.h.RealPath(ctx, full)
	}
	if err != nil {
		return fmt.Errorf("settings: apply %s: %w", rel, err)
	}
	if !w.inside(resolved) {
		return fmt.Errorf("%w: %s resolves to %s, outside %s", ErrPath, rel, resolved, w.root)
	}
	w.dirs[rel] = true
	return nil
}

// read returns the content of rel, or an error wrapping fs.ErrNotExist.
// A file that is a link leading out of root gives ErrPath.
func (w *applier) read(ctx context.Context, rel string) ([]byte, error) {
	if err := w.checkDir(ctx, path.Dir(rel), false); err != nil {
		return nil, err
	}
	full := w.full(rel)
	resolved, err := w.h.RealPath(ctx, full)
	if err != nil {
		return nil, fmt.Errorf("settings: apply %s: %w", rel, err)
	}
	if !w.inside(resolved) {
		return nil, fmt.Errorf("%w: %s resolves to %s, outside %s", ErrPath, rel, resolved, w.root)
	}
	data, err := w.h.ReadFile(ctx, full)
	if err != nil {
		return nil, fmt.Errorf("settings: apply %s: %w", rel, err)
	}
	return data, nil
}

// write replaces rel with data. A link at rel is replaced, not followed.
func (w *applier) write(ctx context.Context, rel string, data []byte, mode fs.FileMode) error {
	if err := w.checkDir(ctx, path.Dir(rel), true); err != nil {
		return err
	}
	if err := w.h.WriteFile(ctx, w.full(rel), data, mode); err != nil {
		return fmt.Errorf("settings: apply %s: %w", rel, err)
	}
	w.debug(ctx, "settings: wrote", rel)
	return nil
}

// readObject returns the JSON object in rel: empty when rel is missing,
// ErrNotObject when it holds anything else.
func (w *applier) readObject(ctx context.Context, rel string) (map[string]json.RawMessage, bool, error) {
	data, err := w.read(ctx, rel)
	if errors.Is(err, fs.ErrNotExist) {
		return map[string]json.RawMessage{}, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	obj, err := jsonobj.Object(data)
	if err != nil {
		return nil, true, fmt.Errorf("%w: %s: %w", ErrNotObject, rel, err)
	}
	return obj, true, nil
}

// writeObject writes obj to rel, indented with sorted keys.
func (w *applier) writeObject(ctx context.Context, rel string, obj map[string]json.RawMessage, mode fs.FileMode) error {
	data, err := jsonobj.Indent(obj)
	if err != nil {
		return fmt.Errorf("settings: apply %s: %w", rel, err)
	}
	return w.write(ctx, rel, data, mode)
}

// mergeObject deep-merges f into the object in rel.
func (w *applier) mergeObject(ctx context.Context, rel string, f File) error {
	existing, _, err := w.readObject(ctx, rel)
	if err != nil {
		return err
	}
	patch, _ := jsonobj.Object(f.Data) // checked by NewTree
	merged := jsonobj.MergeMaps(existing, patch)
	if merged == nil {
		merged = map[string]json.RawMessage{}
	}
	return w.writeObject(ctx, rel, merged, f.Mode)
}

// ownKeys sets keys in the object in rel, removes before-owned keys
// that keys lacks, and strips keys matching the strip patterns.
func (w *applier) ownKeys(ctx context.Context, rel string, f File, keys map[string]json.RawMessage, before []string) error {
	doc, _, err := w.readObject(ctx, rel)
	if err != nil {
		return err
	}
	for _, k := range before {
		if _, still := keys[k]; !still {
			delete(doc, k)
		}
	}
	var stripped []string
	for _, k := range sortedKeys(doc) {
		if _, ours := keys[k]; !ours && matchesAny(w.opts.strip, k) {
			delete(doc, k)
			stripped = append(stripped, k)
		}
	}
	if len(stripped) > 0 && w.opts.log != nil {
		w.opts.log.LogAttrs(ctx, slog.LevelWarn, "settings: removed keys only the profile may set",
			slog.String("file", rel), slog.Any("keys", stripped))
	}
	maps.Copy(doc, keys)
	return w.writeObject(ctx, rel, doc, f.Mode)
}

// conflicts reports whether p is a file in the old state that the tree
// needs as a directory, or sits below a path the tree writes as a file.
func conflicts(t *Tree, p string) bool {
	for q := range t.All() {
		if strings.HasPrefix(q, p+"/") || strings.HasPrefix(p, q+"/") {
			return true
		}
	}
	return false
}

// removeIfEmptyObject removes rel when it is an empty JSON object.
func (w *applier) removeIfEmptyObject(ctx context.Context, rel string) error {
	doc, exists, err := w.readObject(ctx, rel)
	if err != nil || !exists || len(doc) > 0 {
		return err
	}
	return w.remove(ctx, rel)
}

// dropKeys removes keys from the object in rel, if the file exists.
func (w *applier) dropKeys(ctx context.Context, rel string, keys []string) error {
	doc, exists, err := w.readObject(ctx, rel)
	if err != nil || !exists {
		return err
	}
	for _, k := range keys {
		delete(doc, k)
	}
	return w.writeObject(ctx, rel, doc, 0o600)
}

// remove removes rel and then the directories it leaves empty.
func (w *applier) remove(ctx context.Context, rel string) error {
	err := w.checkDir(ctx, path.Dir(rel), false)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := w.h.Remove(ctx, w.full(rel)); err != nil {
		return fmt.Errorf("settings: apply: remove %s: %w", rel, err)
	}
	w.debug(ctx, "settings: removed", rel)
	w.removeEmptyDirs(ctx, path.Dir(rel))
	return nil
}

// removeEmptyDirs removes dir and its parents below root while they are
// empty. Remove fails on a directory that is not empty, which ends the
// walk; that failure is expected and not reported.
func (w *applier) removeEmptyDirs(ctx context.Context, dir string) {
	for ; dir != "."; dir = path.Dir(dir) {
		if w.h.Remove(ctx, w.full(dir)) != nil {
			return
		}
		delete(w.dirs, dir)
	}
}

// readManifest returns the manifest at rel, or an empty one when it is
// missing, and whether the file exists. A corrupt manifest gives
// ErrManifest, or with ResetCorrupt sets it and t's ApplyOwnKeys files
// aside.
func (w *applier) readManifest(ctx context.Context, rel string, t *Tree) (manifest, bool, error) {
	empty := manifest{Version: manifestVersion, Keys: map[string][]string{}}
	data, err := w.read(ctx, rel)
	if errors.Is(err, fs.ErrNotExist) {
		return empty, false, nil
	}
	if err != nil {
		return manifest{}, false, err
	}
	var m manifest
	if err := json.Unmarshal(data, &m); err == nil && m.Version == manifestVersion && validManifest(&m) {
		if m.Keys == nil {
			m.Keys = map[string][]string{}
		}
		return m, true, nil
	}
	if !w.opts.resetCorrupt {
		return manifest{}, false, fmt.Errorf("%w: %s", ErrManifest, path.Join(w.root, rel))
	}
	if err := w.write(ctx, rel+".corrupt", data, 0o600); err != nil {
		return manifest{}, false, err
	}
	for p, f := range t.All() {
		if f.Apply != ApplyOwnKeys {
			continue
		}
		old, err := w.read(ctx, p)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return manifest{}, false, err
		}
		if err := w.write(ctx, p+".corrupt", old, 0o600); err != nil {
			return manifest{}, false, err
		}
		if err := w.h.Remove(ctx, w.full(p)); err != nil {
			return manifest{}, false, fmt.Errorf("settings: apply: remove %s: %w", p, err)
		}
	}
	if w.opts.log != nil {
		w.opts.log.LogAttrs(ctx, slog.LevelWarn, "settings: corrupt manifest set aside; owned settings files restarted",
			slog.String("manifest", rel))
	}
	return empty, true, nil
}

// validManifest reports whether every path in m is a clean relative path.
func validManifest(m *manifest) bool {
	for _, p := range m.Files {
		if !validRelPath(p) {
			return false
		}
	}
	for p := range m.Keys {
		if !validRelPath(p) {
			return false
		}
	}
	return true
}

// writeManifest writes m at rel.
func (w *applier) writeManifest(ctx context.Context, rel string, m manifest) error {
	if m.Files == nil {
		m.Files = []string{}
	}
	data, err := jsonobj.Indent(m)
	if err != nil {
		return fmt.Errorf("settings: apply: manifest: %w", err)
	}
	return w.write(ctx, rel, data, 0o600)
}

// debug logs msg with the file at debug level.
func (w *applier) debug(ctx context.Context, msg, rel string) {
	if w.opts.log != nil {
		w.opts.log.LogAttrs(ctx, slog.LevelDebug, msg, slog.String("file", rel))
	}
}

// matchesAny reports whether name matches one of the path.Match
// patterns. A malformed pattern matches nothing.
func matchesAny(patterns []string, name string) bool {
	for _, p := range patterns {
		if ok, _ := path.Match(p, name); ok {
			return true
		}
	}
	return false
}
