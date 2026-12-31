package wsserver

import (
	"context"
	"errors"
	"net"
	"strings"
	"testing"
	"testing/synctest"
)

func drain(q *sendQueue) string {
	var out strings.Builder
	for {
		m, pr, ok := q.pop()
		if !ok {
			return out.String()
		}
		out.Write(m.data)
		q.release(pr, len(m.data))
	}
}

func push(t *testing.T, q *sendQueue, pr Priority, data string) {
	t.Helper()
	if err := q.tryPush(pr, Text, []byte(data)); err != nil {
		t.Fatalf("tryPush(%q): %v", data, err)
	}
}

func roomy() *sendQueue { return newSendQueue(bounds{100, 1000}, bounds{100, 1000}) }

func TestQueueOrder(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		control, bulk int
		want          string
	}{
		"control passes bulk": {2, 2, "ccbb"},
		"control alone":       {20, 0, strings.Repeat("c", 20)},
		"bulk advances":       {40, 3, strings.Repeat("c", 16) + "b" + strings.Repeat("c", 16) + "b" + strings.Repeat("c", 8) + "b"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			q := roomy()
			for range tc.bulk {
				push(t, q, Bulk, "b")
			}
			for range tc.control {
				push(t, q, Control, "c")
			}
			if got := drain(q); got != tc.want {
				t.Errorf("order %s, want %s", got, tc.want)
			}
		})
	}

	t.Run("within a priority", func(t *testing.T) {
		t.Parallel()
		q := roomy()
		for _, s := range []string{"1", "2", "3"} {
			push(t, q, Bulk, s)
		}
		if got := drain(q); got != "123" {
			t.Errorf("order %s", got)
		}
	})

	// Control messages sent while bulk waits do not count towards the limit
	// once no bulk waits.
	t.Run("streak restarts", func(t *testing.T) {
		t.Parallel()
		q := roomy()
		push(t, q, Bulk, "b")
		for range 10 {
			push(t, q, Control, "c")
		}
		drain(q)
		for range 20 {
			push(t, q, Control, "c")
		}
		push(t, q, Bulk, "b")
		if got, want := drain(q), strings.Repeat("c", 16)+"bcccc"; got != want {
			t.Errorf("order %s, want %s", got, want)
		}
	})
}

func TestQueueBounds(t *testing.T) {
	t.Parallel()
	q := newSendQueue(bounds{1, 4}, bounds{2, 4})
	push(t, q, Bulk, "abc")
	if err := q.tryPush(Bulk, Text, []byte("de")); !errors.Is(err, ErrQueueFull) {
		t.Errorf("over the byte bound: %v", err)
	}
	push(t, q, Bulk, "")
	if err := q.tryPush(Bulk, Text, nil); !errors.Is(err, ErrQueueFull) {
		t.Errorf("over the message bound: %v", err)
	}
	if err := q.tryPush(Bulk, Text, []byte("abcde")); !errors.Is(err, ErrMessageTooLarge) {
		t.Errorf("larger than the queue: %v", err)
	}
	// Bulk data takes no room from control.
	push(t, q, Control, "abcd")

	// The message being written keeps its room.
	q = newSendQueue(bounds{1, 4}, bounds{1, 4})
	push(t, q, Bulk, "abcd")
	m, pr, ok := q.pop()
	if !ok {
		t.Fatal("empty")
	}
	if err := q.tryPush(Bulk, Text, nil); !errors.Is(err, ErrQueueFull) {
		t.Errorf("during the write: %v", err)
	}
	q.release(pr, len(m.data))
	push(t, q, Bulk, "abcd")
}

func TestQueueCopies(t *testing.T) {
	t.Parallel()
	q := roomy()
	buf := []byte("before")
	if err := q.tryPush(Bulk, Binary, buf); err != nil {
		t.Fatal(err)
	}
	copy(buf, "after!")
	if got := drain(q); got != "before" {
		t.Errorf("queued %q", got)
	}
}

