package memory

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/aurimasniekis/go-x/fsguard"
)

// Repository is what a [Session] works against: a [*Store], or a remote
// client such as the one in package remote.
type Repository interface {
	// Checkout returns the files of a revision ("" for the head). Files
	// whose content hash is in have come without Data.
	Checkout(ctx context.Context, scope Scope, rev string, have []string) (*Tree, error)
	// Commit is [Store.Commit].
	Commit(ctx context.Context, scope Scope, base string, changes []Change, m Meta) (*Result, error)
}

// Tree is a revision's files with their content.
type Tree struct {
	// Revision is the revision ("" for an empty collection).
	Revision string `json:"revision"`
	// Files are sorted by path.
	Files []TreeFile `json:"files"`
}

// TreeFile is one file of a [Tree].
type TreeFile struct {
	Path string `json:"path"`
	Blob string `json:"blob"`
	Size int64  `json:"size"`
	// Data is the content, nil when the caller already has it.
	Data []byte `json:"data,omitempty"`
}

// Checkout implements [Repository].
func (s *Store) Checkout(ctx context.Context, scope Scope, rev string, have []string) (*Tree, error) {
	c := s.Collection(scope)
	snap, err := c.Snapshot(ctx, rev)
	if err != nil {
		return nil, err
	}
	known := map[string]bool{}
	for _, h := range have {
		known[h] = true
	}
	t := &Tree{Revision: snap.Revision, Files: make([]TreeFile, 0, len(snap.Files))}
	for _, f := range snap.Files {
		tf := TreeFile{Path: f.Path, Blob: f.Blob, Size: f.Size}
		if !known[f.Blob] {
			data, err := s.content(ctx, scope, f.Blob)
			if err != nil {
				return nil, err
			}
			tf.Data = data
		}
		t.Files = append(t.Files, tf)
	}
	return t, nil
}

// Mount is one collection a session works on.
type Mount struct {
	// Scope is the collection.
	Scope Scope
	// Name is the mount's sub-directory in the session folder (default:
	// the scope's segments joined by "."). It must be a valid scope segment.
	Name string
	// Write allows commits. Read-only mounts are written as read-only
	// files and restored by [Session.Refresh].
	Write bool
}

// SessionSpec configures [OpenSession].
type SessionSpec struct {
	// ID names the session: 1 to 128 letters, digits, '.', '_' and '-'.
	// Commit keys, and the names of conflict siblings (without
	// [WithRejectStale]), derive from it. Re-opening an
	// ID whose state file exists resumes it.
	ID string
	// Dir, when set, is the session folder: each mount is written to
	// Dir/<name>/ as plain files for an agent to edit. It must not exist,
	// or be empty, for a new session. Empty Dir means API-only: use
	// [Session.Read], [Session.Write] and [Session.Delete].
	Dir string
	// StateDir holds the session's state file (<ID>.json) outside the
	// agent's reach. Required with Dir; it is created with mode 0700.
	StateDir string
	// Mounts are the collections; at least one.
	Mounts []Mount
	// Author is recorded in each commit.
	Author string
	// MaxFileBytes refuses larger files when scanning Dir (default the
	// store's [Limits.NoteBytes], or [DefaultNoteBytes] for other
	// repositories).
	MaxFileBytes int64
	// Index renders the generated [IndexFile] written into each mount of
	// Dir (unless the collection stores one).
	Index RenderOptions
	// NoIndexFile skips writing the generated index file.
	NoIndexFile bool
}

type fileRec struct {
	Blob      string `json:"blob,omitempty"`
	MergeBase string `json:"merge_base,omitempty"`
}

type mountState struct {
	Scope string             `json:"scope"`
	Name  string             `json:"name"`
	Write bool               `json:"write"`
	Base  string             `json:"base"`
	Files map[string]fileRec `json:"files"`
	// Heads are the versions [Session.ReadHead] returned, by path, until
	// [Session.Resolve]. They are saved, so that a resumed session keeps them.
	Heads map[string]string `json:"heads,omitempty"`

	scope   Scope
	data    map[string][]byte  // API mode: content by path at the base
	overlay map[string]*[]byte // API mode: uncommitted changes (nil = deleted)
}

type sessionState struct {
	V       int            `json:"v"`
	ID      string         `json:"id"`
	Dir     string         `json:"dir,omitempty"`
	Counter int            `json:"counter"`
	Mounts  []*mountState  `json:"mounts"`
	Pending *pendingCommit `json:"pending,omitempty"`
}

// pendingCommit records a commit before it is sent, so that a session that
// finds it already committed (the process died before recording the
// result) knows exactly which content it contained.
type pendingCommit struct {
	Scope string            `json:"scope"`
	Key   string            `json:"key"`
	Files map[string]string `json:"files"` // path → committed blob, "" for a delete
}

func newPending(m *mountState, key string, ch []Change) *pendingCommit {
	p := &pendingCommit{Scope: m.Scope, Key: key, Files: map[string]string{}}
	for i := range ch {
		if ch[i].Op == OpPut {
			p.Files[ch[i].Path] = hexOf(hashOf(ch[i].Data))
		} else {
			p.Files[ch[i].Path] = ""
		}
	}
	return p
}

