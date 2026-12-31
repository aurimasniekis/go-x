package wsserver_test

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/coder/websocket"

	"github.com/aurimasniekis/go-x/wsserver"
)

func TestEcho(t *testing.T) {
	t.Parallel()
	run(t, func(t *testing.T, e *env) {
		t.Helper()
		c := e.connect()
		defer c.drop()
		if got := c.conn.Protocol(); got != protocol {
			t.Errorf("Protocol = %q", got)
		}
		go c.write("hello")
		typ, b, err := c.conn.Read(t.Context())
		if err != nil || typ != wsserver.Text || string(b) != "hello" {
			t.Fatalf("Read = %v %q %v", typ, b, err)
		}
		if err := c.conn.Send(t.Context(), wsserver.Bulk, wsserver.Binary, b); err != nil {
			t.Fatal(err)
		}
		c.mustRead("hello")
	})
}

func TestSendInvalid(t *testing.T) {
	t.Parallel()
	run(t, func(t *testing.T, e *env) {
		t.Helper()
		c := e.connect()
		defer c.drop()
		for name, err := range map[string]error{
			"priority": c.conn.Send(t.Context(), wsserver.Priority(7), wsserver.Text, nil),
			"type":     c.conn.TrySend(wsserver.Bulk, 0, nil),
		} {
			if !errors.Is(err, wsserver.ErrInvalidOption) {
				t.Errorf("%s: %v", name, err)
			}
		}
		canceled, cancel := context.WithCancel(t.Context())
		cancel()
		if err := c.conn.Send(canceled, wsserver.Bulk, wsserver.Text, nil); !errors.Is(err, context.Canceled) {
			t.Errorf("Send with a canceled context: %v", err)
		}
	})
}

func TestCanceledReadKeepsTheConnection(t *testing.T) {
	t.Parallel()
	run(t, func(t *testing.T, e *env) {
		t.Helper()
		c := e.connect()
		defer c.drop()
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		if _, _, err := c.conn.Read(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Read = %v", err)
		}
		if _, _, err := c.conn.Read(ctx); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("Read with an ended context = %v", err)
		}
		go c.write("still here")
		if _, b, err := c.conn.Read(t.Context()); err != nil || string(b) != "still here" {
			t.Fatalf("Read = %q %v", b, err)
		}
	})
}

func TestCloseFlushes(t *testing.T) {
	t.Parallel()
	run(t, func(t *testing.T, e *env) {
		t.Helper()
		c := e.connect()
		defer c.drop()
		for _, m := range []string{"one", "two", "three"} {
			if err := c.conn.TrySend(wsserver.Bulk, wsserver.Text, []byte(m)); err != nil {
				t.Fatal(err)
			}
		}
		closed := make(chan error, 2)
		for range 2 {
			go func() { closed <- c.conn.Close(wsserver.StatusNormal, "bye") }()
		}
		c.mustRead("one")
		c.mustRead("two")
		c.mustRead("three")
		c.wantClose(1000, "bye")
		for range 2 {
			if err := <-closed; err != nil {
				t.Fatal(err)
			}
		}
		if err := c.conn.Close(wsserver.StatusNormal, ""); err != nil {
			t.Fatal(err)
		}
		wantCause(t, c.conn, wsserver.ErrClosed)
		if err := c.conn.Send(t.Context(), wsserver.Bulk, wsserver.Text, nil); !errors.Is(err, wsserver.ErrClosed) {
			t.Errorf("Send after Close: %v", err)
		}
		if err := c.conn.TrySend(wsserver.Bulk, wsserver.Text, nil); !errors.Is(err, wsserver.ErrClosed) {
			t.Errorf("TrySend after Close: %v", err)
		}
		if _, _, err := c.conn.Read(t.Context()); !errors.Is(err, wsserver.ErrClosed) {
			t.Errorf("Read after Close: %v", err)
		}
	})
}

