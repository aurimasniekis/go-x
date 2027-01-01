package ca

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/aurimasniekis/go-x/fsguard"
)

const (
	dirLock   = "lock"
	dirSuffix = ".ca.json"
)

// Dir is a [Store] in a private directory, one file per domain. It holds an
// exclusive lock on the directory until [Dir.Close], so one process owns it;
// Managers in that process may share it. Files are replaced atomically and
// synced. Create it with [NewDir]. A Dir is safe for concurrent use.
type Dir struct {
	path string

	mu     sync.Mutex
	lock   *fsguard.Lock
	closed bool
}

type dirFile struct {
	Version int64  `json:"version"`
	Doc     []byte `json:"doc"`
}

// NewDir opens path, creating it with mode 0700 if it does not exist, and
// locks it. Local file I/O only, so it takes no context.
//
// It returns fsguard.ErrNotPrivate for a directory others can read,
// fsguard.ErrLocked if another process has it open, and fsguard.ErrUnsupported
// on platforms without file locks. It does not check for network filesystems
// (see fsguard.CheckLocal).
func NewDir(path string) (*Dir, error) {
	if err := fsguard.PrepareDir(path); err != nil {
		return nil, fmt.Errorf("ca: open store: %w", err)
	}
	lock, err := fsguard.AcquireLock(filepath.Join(path, dirLock))
	if err != nil {
		return nil, fmt.Errorf("ca: lock store: %w", err)
	}
	return &Dir{path: path, lock: lock}, nil
}

// Close releases the lock. Every later call fails with fs.ErrClosed. A
// second Close does nothing.
func (s *Dir) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	if err := s.lock.Close(); err != nil {
		return fmt.Errorf("ca: close store: %w", err)
	}
	return nil
}

func (s *Dir) file(domain string) (string, error) {
	if err := checkDomain(domain); err != nil {
		return "", err
	}
	// Hex keeps any domain a safe file name, also without case sensitivity.
	return filepath.Join(s.path, hex.EncodeToString([]byte(domain))+dirSuffix), nil
}

// read returns the file of a domain; a missing file is the zero dirFile.
// s.mu must be held.
func (s *Dir) read(ctx context.Context, name string) (dirFile, error) {
	var f dirFile
	if err := ctx.Err(); err != nil {
		return f, fmt.Errorf("ca: store: %w", err)
	}
	if s.closed {
		return f, fmt.Errorf("ca: store: %w", fs.ErrClosed)
	}
	raw, err := os.ReadFile(name)
	if errors.Is(err, fs.ErrNotExist) {
		return f, nil
	}
	if err != nil {
		return f, fmt.Errorf("ca: read store: %w", err)
	}
	if err := json.Unmarshal(raw, &f); err != nil || f.Version < 1 {
		return dirFile{}, fmt.Errorf("%w: %s", ErrCorrupt, filepath.Base(name))
	}
	return f, nil
}

// Load implements [Store].
func (s *Dir) Load(ctx context.Context, domain string) ([]byte, int64, error) {
	name, err := s.file(domain)
	if err != nil {
		return nil, 0, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.read(ctx, name)
	if err != nil {
		return nil, 0, err
	}
	return f.Doc, f.Version, nil
}

// Save implements [Store]. An error after the file was renamed into place,
// from syncing the directory, leaves the new document stored.
func (s *Dir) Save(ctx context.Context, domain string, doc []byte, have int64) error {
	name, err := s.file(domain)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	f, err := s.read(ctx, name)
	if err != nil {
		return err
	}
	if f.Version != have {
		return ErrConflict
	}
	raw, err := json.Marshal(dirFile{Version: have + 1, Doc: doc})
	if err != nil {
		return fmt.Errorf("ca: encode: %w", err)
	}
	if err := fsguard.WriteFileSync(name, raw, 0o600); err != nil {
		return fmt.Errorf("ca: write store: %w", err)
	}
	return nil
}

// Domains implements [Store], in sorted order. Other files in the directory
// are ignored.
func (s *Dir) Domains(ctx context.Context) ([]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("ca: store: %w", err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, fmt.Errorf("ca: store: %w", fs.ErrClosed)
	}
	entries, err := os.ReadDir(s.path)
	if err != nil {
		return nil, fmt.Errorf("ca: list store: %w", err)
	}
	var out []string
	for _, e := range entries {
		encoded, ok := strings.CutSuffix(e.Name(), dirSuffix)
		if !ok {
			continue
		}
		domain, err := hex.DecodeString(encoded)
		if err != nil || checkDomain(string(domain)) != nil {
			continue
		}
		out = append(out, string(domain))
	}
	slices.Sort(out)
	return out, nil
}