// committedScan rebuilds the scan a replayed commit was made from: the
// synchronized state with the pending changes applied. Files whose content
// is still the same carry it; the others carry only the hash, so that sync
// keeps them as changes made since.
func committedScan(m *mountState, sc map[string]scanned, p *pendingCommit) map[string]scanned {
	blobs := map[string]string{}
	for path, rec := range m.Files {
		if rec.Blob != "" {
			blobs[path] = rec.Blob
		}
	}
	for path, b := range p.Files {
		if b == "" {
			delete(blobs, path)
		} else {
			blobs[path] = b
		}
	}
	out := make(map[string]scanned, len(blobs))
	for path, b := range blobs {
		if f, ok := sc[path]; ok && f.blob == b {
			out[path] = f
		} else {
			out[path] = scanned{blob: b}
		}
	}
	return out
}

// Session is a working copy of one or more collections: a snapshot of each
// head (its base), changed by an agent through plain files in a folder or by
// a host through Read, Write and Delete, and committed back with
// [Session.Commit]. With [WithRejectStale], a commit is rejected with
// [ErrConflict] when a file the session changed has changed in the
// collection since the session read it; see [Session.ReadHead] and
// [Session.Resolve]. Without it, such changes are merged onto the head and
// overlapping ones become conflict siblings.
//
// A Session is not safe for concurrent use, and one session ID must be open
// in one place at a time. Folder I/O goes through [os.Root], so symbolic
// links planted in the folder cannot redirect it.
type Session struct {
	repo  Repository
	spec  SessionSpec
	st    sessionState
	root  *os.Root
	limit int64
}

// OpenSession opens (or resumes) a session against repo. A new session
// checks out each mount's head. A resumed one (its state file exists and so
// does Dir) first commits whatever the previous run left uncommitted, then
// refreshes. With [WithRejectStale], when the resume commit is rejected with
// [ErrConflict], the session is still returned (usable: ReadHead, Resolve and
// Commit work) together with the *[ConflictError]. Errors wrap [ErrInvalidOption] or [ErrInvalidScope] for an
// invalid spec, or come from the repository.
func OpenSession(ctx context.Context, repo Repository, spec SessionSpec) (*Session, error) {
	if err := checkSpec(&spec); err != nil {
		return nil, err
	}
	s := &Session{repo: repo, spec: spec, limit: spec.MaxFileBytes}
	if s.limit <= 0 {
		s.limit = DefaultNoteBytes
	}
	s.st = sessionState{V: 1, ID: spec.ID, Dir: spec.Dir}
	for _, m := range spec.Mounts {
		s.st.Mounts = append(s.st.Mounts, &mountState{Scope: m.Scope.String(), Name: m.Name, Write: m.Write, scope: slices.Clone(m.Scope)})
	}
	if spec.Dir == "" {
		for _, m := range s.st.Mounts {
			if err := s.checkout(ctx, m); err != nil {
				return nil, err
			}
		}
		return s, nil
	}
	if err := fsguard.PrepareDir(spec.StateDir); err != nil {
		return nil, fmt.Errorf("memory: session state: %w", err)
	}
	resumed, err := s.load()
	if err != nil {
		return nil, err
	}
	if !resumed {
		if err := prepareSessionDir(spec.Dir); err != nil {
			return nil, err
		}
	} else if err := os.MkdirAll(spec.Dir, 0o700); err != nil {
		return nil, fmt.Errorf("memory: session folder: %w", err)
	}
	root, err := os.OpenRoot(spec.Dir)
	if err != nil {
		return nil, fmt.Errorf("memory: session folder: %w", err)
	}
	s.root = root
	if resumed {
		_, cerr := s.Commit(ctx, "resume")
		if cerr != nil && !errors.Is(cerr, ErrConflict) {
			_ = root.Close()
			return nil, cerr
		}
		// A rejected resume commit keeps the session usable, so that the
		// agent can ReadHead, redo the change and Resolve it.
		if err := s.Refresh(ctx); err != nil {
			_ = root.Close()
			return nil, err
		}
		return s, cerr
	}
	for _, m := range s.st.Mounts {
		if err := root.MkdirAll(m.Name, 0o700); err != nil {
			_ = root.Close()
			return nil, fmt.Errorf("memory: session folder: %w", err)
		}
		if err := s.checkout(ctx, m); err != nil {
			_ = root.Close()
			return nil, err
		}
	}
	if err := s.save(); err != nil {
		_ = root.Close()
		return nil, err
	}
	return s, nil
}

// OpenSession opens a session against the store; see [OpenSession]. The
// spec's MaxFileBytes and Index default to the store's settings.
func (s *Store) OpenSession(ctx context.Context, spec SessionSpec) (*Session, error) {
	if spec.MaxFileBytes == 0 {
		spec.MaxFileBytes = s.limits.NoteBytes
	}
	if spec.Index == (RenderOptions{}) {
		spec.Index = s.render
	}
	return OpenSession(ctx, s, spec)
}

