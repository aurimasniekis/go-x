package docker

import (
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/workload/bootstrap"
	"github.com/aurimasniekis/go-x/workload/isolation"
)

// answers sees every request of a platform after the engine has answered it
// and before the platform gets the answer. An error loses the answer.
type answers struct {
	next  http.RoundTripper
	after func(call string) error
}

func (a answers) RoundTrip(r *http.Request) (*http.Response, error) {
	res, err := a.next.RoundTrip(r)
	if err != nil {
		return nil, err
	}
	if err := a.after(r.Method + " " + strings.TrimPrefix(r.URL.Path, apiVersion)); err != nil {
		_, _ = io.Copy(io.Discard, res.Body)
		_ = res.Body.Close()
		return nil, err
	}
	return res, nil
}

// startSetup is a prepared workload whose requests the test sees.
type startSetup struct {
	f    *fakeEngine
	in   isolation.Instance
	work string // the IDs of its containers
	rely string

	mu    sync.Mutex
	seen  []string
	after func(call string) error
}

func newStart(t *testing.T, interval time.Duration) *startSetup {
	t.Helper()
	s := &startSetup{f: newFake(t)}
	p := s.f.platform(t, WithCheckInterval(interval))
	p.api.client.Transport = answers{next: p.api.client.Transport, after: func(call string) error {
		s.mu.Lock()
		s.seen = append(s.seen, call)
		after := s.after
		s.mu.Unlock()
		if after != nil {
			return after(call)
		}
		return nil
	}}
	s.in = prepare(t, p, testLaunch("a"))
	s.f.locked(func() {
		s.work, s.rely = s.f.role("workload", "a", 1).id, s.f.role("relay", "a", 1).id
	})
	return s
}

func (s *startSetup) onAnswer(after func(call string) error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.after = after
}

// count is how often the platform got an answer to a call.
func (s *startSetup) count(call string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, c := range s.seen {
		if c == call {
			n++
		}
	}
	return n
}

func (s *startSetup) startCall() string { return "POST /containers/" + s.work + "/start" }

// until waits until the condition holds or the workload breaks.
func (s *startSetup) until(t *testing.T, condition func() bool) {
	t.Helper()
	within(t, "the watch", func() {
		for !condition() {
			select {
			case <-s.in.Broken():
				return
			case <-time.After(time.Millisecond):
			}
		}
	})
}

func (s *startSetup) broken() bool {
	select {
	case <-s.in.Broken():
		return true
	default:
		return false
	}
}

// The watch finds the workload running before the answer to the start has
// arrived: that is not somebody else's start.
func TestWatchDuringOwnStart(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		interval time.Duration
		// check makes the watch read everything back and waits for it.
		check func(*testing.T, *startSetup)
	}{
		"the periodic read-back": {5 * time.Millisecond, func(t *testing.T, s *startSetup) {
			t.Helper()
			// The third read of the network from here follows two whole
			// checks.
			var network string
			s.f.locked(func() {
				for _, n := range s.f.networks {
					if n.spec.Internal && n.spec.Labels[labelID] == "a" {
						network = "GET /networks/" + n.id
					}
				}
			})
			from := s.count(network)
			s.until(t, func() bool { return s.count(network) >= from+3 })
		}},
		"the read-back after the relay was started again": {24 * time.Hour, func(t *testing.T, s *startSetup) {
			t.Helper()
			inspect := "GET /containers/" + s.rely + "/json"
			from := s.count(inspect)
			s.f.locked(func() { s.f.end(s.f.containers[s.rely], bootstrap.ExitInterfaceLost) })
			// The relay is inspected before it is started again, twice by the
			// check after that, and by the event sent once that has begun.
			s.until(t, func() bool { return s.count(inspect) >= from+3 })
			s.f.locked(func() { s.f.emit("container", "die", s.rely, nil) })
			s.until(t, func() bool { return s.count(inspect) >= from+4 })
		}},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newStart(t, tt.interval)
			reached, release := make(chan struct{}), make(chan struct{})
			open := sync.OnceFunc(func() { close(release) })
			defer open()
			s.onAnswer(func(call string) error {
				if call == s.startCall() {
					close(reached)
					<-release
				}
				return nil
			})
			done := make(chan error, 1)
			go func() { done <- s.in.Start(t.Context()) }()
			<-reached
			tt.check(t, s)
			open()
			if err := <-done; err != nil {
				t.Errorf("Start = %v", err)
			}
			if s.broken() {
				t.Error("the workload broke")
			}
		})
	}
}