// A message handled by the reader before the end is not returned after it.
func TestNoReadAfterTheEnd(t *testing.T) {
	t.Parallel()
	run(t, func(t *testing.T, e *env) {
		t.Helper()
		c := e.connect()
		defer c.drop()
		c.write("too late")
		synctest.Wait() // the reader now waits for Read
		go c.closeStatus()
		if err := c.conn.Close(wsserver.StatusNormal, ""); err != nil {
			t.Fatal(err)
		}
		if _, b, err := c.conn.Read(t.Context()); !errors.Is(err, wsserver.ErrClosed) {
			t.Fatalf("Read = %q %v", b, err)
		}
	})
}

func TestCloseWithASilentPeer(t *testing.T) {
	t.Parallel()
	run(t, func(t *testing.T, e *env) {
		t.Helper()
		c := e.connect()
		defer c.drop()
		if err := c.conn.TrySend(wsserver.Bulk, wsserver.Text, []byte("never read")); err != nil {
			t.Fatal(err)
		}
		start := time.Now() // the bubble's clock
		if err := c.conn.Close(wsserver.StatusNormal, ""); err != nil {
			t.Fatal(err)
		}
		if got := time.Since(start); got != 5*time.Second {
			t.Errorf("Close took %v of fake time, want the close timeout", got)
		}
	})
}

func TestCloseInvalid(t *testing.T) {
	t.Parallel()
	run(t, func(t *testing.T, e *env) {
		t.Helper()
		c := e.connect()
		defer c.drop()
		for _, tc := range []struct {
			code   wsserver.StatusCode
			reason string
		}{
			{1005, ""},
			{1009, ""},
			{2999, ""},
			{5000, ""},
			{wsserver.StatusNormal, strings.Repeat("a", 124)},
			{wsserver.StatusNormal, "\xff"},
		} {
			if err := c.conn.Close(tc.code, tc.reason); !errors.Is(err, wsserver.ErrInvalidOption) {
				t.Errorf("Close(%d, %d bytes) = %v", tc.code, len(tc.reason), err)
			}
		}
		if err := c.conn.Err(); err != nil {
			t.Fatalf("the connection ended: %v", err)
		}
		go c.wantClose(4000, strings.Repeat("a", 123))
		if err := c.conn.Close(4000, strings.Repeat("a", 123)); err != nil {
			t.Fatal(err)
		}
	})
}

func TestPeerCloses(t *testing.T) {
	t.Parallel()
	run(t, func(t *testing.T, e *env) {
		t.Helper()
		c := e.connect()
		if err := c.ws.Close(websocket.StatusCode(4001), "leaving"); err != nil {
			t.Fatal(err)
		}
		<-c.conn.Done()
		var ce *wsserver.CloseError
		if !errors.As(c.conn.Err(), &ce) || ce.Code != 4001 || ce.Reason != "leaving" {
			t.Fatalf("cause = %#v", c.conn.Err())
		}
		if strings.Contains(ce.Error(), "leaving") {
			t.Error("Error shows the reason")
		}
	})
}

func TestPeerVanishes(t *testing.T) {
	t.Parallel()
	for name, send := range map[string]bool{"idle": false, "while writing": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run(t, func(t *testing.T, e *env) {
				t.Helper()
				c := e.connect()
				if send {
					if err := c.conn.TrySend(wsserver.Bulk, wsserver.Text, []byte("x")); err != nil {
						t.Fatal(err)
					}
					synctest.Wait()
				}
				c.drop()
				<-c.conn.Done()
				var ce *wsserver.CloseError
				if !errors.As(c.conn.Err(), &ce) || ce.Code != 1006 {
					t.Fatalf("cause = %v", c.conn.Err())
				}
			})
		})
	}
}

// With a message pending for Read the reader notices nothing, so the writer
// has to.
func TestPeerVanishesWhileTheReaderWaits(t *testing.T) {
	t.Parallel()
	run(t, func(t *testing.T, e *env) {
		t.Helper()
		c := e.connect()
		c.write("pending")
		synctest.Wait()
		c.drop()
		if err := c.conn.TrySend(wsserver.Bulk, wsserver.Text, []byte("x")); err != nil {
			t.Fatal(err)
		}
		<-c.conn.Done()
		var ce *wsserver.CloseError
		if !errors.As(c.conn.Err(), &ce) || ce.Code != 1006 {
			t.Fatalf("cause = %v", c.conn.Err())
		}
	})
}

