package metrics

import (
	"log/slog"
	"net/http"
	"runtime/debug"
	"time"
)

// Default limits and scrape settings used by [New].
const (
	// DefaultRouteLimit is the default number of distinct route labels the
	// HTTP middleware admits; see [WithRouteLimit].
	DefaultRouteLimit = 128
	// DefaultNameLimit is the default number of distinct names admitted for
	// each of the transaction, job and health check labels; see
	// [WithNameLimit].
	DefaultNameLimit = 128
	// DefaultScrapeTimeout is the default time limit of one scrape of
	// [Metrics.Handler]; see [WithScrapeLimits].
	DefaultScrapeTimeout = 10 * time.Second
	// DefaultScrapeConcurrency is the default number of scrapes
	// [Metrics.Handler] serves at once; see [WithScrapeLimits].
	DefaultScrapeConcurrency = 4
)

// Option configures [New].
type Option func(*config)

// BuildInfo holds the labels of the build_info gauge. Empty fields are
// filled from the binary's embedded build information: Version from the
// main module's version ("dev" when it has none), Revision from the
// vcs.revision setting ("unknown" when absent) and GoVersion from the
// toolchain that built the binary.
type BuildInfo struct {
	// Version is the release version, for example "v1.4.0".
	Version string
	// Revision is the source revision, for example a commit hash.
	Revision string
	// GoVersion is the Go toolchain version, for example "go1.27.0".
	GoVersion string
}

// Buckets holds histogram bucket upper bounds, in seconds, for the
// built-in duration histograms. A nil field keeps its default; bounds must
// be strictly increasing, or [New] returns [ErrInvalidOption].
type Buckets struct {
	// HTTP is used by http_request_duration_seconds. Default: 5ms to 30s.
	HTTP []float64
	// StoreTx is used by store_tx_duration_seconds. Default: 0.5ms to 5s.
	StoreTx []float64
	// Job is used by job_duration_seconds. Default: 10ms to 1h.
	Job []float64
	// Backup is used by backup_duration_seconds. Default: 1s to 3h.
	Backup []float64
}

type config struct {
	build             BuildInfo
	readBuild         func() (*debug.BuildInfo, bool)
	buckets           Buckets
	route             func(*http.Request) string
	now               func() time.Time
	logger            *slog.Logger
	routeLimit        int
	nameLimit         int
	scrapeTimeout     time.Duration
	scrapeConcurrency int
	noRuntime         bool
	renames           map[string]string
	statfs            func(path string) (FilesystemStats, error)
}

// name returns the configured name of the built-in family def.
func (c *config) name(def string) string {
	if n, ok := c.renames[def]; ok {
		return n
	}
	return def
}

func defaultConfig() config {
	return config{
		readBuild: debug.ReadBuildInfo,
		buckets: Buckets{
			HTTP:    []float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30},
			StoreTx: []float64{0.0005, 0.001, 0.0025, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5},
			Job:     []float64{0.01, 0.05, 0.1, 0.5, 1, 5, 15, 60, 300, 900, 3600},
			Backup:  []float64{1, 5, 15, 60, 300, 900, 3600, 10800},
		},
		now:               time.Now,
		statfs:            statfs,
		routeLimit:        DefaultRouteLimit,
		nameLimit:         DefaultNameLimit,
		scrapeTimeout:     DefaultScrapeTimeout,
		scrapeConcurrency: DefaultScrapeConcurrency,
	}
}

// WithBuildInfo sets the labels of the build_info gauge. Pass the values
// your main package was built with; empty fields fall back to the embedded
// build information (see [BuildInfo]).
func WithBuildInfo(info BuildInfo) Option {
	return func(c *config) { c.build = info }
}

// WithoutRuntimeCollectors leaves out the Go runtime (go_*) and process
// (process_*) collectors that [New] registers by default.
func WithoutRuntimeCollectors() Option {
	return func(c *config) { c.noRuntime = true }
}

// WithBuckets replaces the bucket bounds of the built-in duration
// histograms. Nil fields keep their defaults.
func WithBuckets(b Buckets) Option {
	return func(c *config) {
		if b.HTTP != nil {
			c.buckets.HTTP = b.HTTP
		}
		if b.StoreTx != nil {
			c.buckets.StoreTx = b.StoreTx
		}
		if b.Job != nil {
			c.buckets.Job = b.Job
		}
		if b.Backup != nil {
			c.buckets.Backup = b.Backup
		}
	}
}

// WithRoute sets how [Metrics.HTTPMiddleware] finds the route label of a
// request. fn is called after the wrapped handler has returned, so it can
// read values a router stored on the request. It must return a route
// template such as "/users/{id}", never a raw path, or "" when no route
// matched (exported as "unmatched"). Its result is still bounded by
// [WithRouteLimit].
//
// The default reads [http.Request.Pattern], which [http.ServeMux] sets,
// and keeps its path part: "GET example.com/users/{id}" becomes
// "/users/{id}".
func WithRoute(fn func(*http.Request) string) Option {
	return func(c *config) { c.route = fn }
}

// WithRouteLimit sets how many distinct route labels the HTTP middleware
// admits; later routes are exported as [Other]. Default
// [DefaultRouteLimit]. A limit below 1 makes [New] return
// [ErrInvalidOption].
func WithRouteLimit(n int) Option {
	return func(c *config) { c.routeLimit = n }
}

// WithNameLimit sets how many distinct values each of the transaction
// name, job name and health check name labels admits; later names are
// exported as [Other]. Default [DefaultNameLimit]. A limit below 1 makes
// [New] return [ErrInvalidOption].
func WithNameLimit(n int) Option {
	return func(c *config) { c.nameLimit = n }
}

// WithScrapeLimits sets the time limit of one scrape of [Metrics.Handler]
// and how many scrapes it serves at once; further scrapes are answered
// with 503. Zero keeps a default ([DefaultScrapeTimeout],
// [DefaultScrapeConcurrency]); a negative value removes the limit.
func WithScrapeLimits(timeout time.Duration, concurrency int) Option {
	return func(c *config) {
		if timeout != 0 {
			c.scrapeTimeout = timeout
		}
		if concurrency != 0 {
			c.scrapeConcurrency = concurrency
		}
	}
}

// WithNow sets the clock used to measure request durations and to stamp
// the last successful job and backup runs. Default [time.Now]. Tests use it
// to get exact values.
func WithNow(now func() time.Time) Option {
	return func(c *config) {
		if now != nil {
			c.now = now
		}
	}
}

// WithLogger sets the logger that reports errors while serving a scrape
// (a collector failing, an encoding error). Without one these errors are
// not logged; they are still counted in
// promhttp_metric_handler_errors_total.
func WithLogger(l *slog.Logger) Option {
	return func(c *config) { c.logger = l }
}
