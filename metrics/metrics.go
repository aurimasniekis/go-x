package metrics

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"runtime"
	"strings"
	"sync"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// ErrInvalidNamespace is returned by [New] when the namespace is not a
// valid Prometheus metric name prefix: a letter or '_' followed by
// letters, digits and '_'.
var ErrInvalidNamespace = errors.New("metrics: invalid namespace")

// ErrInvalidOption is returned by [New] when an option has an invalid
// value: a limit below 1 or histogram buckets that are not strictly
// increasing.
var ErrInvalidOption = errors.New("metrics: invalid option")

// Metrics is the base metric set of one service: a private registry (never
// the global default one) holding the Go runtime and process collectors,
// the build_info and ready gauges, and the families behind
// [Metrics.HTTPMiddleware], [Metrics.StoreTx], [Metrics.JobRun],
// [Metrics.BackupRun] and [Metrics.RegisterHealth]. Every metric name
// starts with the namespace given to [New]; [WithMetricName] renames a
// built-in family.
//
// A family that depends on events appears in the exposition once its first
// event has been recorded. Register the service's own collectors with
// [Metrics.Register] and serve everything with [Metrics.Handler].
//
// A nil *Metrics is valid: every method is a no-op, [Metrics.Handler]
// answers 404 and [Metrics.HTTPMiddleware] returns the handler unchanged,
// so metrics can be optional without nil checks at every call site.
// Metrics is safe for concurrent use.
type Metrics struct {
	reg       *prometheus.Registry
	cfg       config
	namespace string

	routes, txNames, jobNames, checkNames *Bounded

	ready prometheus.Gauge

	httpRequests *prometheus.CounterVec
	httpDuration *prometheus.HistogramVec
	httpInFlight *prometheus.GaugeVec

	txTotal    *prometheus.CounterVec
	txDuration *prometheus.HistogramVec

	writerWait    *prometheus.HistogramVec
	txBusyRetries *prometheus.CounterVec

	jobRuns        *prometheus.CounterVec
	jobDuration    *prometheus.HistogramVec
	jobLastSuccess *prometheus.GaugeVec

	backupRuns        *prometheus.CounterVec
	backupDuration    *prometheus.HistogramVec
	backupLastSuccess *prometheus.GaugeVec

	handlerOnce sync.Once
	handler     http.Handler
}

