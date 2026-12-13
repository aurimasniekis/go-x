package metrics

import (
	"fmt"

	"github.com/prometheus/client_golang/prometheus"
)

// HealthReport is the state [Metrics.RegisterHealth] exports: the overall
// readiness status and the outcome of each check. It mirrors the snapshot
// of a health checker such as the go-x health module's Report.
type HealthReport struct {
	// Status is the overall state: "starting", "ready", "degraded",
	// "failed", "stopping" or "unknown". Other values are exported as
	// [Other].
	Status string
	// Checks holds one entry per check.
	Checks []HealthCheck
}

// HealthCheck is the outcome of one check in a [HealthReport].
type HealthCheck struct {
	// Name is the check's name, such as "db". It is bounded by
	// [WithNameLimit].
	Name string
	// Status is "ok", "degraded" or "failed". Other values are exported
	// as [Other].
	Status string
}

// RegisterHealth registers a collector that calls snapshot at every scrape
// and exports:
//
//   - health_status{status}: 1 for the current overall status, 0 for each
//     other known status;
//   - health_check_status{check,status}: for each check, 1 for its current
//     status and 0 for the other known statuses.
//
// snapshot must be fast and must not run the checks themselves: return
// the last cached result. When two checks share a name label (after
// bounding) only the first is exported. RegisterHealth returns an error
// wrapping a [prometheus.AlreadyRegisteredError] when it is called twice.
// A nil *Metrics or a nil snapshot does nothing. The family names can be
// changed with [WithMetricName].
func (m *Metrics) RegisterHealth(snapshot func() HealthReport) error {
	if m == nil || snapshot == nil {
		return nil
	}
	c := &healthCollector{
		snapshot: snapshot,
		names:    m.checkNames,
		status: prometheus.NewDesc(prometheus.BuildFQName(m.namespace, "", m.cfg.name("health_status")),
			"Overall health status: 1 for the current status, 0 for the others.", []string{"status"}, nil),
		check: prometheus.NewDesc(prometheus.BuildFQName(m.namespace, "", m.cfg.name("health_check_status")),
			"Health check status: 1 for the current status of each check, 0 for the others.",
			[]string{"check", "status"}, nil),
	}
	if err := m.reg.Register(c); err != nil {
		return fmt.Errorf("metrics: register health: %w", err)
	}
	return nil
}

type healthCollector struct {
	snapshot      func() HealthReport
	names         *Bounded
	status, check *prometheus.Desc
}

// Describe implements prometheus.Collector.
func (c *healthCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- c.status
	ch <- c.check
}

// Collect implements prometheus.Collector: it reads one snapshot.
func (c *healthCollector) Collect(ch chan<- prometheus.Metric) {
	r := c.snapshot()
	current := healthStatus(r.Status)
	for _, s := range [...]string{"starting", "ready", "degraded", "failed", "stopping", "unknown", Other} {
		if s == Other && current != Other {
			continue
		}
		ch <- prometheus.MustNewConstMetric(c.status, prometheus.GaugeValue, boolValue(s == current), s)
	}
	seen := make(map[string]struct{}, len(r.Checks))
	for _, chk := range r.Checks {
		name := c.names.Value(chk.Name)
		if _, dup := seen[name]; dup {
			continue
		}
		seen[name] = struct{}{}
		st := checkStatus(chk.Status)
		for _, s := range [...]string{"ok", "degraded", "failed", Other} {
			if s == Other && st != Other {
				continue
			}
			ch <- prometheus.MustNewConstMetric(c.check, prometheus.GaugeValue, boolValue(s == st), name, s)
		}
	}
}

func healthStatus(s string) string {
	switch s {
	case "starting", "ready", "degraded", "failed", "stopping", "unknown":
		return s
	default:
		return Other
	}
}

func checkStatus(s string) string {
	switch s {
	case "ok", "degraded", "failed":
		return s
	default:
		return Other
	}
}

func boolValue(b bool) float64 {
	if b {
		return 1
	}
	return 0
}
