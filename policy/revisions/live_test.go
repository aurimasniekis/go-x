package revisions_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	osexec "os/exec"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aurimasniekis/go-x/clock"
	"github.com/aurimasniekis/go-x/policy/live"
	"github.com/aurimasniekis/go-x/policy/revisions"
)

const (
	refused     = "the active revision was refused"
	wentBack    = "the source went back"
	unconfirmed = "the revision could not be confirmed"
	secret      = "secret detail of db.internal"
)

// fakeSource is a Source that holds one document.
type fakeSource struct {
	mu      sync.Mutex
	content string
	seq     uint64
	loadErr error
	// reportErr, when set, is what Report returns.
	reportErr error
	// hang makes Report wait for the end of its context.
	hang    bool
	reports []revisions.Follower
	at      []time.Time // of every call of Report
	onSend  func(revisions.Follower)
}

func digestOf(content string) string { return fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(content))) }

func (f *fakeSource) set(seq uint64, content string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seq, f.content, f.loadErr = seq, content, nil
}

func (f *fakeSource) failLoads(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.loadErr = err
}

func (f *fakeSource) Loader(name string) func(context.Context, revisions.Head) (revisions.Revision, revisions.Head, error) {
	return func(_ context.Context, have revisions.Head) (revisions.Revision, revisions.Head, error) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if f.loadErr != nil {
			return revisions.Revision{}, revisions.Head{}, f.loadErr
		}
		h := revisions.Head{Name: name, Number: int64(f.seq), Sequence: f.seq, Digest: digestOf(f.content)}
		if have.Sequence == h.Sequence && have.Digest == h.Digest {
			return revisions.Revision{}, revisions.Head{}, fmt.Errorf("fake: %w", revisions.ErrUnchanged)
		}
		return revisions.Revision{Name: name, Digest: h.Digest, Content: []byte(f.content)}, h, nil
	}
}

func (f *fakeSource) Report(ctx context.Context, r revisions.Follower) error {
	f.mu.Lock()
	f.at = append(f.at, time.Now())
	hang, err, onSend := f.hang, f.reportErr, f.onSend
	if err == nil && !hang {
		f.reports = append(f.reports, r)
	}
	f.mu.Unlock()
	if onSend != nil {
		onSend(r)
	}
	if hang {
		<-ctx.Done()
		return ctx.Err()
	}
	return err
}

func (f *fakeSource) all() []revisions.Follower {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.reports)
}

func (f *fakeSource) last() revisions.Follower {
	all := f.all()
	if len(all) == 0 {
		return revisions.Follower{}
	}
	return all[len(all)-1]
}

func (f *fakeSource) calls() []time.Time {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.at)
}

// compileText refuses "bad" with an error that must not reach a report, and
// panics on "panic".
func compileText(_ context.Context, _ string, content []byte) (string, error) {
	switch string(content) {
	case "bad":
		return "", errors.New(secret)
	case "panic":
		panic(secret)
	}
	return string(content), nil
}

var fresh = revisions.WithValueOptions(live.WithMaxAge(30*time.Second), live.WithInterval(time.Second))

func newLive(tb testing.TB, s revisions.Source, opts ...revisions.LiveOption) *revisions.Live[string] {
	tb.Helper()
	l, err := revisions.NewLive(s, "rules", compileText,
		append([]revisions.LiveOption{revisions.WithFollowerID("one"), fresh}, opts...)...)
	if err != nil {
		tb.Fatal(err)
	}
	return l
}

func idle() revisions.Target {
	return revisions.Target{Invalidate: func() {}, Pending: func() int { return 0 }}
}

// runLive runs l until the test ends.
func runLive(t *testing.T, l *revisions.Live[string], target revisions.Target) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- l.Run(ctx, target) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Errorf("Run = %v", err)
		}
	})
}

func wantReport(t *testing.T, f *fakeSource, seq uint64, pending int, problem string) {
	t.Helper()
	r := f.last()
	if r.Sequence != seq || r.Pending != pending || r.Error != problem {
		t.Errorf("report = sequence %d, pending %d, error %q; want %d, %d, %q",
			r.Sequence, r.Pending, r.Error, seq, pending, problem)
	}
}

func TestLiveInvalidateBeforeApplied(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := &fakeSource{seq: 1, content: "a"}
		l := newLive(t, f)
		var told, pending atomic.Int64
		runLive(t, l, revisions.Target{
			Invalidate: func() {
				n := uint64(told.Add(1))
				if got := l.Applied().Sequence; got != n-1 {
					t.Errorf("applied %d before Invalidate for %d returned", got, n)
				}
				if s, err := l.Value().Get(); err != nil || s.Sequence != n {
					t.Errorf("Get in Invalidate = %d, %v; want %d", s.Sequence, err, n)
				}
				time.Sleep(5 * time.Second) // loads and reports go on meanwhile
				if got := f.last().Sequence; got != n-1 {
					t.Errorf("reported %d before Invalidate returned", got)
				}
				pending.Store(3)
			},
			Pending: func() int { return int(pending.Load()) },
		})
		time.Sleep(7 * time.Second)
		wantReport(t, f, 1, 3, "")
		if h := l.Applied(); h != (revisions.Head{Name: "rules", Sequence: 1, Digest: digestOf("a")}) {
			t.Errorf("Applied = %+v", h)
		}
		f.set(2, "b")
		time.Sleep(10 * time.Second)
		wantReport(t, f, 2, 3, "")
		if r := f.last(); r.ID != "one" || r.Name != "rules" || r.Digest != digestOf("b") || r.MaxAge != 30*time.Second {
			t.Errorf("report = %+v", r)
		}
	})
}

