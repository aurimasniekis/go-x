package natsoutbox_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aurimasniekis/go-x/natsoutbox"
	"github.com/aurimasniekis/go-x/outbox"
	"github.com/aurimasniekis/go-x/redact"
)

type fakeConn struct {
	mu     sync.Mutex
	down   bool
	err    error         // returned by Publish
	block  chan struct{} // Publish waits for it, when set
	got    []string
	closed int
}

func (c *fakeConn) Publish(_ context.Context, m outbox.Message) error {
	c.mu.Lock()
	block := c.block
	c.mu.Unlock()
	if block != nil {
		<-block
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed > 0 {
		return errors.New("published on a closed connection")
	}
	c.got = append(c.got, m.ID)
	return c.err
}

func (c *fakeConn) Connected() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return !c.down && c.closed == 0
}

func (c *fakeConn) Close() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closed++
}

func (c *fakeConn) set(f func(*fakeConn)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	f(c)
}

func (c *fakeConn) closes() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closed
}

func (c *fakeConn) ids() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.got)
}

// target is the settings of a test switch: what dialing them gives.
type target struct {
	conn *fakeConn
	err  error
	wait chan struct{} // the dial waits for it, when set
}

func dialTarget(_ context.Context, t target) (natsoutbox.Conn, error) {
	if t.wait != nil {
		<-t.wait
	}
	if t.err != nil {
		return nil, t.err
	}
	if t.conn == nil {
		return nil, nil //nolint:nilnil // the broken dial under test
	}
	return t.conn, nil
}

func newSwitch(t *testing.T, opts ...natsoutbox.SwitchOption) *natsoutbox.Switch[target] {
	t.Helper()
	sw, err := natsoutbox.NewSwitch(dialTarget, opts...)
	if err != nil {
		t.Fatal(err)
	}
	return sw
}

func apply(t *testing.T, sw *natsoutbox.Switch[target], to target) {
	t.Helper()
	if err := sw.Apply(t.Context(), to); err != nil {
		t.Fatal(err)
	}
}

func publish(t *testing.T, sw *natsoutbox.Switch[target], id string) error {
	t.Helper()
	return sw.Publish(t.Context(), outbox.Message{ID: id, Subject: "orders.created"})
}

func wantState(t *testing.T, sw *natsoutbox.Switch[target], want natsoutbox.State, since time.Time) {
	t.Helper()
	if got := sw.Status(); got.State != want || !got.Since.Equal(since) {
		t.Errorf("status = %v since %v, want %v since %v", got.State, got.Since, want, since)
	}
}

func TestNewSwitch(t *testing.T) {
	t.Parallel()
	if _, err := natsoutbox.NewSwitch[int](nil); !errors.Is(err, natsoutbox.ErrInvalidOption) {
		t.Errorf("nil dial = %v, want ErrInvalidOption", err)
	}
	sw := newSwitch(t, nil, natsoutbox.WithClock(nil), natsoutbox.WithRedactor(nil))
	if got := sw.Status(); got.State != natsoutbox.StateDisabled || got.Since.IsZero() {
		t.Errorf("new switch = %+v", got)
	}
	if err := publish(t, sw, "1"); !errors.Is(err, natsoutbox.ErrNotConnected) || natsoutbox.IsPermanent(err) {
		t.Errorf("publish = %v, want a temporary ErrNotConnected", err)
	}
}

func TestSwitchStatus(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		sw := newSwitch(t)
		start := time.Now()
		wantState(t, sw, natsoutbox.StateDisabled, start)

		// A failed first apply leaves no connection.
		time.Sleep(time.Second)
		boom := errors.New("boom")
		if err := sw.Apply(t.Context(), target{err: boom}); !errors.Is(err, boom) {
			t.Fatalf("apply = %v, want boom", err)
		}
		wantState(t, sw, natsoutbox.StateDisconnected, start.Add(time.Second))
		if got := sw.Status(); got.LastError != "boom" || !got.LastErrorAt.Equal(start.Add(time.Second)) {
			t.Errorf("status = %+v", got)
		}
		if err := sw.Apply(t.Context(), target{}); err == nil {
			t.Error("apply accepted a nil connection")
		}

		// A connection that has not been up yet is connecting.
		time.Sleep(time.Second)
		conn := &fakeConn{down: true}
		apply(t, sw, target{conn: conn})
		wantState(t, sw, natsoutbox.StateConnecting, start.Add(2*time.Second))
		if got := sw.Status(); got.LastError != "" || !got.LastErrorAt.IsZero() {
			t.Errorf("a successful apply kept the error: %+v", got)
		}

		time.Sleep(time.Second)
		conn.set(func(c *fakeConn) { c.down = false })
		wantState(t, sw, natsoutbox.StateConnected, start.Add(3*time.Second))

		// Publish notices a lost connection and does not send.
		time.Sleep(time.Second)
		conn.set(func(c *fakeConn) { c.down = true })
		if err := publish(t, sw, "1"); !errors.Is(err, natsoutbox.ErrNotConnected) {
			t.Errorf("publish = %v, want ErrNotConnected", err)
		}
		time.Sleep(time.Second)
		wantState(t, sw, natsoutbox.StateDisconnected, start.Add(4*time.Second))
		if len(conn.ids()) != 0 {
			t.Error("published while down")
		}

		sw.Disable()
		wantState(t, sw, natsoutbox.StateDisabled, start.Add(5*time.Second))
		if conn.closes() != 1 {
			t.Errorf("closed %d times", conn.closes())
		}
	})
}