func checkSpec(spec *SessionSpec) error {
	if spec.ID == "" || len(spec.ID) > 128 || spec.ID[0] == '.' {
		return fmt.Errorf("%w: session ID %q", ErrInvalidOption, spec.ID)
	}
	for _, c := range spec.ID {
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '.', c == '_', c == '-':
		default:
			return fmt.Errorf("%w: session ID %q", ErrInvalidOption, spec.ID)
		}
	}
	if len(spec.Mounts) == 0 {
		return fmt.Errorf("%w: no mounts", ErrInvalidOption)
	}
	if spec.Dir != "" && spec.StateDir == "" {
		return fmt.Errorf("%w: a session folder needs a StateDir", ErrInvalidOption)
	}
	names := map[string]bool{}
	scopes := map[string]bool{}
	spec.Mounts = slices.Clone(spec.Mounts)
	for i := range spec.Mounts {
		m := &spec.Mounts[i]
		if err := m.Scope.Validate(); err != nil {
			return err
		}
		if m.Name == "" {
			m.Name = strings.Join(m.Scope, ".")
		}
		if !validSegment(m.Name) {
			return fmt.Errorf("%w: mount name %q", ErrInvalidOption, m.Name)
		}
		if names[m.Name] || scopes[m.Scope.String()] {
			return fmt.Errorf("%w: mount %q twice", ErrInvalidOption, m.Name)
		}
		names[m.Name] = true
		scopes[m.Scope.String()] = true
	}
	return nil
}

func prepareSessionDir(dir string) error {
	ents, err := os.ReadDir(dir)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("memory: session folder: %w", err)
		}
		return nil
	case err != nil:
		return fmt.Errorf("memory: session folder: %w", err)
	case len(ents) > 0:
		return fmt.Errorf("%w: session folder is not empty", ErrInvalidOption)
	}
	return nil
}

func (s *Session) statePath() string { return filepath.Join(s.spec.StateDir, s.spec.ID+".json") }

// load reads the state file; it reports whether the session is resumed.
func (s *Session) load() (bool, error) {
	data, err := os.ReadFile(s.statePath())
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("memory: session state: %w", err)
	}
	var st sessionState
	if err := json.Unmarshal(data, &st); err != nil || st.V != 1 || st.ID != s.spec.ID {
		return false, fmt.Errorf("%w: session state file is damaged", ErrCorrupt)
	}
	if st.Dir != s.spec.Dir || len(st.Mounts) != len(s.st.Mounts) {
		return false, fmt.Errorf("%w: session %s was opened with a different folder or mounts", ErrInvalidOption, s.spec.ID)
	}
	for i, m := range st.Mounts {
		want := s.st.Mounts[i]
		if m.Scope != want.Scope || m.Name != want.Name || m.Write != want.Write {
			return false, fmt.Errorf("%w: session %s was opened with different mounts", ErrInvalidOption, s.spec.ID)
		}
		m.scope = want.scope
		if m.Files == nil {
			m.Files = map[string]fileRec{}
		}
	}
	if _, err := os.Stat(s.spec.Dir); errors.Is(err, fs.ErrNotExist) {
		return false, nil // the folder is gone: start over
	} else if err != nil {
		return false, fmt.Errorf("memory: session folder: %w", err)
	}
	s.st = st
	return true, nil
}

func (s *Session) save() error {
	if s.spec.Dir == "" {
		return nil
	}
	data, err := json.Marshal(&s.st)
	if err != nil {
		return fmt.Errorf("memory: session state: %w", err)
	}
	if err := fsguard.WriteFileSync(s.statePath(), data, 0o600); err != nil {
		return fmt.Errorf("memory: session state: %w", err)
	}
	return nil
}

func (s *Session) mount(scope Scope) (*mountState, error) {
	k := scope.String()
	for _, m := range s.st.Mounts {
		if m.Scope == k {
			return m, nil
		}
	}
	return nil, fmt.Errorf("%w: %s is not mounted", ErrInvalidScope, k)
}

// ID returns the session ID.
func (s *Session) ID() string { return s.spec.ID }

// Path returns the folder of a mounted scope, or "" in API-only mode or for
// a scope that is not mounted.
func (s *Session) Path(scope Scope) string {
	m, err := s.mount(scope)
	if err != nil || s.spec.Dir == "" {
		return ""
	}
	return filepath.Join(s.spec.Dir, m.Name)
}

// Base returns the revision a mounted scope was last synchronized with.
func (s *Session) Base(scope Scope) string {
	m, err := s.mount(scope)
	if err != nil {
		return ""
	}
	return m.Base
}

func cleanRel(p string) error {
	if p == "" || path.Clean(p) != p || strings.HasPrefix(p, "/") || strings.HasPrefix(p, "../") || p == ".." {
		return fmt.Errorf("%w: %q", ErrForbiddenPath, p)
	}
	return nil
}