func TestLiveAppliedReadBeforePending(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := &fakeSource{seq: 1, content: "a"}
		l := newLive(t, f)
		var pending atomic.Int64
		var raced atomic.Bool
		runLive(t, l, revisions.Target{
			Invalidate: func() { pending.Store(3) },
			Pending: func() int {
				if l.Applied().Sequence != 1 || !raced.CompareAndSwap(false, true) {
					return int(pending.Load())
				}
				// A revision is applied while the count is taken, which is
				// still the one from before it.
				f.set(2, "b")
				if _, err := l.Value().GetFresh(t.Context(), 0); err != nil {
					t.Error(err)
				}
				time.Sleep(time.Millisecond)
				if got := l.Applied().Sequence; got != 2 {
					t.Errorf("applied %d, the race did not happen", got)
				}
				return 0
			},
		})
		time.Sleep(10 * time.Second)
		if !raced.Load() {
			t.Fatal("the race did not happen")
		}
		for _, r := range f.all() {
			if r.Sequence == 2 && r.Pending == 0 {
				t.Errorf("done was claimed: %+v", r)
			}
		}
		wantReport(t, f, 2, 3, "")
	})
}

func TestLiveUnchangedConfirms(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := &fakeSource{seq: 1, content: "a"}
		l := newLive(t, f)
		runLive(t, l, idle())
		time.Sleep(10 * time.Minute) // unchanged, but confirmed
		if _, err := l.Value().Get(); err != nil {
			t.Fatal(err)
		}
		wantReport(t, f, 1, 0, "")
		f.failLoads(errors.New(secret))
		time.Sleep(25 * time.Second)
		if _, err := l.Value().Get(); err != nil {
			t.Fatalf("Get within the maximum age of the last confirmation: %v", err)
		}
		wantReport(t, f, 1, 0, unconfirmed)
		time.Sleep(6 * time.Second)
		if _, err := l.Value().Get(); !errors.Is(err, live.ErrStale) {
			t.Fatalf("Get after the maximum age = %v", err)
		}
	})
}

func TestLiveBlankDocument(t *testing.T) {
	t.Parallel()
	// The last are a no-break space and a line separator.
	for _, blank := range []string{"", " \n\t\r\n", "\xc2\xa0\xe2\x80\xa8"} {
		t.Run(fmt.Sprintf("%q", blank), func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var compiled atomic.Int64
				f := &fakeSource{seq: 1, content: blank}
				l, err := revisions.NewLive(f, "rules", func(context.Context, string, []byte) (string, error) {
					compiled.Add(1)
					return "", nil
				}, revisions.WithFollowerID("one"), fresh)
				if err != nil {
					t.Fatal(err)
				}
				if err := l.Validate(t.Context(), "rules", []byte(blank)); err == nil {
					t.Error("Validate took a blank document")
				}
				runLive(t, l, idle())
				time.Sleep(5 * time.Second)
				if _, err := l.Value().Get(); !errors.Is(err, live.ErrNotLoaded) {
					t.Errorf("Get = %v", err)
				}
				wantReport(t, f, 0, 0, refused)
				if n := compiled.Load(); n != 0 {
					t.Errorf("compile ran %d times", n)
				}
				f.set(2, "a")
				time.Sleep(5 * time.Second)
				f.set(3, blank)
				time.Sleep(5 * time.Second)
				wantReport(t, f, 2, 0, refused)
				if n := compiled.Load(); n != 1 {
					t.Errorf("compile ran %d times", n)
				}
			})
		})
	}
}

