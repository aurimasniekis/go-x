package dist

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/aurimasniekis/go-x/clock"
)

// Option configures a [Manager]. Options are applied in order; an invalid value makes [New] fail with an error
// matching [ErrInvalidOption].
type Option func(*config)

type config struct {
	baseURL         string
	platform        string
	keep            int
	refresh         time.Duration
	downloadTimeout time.Duration
	client          *http.Client
	log             *slog.Logger
	clk             clock.Clock
	onWait          func(ctx context.Context, what string) (done func())
}

// Wait reasons passed to the callback of [WithWaitHook].
const (
	// WaitChannel: a channel pointer is being fetched.
	WaitChannel = "channel"
	// WaitDownload: the caller waits for a version install.
	WaitDownload = "download"
	// WaitCacheLock: a launch waits for a GC pass to finish.
	WaitCacheLock = "cache lock"
)

// WithBaseURL sets the release host's base URL; it must be an absolute https URL without credentials, query or
// fragment. Redirects are always restricted to https on this URL's host. The default is [DefaultBaseURL].
func WithBaseURL(u string) Option { return func(c *config) { c.baseURL = u } }

// WithPlatform overrides the release platform key ("linux-x64", "linux-arm64", "linux-x64-musl", "linux-arm64-musl",
// "darwin-x64", "darwin-arm64"). The default is [Platform].
func WithPlatform(p string) Option { return func(c *config) { c.platform = p } }

// WithKeep sets how many of the newest cached versions [Manager.GC] keeps. Protected versions (pinned, in use, held,
// channel targets) are always kept as well; they count toward the n when they are among the newest, and older ones are
// kept on top of them. It must be positive. The default is [DefaultKeep].
func WithKeep(n int) Option { return func(c *config) { c.keep = n } }

// WithRefresh sets how long a channel pointer is memoised and how often [Manager.Run] re-resolves. It must be
// positive. The default is [DefaultRefresh].
func WithRefresh(d time.Duration) Option { return func(c *config) { c.refresh = d } }

// WithDownloadTimeout bounds one version install (manifest and binary). It must be positive. The default is
// [DefaultDownloadTimeout].
func WithDownloadTimeout(d time.Duration) Option { return func(c *config) { c.downloadTimeout = d } }

// WithHTTPClient sets the HTTP client; the manager uses a copy with its own redirect policy. The default is a new
// zero http.Client. Tests pass the client of a TLS test server.
func WithHTTPClient(cl *http.Client) Option { return func(c *config) { c.client = cl } }

// WithLogger sets the logger. The default is silent.
func WithLogger(l *slog.Logger) Option { return func(c *config) { c.log = l } }

// WithClock sets the clock for the memoisation of channel pointers, the install timestamps, the poll between lock
// attempts and the prefetch ticker. The default is [clock.System].
func WithClock(clk clock.Clock) Option { return func(c *config) { c.clk = clk } }

// WithWaitHook sets a callback that is called when an operation starts to wait on something slow, with the reason
// (one of the Wait* constants), and whose returned function is called when the wait ends (it may be nil). A caller uses
// it to report "waiting for the download" to its own progress or journal. The default is none.
func WithWaitHook(fn func(ctx context.Context, what string) (done func())) Option {
	return func(c *config) { c.onWait = fn }
}
