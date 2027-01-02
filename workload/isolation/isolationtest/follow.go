package isolationtest

import (
	"bytes"
	"context"
	"strings"
	"sync"
	"time"

	"github.com/aurimasniekis/go-x/workload/isolation"
)

// The lines that a followed workload writes, before the following starts and
// while it runs.
const (
	soFarOut = "isolationtest-so-far-stdout\n"
	soFarErr = "isolationtest-so-far-stderr\n"
	laterOut = "isolationtest-later-stdout\n"
	laterErr = "isolationtest-later-stderr\n"
	lastOut  = "isolationtest-last-stdout\n"
	lastErr  = "isolationtest-last-stderr\n"
)

// followSilence is how long a follow is given to show that it goes on while
// the workload writes nothing.
const followSilence = 500 * time.Millisecond

// stream collects what is followed and says when more has come.
type stream struct {
	mu   sync.Mutex
	text bytes.Buffer
	more chan struct{} // closed and replaced at each write
}

func newStream() *stream { return &stream{more: make(chan struct{})} }

// Write implements io.Writer.
func (s *stream) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.text.Write(p)
	close(s.more)
	s.more = make(chan struct{})
	return len(p), nil
}

func (s *stream) read() (string, <-chan struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.text.String(), s.more
}

// has waits until the stream holds line, the call that writes it has ended or
// ctx has.
func (s *stream) has(ctx context.Context, line string, ended <-chan struct{}) bool {
	for {
		text, more := s.read()
		if strings.Contains(text, line) {
			return true
		}
		select {
		case <-more:
		case <-ended:
			text, _ = s.read()
			return strings.Contains(text, line)
		case <-ctx.Done():
			return false
		}
	}
}

// following is one call of FollowLogs in the background.
type following struct {
	out, errOut *stream
	ended       chan struct{} // closed when the call has returned
	err         error         // read it after ended is closed
	cancel      context.CancelFunc
}

func (r *run) follow(f isolation.LogFollower) *following {
	ctx, cancel := context.WithCancel(r.t.Context())
	c := &following{out: newStream(), errOut: newStream(), ended: make(chan struct{}), cancel: cancel}
	r.t.Cleanup(cancel)
	go func() {
		defer close(c.ended)
		c.err = f.FollowLogs(ctx, c.out, c.errOut)
	}()
	return c
}

// returned waits for the call to return. A call that does not is canceled.
func (r *run) returned(c *following, after string) bool {
	select {
	case <-c.ended:
		return true
	case <-r.next().Done():
		r.violate("FollowLogs did not return %s", after)
		c.cancel()
		return false
	}
}

// arrived requires that the lines come while the call follows.
func (r *run) arrived(c *following, what, out, errOut string) bool {
	ctx := r.next()
	errTo := c.errOut
	if r.f.OneLog {
		errTo = c.out
	}
	if c.out.has(ctx, out, c.ended) && errTo.has(ctx, errOut, c.ended) {
		return true
	}
	r.violate("FollowLogs did not write %s", what)
	c.cancel()
	return false
}

// once requires that each line is there once, on its own stream only. With
// Fixture.OneLog that stream is stdout for every line.
func (r *run) once(from string, c *following, out, errOut []string) {
	stdout, _ := c.out.read()
	stderr, _ := c.errOut.read()
	check := func(line, own, other, name string) {
		if n := strings.Count(own, line); n != 1 {
			r.violate("%s wrote %q %d times to %s, want once", from, strings.TrimSpace(line), n, name)
		}
		if strings.Contains(other, line) {
			r.violate("%s wrote %q to the other stream than %s", from, strings.TrimSpace(line), name)
		}
	}
	for _, line := range out {
		check(line, stdout, stderr, "stdout")
	}
	for _, line := range errOut {
		if r.f.OneLog {
			check(line, stdout, stderr, "stdout")
		} else {
			check(line, stderr, stdout, "stderr")
		}
	}
}