func TestLiveRefusedDocument(t *testing.T) {
	t.Parallel()
	for content, problem := range map[string]string{"bad": refused, "panic": unconfirmed} {
		t.Run(content, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f := &fakeSource{seq: 1, content: "a"}
				l := newLive(t, f)
				var told atomic.Int64
				runLive(t, l, revisions.Target{Invalidate: func() { told.Add(1) }, Pending: func() int { return 0 }})
				time.Sleep(2 * time.Second)
				f.set(2, content)
				time.Sleep(25 * time.Second)
				if s, err := l.Value().Get(); err != nil || s.Sequence != 1 {
					t.Fatalf("Get = %d, %v", s.Sequence, err)
				}
				wantReport(t, f, 1, 0, problem)
				time.Sleep(10 * time.Second)
				if _, err := l.Value().Get(); !errors.Is(err, live.ErrStale) {
					t.Fatalf("Get = %v", err)
				}
				if got := l.Applied().Sequence; got != 1 || told.Load() != 1 {
					t.Errorf("applied %d, told %d times", got, told.Load())
				}
				f.set(3, "good")
				time.Sleep(15 * time.Second)
				wantReport(t, f, 3, 0, "")
				if _, err := l.Value().Get(); err != nil {
					t.Error(err)
				}
				for _, r := range f.all() {
					if r.Sequence == 2 || strings.Contains(fmt.Sprintf("%+v", r), "secret") {
						t.Errorf("report = %+v", r)
					}
				}
			})
		})
	}
}

func TestLiveSourceWentBack(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		change  func(*fakeSource)
		problem string
	}{
		"another document": {func(f *fakeSource) { f.set(5, "other") }, wentBack},
		"lower sequence":   {func(f *fakeSource) { f.set(4, "a") }, wentBack},
		"client's refusal": {
			func(f *fakeSource) { f.failLoads(fmt.Errorf("%s: %w", secret, revisions.ErrRegressed)) }, wentBack,
		},
		"source away": {func(f *fakeSource) { f.failLoads(errors.New(secret)) }, unconfirmed},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f := &fakeSource{seq: 5, content: "a"}
				l := newLive(t, f)
				runLive(t, l, idle())
				time.Sleep(2 * time.Second)
				if s, err := l.Value().Get(); err != nil || s.Revision != digestOf("a") || s.Sequence != 5 {
					t.Fatalf("Get = %+v, %v", s, err)
				}
				tc.change(f)
				time.Sleep(2 * time.Second) // the loads back off
				wantReport(t, f, 5, 0, tc.problem)
				time.Sleep(time.Minute)
				if _, err := l.Value().Get(); !errors.Is(err, live.ErrStale) {
					t.Errorf("Get = %v", err)
				}
				wantReport(t, f, 5, 0, tc.problem)
			})
		})
	}
}

// With the default report interval of 150 seconds here, these changes are only
// reported in time because they are looked for every second.
func TestLiveChangesReportedWithinASecond(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := &fakeSource{seq: 1, content: "a"}
		l := newLive(t, f, revisions.WithValueOptions(live.WithMaxAge(10*time.Minute), live.WithInterval(100*time.Millisecond)))
		var pending atomic.Int64
		pending.Store(3)
		runLive(t, l, revisions.Target{Invalidate: func() {}, Pending: func() int { return int(pending.Load()) }})
		time.Sleep(5 * time.Second)
		wantReport(t, f, 1, 3, "")
		sent := len(f.all())
		pending.Store(2) // neither reached nor left 0
		time.Sleep(5 * time.Second)
		if n := len(f.all()); n != sent {
			t.Errorf("%d more reports", n-sent)
		}
		for _, step := range []struct {
			change  func()
			pending int
			problem string
		}{
			{func() { pending.Store(0) }, 0, ""},
			{func() { pending.Store(4) }, 4, ""},
			{func() { f.failLoads(errors.New(secret)) }, 4, unconfirmed},
		} {
			step.change()
			time.Sleep(1200 * time.Millisecond) // a load, and the next look
			wantReport(t, f, 1, step.pending, step.problem)
		}
	})
}

func TestLiveReportInterval(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		opts []revisions.LiveOption
		want time.Duration
	}{
		"default": {nil, 7500 * time.Millisecond},
		"set":     {[]revisions.LiveOption{revisions.WithReportInterval(2500 * time.Millisecond)}, 2500 * time.Millisecond},
		"short":   {[]revisions.LiveOption{revisions.WithReportInterval(100 * time.Millisecond)}, 100 * time.Millisecond},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f := &fakeSource{seq: 1, content: "a"}
				runLive(t, newLive(t, f, tc.opts...), idle())
				time.Sleep(time.Minute)
				calls := f.calls()
				// The first two are the one at once and the one of the applied revision.
				for i := 2; i < len(calls); i++ {
					if d := calls[i].Sub(calls[i-1]); d != tc.want {
						t.Fatalf("report %d came %v after the one before, want %v", i, d, tc.want)
					}
				}
				if len(calls) < 5 {
					t.Fatalf("%d reports", len(calls))
				}
			})
		})
	}
}

// stepClock is the clock of the test bubble, set off by a step.
type stepClock struct{ step atomic.Int64 }

func (c *stepClock) Now() time.Time                         { return time.Now().Add(time.Duration(c.step.Load())) }
func (c *stepClock) After(d time.Duration) <-chan time.Time { return time.After(d) }