// Read returns a file of a mounted scope as the session sees it, including
// uncommitted changes. A missing file returns an error wrapping
// [ErrNotFound].
func (s *Session) Read(scope Scope, p string) (*Note, error) {
	m, err := s.mount(scope)
	if err != nil {
		return nil, err
	}
	if err := cleanRel(p); err != nil {
		return nil, err
	}
	var data []byte
	if s.root == nil {
		if o, ok := m.overlay[p]; ok {
			if o == nil {
				return nil, fmt.Errorf("%w: %q", ErrNotFound, p)
			}
			data = *o
		} else if d, ok := m.data[p]; ok {
			data = d
		} else {
			return nil, fmt.Errorf("%w: %q", ErrNotFound, p)
		}
	} else {
		d, err := s.root.ReadFile(path.Join(m.Name, p))
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Errorf("%w: %q", ErrNotFound, p)
		}
		if err != nil {
			return nil, fmt.Errorf("memory: %w", err)
		}
		data = d
	}
	return ParseNote(p, data)
}

// Write writes a note (n.Marshal()) at n.Path in a mounted scope. It
// returns an error wrapping [ErrReadOnly] for a read-only mount. Content is
// validated only on commit.
func (s *Session) Write(scope Scope, n *Note) error {
	m, err := s.mount(scope)
	if err != nil {
		return err
	}
	if !m.Write {
		return fmt.Errorf("%w: %s", ErrReadOnly, m.Scope)
	}
	if err := cleanRel(n.Path); err != nil {
		return err
	}
	data := n.Marshal()
	if s.root == nil {
		if m.overlay == nil {
			m.overlay = map[string]*[]byte{}
		}
		m.overlay[n.Path] = &data
		return nil
	}
	return s.writeFile(m, n.Path, data, 0o600)
}

// Delete removes a file from a mounted scope. Deleting a missing file
// succeeds.
func (s *Session) Delete(scope Scope, p string) error {
	m, err := s.mount(scope)
	if err != nil {
		return err
	}
	if !m.Write {
		return fmt.Errorf("%w: %s", ErrReadOnly, m.Scope)
	}
	if err := cleanRel(p); err != nil {
		return err
	}
	if s.root == nil {
		if m.overlay == nil {
			m.overlay = map[string]*[]byte{}
		}
		m.overlay[p] = nil
		return nil
	}
	if err := s.root.Remove(path.Join(m.Name, p)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("memory: %w", err)
	}
	return nil
}

func (s *Session) writeFile(m *mountState, p string, data []byte, perm os.FileMode) error {
	full := path.Join(m.Name, p)
	if dir := path.Dir(full); dir != "." {
		if err := s.root.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("memory: %w", err)
		}
	}
	if err := s.root.Remove(full); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("memory: %w", err)
	}
	if err := s.root.WriteFile(full, data, perm); err != nil {
		return fmt.Errorf("memory: %w", err)
	}
	if err := s.root.Chmod(full, perm); err != nil {
		return fmt.Errorf("memory: %w", err)
	}
	return nil
}

func (s *Session) removeFile(m *mountState, p string) error {
	if err := s.root.Remove(path.Join(m.Name, p)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("memory: %w", err)
	}
	return nil
}

// checkoutTree is repo.Checkout followed by [checkTree].
func (s *Session) checkoutTree(ctx context.Context, scope Scope, rev string, have []string) (*Tree, error) {
	t, err := s.repo.Checkout(ctx, scope, rev, have)
	if err != nil {
		return nil, err
	}
	if err := checkTree(t); err != nil {
		return nil, err
	}
	return t, nil
}

// checkout loads a mount's head into the folder or memory.
func (s *Session) checkout(ctx context.Context, m *mountState) error {
	t, err := s.checkoutTree(ctx, m.scope, "", nil)
	if err != nil {
		return err
	}
	m.Base = t.Revision
	m.Files = map[string]fileRec{}
	if s.root == nil {
		m.data = map[string][]byte{}
		m.overlay = nil
	}
	perm := s.perm(m)
	for _, f := range t.Files {
		if f.Path == IndexFile {
			if s.root != nil && !s.spec.NoIndexFile {
				if err := s.writeFile(m, f.Path, f.Data, 0o400); err != nil {
					return err
				}
			}
			continue
		}
		m.Files[f.Path] = fileRec{Blob: f.Blob}
		if s.root == nil {
			m.data[f.Path] = f.Data
			continue
		}
		if err := s.writeFile(m, f.Path, f.Data, perm); err != nil {
			return err
		}
	}
	return s.writeIndex(m, t)
}

func (s *Session) perm(m *mountState) os.FileMode {
	if m.Write {
		return 0o600
	}
	return 0o400
}

