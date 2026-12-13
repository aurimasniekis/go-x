package interactive

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/aurimasniekis/go-x/claude/dialog"
	"github.com/aurimasniekis/go-x/herdr/core"
)

type watchConfig struct {
	classifier dialog.Classifier
	ctx        dialog.Context
	onDialog   func(dialog.Result)
	interval   time.Duration
}

// WatchOption configures [Session.Watch].
type WatchOption func(*watchConfig)

// WatchAutoAnswer lets Watch answer the dialogs with these registry IDs (see
// the claude/dialog IDs). Without it Watch only classifies, and never types.
// Answering also needs the Claude Code version: every default registry entry
// is known only for a version range, so without [WatchContext] with a
// Version set nothing in the default registry is recognized or answered.
func WatchAutoAnswer(ids ...string) WatchOption {
	return func(c *watchConfig) { c.classifier.Answer = append(c.classifier.Answer, ids...) }
}

// WatchRegistry replaces the dialogs Watch recognizes (default
// dialog.DefaultRegistry).
func WatchRegistry(r []dialog.Entry) WatchOption {
	return func(c *watchConfig) { c.classifier.Registry = r }
}

// WatchContext sets the facts answers may depend on: the Claude Code
// version, provisioned directories, trusted settings. Watch always adds the
// terminal's working directory to Dirs, so passing Dirs adds to it. Version is
// needed to recognize any dialog of the default registry (see
// [WatchAutoAnswer]).
func WatchContext(dc dialog.Context) WatchOption {
	return func(c *watchConfig) { c.ctx = dc }
}

// OnDialog sets the function Watch calls once for each dialog that appears
// (not for the same dialog again while it stays), with what was recognized
// and whether Watch answered it (Result.Keys not empty). It runs on Watch's
// goroutine, so a slow function slows the watch.
func OnDialog(fn func(dialog.Result)) WatchOption {
	return func(c *watchConfig) { c.onDialog = fn }
}

// WatchInterval sets how often Watch reads the screen (default: the
// Client's poll interval).
func WatchInterval(d time.Duration) WatchOption {
	return func(c *watchConfig) {
		if d > 0 {
			c.interval = d
		}
	}
}

// Watch reads the session's screen at an interval and classifies it with
// claude/dialog until the terminal finishes (it then returns nil) or ctx ends.
// Each dialog that appears is passed to [OnDialog]; with [WatchAutoAnswer],
// the keys of an opted-in, known dialog are typed, once for as long as the
// same dialog (same kind and ID) stays on screen, whatever else on the screen
// changes. Watch reads the screen whatever phase the session is in. Dialogs that are
// not on the list are only reported: permission prompts, login and anything
// unknown are never answered.
//
// Errors: the context's error; a *core.Error from reading or typing.
func (s *Session) Watch(ctx context.Context, opts ...WatchOption) error {
	cfg := watchConfig{interval: s.c.poll}
	for _, o := range opts {
		o(&cfg)
	}
	if !slices.Contains(cfg.ctx.Dirs, s.term.Cwd) {
		cfg.ctx.Dirs = append(slices.Clone(cfg.ctx.Dirs), s.term.Cwd)
	}
	tick := time.NewTicker(cfg.interval)
	defer tick.Stop()
	var seen string
	for {
		t, err := s.fetch(ctx)
		if err != nil {
			return err
		}
		if !t.Live() {
			return nil
		}
		scr, err := s.c.core.Read(ctx, core.ReadRequest{Terminal: s.addr()})
		if err != nil {
			return fmt.Errorf("interactive: watch: %w", err)
		}
		r := cfg.classifier.Classify(scr.Text, cfg.ctx)
		if r.Kind == dialog.None {
			seen = ""
		} else if key := r.Kind.String() + "/" + r.ID; key != seen {
			seen = key
			if cfg.onDialog != nil {
				cfg.onDialog(r)
			}
			if len(r.Keys) > 0 {
				if err := s.Keys(ctx, r.Keys...); err != nil && !isFinished(err) {
					return err
				}
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("interactive: watch: %w", ctx.Err())
		case <-tick.C:
		}
	}
}

func isFinished(err error) bool { return core.KindOf(err) == core.KindFinished }