func TestLiveClockSetBack(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := &fakeSource{seq: 1, content: "a"}
		c := &stepClock{}
		runLive(t, newLive(t, f, revisions.WithLiveClock(c)), idle())
		time.Sleep(20 * time.Second)
		c.step.Store(int64(-time.Hour))
		before := len(f.calls())
		time.Sleep(time.Minute)
		calls := f.calls()[before:]
		if len(calls) < 7 {
			t.Fatalf("%d reports in the minute after the clock was set back", len(calls))
		}
		for i := 1; i < len(calls); i++ {
			if d := calls[i].Sub(calls[i-1]); d != 7500*time.Millisecond {
				t.Errorf("report %d came %v after the one before", i, d)
			}
		}
	})
}

// A revision is reported as soon as Invalidate returns, not at the next look.
func TestLiveAppliedReportedAtOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := &fakeSource{seq: 1, content: "a"}
		var applied, reported atomic.Int64
		f.onSend = func(r revisions.Follower) {
			if r.Sequence == 2 {
				reported.CompareAndSwap(0, time.Now().UnixNano())
			}
		}
		l := newLive(t, f)
		runLive(t, l, revisions.Target{
			Invalidate: func() {
				if l.Value().Status().Sequence == 2 {
					time.Sleep(1234 * time.Millisecond) // off the beat of the looks
					applied.Store(time.Now().UnixNano())
				}
			},
			Pending: func() int { return 0 },
		})
		time.Sleep(5 * time.Second)
		f.set(2, "b")
		time.Sleep(10 * time.Second)
		if a, r := applied.Load(), reported.Load(); a == 0 || r != a {
			t.Errorf("reported %v after it was applied", time.Duration(r-a))
		}
	})
}

// A failed report is tried again long before the next one is due.
func TestLiveFailedReportRetriedEarly(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := &fakeSource{seq: 1, content: "a"}
		runLive(t, newLive(t, f, revisions.WithReportInterval(20*time.Second)), idle())
		time.Sleep(5 * time.Second)
		f.mu.Lock()
		f.reportErr = errors.New("away")
		f.mu.Unlock()
		before := len(f.calls())
		time.Sleep(20 * time.Second) // the one that is due fails
		calls := f.calls()[before:]
		if len(calls) < 2 {
			t.Fatalf("%d attempts", len(calls))
		}
		if d := calls[1].Sub(calls[0]); d > time.Second {
			t.Errorf("tried again after %v", d)
		}
	})
}

// lingering is a Source whose Report takes a while to end with its context.
type lingering struct {
	*fakeSource
	ended atomic.Bool
}

func (s *lingering) Report(ctx context.Context, _ revisions.Follower) error {
	<-ctx.Done()
	time.Sleep(3 * time.Second)
	s.ended.Store(true)
	return ctx.Err()
}

func TestLiveRunWaitsForReport(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s := &lingering{fakeSource: &fakeSource{seq: 1, content: "a"}}
		l := newLive(t, s)
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error, 1)
		go func() { done <- l.Run(ctx, idle()) }()
		time.Sleep(time.Second)
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Errorf("Run = %v", err)
		}
		if !s.ended.Load() {
			t.Error("Run returned while a report was under way")
		}
	})
}

func TestLivePendingDoesNotReturn(t *testing.T) {
	t.Parallel()
	for name, exit := range map[string]bool{"blocks": false, "goexit": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f := &fakeSource{seq: 1, content: "a"}
				l := newLive(t, f)
				release := make(chan struct{})
				var stuck atomic.Bool
				ctx, cancel := context.WithCancel(t.Context())
				done := make(chan error, 1)
				go func() {
					done <- l.Run(ctx, revisions.Target{Invalidate: func() {}, Pending: func() int {
						if !stuck.Load() {
							return 0
						}
						if exit {
							runtime.Goexit()
						}
						<-release
						return 0
					}})
				}()
				time.Sleep(2 * time.Second)
				stuck.Store(true)
				time.Sleep(2 * time.Second)
				f.set(2, "b")
				time.Sleep(time.Minute)
				wantReport(t, f, 1, 0, "")
				cancel()
				synctest.Wait()
				returned := false
				select {
				case err := <-done:
					returned = true
					if !errors.Is(err, context.Canceled) {
						t.Errorf("Run = %v", err)
					}
				default:
				}
				// Only a Pending that blocks keeps Run from returning.
				if returned != exit {
					t.Errorf("Run returned: %t", returned)
				}
				if !returned {
					close(release)
					if err := <-done; !errors.Is(err, context.Canceled) {
						t.Errorf("Run = %v", err)
					}
				}
			})
		})
	}
}

// A callback of the application on the Value that blocks holds up Invalidate.
func TestLiveForeignCallbackBlocks(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := &fakeSource{seq: 1, content: "a"}
		l := newLive(t, f)
		release := make(chan struct{})
		t.Cleanup(func() { close(release) })
		l.Value().OnChange(func(s live.Snapshot[string]) {
			if s.Sequence == 2 {
				<-release
			}
		})
		var told atomic.Int64
		runLive(t, l, revisions.Target{Invalidate: func() { told.Add(1) }, Pending: func() int { return 0 }})
		time.Sleep(2 * time.Second)
		f.set(2, "b")
		time.Sleep(time.Minute)
		if s, err := l.Value().Get(); err != nil || s.Sequence != 2 || told.Load() != 1 {
			t.Errorf("Get = %d, %v; told %d times", s.Sequence, err, told.Load())
		}
		wantReport(t, f, 1, 0, "")
	})
}

