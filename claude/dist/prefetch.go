package dist

import (
	"context"
	"log/slog"
)

// Run prefetches the given channels until ctx ends: it re-resolves them at once and then every refresh interval (see
// [WithRefresh]) and installs their targets in the background, so launches rarely wait for a download. Unknown
// channels are skipped. A failing channel refresh is logged and retried at the next interval, with the other channels
// unaffected, so an unreachable host never ends Run. Run blocks until ctx ends and then returns; it does not wait for
// installs it started (those stop at [Manager.Close]).
func (m *Manager) Run(ctx context.Context, channels ...string) {
	for {
		m.prefetchOnce(ctx, channels)
		select {
		case <-ctx.Done():
			return
		case <-m.clk.After(m.refresh):
		}
	}
}

func (m *Manager) prefetchOnce(ctx context.Context, channels []string) {
	for _, ch := range channels {
		if !ValidChannel(ch) {
			continue
		}
		v, err := m.refreshChannel(ctx, ch)
		if err != nil {
			m.log.Warn("dist: channel refresh failed", slog.String("channel", ch), slog.String("error", err.Error()))
			continue
		}
		m.Prefetch(Version(v)) //nolint:contextcheck // installs run on the manager's context, bounded by the download timeout
	}
}
