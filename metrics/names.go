package metrics

import (
	"fmt"
	"slices"
)

// families returns the default names, without the namespace, of every
// built-in metric family; [WithMetricName] accepts exactly these.
func families() []string {
	return []string{
		"build_info", "ready",
		"http_requests_total", "http_request_duration_seconds", "http_requests_in_flight",
		"store_tx_total", "store_tx_duration_seconds", "store_tx_busy_retries_total",
		"store_writer_wait_seconds", "store_writer_queue_depth", "store_db_bytes", "store_wal_bytes",
		"job_runs_total", "job_duration_seconds", "job_last_success_timestamp_seconds",
		"backup_runs_total", "backup_duration_seconds", "backup_last_success_timestamp_seconds",
		"health_status", "health_check_status",
		"storage_filesystem_size_bytes", "storage_filesystem_avail_bytes",
	}
}

// WithMetricName renames one built-in metric family. family is the
// default name without the namespace, for example "health_status"; name is
// the new name, also without the namespace, which [New] still prefixes:
//
//	metrics.WithMetricName("health_status", "readiness_state")
//
// exports shop_readiness_state under the namespace "shop". Label names and
// values do not change. Several calls rename several families; a later call
// for the same family wins. [New] returns [ErrInvalidOption] when family is
// not a built-in family (the names are listed in the module docs), when
// name is not a valid metric name (a letter or '_' followed by letters,
// digits and '_') or when two families end up with the same name.
func WithMetricName(family, name string) Option {
	return func(c *config) {
		if c.renames == nil {
			c.renames = make(map[string]string)
		}
		c.renames[family] = name
	}
}

// validateNames checks the renames set by [WithMetricName].
func (c *config) validateNames() error {
	for fam, n := range c.renames {
		if !slices.Contains(families(), fam) {
			return fmt.Errorf("%w: unknown metric family %q", ErrInvalidOption, fam)
		}
		if !validNamespace(n) {
			return fmt.Errorf("%w: invalid name %q for metric family %q", ErrInvalidOption, n, fam)
		}
	}
	seen := make(map[string]string)
	for _, fam := range families() {
		n := c.name(fam)
		if other, dup := seen[n]; dup {
			return fmt.Errorf("%w: metric families %q and %q share the name %q", ErrInvalidOption, other, fam, n)
		}
		seen[n] = fam
	}
	return nil
}