// write makes the workload write, if the hook can.
func (r *run) write(l isolation.Launch, out, errOut string) bool {
	if err := r.f.Write(r.next(), l, out, errOut); err != nil {
		r.missing("Write hook failed: " + err.Error())
		return false
	}
	return true
}

// follower prepares a workload whose instance can be followed.
func (r *run) follower(l isolation.Launch) (isolation.Instance, isolation.LogFollower, bool) {
	in, ok := r.prepare(r.f.Platform, l)
	if !ok {
		return nil, nil, false
	}
	f, ok := in.(isolation.LogFollower)
	if !ok {
		if r.f.meansFollowing(r.f.Platform) {
			r.violate("the fixture has Write, OneLog or Exit, but %s", followLacking)
		} else {
			r.missing(followLacking)
		}
		r.close(in)
	}
	return in, f, ok
}

func (r *run) followLogs() {
	l := r.launch("follow", 1)
	in, f, ok := r.follower(l)
	if !ok {
		return
	}
	early, cancel := r.context()
	defer cancel()
	if err := f.FollowLogs(early, newStream(), newStream()); err == nil {
		r.violate("FollowLogs succeeded before Start")
	} else if early.Err() != nil {
		r.violate("FollowLogs blocked before Start instead of failing")
	}
	if r.f.Write == nil || r.f.Exit == nil {
		r.missing("no Write or no Exit hook")
		r.close(in)
		return
	}
	if r.start(in) {
		r.followToTheEnd(in, f, l)
	}
	r.close(in)
	r.followCanceled()
}

// followToTheEnd follows a workload until it ends by itself, and then the ended
// one.
func (r *run) followToTheEnd(in isolation.Instance, f isolation.LogFollower, l isolation.Launch) {
	if !r.write(l, soFarOut, soFarErr) {
		return
	}
	c := r.follow(f)
	if !r.arrived(c, "the output so far", soFarOut, soFarErr) {
		return
	}
	// A second call at the same time, as LogFollower allows.
	second := r.follow(f)
	defer second.cancel()
	if !r.arrived(second, "the output so far to a second call", soFarOut, soFarErr) {
		c.cancel()
		return
	}
	if !r.write(l, laterOut, laterErr) || !r.arrived(c, "the later output", laterOut, laterErr) {
		c.cancel()
		return
	}
	running, done := context.WithTimeout(r.t.Context(), min(r.f.Timeout, followSilence))
	defer done()
	select {
	case <-c.ended:
		r.violate("FollowLogs returned while the workload runs")
	case <-running.Done():
	}
	// Nothing waits for these: a follower that stops at the end loses them.
	if !r.write(l, lastOut, lastErr) || !r.exits(in, l) || !r.returned(c, "after the workload ended") {
		c.cancel()
		return
	}
	if c.err != nil {
		r.violate("FollowLogs of a workload that ended failed: %v", c.err)
	}
	all := []string{soFarOut, laterOut, lastOut}
	allErr := []string{soFarErr, laterErr, lastErr}
	r.once("FollowLogs", c, all, allErr)
	if r.returned(second, "after the workload ended, for a second call") {
		if second.err != nil {
			r.violate("a second FollowLogs of a workload failed: %v", second.err)
		}
		r.once("a second FollowLogs", second, all, allErr)
	}

	again := r.follow(f)
	if !r.returned(again, "for a workload that had ended") {
		return
	}
	if again.err != nil {
		r.violate("FollowLogs of an ended workload failed: %v", again.err)
	}
	r.once("FollowLogs of an ended workload", again, all, allErr)
}

// followCanceled ends the context of a follow while the workload runs.
func (r *run) followCanceled() {
	l := r.launch("follow-canceled", 1)
	in, f, ok := r.follower(l)
	if !ok {
		return
	}
	defer r.close(in)
	if !r.start(in) || !r.write(l, soFarOut, soFarErr) {
		return
	}
	c := r.follow(f)
	if !r.arrived(c, "the output so far", soFarOut, soFarErr) {
		return
	}
	c.cancel()
	if r.returned(c, "after its context ended") && c.err == nil {
		r.violate("FollowLogs returned nil after its context ended, while the workload runs")
	}
}