// writeIndex writes the generated index file unless the tree has a stored
// one.
func (s *Session) writeIndex(m *mountState, t *Tree) error {
	if s.root == nil || s.spec.NoIndexFile {
		return nil
	}
	for _, f := range t.Files {
		if f.Path == IndexFile {
			return nil
		}
	}
	sub, err := s.root.OpenRoot(m.Name)
	if err != nil {
		return fmt.Errorf("memory: %w", err)
	}
	ix, err := BuildIndex(sub.FS())
	_ = sub.Close()
	if err != nil {
		return err
	}
	return s.writeFile(m, IndexFile, []byte(Render(ix, s.spec.Index)), 0o400)
}

type scanned struct {
	blob string
	data []byte
}

// scan reads a mount's folder: path → content. Hidden files and
// directories, harness configuration and index files are skipped.
func (s *Session) scan(m *mountState) (map[string]scanned, error) {
	out := map[string]scanned{}
	if s.root == nil {
		for p, rec := range m.Files {
			if rec.Blob != "" {
				out[p] = scanned{blob: rec.Blob, data: m.data[p]}
			}
		}
		for p, o := range m.overlay {
			if o == nil {
				delete(out, p)
				continue
			}
			out[p] = scanned{blob: hexOf(hashOf(*o)), data: *o}
		}
		return out, nil
	}
	sub, err := s.root.OpenRoot(m.Name)
	if err != nil {
		return nil, fmt.Errorf("memory: %w", err)
	}
	defer func() { _ = sub.Close() }()
	err = fs.WalkDir(sub.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == "." {
			return nil
		}
		if strings.HasPrefix(d.Name(), ".") || harnessPath(p) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if d.Name() == IndexFile {
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return pathErr(p, "symbolic link")
		}
		if !d.Type().IsRegular() {
			return pathErr(p, "not a regular file")
		}
		info, err := d.Info()
		if err != nil {
			return fmt.Errorf("memory: %w", err)
		}
		if info.Mode().Perm()&0o111 != 0 {
			return pathErr(p, "executable file")
		}
		if info.Size() > s.limit {
			return fmt.Errorf("%w: %q is %d bytes, limit %d", ErrTooLarge, p, info.Size(), s.limit)
		}
		data, err := sub.ReadFile(p)
		if err != nil {
			return fmt.Errorf("memory: %w", err)
		}
		out[p] = scanned{blob: hexOf(hashOf(data)), data: data}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("memory: scan session folder: %w", err)
	}
	return out, nil
}

// skippedFile returns the first file in a writable mount's folder that
// scan skips (hidden files and harness configuration), or "".
func (s *Session) skippedFile(m *mountState) (string, error) {
	if s.root == nil || !m.Write {
		return "", nil
	}
	sub, err := s.root.OpenRoot(m.Name)
	if err != nil {
		return "", fmt.Errorf("memory: %w", err)
	}
	defer func() { _ = sub.Close() }()
	found := ""
	err = fs.WalkDir(sub.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		skipped := strings.HasPrefix(d.Name(), ".") || harnessPath(p) || hiddenDir(p)
		if p == "." || d.IsDir() || !skipped {
			return nil
		}
		if rec, ok := m.Files[p]; ok {
			// Checked out from the collection (such as policy files).
			if data, err := sub.ReadFile(p); err == nil && hexOf(hashOf(data)) == rec.Blob {
				return nil
			}
		}
		found = p
		return fs.SkipAll
	})
	if err != nil {
		return "", fmt.Errorf("memory: scan session folder: %w", err)
	}
	return found, nil
}

// hiddenDir reports whether a directory above p is hidden.
func hiddenDir(p string) bool {
	dir, _ := path.Split(p)
	for seg := range strings.SplitSeq(strings.TrimSuffix(dir, "/"), "/") {
		if strings.HasPrefix(seg, ".") {
			return true
		}
	}
	return false
}

// checkTree validates a tree from the repository before the session
// writes it: paths must be clean, relative, not hidden (except below
// [PolicyDir]) and not harness configuration, and content must match its
// hash. A remote repository cannot write outside the mount this way.
func checkTree(t *Tree) error {
	for i := range t.Files {
		f := &t.Files[i]
		if err := cleanRel(f.Path); err != nil {
			return fmt.Errorf("%w: checkout path %q", ErrCorrupt, f.Path)
		}
		if harnessPath(f.Path) || (hiddenDir(f.Path) || strings.HasPrefix(path.Base(f.Path), ".")) && !strings.HasPrefix(f.Path, PolicyDir+"/") {
			return fmt.Errorf("%w: checkout path %q", ErrCorrupt, f.Path)
		}
		if f.Data != nil && hexOf(hashOf(f.Data)) != f.Blob {
			return fmt.Errorf("%w: checkout content of %q does not match its hash", ErrCorrupt, f.Path)
		}
	}
	return nil
}

// changes compares a scan with the synchronized state.
func changes(m *mountState, sc map[string]scanned) []Change {
	var out []Change
	for _, p := range slices.Sorted(maps.Keys(sc)) {
		f := sc[p]
		rec := m.Files[p]
		if rec.Blob == f.blob {
			continue
		}
		out = append(out, Change{Op: OpPut, Path: p, Data: f.data, Base: rec.changeBase()})
	}
	for _, p := range slices.Sorted(maps.Keys(m.Files)) {
		rec := m.Files[p]
		if _, ok := sc[p]; ok || rec.Blob == "" {
			continue
		}
		out = append(out, Change{Op: OpDelete, Path: p, Base: rec.changeBase()})
	}
	return out
}

