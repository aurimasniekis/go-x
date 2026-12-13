package disttest

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/aurimasniekis/go-x/claude/dist"
)

// Platform is the release platform the fake serves and Manager installs.
const Platform = "linux-x64"

// basePath is the release base's path on the fake server.
const basePath = "/claude-code-releases"

// Server is a fake release host.
type Server struct {
	srv *httptest.Server

	mu        sync.Mutex
	pointers  map[string]string
	manifests map[string][]byte
	binaries  map[string][]byte
	hold      chan struct{}
	// holdOnly limits Hold to these versions (empty: every version).
	holdOnly map[string]bool

	// BinaryHits counts binary downloads.
	BinaryHits atomic.Int32
}

// New starts a fake release host, closed with the test.
func New(tb testing.TB) *Server {
	tb.Helper()
	s := Start()
	tb.Cleanup(s.Close)
	return s
}

// Start starts a fake release host that the caller closes with [Server.Close]. Tests use [New]; Start is for code
// that has no *testing.T, such as an Example.
func Start() *Server {
	s := &Server{pointers: map[string]string{}, manifests: map[string][]byte{}, binaries: map[string][]byte{}}
	s.srv = httptest.NewUnstartedServer(http.HandlerFunc(s.serve))
	s.srv.Config.ErrorLog = slog.NewLogLogger(slog.DiscardHandler, slog.LevelError) // handshakes cut short by a closing test
	s.srv.StartTLS()
	return s
}

// Close releases held downloads and shuts the host down. It is safe to call more than once.
func (s *Server) Close() {
	s.Release()
	s.srv.Close()
}

// BaseURL is the release base on the fake host.
func (s *Server) BaseURL() string { return s.srv.URL + basePath }

// Client trusts the fake host's certificate.
func (s *Server) Client() *http.Client { return s.srv.Client() }

// Add publishes version with body as its linux-x64 binary and a matching manifest.
func (s *Server) Add(version string, body []byte) {
	sum := sha256.Sum256(body)
	raw, _ := json.Marshal(map[string]any{
		"version": version,
		"platforms": map[string]any{
			Platform: map[string]any{"binary": dist.BinaryName, "checksum": hex.EncodeToString(sum[:]), "size": len(body)},
		},
	})
	s.mu.Lock()
	defer s.mu.Unlock()
	s.manifests[version], s.binaries[version] = raw, body
}

// SetBinary replaces the bytes served for version's binary without touching its manifest, so the download no longer
// matches the manifest (a tampered binary). Add must have been called for version.
func (s *Server) SetBinary(version string, body []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.binaries[version] = body
}

// SetManifest replaces the manifest served for version with raw (a tampered or malformed manifest).
func (s *Server) SetManifest(version string, raw []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.manifests[version] = raw
}

// Manifest returns the manifest currently served for version.
func (s *Server) Manifest(version string) []byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]byte(nil), s.manifests[version]...)
}

// SetPointer points channel at version.
func (s *Server) SetPointer(channel, version string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.pointers[channel] = version
}

// Hold makes binary downloads of versions (every version when none is given) wait until Release (or the request ends).
func (s *Server) Hold(versions ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.hold == nil {
		s.hold = make(chan struct{})
	}
	s.holdOnly = map[string]bool{}
	for _, v := range versions {
		s.holdOnly[v] = true
	}
}

// Release lets held binary downloads go on.
func (s *Server) Release() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.hold != nil {
		close(s.hold)
		s.hold = nil
	}
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	rest, ok := strings.CutPrefix(r.URL.Path, basePath+"/")
	if !ok {
		http.NotFound(w, r)
		return
	}
	parts := strings.Split(rest, "/")
	s.mu.Lock()
	var body []byte
	var found bool
	var hold chan struct{}
	switch {
	case len(parts) == 1:
		var v string
		v, found = s.pointers[parts[0]]
		body = []byte(v + "\n")
	case len(parts) == 2 && parts[1] == "manifest.json":
		body, found = s.manifests[parts[0]]
	case len(parts) == 3 && parts[1] == Platform && parts[2] == dist.BinaryName:
		body, found = s.binaries[parts[0]]
		if len(s.holdOnly) == 0 || s.holdOnly[parts[0]] {
			hold = s.hold
		}
		s.BinaryHits.Add(1)
	}
	s.mu.Unlock()
	if !found {
		http.NotFound(w, r)
		return
	}
	if hold != nil {
		select {
		case <-hold:
		case <-r.Context().Done():
			return
		}
	}
	_, _ = w.Write(body)
}

// Manager opens a dist.Manager on dir against the fake host. opts follow the defaults (this host's base URL, platform
// and TLS client), so they can override them. The cache's read-only
// directories are made writable again when the test ends, so the temporary directory can be removed.
func (s *Server) Manager(tb testing.TB, dir string, opts ...dist.Option) *dist.Manager {
	tb.Helper()
	tb.Cleanup(func() { MakeWritable(dir) }) // runs after the manager's Close
	m, err := s.NewManager(dir, opts...)
	if err != nil {
		tb.Fatal(err)
	}
	tb.Cleanup(m.Close)
	return m
}

// NewManager is [Server.Manager] for code without a *testing.T: the caller closes the manager and calls MakeWritable
// on dir when done.
func (s *Server) NewManager(dir string, opts ...dist.Option) (*dist.Manager, error) {
	all := append([]dist.Option{dist.WithBaseURL(s.BaseURL()), dist.WithPlatform(Platform), dist.WithHTTPClient(s.Client())}, opts...)
	return dist.New(dir, all...)
}

// MakeWritable makes every directory under dir writable again (verified version directories are 0500).
func MakeWritable(dir string) {
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && d.IsDir() {
			_ = os.Chmod(p, 0o700) //nolint:gosec // test cleanup of a test's own cache
		}
		return nil
	})
}

// StubBinary is a stub "claude" executable that prints version like Claude Code's --version.
func StubBinary(version string) []byte {
	return []byte("#!/bin/sh\necho '" + version + " (Claude Code)'\n")
}