// Somebody else starts the workload after Start has read it back: it is not
// taken over, and a process that has ended is not run again.
func TestForeignStartDuringStart(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		at     string // the part of the call before which it happens
		status string
		asked  int // how often Start asks the engine to start
	}{
		"during the probe":                {"/wait", "running", 0},
		"during the probe, and has ended": {"/wait", "exited", 0},
		"as the call to start arrives":    {"/start", "running", 1},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newStart(t, 24*time.Hour)
			var once sync.Once
			s.f.locked(func() {
				s.f.gate = func(call string) {
					ours := strings.HasSuffix(call, tt.at)
					if tt.at == "/start" {
						ours = call == s.startCall()
					}
					if ours {
						once.Do(func() {
							s.f.locked(func() {
								c := s.f.containers[s.work]
								c.status, c.done = tt.status, make(chan struct{})
							})
						})
					}
				}
			})
			err := s.in.Start(t.Context())
			wantRefused(t, err, isolation.FailsClosed)
			if !errors.Is(err, isolation.ErrBroken) {
				t.Errorf("Start = %v", err)
			}
			if !s.broken() {
				t.Error("the workload did not break")
			}
			if n := s.count(s.startCall()); n != tt.asked {
				t.Errorf("asked %d times to start, want %d", n, tt.asked)
			}
			wantNothingLeft(t, s.f)
		})
	}
}

// A start that fails, or whose answer is lost, leaves nothing running, also
// when the workload cannot be removed.
func TestFailedStartLeavesNothingRunning(t *testing.T) {
	t.Parallel()
	refused := func(s *startSetup) {
		s.f.failOn("^" + s.startCall() + "$")
	}
	lost := func(s *startSetup) {
		s.onAnswer(func(call string) error {
			if call == s.startCall() {
				return errors.New("the answer is lost")
			}
			return nil
		})
	}
	tests := map[string]struct {
		fail    func(*startSetup)
		removal bool // the workload can be removed
	}{
		"the engine refuses":                       {refused, true},
		"the answer is lost":                       {lost, true},
		"the engine refuses and removal fails too": {refused, false},
		"the answer is lost and removal fails":     {lost, false},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newStart(t, 24*time.Hour)
			tt.fail(s)
			if !tt.removal {
				// From the call to start on, the engine removes nothing, so
				// that nothing else tells the watch.
				s.f.locked(func() {
					s.f.gate = func(call string) {
						if call == s.startCall() {
							s.f.failOn("^DELETE /")
							s.f.failOn("^POST /networks/")
						}
					}
				})
			}
			if err := s.in.Start(t.Context()); err == nil {
				t.Fatal("started")
			}
			if !tt.removal {
				within(t, "Wait", func() {
					if _, err := s.in.Wait(t.Context()); !errors.Is(err, isolation.ErrBroken) {
						t.Errorf("Wait = %v", err)
					}
				})
				s.f.locked(func() {
					if status := s.f.containers[s.work].status; status == "running" {
						t.Errorf("the workload is %s", status)
					}
				})
				s.f.locked(func() { clear(s.f.fail) })
				if err := s.in.Close(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			wantNothingLeft(t, s.f)
		})
	}
}

// The watch reads back while Close removes the objects: that is not a break.
func TestWatchDuringClose(t *testing.T) {
	t.Parallel()
	s := newStart(t, 5*time.Millisecond)
	if err := s.in.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	// The removal is held where the relay is gone and the workload still runs:
	// once that has ended too, there is nothing left to watch.
	reached, release := make(chan struct{}), make(chan struct{})
	open := sync.OnceFunc(func() { close(release) })
	defer open()
	s.f.locked(func() {
		s.f.gate = func(call string) {
			if call == "DELETE /containers/"+s.work {
				s.f.locked(func() { delete(s.f.containers, s.rely) })
				close(reached)
				<-release
			}
		}
	})
	done := make(chan error, 1)
	go func() { done <- s.in.Close(t.Context()) }()
	<-reached
	// Every check begins by asking what the engine is.
	from := s.count("GET /info")
	s.until(t, func() bool { return s.count("GET /info") >= from+3 })
	if s.broken() {
		t.Error("the workload broke")
	}
	open()
	if err := <-done; err != nil {
		t.Error(err)
	}
	if s.broken() {
		t.Error("the workload broke")
	}
	if !slices.Equal(s.f.left(), nil) {
		t.Errorf("left = %v", s.f.left())
	}
}