// New returns the metric set for the service whose metric names start with
// namespace, for example "shop" for shop_http_requests_total. It registers
// the Go runtime and process collectors (unless [WithoutRuntimeCollectors]),
// a build_info gauge set to 1 with version, revision and goversion labels
// (see [WithBuildInfo]) and a ready gauge set to 0 (see [Metrics.SetReady]).
//
// New returns [ErrInvalidNamespace] for an invalid namespace and
// [ErrInvalidOption] for an invalid option value.
func New(namespace string, opts ...Option) (*Metrics, error) {
	if !validNamespace(namespace) {
		return nil, fmt.Errorf("%w: %q", ErrInvalidNamespace, namespace)
	}
	cfg := defaultConfig()
	for _, o := range opts {
		if o != nil {
			o(&cfg)
		}
	}
	if err := cfg.validateNames(); err != nil {
		return nil, err
	}
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	m := &Metrics{
		reg:        prometheus.NewRegistry(),
		cfg:        cfg,
		namespace:  namespace,
		routes:     NewBounded(cfg.routeLimit, nil),
		txNames:    NewBounded(cfg.nameLimit, validName),
		jobNames:   NewBounded(cfg.nameLimit, validName),
		checkNames: NewBounded(cfg.nameLimit, nil),
	}
	b := cfg.buildInfo()
	build := prometheus.NewGauge(prometheus.GaugeOpts{
		Namespace:   namespace,
		Name:        cfg.name("build_info"),
		Help:        "Build information of the running binary; always 1.",
		ConstLabels: prometheus.Labels{"version": b.Version, "revision": b.Revision, "goversion": b.GoVersion},
	})
	build.Set(1)
	m.ready = prometheus.NewGauge(prometheus.GaugeOpts{
		Namespace: namespace, Name: cfg.name("ready"),
		Help: "1 when the service is ready to serve traffic, 0 otherwise.",
	})

	m.httpRequests = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: namespace, Name: cfg.name("http_requests_total"),
		Help: "HTTP requests by route template, method and status class.",
	}, []string{"route", "method", "code"})
	m.httpDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Namespace: namespace, Name: cfg.name("http_request_duration_seconds"),
		Help:    "HTTP request duration by route template and method.",
		Buckets: cfg.buckets.HTTP,
	}, []string{"route", "method"})
	m.httpInFlight = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Namespace: namespace, Name: cfg.name("http_requests_in_flight"),
		Help: "HTTP requests currently being served.",
	}, nil)

	m.txTotal = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: namespace, Name: cfg.name("store_tx_total"),
		Help: "Store transactions by name and final result.",
	}, []string{"name", "result"})
	m.txDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Namespace: namespace, Name: cfg.name("store_tx_duration_seconds"),
		Help:    "Store transaction duration, retries included, by name.",
		Buckets: cfg.buckets.StoreTx,
	}, []string{"name"})

	m.jobRuns = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: namespace, Name: cfg.name("job_runs_total"),
		Help: "Background job runs by job name and result.",
	}, []string{"job", "result"})
	m.jobDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Namespace: namespace, Name: cfg.name("job_duration_seconds"),
		Help:    "Background job run duration by job name.",
		Buckets: cfg.buckets.Job,
	}, []string{"job"})
	m.jobLastSuccess = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Namespace: namespace, Name: cfg.name("job_last_success_timestamp_seconds"),
		Help: "End time of the last successful run of a job, in Unix seconds.",
	}, []string{"job"})

	m.backupRuns = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: namespace, Name: cfg.name("backup_runs_total"),
		Help: "Backup runs by result.",
	}, []string{"result"})
	m.backupDuration = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Namespace: namespace, Name: cfg.name("backup_duration_seconds"),
		Help:    "Backup run duration.",
		Buckets: cfg.buckets.Backup,
	}, nil)
	m.backupLastSuccess = prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Namespace: namespace, Name: cfg.name("backup_last_success_timestamp_seconds"),
		Help: "End time of the last successful backup, in Unix seconds.",
	}, nil)

	m.writerWait = prometheus.NewHistogramVec(prometheus.HistogramOpts{
		Namespace: namespace, Name: cfg.name("store_writer_wait_seconds"),
		Help:    "Time store transactions waited for the single writer.",
		Buckets: cfg.buckets.StoreTx,
	}, nil)
	m.txBusyRetries = prometheus.NewCounterVec(prometheus.CounterOpts{
		Namespace: namespace, Name: cfg.name("store_tx_busy_retries_total"),
		Help: "Store transaction attempts retried after the database was busy.",
	}, nil)

	m.reg.MustRegister(build, m.ready, m.writerWait, m.txBusyRetries,
		m.httpRequests, m.httpDuration, m.httpInFlight,
		m.txTotal, m.txDuration,
		m.jobRuns, m.jobDuration, m.jobLastSuccess,
		m.backupRuns, m.backupDuration, m.backupLastSuccess)
	if !cfg.noRuntime {
		m.reg.MustRegister(
			collectors.NewGoCollector(),
			collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
		)
	}
	return m, nil
}

// Namespace returns the namespace given to [New], "" for a nil *Metrics.
func (m *Metrics) Namespace() string {
	if m == nil {
		return ""
	}
	return m.namespace
}

// Registry returns the private registry, for registering collectors with
// libraries that take a [prometheus.Registerer] and for tests (see the
// metricstest package). It returns nil for a nil *Metrics.
func (m *Metrics) Registry() *prometheus.Registry {
	if m == nil {
		return nil
	}
	return m.reg
}

// Register adds collectors to the registry. It tries every collector and
// returns the joined errors of those that failed, each wrapping the
// registry's error (for example a [prometheus.AlreadyRegisteredError]).
// Name your metrics with the same namespace, for example with
// prometheus.CounterOpts{Namespace: m.Namespace(), ...}.
func (m *Metrics) Register(cs ...prometheus.Collector) error {
	if m == nil {
		return nil
	}
	var errs []error
	for _, c := range cs {
		if err := m.reg.Register(c); err != nil {
			errs = append(errs, fmt.Errorf("metrics: register: %w", err))
		}
	}
	return errors.Join(errs...)
}