func TestReadLimit(t *testing.T) {
	t.Parallel()
	run(t, func(t *testing.T, e *env) {
		t.Helper()
		e.opts = []wsserver.ConnOption{wsserver.WithReadLimit(8)}
		c := e.connect()
		defer c.drop()
		written := make(chan struct{})
		go func() {
			defer close(written)
			// The write may fail: the server stops at the limit.
			_ = c.ws.Write(t.Context(), websocket.MessageText, []byte("more than eight bytes"))
		}()
		c.wantClose(1009, "read limited at 9 bytes")
		wantCause(t, c.conn, wsserver.ErrMessageTooBig)
		<-written
	})
}

func TestPing(t *testing.T) {
	t.Parallel()
	opts := []wsserver.ConnOption{wsserver.WithPing(10*time.Second, 2*time.Second)}

	t.Run("answered", func(t *testing.T) {
		t.Parallel()
		run(t, func(t *testing.T, e *env) {
			t.Helper()
			e.opts = opts
			c := e.connect()
			defer c.drop()
			go c.closeStatus() // reading answers pings
			time.Sleep(time.Minute)
			if err := c.conn.Err(); err != nil {
				t.Fatal(err)
			}
		})
	})

	// A peer that reads nothing blocks the ping write. The library gives that
	// write five seconds, which a longer pong wait lets expire first.
	for name, timeout := range map[string]time.Duration{"no pong": 2 * time.Second, "blocked write": time.Hour} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run(t, func(t *testing.T, e *env) {
				t.Helper()
				e.opts = []wsserver.ConnOption{wsserver.WithPing(10*time.Second, timeout)}
				c := e.connect()
				defer c.drop()
				wantCause(t, c.conn, wsserver.ErrPingTimeout)
			})
		})
	}

	// The reader waits for Read, so no pong can be seen: the peer is not
	// taken for dead until the application reads again.
	t.Run("waiting reader", func(t *testing.T) {
		t.Parallel()
		run(t, func(t *testing.T, e *env) {
			t.Helper()
			e.opts = opts
			c := e.connect()
			defer c.drop()
			c.write("pending")
			go c.closeStatus()
			// The ping goes out at 10 s. The client's pong waits for the
			// server to read, which the library allows for 5 s.
			time.Sleep(13 * time.Second)
			if err := c.conn.Err(); err != nil {
				t.Fatal(err)
			}
			if _, _, err := c.conn.Read(t.Context()); err != nil {
				t.Fatal(err)
			}
			time.Sleep(time.Minute)
			if err := c.conn.Err(); err != nil {
				t.Fatal(err)
			}
		})
	})

	// The ping waits behind a data write that the peer takes slowly.
	t.Run("slow write", func(t *testing.T) {
		t.Parallel()
		run(t, func(t *testing.T, e *env) {
			t.Helper()
			e.opts = []wsserver.ConnOption{
				wsserver.WithPing(10*time.Second, 2*time.Second),
				wsserver.WithWriteTimeout(time.Minute),
			}
			c := e.connect()
			defer c.drop()
			if err := c.conn.TrySend(wsserver.Bulk, wsserver.Text, []byte("slow")); err != nil {
				t.Fatal(err)
			}
			time.Sleep(14 * time.Second) // past the ping and its wait
			if err := c.conn.Err(); err != nil {
				t.Fatal(err)
			}
			c.mustRead("slow")
		})
	})

	// Messages from the peer show that it is alive.
	t.Run("received messages", func(t *testing.T) {
		t.Parallel()
		run(t, func(t *testing.T, e *env) {
			t.Helper()
			e.opts = opts
			c := e.connect()
			defer c.drop()
			got := make(chan struct{})
			go func() {
				for {
					if _, _, err := c.conn.Read(t.Context()); err != nil {
						close(got)
						return
					}
				}
			}()
			// The client never reads, so it answers no ping, but it sends
			// while the server waits for one. Its socket is not read while
			// the ping write is blocked, so the server reads here.
			time.Sleep(11 * time.Second)
			c.write("alive")
			synctest.Wait()
			time.Sleep(1500 * time.Millisecond)
			if err := c.conn.Err(); err != nil {
				t.Fatal(err)
			}
			wantCause(t, c.conn, wsserver.ErrPingTimeout)
			<-got
		})
	})
}

