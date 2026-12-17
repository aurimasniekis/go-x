package dist

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aurimasniekis/go-x/clock"
)

var (
	errCacheDir = errors.New("dist: unusable cache directory")
	errRedirect = errors.New("dist: refusing a redirect")
	errResponse = errors.New("dist: bad response")
)

// Defaults.
const (
	// DefaultKeep is how many of the newest versions GC keeps; protected versions are kept as well.
	DefaultKeep = 3
	// DefaultRefresh is how long a channel pointer is memoised and how often Run re-resolves.
	DefaultRefresh = 15 * time.Minute
	// DefaultDownloadTimeout bounds one version install (manifest and binary).
	DefaultDownloadTimeout = 15 * time.Minute

	// pointerTimeout bounds one channel pointer or manifest request.
	pointerTimeout = 30 * time.Second
	// maxPointerBytes and maxManifestBytes cap the small metadata responses (the pointer is "2.1.322\n", a manifest
	// about 2 KB).
	maxPointerBytes  = 64
	maxManifestBytes = 1 << 20
	// maxBinarySize rejects a manifest that announces an absurd size (2.1.322 linux-x64 is about 340 MB).
	maxBinarySize = 4 << 30

	memoFile     = "channels.json"
	verifiedFile = "verified.json"
	manifestFile = "manifest.json"
)

func validPlatform(p string) bool {
	switch p {
	case "linux-x64", "linux-arm64", "linux-x64-musl", "linux-arm64-musl", "darwin-x64", "darwin-arm64":
		return true
	}
	return false
}

// Installed is one verified cached version; it is also the content of <dir>/<version>/verified.json.
type Installed struct {
	// Version is the release version.
	Version Version `json:"version"`
	// Platform is the release platform key the binary is for.
	Platform string `json:"platform"`
	// SHA256 is the binary's hex SHA-256, as the manifest announced it.
	SHA256 string `json:"sha256"`
	// Size is the binary's size in bytes.
	Size int64 `json:"size"`
	// ManifestSHA256 is the hex SHA-256 of the manifest the install was verified against.
	ManifestSHA256 string `json:"manifest_sha256"`
	// FetchedAt is when the install was made.
	FetchedAt time.Time `json:"fetched_at"`
	// Path is the absolute path of the cached binary; it is not stored in verified.json.
	Path string `json:"-"`
}

// Request says what Acquire should resolve and hold.
type Request struct {
	// Target is a channel ([ChannelLatest], [ChannelStable]) or an exact X.Y.Z version. The empty string means
	// ChannelLatest.
	Target string
}

// Resolution is the version a launch should run.
type Resolution struct {
	// Requested is what was asked for: a channel or an exact version.
	Requested string
	// Target is the version Requested resolves to now; empty when a channel pointer could not be fetched.
	Target Version
	// Version and Path are what to run. They differ from Target only when the target is not cached yet (it is being
	// downloaded in the background) or the pointer was unavailable: the newest verified cached version runs instead.
	Version Version
	// Path is the absolute path of Version's binary.
	Path string
	// Fallback says why Version is not Target (one of the Fallback* reasons); empty when the target runs.
	Fallback string
}

// Fallback reasons: why a channel launch runs another version than the channel's target. A fallback is never newer
// than the target (or, with the pointer unavailable, than the last known target).
const (
	// FallbackLastTarget: the pointer is unavailable; the channel's last known target runs.
	FallbackLastTarget = "last_target"
	// FallbackPreviousTarget: the target is not cached yet; the channel's previous target runs while it downloads.
	FallbackPreviousTarget = "previous_target"
	// FallbackOlderCached: neither is cached; the newest cached version not newer than the (last known) target runs.
	FallbackOlderCached = "older_cached"
	// FallbackNewestCached: the pointer is unavailable and no target was ever known; the newest cached version runs.
	FallbackNewestCached = "newest_cached"
)

// IsFallback reports whether reason is one of the Fallback* reasons.
func IsFallback(reason string) bool {
	switch reason {
	case FallbackLastTarget, FallbackPreviousTarget, FallbackOlderCached, FallbackNewestCached:
		return true
	}
	return false
}