// changeBase is the version a change to the file was made from: the one the
// session read before the file changed on main meanwhile, otherwise what the
// session checked out ([Absent] for a new file). Sending it with every change
// lets a store with [WithRejectStale] check exactly, even when maintenance has
// removed the session's base revision; without it, it feeds the merge.
func (r fileRec) changeBase() string {
	switch {
	case r.MergeBase != "":
		return r.MergeBase
	case r.Blob != "":
		return r.Blob
	default:
		return Absent
	}
}

// Commit commits each writable mount's changes, each based on the version of
// its file the session read, and then brings the session up to date with the
// result: files the session did not change since the scan are updated and the
// index file is regenerated. Files changed while the commit ran are left
// alone and committed next time.
//
// With [WithRejectStale], when a file changed in the collection since the
// session read it, that mount's commit is rejected as a whole with an error
// wrapping [ErrConflict] (a [*ConflictError] with the current versions):
// nothing of it is written and the session's files are left as they are. Read
// the current version with [Session.ReadHead], redo the change in the file,
// call [Session.Resolve] for it and commit again. Without it, such changes
// are merged onto the head.
//
// It returns one [Result] per mount that had changes. On an error the
// results of the mounts committed before it are returned with it; nothing is
// lost, and the next Commit retries. Errors are those of [Store.Commit],
// plus [ErrForbiddenPath] for a symbolic link, special or executable file
// in the folder and [ErrTooLarge] for a file over MaxFileBytes.
func (s *Session) Commit(ctx context.Context, reason string) ([]Result, error) {
	var out []Result
	for _, m := range s.st.Mounts {
		if !m.Write {
			continue
		}
		var last *Result
		for range 2 {
			sc, err := s.scan(m)
			if err != nil {
				return out, err
			}
			ch := changes(m, sc)
			if len(ch) == 0 {
				break
			}
			meta := Meta{Key: s.spec.ID + "/" + strconv.Itoa(s.st.Counter), Session: s.spec.ID, Author: s.spec.Author, Reason: reason}
			crashed := s.st.Pending
			if s.root != nil {
				s.st.Pending = newPending(m, meta.Key, ch)
				if err := s.save(); err != nil {
					return out, err
				}
			}
			res, err := s.repo.Commit(ctx, m.scope, m.Base, ch, meta)
			if err != nil {
				return out, err
			}
			s.st.Pending = nil
			s.st.Counter++
			if err := s.save(); err != nil {
				return out, err
			}
			if res.Replayed {
				// A previous run committed this key and crashed before
				// recording it. When its record says what it contained,
				// move to that revision as if it had just been committed
				// (keeping any change made since); otherwise commit what
				// is left on top of it.
				if s.root != nil && crashed != nil && crashed.Key == meta.Key && crashed.Scope == m.Scope {
					if err := s.sync(ctx, m, res.Revision, committedScan(m, sc, crashed), false); err != nil {
						return out, err
					}
					last = res
				}
				continue
			}
			if err := s.sync(ctx, m, res.Revision, sc, false); err != nil {
				return out, err
			}
			last = res
			break
		}
		if last != nil {
			out = append(out, *last)
		}
	}
	return out, nil
}

// Refresh brings every mount up to its current head without committing:
// files the session has not changed are updated, changed ones are left
// alone, and the next commit rejects them with [ErrConflict] when they also
// changed in the collection (see [Session.Resolve]). Read-only mounts are
// restored completely.
func (s *Session) Refresh(ctx context.Context) error {
	for _, m := range s.st.Mounts {
		sc, err := s.scan(m)
		if err != nil {
			return err
		}
		if err := s.sync(ctx, m, "", sc, true); err != nil {
			return err
		}
	}
	return nil
}

// ReadHead returns a file of a mounted scope as it is in the collection's
// current head, not the session's copy of it: the version to redo a change
// against after [ErrConflict]. A file that does not exist returns an error
// wrapping [ErrNotFound].
func (s *Session) ReadHead(ctx context.Context, scope Scope, p string) (*Note, error) {
	m, err := s.mount(scope)
	if err != nil {
		return nil, err
	}
	if err := cleanRel(p); err != nil {
		return nil, err
	}
	t, err := s.checkoutTree(ctx, m.scope, "", nil)
	if err != nil {
		return nil, err
	}
	for i := range t.Files {
		if t.Files[i].Path == p {
			n, err := ParseNote(p, t.Files[i].Data)
			if err == nil {
				m.setHead(p, t.Files[i].Blob)
				err = s.save()
			}
			return n, err
		}
	}
	m.setHead(p, Absent)
	if err := s.save(); err != nil {
		return nil, err
	}
	return nil, fmt.Errorf("%w: %q", ErrNotFound, p)
}

