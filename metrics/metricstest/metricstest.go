// Package metricstest reads and checks metrics in tests: the value of a
// series, the sum of a histogram, a comparison with an expected exposition
// and a lint pass over metric names and help texts.
//
// Every helper takes a [prometheus.Gatherer], such as the registry returned
// by metrics.Metrics.Registry or any *prometheus.Registry, and reports
// problems through the [testing.TB] it is given. Gathering fails the test
// at once (Fatal); mismatches are reported with Error so a test can check
// several values. The helpers are safe to call from parallel tests as long
// as the gatherer is.
package metricstest

import (
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	dto "github.com/prometheus/client_model/go"
)

// Value returns the sum over every series of the family name whose labels
// include each pair in labels, given as "key", "value", ... Counters and
// gauges add their value, histograms and summaries their sample count, and
// untyped metrics their value. A missing family or no matching series is
// 0. An odd number of label arguments fails the test.
func Value(tb testing.TB, g prometheus.Gatherer, name string, labels ...string) float64 {
	tb.Helper()
	var sum float64
	for _, m := range series(tb, g, name, labels) {
		switch {
		case m.Counter != nil:
			sum += m.GetCounter().GetValue()
		case m.Gauge != nil:
			sum += m.GetGauge().GetValue()
		case m.Histogram != nil:
			sum += float64(m.GetHistogram().GetSampleCount())
		case m.Summary != nil:
			sum += float64(m.GetSummary().GetSampleCount())
		case m.Untyped != nil:
			sum += m.GetUntyped().GetValue()
		}
	}
	return sum
}

// Sum returns the sum of the observations of the histograms and summaries
// of family name whose labels include each pair in labels; see [Value]
// for how labels match. Counters and gauges are ignored.
func Sum(tb testing.TB, g prometheus.Gatherer, name string, labels ...string) float64 {
	tb.Helper()
	var sum float64
	for _, m := range series(tb, g, name, labels) {
		switch {
		case m.Histogram != nil:
			sum += m.GetHistogram().GetSampleSum()
		case m.Summary != nil:
			sum += m.GetSummary().GetSampleSum()
		}
	}
	return sum
}

// Exists reports whether family name has at least one series whose labels
// include each pair in labels. Use it where a value of 0 cannot tell a
// series set to 0 from a missing one.
func Exists(tb testing.TB, g prometheus.Gatherer, name string, labels ...string) bool {
	tb.Helper()
	return len(series(tb, g, name, labels)) > 0
}

// Compare checks the families named in names against expected, a text
// exposition with HELP and TYPE lines, and reports any difference as a
// test error. With no names every gathered family is compared.
func Compare(tb testing.TB, g prometheus.Gatherer, expected string, names ...string) {
	tb.Helper()
	if err := testutil.GatherAndCompare(g, strings.NewReader(expected), names...); err != nil {
		tb.Errorf("metricstest.Compare: %v", err)
	}
}

// Lint reports every problem the Prometheus linter finds in the gathered
// metrics (names, units, help texts) as a test error.
func Lint(tb testing.TB, g prometheus.Gatherer) {
	tb.Helper()
	problems, err := testutil.GatherAndLint(g)
	if err != nil {
		tb.Fatalf("metricstest.Lint: %v", err)
	}
	for _, p := range problems {
		tb.Errorf("metricstest.Lint: %s: %s", p.Metric, p.Text)
	}
}

// series returns the series of family name that match labels.
func series(tb testing.TB, g prometheus.Gatherer, name string, labels []string) []*dto.Metric {
	tb.Helper()
	if len(labels)%2 != 0 {
		tb.Fatalf("metricstest: odd number of label arguments %q", labels)
	}
	fams, err := g.Gather()
	if err != nil {
		tb.Fatalf("metricstest: gather: %v", err)
	}
	var out []*dto.Metric
	for _, f := range fams {
		if f.GetName() != name {
			continue
		}
		for _, m := range f.GetMetric() {
			if matches(m, labels) {
				out = append(out, m)
			}
		}
	}
	return out
}

func matches(m *dto.Metric, labels []string) bool {
	for i := 0; i < len(labels); i += 2 {
		found := false
		for _, l := range m.GetLabel() {
			if l.GetName() == labels[i] && l.GetValue() == labels[i+1] {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}