// Pending reports whether the run gets another version than the requested target.
func (r Resolution) Pending() bool { return r.Version != r.Target }

type memoEntry struct {
	Version string `json:"version"`
	// Previous is the channel's target before Version, the first fallback while Version downloads.
	Previous   string    `json:"previous,omitempty"`
	ResolvedAt time.Time `json:"resolved_at"`
}

// failure is a failed background install: how often in a row, and when it last failed.
type failure struct {
	n  int
	at time.Time
}

// chanCall is one shared channel pointer fetch.
type chanCall struct {
	done chan struct{}
	v    string
	err  error
}

type call struct {
	done chan struct{}
	inst Installed
	err  error
}

// Manager resolves, installs and garbage-collects cached Claude Code versions. Make one with [New]; it is safe for
// concurrent use.
type Manager struct {
	dir      string
	base     *url.URL
	platform string
	keep     int
	refresh  time.Duration
	timeout  time.Duration
	client   *http.Client
	log      *slog.Logger
	clk      clock.Clock
	onWait   func(ctx context.Context, what string) (done func())

	ctx    context.Context //nolint:containedctx // the manager's own lifecycle context for shared background work, never a caller's
	cancel context.CancelFunc
	wg     sync.WaitGroup

	mu       sync.Mutex
	memo     map[string]memoEntry
	inflight map[string]*call
	// hashed are the stat fingerprints of binaries this manager hashed itself (install, Verify), by version.
	hashed map[string]fingerprint
	// failed are the versions whose background install failed, for the backoff before the next one (see Prefetch).
	failed map[string]failure
	// chanFlight are the channel pointer fetches in progress, shared by concurrent callers.
	chanFlight map[string]*chanCall

	// gcMu serializes GC with the launch holds: Acquire registers a hold under it and GC reads the holds under it.
	gcMu sync.Mutex
	held map[string]int
	// holdLocks are the shared locks on hold files for the versions in held (not those still installing).
	holdLocks map[string]*holdLock

	// hashes counts full binary hashes (tests); afterHold, when set, runs right after Acquire took its hold (tests race
	// GC and removals there).
	hashes    atomic.Int64
	afterHold func(Resolution)
	// renameDir, when set, replaces os.Rename for version directories (tests simulate platforms that refuse to rename
	// a directory its owner cannot write).
	renameDir func(oldpath, newpath string) error
}

// New validates the options, creates the cache directory dir and loads the memoised channel pointers.
//
// dir must be absolute; it is created with mode 0700 when missing, and an existing one must be a real directory owned
// by the current user and writable by nobody else. New returns an error matching [ErrInvalidOption] for a relative
// dir, a bad option value or an unsupported platform, and a plain error when the directory is unusable.
func New(dir string, opts ...Option) (*Manager, error) {
	c := config{
		baseURL: DefaultBaseURL, keep: DefaultKeep, refresh: DefaultRefresh, downloadTimeout: DefaultDownloadTimeout,
		clk: clock.System(),
	}
	for _, opt := range opts {
		opt(&c)
	}
	if !filepath.IsAbs(dir) {
		return nil, fmt.Errorf("%w: cache directory must be absolute, got %q", ErrInvalidOption, dir)
	}
	base, err := parseBaseURL(c.baseURL)
	if err != nil {
		return nil, err
	}
	if c.platform == "" {
		if c.platform, err = Platform(); err != nil {
			return nil, err
		}
	}
	if !validPlatform(c.platform) {
		return nil, fmt.Errorf("%w: unsupported platform %q", ErrInvalidOption, c.platform)
	}
	if c.keep <= 0 || c.refresh <= 0 || c.downloadTimeout <= 0 {
		return nil, fmt.Errorf("%w: keep, refresh and download timeout must be positive", ErrInvalidOption)
	}
	if c.clk == nil {
		return nil, fmt.Errorf("%w: nil clock", ErrInvalidOption)
	}
	client := &http.Client{}
	if c.client != nil {
		cl := *c.client
		client = &cl
	}
	client.CheckRedirect = sameHostRedirects(base)
	if c.log == nil {
		c.log = slog.New(slog.DiscardHandler)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("dist: create cache directory: %w", err)
	}
	if err := checkCacheDir(dir); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	m := &Manager{
		dir: dir, base: base, platform: c.platform, keep: c.keep, refresh: c.refresh, timeout: c.downloadTimeout,
		client: client, log: c.log, clk: c.clk, onWait: c.onWait, ctx: ctx, cancel: cancel,
		memo: map[string]memoEntry{}, inflight: map[string]*call{}, hashed: map[string]fingerprint{}, held: map[string]int{},
		holdLocks: map[string]*holdLock{}, failed: map[string]failure{}, chanFlight: map[string]*chanCall{},
	}
	m.loadMemo()
	return m, nil
}