func TestWriteTimeout(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		opts    []wsserver.ConnOption
		timeout time.Duration
	}{
		"default": {nil, 30 * time.Second},
		"set":     {[]wsserver.ConnOption{wsserver.WithWriteTimeout(2 * time.Second)}, 2 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run(t, func(t *testing.T, e *env) {
				t.Helper()
				e.opts = tc.opts
				c := e.connect()
				defer c.drop()
				start := time.Now()
				if err := c.conn.TrySend(wsserver.Bulk, wsserver.Text, []byte("never read")); err != nil {
					t.Fatal(err)
				}
				wantCause(t, c.conn, wsserver.ErrWriteTimeout)
				if got := time.Since(start); got < tc.timeout || got > 2*tc.timeout {
					t.Errorf("ended after %v of fake time", got)
				}
			})
		})
	}
}

// A full queue makes Send wait; room, its context and the end wake it.
func TestSendWaits(t *testing.T) {
	t.Parallel()
	run(t, func(t *testing.T, e *env) {
		t.Helper()
		e.opts = []wsserver.ConnOption{wsserver.WithBulkQueue(1, 16)}
		c := e.connect()
		defer c.drop()
		send := func(ctx context.Context, m string) <-chan error {
			res := make(chan error, 1)
			go func() { res <- c.conn.Send(ctx, wsserver.Bulk, wsserver.Text, []byte(m)) }()
			synctest.Wait()
			return res
		}
		if err := <-send(t.Context(), "one"); err != nil {
			t.Fatal(err)
		}
		waiting := send(t.Context(), "two")
		ctx, cancel := context.WithCancel(t.Context())
		behind := send(ctx, "behind")
		if err := c.conn.TrySend(wsserver.Bulk, wsserver.Text, nil); !errors.Is(err, wsserver.ErrQueueFull) {
			t.Fatalf("TrySend = %v", err)
		}
		cancel()
		if err := <-behind; !errors.Is(err, context.Canceled) {
			t.Fatalf("Send = %v", err)
		}
		c.mustRead("one")
		if err := <-waiting; err != nil {
			t.Fatal(err)
		}
		c.mustRead("two")

		if err := <-send(t.Context(), "three"); err != nil {
			t.Fatal(err)
		}
		ctx, cancel = context.WithCancel(t.Context())
		waiting = send(ctx, "four")
		cancel()
		if err := <-waiting; !errors.Is(err, context.Canceled) {
			t.Fatalf("Send = %v", err)
		}
		waiting, behind = send(t.Context(), "five"), send(t.Context(), "six")
		go c.closeStatus()
		if err := c.conn.Close(wsserver.StatusNormal, ""); err != nil {
			t.Fatal(err)
		}
		for _, res := range []<-chan error{waiting, behind} {
			if err := <-res; !errors.Is(err, wsserver.ErrClosed) {
				t.Errorf("Send = %v", err)
			}
		}
		if err := c.conn.Send(t.Context(), wsserver.Bulk, wsserver.Text, make([]byte, 17)); !errors.Is(err, wsserver.ErrClosed) {
			t.Errorf("Send = %v", err)
		}
	})
}