func TestQueueWaiting(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		q := newSendQueue(bounds{1, 8}, bounds{8, 8})
		done := make(chan struct{})
		send := func(ctx context.Context, data string) <-chan error {
			res := make(chan error, 1)
			go func() { res <- q.push(ctx, done, Bulk, Text, []byte(data)) }()
			synctest.Wait()
			return res
		}
		push(t, q, Bulk, "123456")
		large := send(t.Context(), "abcdef")
		// A small message would fit, but does not overtake the waiting one.
		if err := q.tryPush(Bulk, Text, []byte("x")); !errors.Is(err, ErrQueueFull) {
			t.Errorf("TrySend past a waiting sender: %v", err)
		}
		small := send(t.Context(), "x")
		ctx, cancel := context.WithCancel(t.Context())
		canceled := send(ctx, "y")
		cancel()
		if err := <-canceled; !errors.Is(err, context.Canceled) {
			t.Errorf("waiting for a turn: %v", err)
		}
		m, pr, _ := q.pop()
		q.release(pr, len(m.data))
		for _, res := range []<-chan error{large, small} {
			if err := <-res; err != nil {
				t.Fatal(err)
			}
		}
		if got := drain(q); got != "abcdefx" {
			t.Errorf("order %q", got)
		}

		push(t, q, Bulk, "12345678")
		waiting, behind := send(t.Context(), "a"), send(t.Context(), "b")
		q.stop(true)
		close(done)
		for _, res := range []<-chan error{waiting, behind} {
			if err := <-res; !errors.Is(err, errStopped) {
				t.Errorf("after stop: %v", err)
			}
		}
		if !q.empty() {
			t.Error("dropped messages remain")
		}
		if err := q.tryPush(Control, Text, nil); !errors.Is(err, errStopped) {
			t.Errorf("tryPush after stop: %v", err)
		}
	})
}

func TestQueueStopSeenByTheTurnHolder(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		q := newSendQueue(bounds{1, 1}, bounds{1, 1})
		push(t, q, Bulk, "a")
		res := make(chan error, 1)
		go func() { res <- q.push(t.Context(), nil, Bulk, Text, nil) }()
		synctest.Wait()
		q.stop(false)
		notify(q.lanes[Bulk].space)
		if err := <-res; !errors.Is(err, errStopped) {
			t.Errorf("push = %v", err)
		}
		if got := drain(q); got != "a" {
			t.Errorf("a flushing stop kept %q", got)
		}
	})
}

// bufferedConn records the send buffer it was given.
type bufferedConn struct {
	net.Conn

	size int
}

func (c *bufferedConn) SetWriteBuffer(n int) error { c.size = n; return nil }

type wrappedConn struct {
	net.Conn

	under net.Conn
}

func (c wrappedConn) NetConn() net.Conn { return c.under }

func TestPrepareConn(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ set, want int }{"set": {1024, 1024}, "system default": {0, 0}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			socket := &bufferedConn{}
			// As for TLS, the buffer is set on the connection underneath.
			if got := prepareConn(wrappedConn{under: socket}, tc.set); got != net.Conn(socket) || socket.size != tc.want {
				t.Errorf("conn %T, size %d", got, socket.size)
			}
		})
	}
}

func TestDefaultSendBuffer(t *testing.T) {
	t.Parallel()
	cfg, err := newConnConfig()
	if err != nil {
		t.Fatal(err)
	}
	conn := &bufferedConn{}
	prepareConn(conn, cfg.sendBuffer)
	if conn.size != 64<<10 {
		t.Errorf("send buffer = %d", conn.size)
	}
}

func BenchmarkQueue(b *testing.B) {
	q := roomy()
	data := make([]byte, 64)
	b.ReportAllocs()
	for b.Loop() {
		if err := q.tryPush(Bulk, Binary, data); err != nil {
			b.Fatal(err)
		}
		m, pr, _ := q.pop()
		q.release(pr, len(m.data))
	}
}