// parseBaseURL accepts an absolute https URL without credentials, query or fragment.
func parseBaseURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("%w: base URL must be an absolute https URL, got %q", ErrInvalidOption, raw)
	}
	if u.Scheme != "https" {
		return nil, fmt.Errorf("%w: base URL must use https, got %q", ErrInvalidOption, u.Scheme)
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("%w: base URL must not contain credentials, a query or a fragment", ErrInvalidOption)
	}
	u.Path = strings.TrimRight(u.Path, "/")
	u.RawPath = ""
	return u, nil
}

// checkCacheDir refuses a cache directory that is a link, not a directory, writable by group or others, or owned by
// another user: whoever can write there can plant the binaries the node runs.
func checkCacheDir(dir string) error {
	fi, err := os.Lstat(dir)
	switch {
	case err != nil:
		return fmt.Errorf("dist: cache directory: %w", err)
	case fi.Mode()&os.ModeSymlink != 0:
		return fmt.Errorf("%w: %s is a symbolic link", errCacheDir, dir)
	case !fi.IsDir():
		return fmt.Errorf("%w: %s is not a directory", errCacheDir, dir)
	case fi.Mode().Perm()&0o022 != 0:
		return fmt.Errorf("%w: %s is writable by group or others (mode %v)", errCacheDir, dir, fi.Mode().Perm())
	case !ownedByMe(fi):
		return fmt.Errorf("%w: %s is owned by another user", errCacheDir, dir)
	}
	return nil
}

// sameHostRedirects allows a redirect only to https on the base URL's host (and port).
func sameHostRedirects(base *url.URL) func(*http.Request, []*http.Request) error {
	return func(req *http.Request, via []*http.Request) error {
		if req.URL.Scheme != "https" {
			return fmt.Errorf("%w to %s", errRedirect, req.URL.Scheme)
		}
		if !strings.EqualFold(req.URL.Host, base.Host) {
			return fmt.Errorf("%w to another host", errRedirect)
		}
		if len(via) >= 5 {
			return fmt.Errorf("%w: too many", errRedirect)
		}
		return nil
	}
}

// Close cancels the background installs and prefetches and waits for them to stop. An Ensure or Acquire that is
// waiting on such an install returns an error wrapping context.Canceled; later Ensure and Acquire calls for a version
// that is not cached fail the same way, while cached versions still resolve. Close is idempotent and safe to call
// concurrently.
func (m *Manager) Close() {
	m.mu.Lock() // start checks the context under mu before wg.Add
	m.cancel()
	m.mu.Unlock()
	m.wg.Wait()
}

// Dir returns the cache directory.
func (m *Manager) Dir() string { return m.dir }

// Platform returns the release platform key the manager installs, such as "linux-x64".
func (m *Manager) Platform() string { return m.platform }

// Resolve maps target, a channel ([ChannelLatest], [ChannelStable]) or an exact X.Y.Z version (the empty string means
// ChannelLatest), to the exact version it names now. A channel is read from its pointer on the release host and
// memoised for the refresh interval (see [WithRefresh]); an exact version is only validated, with no network request
// and no check that the host has it ([Manager.Ensure] does that).
//
// Resolve returns an error matching [ErrInvalidVersion] for an unknown channel, a malformed version or a pointer that
// does not hold a version, and the transport or status error (ErrNotFound for a 404) when the pointer cannot be read.
// Use [Manager.Acquire] for a launch: it falls back to a cached version when the pointer is unreachable.
func (m *Manager) Resolve(ctx context.Context, target string) (Version, error) {
	_, v, perr, err := m.target(ctx, target)
	if err != nil {
		return "", err
	}
	if perr != nil {
		return "", perr
	}
	return Version(v), nil
}