func TestSwitchPublishErrors(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		err      error
		canceled bool
		recorded bool
	}{
		{name: "temporary", err: natsoutbox.ErrAckTimeout, recorded: true},
		{name: "permanent", err: natsoutbox.ErrInvalidSubject},
		{name: "caller gave up", err: context.Canceled, canceled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sw := newSwitch(t)
			defer sw.Close()
			apply(t, sw, target{conn: &fakeConn{err: tc.err}})
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tc.canceled {
				cancel()
			}
			if err := sw.Publish(ctx, outbox.Message{ID: "1"}); !errors.Is(err, tc.err) {
				t.Errorf("publish = %v, want %v", err, tc.err)
			}
			if got := sw.Status().LastError != ""; got != tc.recorded {
				t.Errorf("recorded = %v, want %v", got, tc.recorded)
			}
		})
	}
}

func TestSwitchRedactsErrors(t *testing.T) {
	t.Parallel()
	seed := "SU" + strings.Repeat("A", 56)
	registered := redact.New()
	registered.Add("hunter2-plain")
	for _, tc := range []struct{ name, msg, want string }{
		{"user and password", "dial nats://alice:s3cr3t@host:4222: refused", "dial nats://host:4222: refused"},
		{"token", "dial tls://t0ken@host:4222", "dial tls://host:4222"},
		{"odd password", `parse "nats://alice:pa ss/w,rd@host": bad`, `parse "nats://host": bad`},
		{"several", "nats://a:b@one,nats://c:d@two", "nats://one,nats://two"},
		{"no scheme", "cannot use alice:s3cr3t@host", "cannot use host"},
		{"seed", "bad seed " + seed, "bad seed [REDACTED]"},
		{"registered", "bad value hunter2-plain", "bad value [REDACTED]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sw := newSwitch(t, natsoutbox.WithRedactor(registered))
			cause := errors.New(tc.msg)
			err := sw.Apply(t.Context(), target{err: cause})
			if !errors.Is(err, cause) {
				t.Fatalf("apply = %v, want to wrap the cause", err)
			}
			if got := sw.Status().LastError; got != tc.want {
				t.Errorf("LastError = %q, want %q", got, tc.want)
			}
			if want := "natsoutbox: apply: " + tc.want; err.Error() != want {
				t.Errorf("error = %q, want %q", err, want)
			}
		})
	}
}

// Apply returns once the old connection is closed, which is after its
// publishes returned; new publishes use the new one meanwhile.
func TestSwitchSwapWaitsForPublishes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		cancel bool // Apply stops waiting
	}{{name: "wait"}, {name: "context ends", cancel: true}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				old, next := &fakeConn{block: make(chan struct{})}, &fakeConn{}
				sw := newSwitch(t)
				apply(t, sw, target{conn: old})
				published := make(chan error, 1)
				go func() { published <- publish(t, sw, "slow") }()
				synctest.Wait()

				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				applied := make(chan error, 1)
				go func() { applied <- sw.Apply(ctx, target{conn: next}) }()
				synctest.Wait()
				if err := publish(t, sw, "fast"); err != nil {
					t.Fatal(err)
				}
				if len(applied) != 0 || old.closes() != 0 {
					t.Fatal("the old connection did not wait for its publish")
				}
				if tc.cancel {
					cancel()
					if err := <-applied; err != nil {
						t.Fatalf("apply = %v, want nil: the swap happened", err)
					}
				}

				close(old.block)
				if err := <-published; err != nil {
					t.Fatal(err)
				}
				if !tc.cancel {
					if err := <-applied; err != nil {
						t.Fatal(err)
					}
				}
				synctest.Wait()
				if old.closes() != 1 || !slices.Equal(old.ids(), []string{"slow"}) || !slices.Equal(next.ids(), []string{"fast"}) {
					t.Errorf("old closed %d times with %v, next has %v", old.closes(), old.ids(), next.ids())
				}
				sw.Close()
			})
		})
	}
}