// A load error that joins ErrUnchanged with another one confirms the document.
func TestLiveJoinedUnchangedConfirms(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := &fakeSource{seq: 1, content: "a"}
		l := newLive(t, f)
		runLive(t, l, idle())
		time.Sleep(2 * time.Second)
		f.failLoads(errors.Join(revisions.ErrUnchanged, errors.New("and broken")))
		time.Sleep(5 * time.Minute)
		if _, err := l.Value().Get(); err != nil {
			t.Error(err)
		}
	})
}

// A long wait with nothing new must not make the value stale.
func TestLiveLongWaitStaysFresh(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s, _, _ := newFollowed(t)
		publish(t, s, "rules", "v1")
		srv := httptest.NewTestServer(t, revisions.Handler(s, func(*http.Request) (string, error) { return "two", nil }))
		c, err := revisions.NewClient(srv.URL, srv.Client(), revisions.WithWait(20*time.Second))
		if err != nil {
			t.Fatal(err)
		}
		l, err := revisions.NewLive(c, "rules", compileText, revisions.WithValueOptions(live.WithMaxAge(time.Minute)))
		if err != nil {
			t.Fatal(err)
		}
		runLive(t, l, idle())
		time.Sleep(2 * time.Second)
		stale := 0
		for range 600 {
			time.Sleep(time.Second)
			if _, err := l.Value().Get(); err != nil {
				stale++
			}
		}
		if stale != 0 {
			t.Errorf("refused in %d of 600 seconds: %v", stale, l.Value().Status().LastError)
		}
	})
}

func TestNewLiveWait(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		wait, maxAge, interval time.Duration
		ok                     bool
	}{
		"default interval":          {22 * time.Second, time.Minute, 0, true},
		"default interval, reached": {22500 * time.Millisecond, time.Minute, 0, false},
		"own interval":              {29 * time.Second, time.Minute, time.Second, true},
		"own interval, twice":       {30 * time.Second, time.Minute, time.Second, false},
		"no wait":                   {0, 10 * time.Nanosecond, 0, true},
		"huge wait":                 {math.MaxInt64, time.Minute, 0, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			c, err := revisions.NewClient("http://example.com", nil, revisions.WithWait(tc.wait))
			if err != nil {
				t.Fatal(err)
			}
			opts := []live.Option{live.WithMaxAge(tc.maxAge)}
			if tc.interval != 0 {
				opts = append(opts, live.WithInterval(tc.interval))
			}
			_, err = revisions.NewLive(c, "rules", compileText, revisions.WithValueOptions(opts...))
			if (err == nil) != tc.ok || (err != nil && !errors.Is(err, revisions.ErrInvalidOption)) {
				t.Errorf("NewLive = %v", err)
			}
		})
	}
}

// logs is a slog.Handler that keeps the messages.
type logs struct {
	slog.Handler
	mu   sync.Mutex
	list []string
}

func (l *logs) Enabled(context.Context, slog.Level) bool { return true }

func (l *logs) Handle(_ context.Context, r slog.Record) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.list = append(l.list, r.Message)
	return nil
}

func (l *logs) messages() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.list)
}

func TestLiveFailingReports(t *testing.T) {
	t.Parallel()
	for name, hang := range map[string]bool{"refused": false, "hanging": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f := &fakeSource{seq: 1, content: "a", hang: hang}
				if !hang {
					f.reportErr = errors.New("away")
				}
				log := &logs{}
				runLive(t, newLive(t, f, revisions.WithLiveLogger(slog.New(log)), revisions.WithLiveLogger(nil)), idle())
				time.Sleep(2 * time.Minute)
				if n := len(f.calls()); n < 5 {
					t.Errorf("%d attempts", n)
				}
				f.mu.Lock()
				f.hang, f.reportErr = false, nil
				f.mu.Unlock()
				time.Sleep(time.Minute)
				wantReport(t, f, 1, 0, "")
				want := []string{"revisions: report failed", "revisions: report works again"}
				if got := log.messages(); !slices.Equal(got, want) {
					t.Errorf("logged %q", got)
				}
			})
		})
	}
}

// A report that hangs is given up after 10 seconds, and Run ends with its
// context also while one hangs.
func TestLiveReportTimeout(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := &fakeSource{seq: 1, content: "a", hang: true}
		runLive(t, newLive(t, f), idle())
		time.Sleep(25 * time.Second)
		calls := f.calls()
		if len(calls) < 2 {
			t.Fatalf("%d attempts", len(calls))
		}
		if d := calls[1].Sub(calls[0]); d < 10*time.Second || d > 12*time.Second {
			t.Errorf("second attempt after %v", d)
		}
	})
}