// target validates requested ("" means ChannelLatest) and returns it with the version it targets: itself when exact,
// else the channel's pointer. perr is set (and target empty) when the pointer could not be fetched.
func (m *Manager) target(ctx context.Context, requested string) (req, target string, perr, err error) {
	if requested == "" {
		requested = ChannelLatest
	}
	if ValidVersion(requested) {
		return requested, requested, nil, nil
	}
	if !ValidChannel(requested) {
		return "", "", nil, fmt.Errorf("%w: %q (want latest, stable or X.Y.Z)", ErrInvalidVersion, requested)
	}
	target, perr = m.channel(ctx, requested)
	return requested, target, perr, nil
}

// pick decides from the cache alone (no network, no waiting) what requested runs now, given its target (see target).
// want is the version to install first when nothing requested may run is cached; the caller installs it and picks
// again. Acquire calls it under GC's lock.
func (m *Manager) pick(requested, target string, perr error) (res Resolution, want string, err error) {
	if perr != nil {
		inst, why, ok := m.fallback(requested, "")
		if !ok {
			return Resolution{}, "", fmt.Errorf("%w: %w", ErrNoVersion, perr)
		}
		m.log.Warn("dist channel unavailable; using a cached version", slog.String("channel", requested),
			slog.String("version", string(inst.Version)), slog.String("fallback", why), slog.String("error", perr.Error()))
		return Resolution{Requested: requested, Version: inst.Version, Path: inst.Path, Fallback: why}, "", nil
	}
	if inst, ok := m.lookup(target); ok {
		return Resolution{Requested: requested, Target: Version(target), Version: inst.Version, Path: inst.Path}, "", nil
	}
	if ValidChannel(requested) {
		if inst, why, ok := m.fallback(requested, target); ok {
			m.Prefetch(Version(target))
			return Resolution{Requested: requested, Target: Version(target), Version: inst.Version, Path: inst.Path, Fallback: why}, "", nil
		}
	}
	return Resolution{}, target, nil
}

// fallback picks a cached version for channel when target (empty: the pointer is unavailable) cannot run, and says
// why (a Fallback* reason). It never picks a version newer than the target, or than the last known target when the
// pointer is unavailable; only with no target ever known does any cached version qualify.
func (m *Manager) fallback(channel, target string) (Installed, string, bool) {
	m.mu.Lock()
	e, known := m.memo[channel]
	m.mu.Unlock()
	bound := target
	if target == "" && known {
		bound = e.Version
		if inst, ok := m.lookup(e.Version); ok {
			return inst, FallbackLastTarget, true
		}
	}
	notNewer := func(v string) bool { return bound == "" || CompareVersions(Version(v), Version(bound)) <= 0 }
	if known && e.Previous != "" && notNewer(e.Previous) {
		if inst, ok := m.lookup(e.Previous); ok {
			return inst, FallbackPreviousTarget, true
		}
	}
	why := FallbackOlderCached
	if bound == "" {
		why = FallbackNewestCached
	}
	for _, inst := range m.Installed() { // newest first
		if notNewer(string(inst.Version)) {
			return inst, why, true
		}
	}
	return Installed{}, "", false
}