// Handler returns the /metrics handler for the registry, in the
// Prometheus text or OpenMetrics format as the scraper asks. A failing
// collector does not fail the scrape: the other metrics are still served.
// Scrapes are limited in time and concurrency (see [WithScrapeLimits]) and
// counted in promhttp_metric_handler_requests_total. Every call returns
// the same handler. A nil *Metrics returns a handler that answers 404.
func (m *Metrics) Handler() http.Handler {
	if m == nil {
		return http.NotFoundHandler()
	}
	m.handlerOnce.Do(func() {
		opts := promhttp.HandlerOpts{
			Registry:            m.reg,
			ErrorHandling:       promhttp.ContinueOnError,
			EnableOpenMetrics:   true,
			MaxRequestsInFlight: max(m.cfg.scrapeConcurrency, 0),
			Timeout:             max(m.cfg.scrapeTimeout, 0),
		}
		if m.cfg.logger != nil {
			opts.ErrorLog = promLogger{m.cfg.logger}
		}
		m.handler = promhttp.InstrumentMetricHandler(m.reg, promhttp.HandlerFor(m.reg, opts))
	})
	return m.handler
}

// SetReady sets the ready gauge: 1 when ready is true, 0 otherwise. Call it
// once startup has finished and again with false when shutdown begins.
func (m *Metrics) SetReady(ready bool) {
	if m == nil {
		return
	}
	if ready {
		m.ready.Set(1)
	} else {
		m.ready.Set(0)
	}
}

func (c *config) validate() error {
	if c.routeLimit < 1 {
		return fmt.Errorf("%w: route limit %d is below 1", ErrInvalidOption, c.routeLimit)
	}
	if c.nameLimit < 1 {
		return fmt.Errorf("%w: name limit %d is below 1", ErrInvalidOption, c.nameLimit)
	}
	for _, b := range []struct {
		name   string
		bounds []float64
	}{
		{"HTTP", c.buckets.HTTP},
		{"StoreTx", c.buckets.StoreTx},
		{"Job", c.buckets.Job},
		{"Backup", c.buckets.Backup},
	} {
		if !increasing(b.bounds) {
			return fmt.Errorf("%w: %s buckets %v are not strictly increasing", ErrInvalidOption, b.name, b.bounds)
		}
	}
	return nil
}

// buildInfo returns the configured build information with blanks filled
// from the embedded build information.
func (c *config) buildInfo() BuildInfo {
	b := c.build
	if b.Version == "" || b.Revision == "" {
		if bi, ok := c.readBuild(); ok && bi != nil {
			if b.Version == "" && bi.Main.Version != "" && bi.Main.Version != "(devel)" {
				b.Version = bi.Main.Version
			}
			for _, s := range bi.Settings {
				if s.Key == "vcs.revision" && b.Revision == "" {
					b.Revision = s.Value
				}
			}
		}
	}
	if b.Version == "" {
		b.Version = "dev"
	}
	if b.Revision == "" {
		b.Revision = "unknown"
	}
	if b.GoVersion == "" {
		b.GoVersion = runtime.Version()
	}
	return b
}

// increasing reports whether bounds is non-empty and strictly increasing.
func increasing(bounds []float64) bool {
	if len(bounds) == 0 {
		return false
	}
	for i := 1; i < len(bounds); i++ {
		if !(bounds[i] > bounds[i-1]) {
			return false
		}
	}
	return true
}

// validNamespace reports whether ns is a valid metric name prefix.
func validNamespace(ns string) bool {
	if ns == "" {
		return false
	}
	for i := range len(ns) {
		c := ns[i]
		letter := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_'
		if !letter && (i == 0 || c < '0' || c > '9') {
			return false
		}
	}
	return true
}

// promLogger adapts a *slog.Logger to promhttp.Logger.
type promLogger struct{ l *slog.Logger }

// Println logs a scrape error.
func (p promLogger) Println(v ...any) {
	p.l.Error("metrics: scrape error", slog.String("error", strings.TrimSpace(fmt.Sprintln(v...))))
}