func TestLiveWithoutReports(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := &fakeSource{seq: 1, content: "a"}
		l, err := revisions.NewLive(f, "rules", compileText, revisions.WithoutReports(),
			revisions.WithValueOptions(live.WithMaxAge(48*time.Hour), nil))
		if err != nil {
			t.Fatal(err)
		}
		var told atomic.Int64
		runLive(t, l, revisions.Target{
			Invalidate: func() { told.Add(1) },
			Pending: func() int {
				t.Error("Pending was called")
				return 0
			},
		})
		time.Sleep(time.Second)
		if l.Applied().Sequence != 1 || told.Load() != 1 || len(f.calls()) != 0 {
			t.Errorf("applied %d, told %d, reports %d", l.Applied().Sequence, told.Load(), len(f.calls()))
		}
	})
}

// A revision loaded before Run is served, and applied and reported only once
// Run has told the target.
func TestLiveLoadedBeforeRun(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := &fakeSource{seq: 1, content: "a"}
		l := newLive(t, f, revisions.WithLiveClock(clock.System()))
		if s, err := l.Value().GetFresh(t.Context(), 0); err != nil || s.Value != "a" {
			t.Fatalf("GetFresh = %+v, %v", s, err)
		}
		time.Sleep(time.Second)
		if l.Applied() != (revisions.Head{}) || len(f.calls()) != 0 {
			t.Fatalf("applied %+v, %d reports", l.Applied(), len(f.calls()))
		}
		runLive(t, l, idle())
		time.Sleep(time.Second)
		wantReport(t, f, 1, 0, "")
	})
}

func TestLiveInvalidateDoesNotReturn(t *testing.T) {
	t.Parallel()
	for name, exit := range map[string]bool{"blocks": false, "goexit": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				f := &fakeSource{seq: 1, content: "a"}
				l := newLive(t, f)
				release := make(chan struct{})
				// Closed after Run has returned, which runLive below waits for:
				// it does not wait for Invalidate.
				t.Cleanup(func() { close(release) })
				var told atomic.Int64
				runLive(t, l, revisions.Target{
					Invalidate: func() {
						if told.Add(1) != 2 {
							return
						}
						if exit {
							t.SkipNow() // runtime.Goexit on the goroutine of the callback
						}
						<-release
					},
					Pending: func() int { return 0 },
				})
				time.Sleep(2 * time.Second)
				f.set(2, "b")
				time.Sleep(time.Minute)
				wantReport(t, f, 1, 0, "")
				if !exit {
					// Nor is a later one, which waits behind it.
					f.set(3, "c")
					time.Sleep(time.Minute)
					wantReport(t, f, 1, 0, "")
					if s, err := l.Value().Get(); err != nil || s.Sequence != 3 || told.Load() != 2 {
						t.Errorf("Get = %d, %v; told %d times", s.Sequence, err, told.Load())
					}
				}
				for _, r := range f.all() {
					if r.Sequence > 1 {
						t.Errorf("reported %d", r.Sequence)
					}
				}
			})
		})
	}
}

// A panic in Invalidate or Pending ends the process, so the test runs itself.
func TestLivePanicEndsProcess(t *testing.T) {
	t.Parallel()
	const env = "REVISIONS_TEST_PANIC"
	if in := os.Getenv(env); in != "" {
		panicIn(t, in)
		return
	}
	for _, in := range []string{"Invalidate", "Pending"} {
		t.Run(in, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			//nolint:gosec // the test binary runs itself
			cmd := osexec.CommandContext(ctx, os.Args[0], "-test.run=^TestLivePanicEndsProcess$")
			cmd.Env = append(os.Environ(), env+"="+in)
			out, err := cmd.CombinedOutput()
			var exit *osexec.ExitError
			if !errors.As(err, &exit) || !strings.Contains(string(out), "panic: boom in "+in) {
				t.Fatalf("child: %v\n%s", err, out)
			}
			if !strings.Contains(string(out), "reported 1\n") || strings.Contains(string(out), "reported 2\n") {
				t.Errorf("child reported:\n%s", out)
			}
		})
	}
}

// panicIn applies a first revision and panics while applying or counting the
// second. It does not return.
func panicIn(t *testing.T, in string) {
	t.Helper()
	f := &fakeSource{seq: 1, content: "a"}
	l := newLive(t, f)
	var told atomic.Int64
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	target := revisions.Target{
		Invalidate: func() {
			if told.Add(1) == 2 && in == "Invalidate" {
				panic("boom in Invalidate")
			}
		},
		Pending: func() int {
			if l.Applied().Sequence == 2 && in == "Pending" {
				panic("boom in Pending")
			}
			return 0
		},
	}
	f.onSend = func(r revisions.Follower) {
		_, _ = fmt.Fprintf(os.Stdout, "reported %d\n", r.Sequence)
		if r.Sequence == 1 {
			f.set(2, "b")
			l.Value().Kick()
		}
	}
	_ = l.Run(ctx, target)
	t.Fatal("no panic")
}