func (m *mountState) setHead(p, v string) {
	if m.Heads == nil {
		m.Heads = map[string]string{}
	}
	m.Heads[p] = v
}

// Resolve tells the session that the files at paths in a mounted scope were
// reconciled with the collection's current head, usually after
// [ErrConflict]: their content in the session is now based on the head's
// version, so the next [Session.Commit] replaces it, unless it changed again
// in the meantime (then that conflicts again). When the file was read with
// [Session.ReadHead], its content is based on the version that call
// returned, so a change that landed between ReadHead and Resolve is not
// overwritten but conflicts on the next commit. Files without local changes
// are just brought up to date. It returns an error wrapping [ErrReadOnly]
// for a read-only mount.
func (s *Session) Resolve(ctx context.Context, scope Scope, paths ...string) error {
	m, err := s.mount(scope)
	if err != nil {
		return err
	}
	if !m.Write {
		return fmt.Errorf("%w: %s", ErrReadOnly, m.Scope)
	}
	for _, p := range paths {
		if err := cleanRel(p); err != nil {
			return err
		}
	}
	sc, err := s.scan(m)
	if err != nil {
		return err
	}
	if err := s.sync(ctx, m, "", sc, true); err != nil {
		return err
	}
	for _, p := range paths {
		rec, ok := m.Files[p]
		switch {
		case !ok:
		case rec.Blob == "":
			// The head no longer has the file. When ReadHead returned a
			// version of it, stay based on that one, so that the next commit
			// conflicts instead of re-creating a note deleted since.
			if v, ok := m.Heads[p]; ok && v != Absent {
				m.Files[p] = fileRec{MergeBase: v}
			} else {
				delete(m.Files, p)
			}
		default:
			rec.MergeBase = ""
			if v, ok := m.Heads[p]; ok && v != rec.Blob {
				rec.MergeBase = v // the head moved after ReadHead: stay based on what was read
			}
			m.Files[p] = rec
		}
		delete(m.Heads, p)
	}
	return s.save()
}

// sync moves a mount to revision rev ("" for the head). sc is the scan the
// session's state is compared with: files whose content still equals the
// scan are brought up to date; others are kept, with their merge base
// recorded. When refresh is set, sc is the current content rather than what
// was committed.
func (s *Session) sync(ctx context.Context, m *mountState, rev string, sc map[string]scanned, refresh bool) error {
	have := make([]string, 0, len(sc))
	for _, f := range sc {
		have = append(have, f.blob)
	}
	if s.root == nil {
		for _, d := range m.data {
			have = append(have, hexOf(hashOf(d)))
		}
	}
	t, err := s.checkoutTree(ctx, m.scope, rev, have)
	if err != nil {
		return err
	}
	tree := map[string]TreeFile{}
	for _, f := range t.Files {
		if f.Path != IndexFile {
			tree[f.Path] = f
		}
	}
	if s.root == nil {
		return s.syncMemory(m, t, tree, sc, refresh)
	}
	paths := map[string]bool{}
	for p := range tree {
		paths[p] = true
	}
	for p := range m.Files {
		paths[p] = true
	}
	for p := range sc {
		paths[p] = true
	}
	perm := s.perm(m)
	for _, p := range slices.Sorted(maps.Keys(paths)) {
		expected := sc[p].blob
		if refresh || !m.Write {
			expected = m.Files[p].Blob
		}
		now, err := s.diskBlob(m, p)
		if err != nil {
			return err
		}
		tf, inTree := tree[p]
		if now == expected || !m.Write {
			if inTree {
				if now != tf.Blob {
					data, err := s.treeData(ctx, m, t, tf, sc)
					if err != nil {
						return err
					}
					if err := s.writeFile(m, p, data, perm); err != nil {
						return err
					}
				}
				m.Files[p] = fileRec{Blob: tf.Blob}
			} else {
				if now != "" {
					if err := s.removeFile(m, p); err != nil {
						return err
					}
				}
				delete(m.Files, p)
			}
			continue
		}
		// Changed since the scan (or, for Refresh, since the last sync):
		// keep the file and remember what it was made from.
		mb := m.Files[p].MergeBase
		if mb == "" {
			mb = expected
			if refresh {
				mb = m.Files[p].Blob
			}
			if mb == "" {
				mb = Absent
			}
		}
		rec := fileRec{MergeBase: mb}
		if inTree {
			rec.Blob = tf.Blob
		}
		if rec.Blob == mb || (rec.Blob == "" && mb == Absent) {
			rec.MergeBase = ""
		}
		if rec.Blob == "" && rec.MergeBase == "" {
			delete(m.Files, p)
			continue
		}
		m.Files[p] = rec
	}
	if err := s.writeIndexFrom(ctx, m, t); err != nil {
		return err
	}
	m.Base = t.Revision
	return s.save()
}

