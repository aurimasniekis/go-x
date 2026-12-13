package interactive

import (
	"context"
	"fmt"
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

// WithAutoAnswer lets Watch answer the dialogs with these registry IDs (see
// the claude/dialog IDs). Without it Watch only classifies, and never types.
func WithAutoAnswer(ids ...string) WatchOption {
	return func(c *watchConfig) { c.classifier.Answer = append(c.classifier.Answer, ids...) }
}

// WithDialogRegistry replaces the dialogs Watch recognizes (default
// dialog.DefaultRegistry).
func WithDialogRegistry(r []dialog.Entry) WatchOption {
	return func(c *watchConfig) { c.classifier.Registry = r }
}

// WithDialogContext sets the facts answers may depend on: the Claude Code
// version, provisioned directories, trusted settings. The default has the
// terminal's working directory as the only provisioned directory.
func WithDialogContext(dc dialog.Context) WatchOption {
	return func(c *watchConfig) { c.ctx = dc }
}

// OnDialog sets the function Watch calls once for each dialog that appears
// (not for the same dialog again while it stays), with what was recognized
// and whether Watch answered it (Result.Keys not empty). It runs on Watch's
// goroutine, so a slow function slows the watch.
func OnDialog(fn func(dialog.Result)) WatchOption {
	return func(c *watchConfig) { c.onDialog = fn }
}

// WithWatchInterval sets how often Watch reads the screen (default: the
// Client's poll interval).
func WithWatchInterval(d time.Duration) WatchOption {
	return func(c *watchConfig) {
		if d > 0 {
			c.interval = d
		}
	}
}

// Watch reads the session's screen at an interval and classifies it with
// claude/dialog until the terminal finishes (it then returns nil) or ctx ends.
// Each dialog that appears is passed to [OnDialog]; with [WithAutoAnswer],
// the keys of an opted-in, known dialog are typed, once. Dialogs that are
// not on the list are only reported: permission prompts, login and anything
// unknown are never answered.
//
// Errors: the context's error; a *core.Error from reading or typing.
func (s *Session) Watch(ctx context.Context, opts ...WatchOption) error {
	cfg := watchConfig{interval: s.c.poll}
	cfg.ctx.Dirs = []string{s.term.Cwd}
	for _, o := range opts {
		o(&cfg)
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
		} else if key := r.Kind.String() + "/" + r.ID + "/" + fmt.Sprint(r.Lines); key != seen {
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