// onReport is a Store whose loads can be made to fail.
type onReport struct {
	*revisions.Store
	down atomic.Bool
}

func (s *onReport) Loader(name string) func(context.Context, revisions.Head) (revisions.Revision, revisions.Head, error) {
	load := s.Store.Loader(name)
	return func(ctx context.Context, have revisions.Head) (revisions.Revision, revisions.Head, error) {
		if s.down.Load() {
			return revisions.Revision{}, revisions.Head{}, errors.New(secret)
		}
		return load(ctx, have)
	}
}

// A new Live claims nothing of what the run before it reported.
func TestLiveRestartReportsNothingApplied(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s, _, _ := newFollowed(t)
		h := publish(t, s, "rules", "v1")
		if err := s.Report(t.Context(), serving("one", h)); err != nil {
			t.Fatal(err)
		}
		source := &onReport{Store: s}
		source.down.Store(true)
		runLive(t, newLive(t, source), idle())
		time.Sleep(1500 * time.Millisecond) // the report at once, and the one of the failed load
		c, err := s.Converged(t.Context(), "rules", h.Sequence)
		if err != nil {
			t.Fatal(err)
		}
		if c.Done() || len(c.Behind) != 1 || c.Behind[0].Sequence != 0 || c.Behind[0].Error != unconfirmed {
			t.Errorf("convergence = %+v", c)
		}
	})
}

// The process with the database and one that follows it over HTTP.
func TestLiveStoreAndClient(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		s, _, _ := newFollowed(t)
		publish(t, s, "rules", "v1")
		srv := httptest.NewTestServer(t, revisions.Handler(s, func(*http.Request) (string, error) { return "two", nil }))
		hc := srv.Client()
		c, err := revisions.NewClient(srv.URL, hc, revisions.WithWait(5*time.Second))
		if err != nil {
			t.Fatal(err)
		}
		two, err := revisions.NewLive(c, "rules", compileText, fresh)
		if err != nil {
			t.Fatal(err)
		}
		one := newLive(t, s)
		runLive(t, one, idle())
		runLive(t, two, idle())
		for _, content := range []string{"v2", "v3"} {
			latest := add(t, s, "rules", content)
			_, active, err := s.Active(t.Context(), "rules")
			if err != nil {
				t.Fatal(err)
			}
			h, err := s.Activate(t.Context(), revisions.Activation{Name: "rules", Number: latest.Number, ExpectActive: active.Number},
				one.Validate)
			if err != nil {
				t.Fatal(err)
			}
			time.Sleep(15 * time.Second)
			cv, err := s.Converged(t.Context(), "rules", h.Sequence)
			if err != nil {
				t.Fatal(err)
			}
			if !cv.Done() || len(cv.Missing("one", "two")) != 0 {
				t.Fatalf("convergence = %+v", cv)
			}
			for _, l := range []*revisions.Live[string]{one, two} {
				if v, err := l.Value().Get(); err != nil || v.Value != content || l.Applied().Digest != h.Digest {
					t.Errorf("Get = %+v, %v", v, err)
				}
			}
		}
	})
}

func TestLiveValidate(t *testing.T) {
	t.Parallel()
	l := newLive(t, &fakeSource{})
	for name, tc := range map[string]struct {
		name, content string
		ok            bool
	}{
		"good":       {"rules", "a", true},
		"bad":        {"rules", "bad", false},
		"blank":      {"rules", " ", false},
		"other name": {"other", "a", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := l.Validate(t.Context(), tc.name, []byte(tc.content))
			if (err == nil) != tc.ok {
				t.Errorf("Validate = %v", err)
			}
			if errors.Is(err, revisions.ErrInvalidDocument) {
				t.Error("the store wraps ErrInvalidDocument, not the validator")
			}
		})
	}
	if err := l.Validate(t.Context(), "other", []byte("a")); !errors.Is(err, revisions.ErrInvalidOption) {
		t.Errorf("Validate of another name = %v", err)
	}
}

// A panic of compile in an activation is the caller's.
func TestLiveValidatePanics(t *testing.T) {
	t.Parallel()
	l := newLive(t, &fakeSource{})
	defer func() {
		if r := recover(); r != secret {
			t.Errorf("recovered %v", r)
		}
	}()
	_ = l.Validate(t.Context(), "rules", []byte("panic"))
}