func TestCloseStatus(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		code wsserver.StatusCode
		ok   bool
		want int
		warn bool
	}{
		{name: "chosen", code: 4401, ok: true, want: 4401},
		{name: "declined", code: 4401, want: 1001},
		{name: "invalid", code: 1006, ok: true, want: 1001, warn: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			run(t, func(t *testing.T, e *env) {
				t.Helper()
				e.opts = []wsserver.ConnOption{wsserver.WithCloseStatus(
					func(cause error) (wsserver.StatusCode, string, bool) {
						if !errors.Is(cause, wsserver.ErrClosed) {
							return 0, "", false
						}
						return tc.code, "", tc.ok
					})}
				e.handle = func(*wsserver.Conn, *http.Request) {}
				c := e.connect()
				defer c.drop()
				c.wantClose(tc.want, "")
				if got := strings.Contains(e.logs.String(), "close status refused"); got != tc.warn {
					t.Errorf("warned = %v", got)
				}
			})
		})
	}
}

func TestContext(t *testing.T) {
	t.Parallel()
	run(t, func(t *testing.T, e *env) {
		t.Helper()
		c := e.connect()
		defer c.drop()
		open, cancelOpen := c.conn.Context(t.Context())
		defer cancelOpen()
		released, release := c.conn.Context(t.Context())
		release()
		if !errors.Is(context.Cause(released), context.Canceled) {
			t.Errorf("cause after release = %v", context.Cause(released))
		}
		go c.closeStatus()
		if err := c.conn.Close(wsserver.StatusNormal, ""); err != nil {
			t.Fatal(err)
		}
		<-open.Done()
		late, cancelLate := c.conn.Context(t.Context())
		defer cancelLate()
		for _, ctx := range []context.Context{open, late} {
			if !errors.Is(context.Cause(ctx), wsserver.ErrClosed) {
				t.Errorf("cause = %v", context.Cause(ctx))
			}
		}
	})
}

// The connection ends when its handler returns or panics.
func TestHandlerEnds(t *testing.T) {
	t.Parallel()
	for name, end := range map[string]func(){
		"returns": func() {},
		"panics":  func() { panic(http.ErrAbortHandler) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run(t, func(t *testing.T, e *env) {
				t.Helper()
				release := make(chan struct{})
				e.handle = func(c *wsserver.Conn, _ *http.Request) {
					if err := c.TrySend(wsserver.Bulk, wsserver.Text, []byte("first")); err != nil {
						t.Error(err)
					}
					if err := c.TrySend(wsserver.Bulk, wsserver.Text, []byte("dropped")); err != nil {
						t.Error(err)
					}
					<-release
					end()
				}
				c := e.connect()
				defer c.drop()
				synctest.Wait()
				close(release)
				wantCause(t, c.conn, wsserver.ErrClosed)
				c.mustRead("first")
				if _, err := c.read(); websocket.CloseStatus(err) != websocket.StatusGoingAway {
					t.Errorf("read = %v", err)
				}
			})
		})
	}
}

// Many senders, readers and closers at once, for the race detector. Only
// totals and each sender's order are asserted.
func TestConcurrentUse(t *testing.T) {
	t.Parallel()
	run(t, func(t *testing.T, e *env) {
		t.Helper()
		c := e.connect()
		defer c.drop()
		const senders, messages = 8, 20
		for s := range senders {
			go func() {
				for i := range messages {
					pr := wsserver.Priority(s % 2)
					if err := c.conn.Send(t.Context(), pr, wsserver.Binary, []byte{byte(s), byte(i)}); err != nil {
						t.Error(err)
						return
					}
				}
			}()
		}
		var next [senders]byte
		for range senders * messages {
			_, b, err := c.ws.Read(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if b[1] != next[b[0]] {
				t.Fatalf("sender %d: got message %d, want %d", b[0], b[1], next[b[0]])
			}
			next[b[0]]++
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			for {
				if _, _, err := c.conn.Read(t.Context()); err != nil {
					return
				}
			}
		}()
		for range 4 {
			go func() {
				// Both may fail once the connection is ending.
				_ = c.conn.TrySend(wsserver.Bulk, wsserver.Text, []byte("late"))
				_ = c.conn.Close(wsserver.StatusNormal, "")
			}()
		}
		go func() {
			if err := e.ws.Shutdown(t.Context()); err != nil {
				t.Error(err)
			}
		}()
		c.closeStatus()
		<-done
	})
}