func TestSwitchApplyOrder(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		first, last := &fakeConn{}, &fakeConn{}
		gate := make(chan struct{})
		sw := newSwitch(t)
		results := make(chan error, 2)
		go func() { results <- sw.Apply(t.Context(), target{conn: first, wait: gate}) }()
		synctest.Wait()
		wantState(t, sw, natsoutbox.StateConnecting, time.Now())

		// One call gives up in the queue; the one behind it still waits.
		ctx, cancel := context.WithCancel(t.Context())
		gaveUp := make(chan error, 1)
		go func() { gaveUp <- sw.Apply(ctx, target{conn: &fakeConn{}}) }()
		synctest.Wait()
		go func() { results <- sw.Apply(t.Context(), target{conn: last}) }()
		synctest.Wait()
		cancel()
		if err := <-gaveUp; !errors.Is(err, context.Canceled) {
			t.Errorf("queued apply = %v, want context.Canceled", err)
		}
		synctest.Wait()
		if len(results) != 0 {
			t.Fatal("a queued apply did not wait")
		}

		close(gate)
		for range 2 {
			if err := <-results; err != nil {
				t.Fatal(err)
			}
		}
		if err := publish(t, sw, "1"); err != nil {
			t.Fatal(err)
		}
		if first.closes() != 1 || !slices.Equal(last.ids(), []string{"1"}) {
			t.Errorf("first closed %d times, last has %v", first.closes(), last.ids())
		}
		sw.Close()
	})
}

// Disable and Close win over the applies made before them.
func TestSwitchShutdownDuringApply(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		stop func(*natsoutbox.Switch[target])
		want error
		fail error // of the running dial
	}{
		{name: "disable", stop: (*natsoutbox.Switch[target]).Disable},
		{name: "disable, dial fails", stop: (*natsoutbox.Switch[target]).Disable, fail: errors.New("boom")},
		{name: "close", stop: (*natsoutbox.Switch[target]).Close, want: natsoutbox.ErrClosed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				dialing, queued := &fakeConn{}, &fakeConn{}
				gate := make(chan struct{})
				sw := newSwitch(t)
				results := make(chan error, 2)
				go func() { results <- sw.Apply(t.Context(), target{conn: dialing, err: tc.fail, wait: gate}) }()
				synctest.Wait()
				go func() { results <- sw.Apply(t.Context(), target{conn: queued}) }()
				synctest.Wait()

				tc.stop(sw)
				wantState(t, sw, natsoutbox.StateDisabled, time.Now())
				close(gate)
				for range 2 {
					if err := <-results; !errors.Is(err, tc.want) {
						t.Errorf("apply = %v, want %v", err, tc.want)
					}
				}
				wantClosed := 1
				if tc.fail != nil {
					wantClosed = 0 // there is no connection to close
				}
				if dialing.closes() != wantClosed || queued.closes() != 0 {
					t.Errorf("closed %d and %d times", dialing.closes(), queued.closes())
				}
				if got := sw.Status(); got.State != natsoutbox.StateDisabled || got.LastError != "" {
					t.Errorf("status = %+v", got)
				}
			})
		})
	}
}

func TestSwitchClose(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		conn := &fakeConn{block: make(chan struct{})}
		sw := newSwitch(t)
		apply(t, sw, target{conn: conn})
		go func() {
			if err := publish(t, sw, "1"); err != nil {
				t.Error(err)
			}
		}()
		synctest.Wait()

		done := make(chan struct{}, 2)
		for range 2 {
			go func() {
				sw.Close()
				done <- struct{}{}
			}()
		}
		synctest.Wait()
		if len(done) != 0 || conn.closes() != 0 {
			t.Fatal("Close did not wait for the publish")
		}
		close(conn.block)
		<-done
		<-done
		sw.Close()
		sw.Disable()
		if conn.closes() != 1 {
			t.Errorf("closed %d times", conn.closes())
		}
		if err := sw.Apply(t.Context(), target{conn: &fakeConn{}}); !errors.Is(err, natsoutbox.ErrClosed) {
			t.Errorf("apply = %v, want ErrClosed", err)
		}
		if err := publish(t, sw, "2"); !errors.Is(err, natsoutbox.ErrNotConnected) {
			t.Errorf("publish = %v, want ErrNotConnected", err)
		}
	})
}