func TestNewLiveRefusals(t *testing.T) {
	t.Parallel()
	s, _ := newStore(t)
	client, err := revisions.NewClient("http://example.com", nil, revisions.WithWait(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeSource{}
	id := revisions.WithFollowerID("one")
	maxAge := func(d time.Duration) revisions.LiveOption { return revisions.WithValueOptions(live.WithMaxAge(d)) }
	tests := map[string]struct {
		source  revisions.Source
		name    string
		compile func(context.Context, string, []byte) (string, error)
		opts    []revisions.LiveOption
	}{
		"nil source":                 {nil, "rules", compileText, []revisions.LiveOption{id}},
		"nil store":                  {(*revisions.Store)(nil), "rules", compileText, []revisions.LiveOption{id}},
		"nil client":                 {(*revisions.Client)(nil), "rules", compileText, nil},
		"nil compile":                {f, "rules", nil, []revisions.LiveOption{id}},
		"name":                       {f, "Not A Name!", compileText, []revisions.LiveOption{id}},
		"store without ID":           {s, "rules", compileText, nil},
		"other source without ID":    {f, "rules", compileText, nil},
		"bad ID":                     {f, "rules", compileText, []revisions.LiveOption{revisions.WithFollowerID("")}},
		"maximum age":                {f, "rules", compileText, []revisions.LiveOption{id, maxAge(revisions.MaxFollowerAge + 1)}},
		"wait not below maximum age": {client, "rules", compileText, []revisions.LiveOption{maxAge(time.Minute)}},
		"interval at maximum age": {f, "rules", compileText, []revisions.LiveOption{
			id, maxAge(time.Minute), revisions.WithReportInterval(time.Minute),
		}},
		"interval of 0": {f, "rules", compileText, []revisions.LiveOption{id, revisions.WithReportInterval(0)}},
		"live option":   {f, "rules", compileText, []revisions.LiveOption{id, maxAge(-1)}},
		"nil clock":     {f, "rules", compileText, []revisions.LiveOption{id, revisions.WithLiveClock(nil)}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			l, err := revisions.NewLive(tc.source, tc.name, tc.compile, tc.opts...)
			if !errors.Is(err, revisions.ErrInvalidOption) || l != nil {
				t.Errorf("NewLive = %v, %v", l, err)
			}
		})
	}
	if _, err := revisions.NewLive(f, "rules", compileText, id, maxAge(-1)); !errors.Is(err, live.ErrInvalidOption) {
		t.Errorf("the error of policy/live is lost: %v", err)
	}
	if _, err := revisions.NewLive(s, "rules", compileText, revisions.WithoutReports(), nil); err != nil {
		t.Errorf("NewLive without reports = %v", err)
	}
}

func TestLiveRunRefusals(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		l := newLive(t, &fakeSource{seq: 1, content: "a"})
		for name, target := range map[string]revisions.Target{
			"no Invalidate": {Pending: idle().Pending},
			"no Pending":    {Invalidate: idle().Invalidate},
		} {
			if err := l.Run(t.Context(), target); !errors.Is(err, revisions.ErrInvalidOption) {
				t.Errorf("%s: Run = %v", name, err)
			}
		}
		runLive(t, l, idle()) // a refused call does not count
		synctest.Wait()
		if err := l.Run(t.Context(), idle()); !errors.Is(err, revisions.ErrInvalidOption) {
			t.Errorf("second Run = %v", err)
		}
	})
}

// For the race detector: publishing, reading and reporting at once.
func TestLiveConcurrent(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		f := &fakeSource{seq: 1, content: "a"}
		l := newLive(t, f)
		var pending atomic.Int64
		runLive(t, l, revisions.Target{
			Invalidate: func() { pending.Add(1) },
			Pending:    func() int { return int(pending.Load()) },
		})
		var wg sync.WaitGroup
		for range 4 {
			wg.Go(func() {
				for range 200 {
					applied := l.Applied().Sequence
					if s, err := l.Value().Get(); err == nil && s.Sequence < applied {
						t.Errorf("serving %d, applied %d", s.Sequence, applied)
					}
					time.Sleep(10 * time.Millisecond)
				}
			})
		}
		wg.Go(func() {
			for i := range 100 {
				f.set(uint64(i+2), strconv.Itoa(i))
				if _, err := l.Value().GetFresh(t.Context(), 0); err != nil {
					t.Error(err)
				}
				time.Sleep(15 * time.Millisecond)
			}
		})
		wg.Wait()
		time.Sleep(10 * time.Second)
		if l.Applied().Sequence != 101 || f.last().Sequence != 101 {
			t.Errorf("applied %d, reported %d", l.Applied().Sequence, f.last().Sequence)
		}
	})
}

func FuzzLiveValidate(f *testing.F) {
	for _, seed := range []string{"", " \n\t\r\n", "a", "\x00", "\xc2\xa0"} {
		f.Add([]byte(seed))
	}
	f.Fuzz(func(t *testing.T, content []byte) {
		compiled := false
		l, err := revisions.NewLive(&fakeSource{}, "rules", func(context.Context, string, []byte) (string, error) {
			compiled = true
			return "", nil
		}, revisions.WithoutReports())
		if err != nil {
			t.Fatal(err)
		}
		err = l.Validate(t.Context(), "rules", content)
		blank := len(bytes.TrimSpace(content)) == 0
		if compiled == blank || (err == nil) == blank {
			t.Errorf("blank %t: compiled %t, error %v", blank, compiled, err)
		}
	})
}
