package metrics

import (
	"fmt"
	"log/slog"
	"maps"
	"slices"

	"github.com/prometheus/client_golang/prometheus"
)

// FilesystemStats is the capacity of one filesystem, in bytes.
type FilesystemStats struct {
	// Size is the total size of the filesystem.
	Size uint64
	// Avail is the space available to unprivileged processes.
	Avail uint64
}

// WithStatfs replaces the function that reads the capacity of the
// filesystem holding a path, used by [Metrics.RegisterFilesystems]. The
// default uses statfs(2) on Linux and always fails on other systems, so
// the filesystem series are then left out. Tests use it to return fixed
// values. A nil fn keeps the default.
func WithStatfs(fn func(path string) (FilesystemStats, error)) Option {
	return func(c *config) {
		if fn != nil {
			c.statfs = fn
		}
	}
}

// RegisterFilesystems exports, for every volume, the size and the
// available space of the filesystem holding its path:
//
//   - storage_filesystem_size_bytes{volume}
//   - storage_filesystem_avail_bytes{volume}
//
// volumes maps a volume name, a code-defined identifier such as "data" or
// "backups", to a path on it. The paths are read at every scrape (see
// [WithStatfs]); a volume whose path cannot be read is left out of that
// scrape and the error is logged when [WithLogger] is set. Volume names are
// bounded by [WithNameLimit], and the paths are never exported. The map is
// copied. It returns an error wrapping a [prometheus.AlreadyRegisteredError]
// when it is called twice. A nil *Metrics or an empty map does nothing.
func (m *Metrics) RegisterFilesystems(volumes map[string]string) error {
	if m == nil || len(volumes) == 0 {
		return nil
	}
	names := NewBounded(m.cfg.nameLimit, nil)
	c := &fsCollector{
		statfs: m.cfg.statfs,
		logger: m.cfg.logger,
		size: prometheus.NewDesc(prometheus.BuildFQName(m.namespace, "", m.cfg.name("storage_filesystem_size_bytes")),
			"Size of the filesystem holding a volume.", []string{"volume"}, nil),
		avail: prometheus.NewDesc(prometheus.BuildFQName(m.namespace, "", m.cfg.name("storage_filesystem_avail_bytes")),
			"Space available on the filesystem holding a volume.", []string{"volume"}, nil),
	}
	for _, v := range slices.Sorted(maps.Keys(volumes)) {
		c.volumes = append(c.volumes, fsVolume{name: names.Value(v), path: volumes[v]})
	}
	if err := m.reg.Register(c); err != nil {
		return fmt.Errorf("metrics: register filesystems: %w", err)
	}
	return nil
}

type fsVolume struct{ name, path string }

type fsCollector struct {
	statfs      func(string) (FilesystemStats, error)
	logger      *slog.Logger
	volumes     []fsVolume
	size, avail *prometheus.Desc
}

// Describe implements prometheus.Collector.
func (c *fsCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- c.size
	ch <- c.avail
}

// Collect implements prometheus.Collector.
func (c *fsCollector) Collect(ch chan<- prometheus.Metric) {
	seen := make(map[string]struct{}, len(c.volumes))
	for _, v := range c.volumes {
		if _, dup := seen[v.name]; dup {
			continue
		}
		st, err := c.statfs(v.path)
		if err != nil {
			if c.logger != nil {
				c.logger.Error("metrics: read filesystem", slog.String("volume", v.name), slog.String("error", err.Error()))
			}
			continue
		}
		seen[v.name] = struct{}{}
		ch <- prometheus.MustNewConstMetric(c.size, prometheus.GaugeValue, float64(st.Size), v.name)
		ch <- prometheus.MustNewConstMetric(c.avail, prometheus.GaugeValue, float64(st.Avail), v.name)
	}
}