func (s *Session) writeIndexFrom(ctx context.Context, m *mountState, t *Tree) error {
	for _, f := range t.Files {
		if f.Path == IndexFile && !s.spec.NoIndexFile {
			data := f.Data
			if data == nil {
				if cur, err := s.root.ReadFile(path.Join(m.Name, IndexFile)); err == nil && hexOf(hashOf(cur)) == f.Blob {
					return nil
				}
				full, err := s.checkoutTree(ctx, m.scope, t.Revision, nil)
				if err != nil {
					return err
				}
				for _, ff := range full.Files {
					if ff.Path == IndexFile {
						data = ff.Data
					}
				}
			}
			return s.writeFile(m, IndexFile, data, 0o400)
		}
	}
	return s.writeIndex(m, t)
}

func (s *Session) treeData(ctx context.Context, m *mountState, t *Tree, tf TreeFile, sc map[string]scanned) ([]byte, error) {
	if tf.Data != nil || tf.Size == 0 {
		return tf.Data, nil
	}
	for _, f := range sc {
		if f.blob == tf.Blob && f.data != nil {
			return f.data, nil
		}
	}
	for p, rec := range m.Files {
		if rec.Blob == tf.Blob {
			if d, err := s.root.ReadFile(path.Join(m.Name, p)); err == nil && hexOf(hashOf(d)) == tf.Blob {
				return d, nil
			}
		}
	}
	full, err := s.checkoutTree(ctx, m.scope, t.Revision, nil)
	if err != nil {
		return nil, err
	}
	for _, f := range full.Files {
		if f.Blob == tf.Blob {
			return f.Data, nil
		}
	}
	return nil, fmt.Errorf("%w: content %s missing from checkout", ErrNotFound, tf.Blob)
}

func (s *Session) diskBlob(m *mountState, p string) (string, error) {
	full := path.Join(m.Name, p)
	info, err := s.root.Lstat(full)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("memory: %w", err)
	}
	if !info.Mode().IsRegular() {
		return "x", nil // never equal to a hash: treated as changed
	}
	data, err := s.root.ReadFile(full)
	if err != nil {
		return "", fmt.Errorf("memory: %w", err)
	}
	return hexOf(hashOf(data)), nil
}

// syncMemory is sync for API-only sessions. After a commit, the overlay
// was committed and is dropped; on Refresh it is kept, and each changed
// path remembers the content it was made from as its merge base.
func (s *Session) syncMemory(m *mountState, t *Tree, tree map[string]TreeFile, sc map[string]scanned, refresh bool) error {
	old, oldFiles := m.data, m.Files
	m.data = map[string][]byte{}
	m.Files = map[string]fileRec{}
	byBlob := map[string][]byte{}
	for _, d := range old {
		byBlob[hexOf(hashOf(d))] = d
	}
	for _, f := range sc {
		byBlob[f.blob] = f.data
	}
	for p, f := range tree {
		data := f.Data
		if data == nil {
			data = byBlob[f.Blob]
		}
		m.data[p] = data
		m.Files[p] = fileRec{Blob: f.Blob}
	}
	if !refresh {
		m.overlay = nil
		m.Base = t.Revision
		return nil
	}
	for p, o := range m.overlay {
		rec := m.Files[p]
		if (o != nil && hexOf(hashOf(*o)) == rec.Blob) || (o == nil && rec.Blob == "") {
			delete(m.overlay, p) // the head already has this change
			continue
		}
		mb := oldFiles[p].MergeBase
		if mb == "" {
			mb = oldFiles[p].Blob
		}
		if mb == "" {
			mb = Absent
		}
		if rec.Blob != mb && (rec.Blob != "" || mb != Absent) {
			rec.MergeBase = mb
			m.Files[p] = rec
		}
	}
	m.Base = t.Revision
	return nil
}

// Close commits what is left and ends the session. With a folder, the folder
// and state file are removed only when everything was committed; otherwise
// Close returns an error wrapping [ErrUncommitted] (or the commit's error)
// and keeps both, so that re-opening the session resumes it. Files a commit
// never takes (hidden files such as ".scratch.md", harness configuration)
// also make Close fail with [ErrUncommitted] instead of being deleted with
// the folder: remove them first, or remove the folder yourself.
func (s *Session) Close(ctx context.Context) error {
	if _, err := s.Commit(ctx, "close"); err != nil {
		return err
	}
	if s.root == nil {
		return nil
	}
	for _, m := range s.st.Mounts {
		if !m.Write {
			continue
		}
		sc, err := s.scan(m)
		if err != nil {
			return err
		}
		if len(changes(m, sc)) > 0 {
			return fmt.Errorf("%w: %s", ErrUncommitted, m.Scope)
		}
	}
	for _, m := range s.st.Mounts {
		if p, err := s.skippedFile(m); err != nil {
			return err
		} else if p != "" {
			return fmt.Errorf("%w: %s: %q is not committed (hidden and harness files never are); remove it to close", ErrUncommitted, m.Scope, p)
		}
	}
	_ = s.root.Close()
	if err := os.RemoveAll(s.spec.Dir); err != nil {
		return fmt.Errorf("memory: remove session folder: %w", err)
	}
	if err := os.Remove(s.statePath()); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("memory: remove session state: %w", err)
	}
	return nil
}
