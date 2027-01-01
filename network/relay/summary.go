package relay

import (
	"log/slog"
	"sync"
	"time"
)

// summaryPeriod is how often a repeating warning is written at most.
const summaryPeriod = time.Minute

// summary writes warnings that peers can cause at will. The first of a kind is
// written at once; those that follow within a minute are counted and written as
// one line, with the details of the last.
type summary struct {
	log *slog.Logger

	mu    sync.Mutex
	kinds map[string]*repeated
}

type repeated struct {
	count int
	args  []any
	timer *time.Timer
}

func newSummary(log *slog.Logger) *summary {
	return &summary{log: log, kinds: map[string]*repeated{}}
}

// warn records one warning; msg is its kind.
func (s *summary) warn(msg string, args ...any) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if r, ok := s.kinds[msg]; ok {
		r.count++
		r.args = args
		return
	}
	s.write(msg, 1, args)
	r := &repeated{}
	r.timer = time.AfterFunc(summaryPeriod, func() { s.flush(msg, r) })
	s.kinds[msg] = r
}

// flush ends a period of one kind.
func (s *summary) flush(msg string, r *repeated) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.kinds[msg] != r {
		return
	}
	if r.count == 0 {
		delete(s.kinds, msg)
		return
	}
	s.write(msg, r.count, r.args)
	r.count, r.args = 0, nil
	r.timer.Reset(summaryPeriod)
}

// close writes what is still counted and stops the timers.
func (s *summary) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for msg, r := range s.kinds {
		r.timer.Stop()
		if r.count > 0 {
			s.write(msg, r.count, r.args)
		}
		delete(s.kinds, msg)
	}
}

func (s *summary) write(msg string, count int, args []any) {
	s.log.Warn(msg, append([]any{"count", count}, args...)...)
}