// channel returns the version channel points to, memoised for the refresh interval.
func (m *Manager) channel(ctx context.Context, channel string) (string, error) {
	if !ValidChannel(channel) {
		return "", fmt.Errorf("%w: unknown channel %q", ErrInvalidVersion, channel)
	}
	m.mu.Lock()
	e, ok := m.memo[channel]
	m.mu.Unlock()
	if ok && m.clk.Now().Sub(e.ResolvedAt) < m.refresh && !e.ResolvedAt.After(m.clk.Now()) {
		return e.Version, nil
	}
	defer m.waiting(ctx, WaitChannel)()
	m.mu.Lock()
	c, shared := m.chanFlight[channel]
	if !shared {
		c = &chanCall{done: make(chan struct{})}
		if err := m.ctx.Err(); err != nil { // closed
			m.mu.Unlock()
			return "", fmt.Errorf("dist: %w", err)
		}
		m.chanFlight[channel] = c
		m.wg.Go(func() {
			// The fetch is shared, so it runs on the manager's context (bounded by pointerTimeout), not one caller's.
			c.v, c.err = m.refreshChannel(m.ctx, channel)
			m.mu.Lock()
			delete(m.chanFlight, channel)
			m.mu.Unlock()
			close(c.done)
		})
	}
	m.mu.Unlock()
	select {
	case <-c.done:
		return c.v, c.err
	case <-ctx.Done():
		return "", fmt.Errorf("dist: %w", ctx.Err())
	}
}

// waiting reports a wait to the WithWaitHook callback and returns the function that ends it.
func (m *Manager) waiting(ctx context.Context, what string) func() {
	if m.onWait == nil {
		return func() {}
	}
	if done := m.onWait(ctx, what); done != nil {
		return done
	}
	return func() {}
}

// previousTargets returns the channels' previous targets, protected from GC as fallbacks.
func (m *Manager) previousTargets() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for _, e := range m.memo {
		if e.Previous != "" {
			out = append(out, e.Previous)
		}
	}
	return out
}

// resolved returns the memoised channel targets, fresh or not.
func (m *Manager) resolved() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]string, 0, len(m.memo))
	for _, e := range m.memo {
		out = append(out, e.Version)
	}
	return out
}

func (m *Manager) refreshChannel(ctx context.Context, channel string) (string, error) {
	body, err := m.get(ctx, m.base.JoinPath(channel), maxPointerBytes) //nolint:gosec // G125: channel is one of the known channels
	if err != nil {
		return "", fmt.Errorf("dist: resolve %s: %w", channel, err)
	}
	v := strings.TrimSpace(string(body))
	if !ValidVersion(v) {
		return "", fmt.Errorf("%w: the %s pointer is not a version", ErrInvalidVersion, channel)
	}
	m.mu.Lock()
	old := m.memo[channel]
	e := memoEntry{Version: v, Previous: old.Previous, ResolvedAt: m.clk.Now().UTC()}
	if old.Version != "" && old.Version != v {
		e.Previous = old.Version
	}
	m.memo[channel] = e
	snapshot := maps.Clone(m.memo)
	m.mu.Unlock()
	if err := writeFileAtomic(filepath.Join(m.dir, memoFile), snapshot); err != nil {
		m.log.Warn("dist: could not persist channel pointers", slog.String("error", err.Error()))
	}
	return v, nil
}

func (m *Manager) loadMemo() {
	b, err := os.ReadFile(filepath.Join(m.dir, memoFile))
	if err != nil {
		return
	}
	var saved map[string]memoEntry
	if json.Unmarshal(b, &saved) != nil {
		return
	}
	for c, e := range saved {
		if !ValidChannel(c) || !ValidVersion(e.Version) {
			continue
		}
		if !ValidVersion(e.Previous) || e.Previous == e.Version {
			e.Previous = ""
		}
		m.memo[c] = e
	}
}

// get fetches a small metadata document, bounded by pointerTimeout and limit bytes.
func (m *Manager) get(ctx context.Context, u *url.URL, limit int64) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, pointerTimeout)
	defer cancel()
	resp, err := m.do(ctx, u)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("dist: read response: %w", err)
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("%w: larger than %d bytes", errResponse, limit)
	}
	return b, nil
}

// do sends a GET and maps the status: 404 is ErrNotFound, anything but 200 an error.
func (m *Manager) do(ctx context.Context, u *url.URL) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("dist: build request: %w", err)
	}
	resp, err := m.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("dist: send request: %w", err)
	}
	switch resp.StatusCode {
	case http.StatusOK:
		return resp, nil
	case http.StatusNotFound:
		_ = resp.Body.Close()
		return nil, ErrNotFound
	}
	_ = resp.Body.Close()
	return nil, fmt.Errorf("%w: status %d", errResponse, resp.StatusCode)
}
