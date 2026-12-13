package httpmw_test

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/httpmw"
)

func TestWriteProgressDeadlines(t *testing.T) {
	t.Parallel()
	const idle = 10 * time.Second
	tests := []struct {
		name    string
		opts    []httpmw.WriteProgressOption
		payload int
		want    []string // events, after the initial deadline reset
	}{
		{
			name: "one small write", payload: 5,
			opts: []httpmw.WriteProgressOption{httpmw.WithWriteChunk(8)},
			want: []string{"wd", "write:5"},
		},
		{
			name: "split into chunks", payload: 20,
			opts: []httpmw.WriteProgressOption{httpmw.WithWriteChunk(8)},
			want: []string{"wd", "write:8", "wd", "write:8", "wd", "write:4"},
		},
		{
			name: "exact multiple", payload: 16,
			opts: []httpmw.WriteProgressOption{httpmw.WithWriteChunk(8)},
			want: []string{"wd", "write:8", "wd", "write:8"},
		},
		{
			name: "invalid chunk keeps the default", payload: 20,
			opts: []httpmw.WriteProgressOption{httpmw.WithWriteChunk(0)},
			want: []string{"wd", "write:20"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			clock := newFakeClock()
			start := clock.Now()
			w := newDeadlineWriter(clock)
			w.step = time.Second
			opts := append([]httpmw.WriteProgressOption{httpmw.WithWriteIdle(idle), httpmw.WithWriteClock(clock.Now)}, tt.opts...)
			h := httpmw.WriteProgress(opts...)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				n, err := w.Write(bytes.Repeat([]byte("x"), tt.payload))
				if err != nil || n != tt.payload {
					t.Errorf("Write = %d, %v", n, err)
				}
			}))
			h.ServeHTTP(w, newRequest(t, http.MethodGet, "/", nil))

			// The first deadline reset clears a deadline left by an earlier
			// response; the last one covers net/http's final flush.
			got := w.events()
			if len(got) < 2 || got[0] != "wd" || got[len(got)-1] != "wd" {
				t.Fatalf("events = %v, want a reset first and a final deadline last", got)
			}
			if inner := got[1 : len(got)-1]; !slices.Equal(inner, tt.want) {
				t.Fatalf("events = %v, want %v", inner, tt.want)
			}
			wd := w.writeDeadlines()
			if !wd[0].IsZero() {
				t.Errorf("first deadline = %v, want zero", wd[0])
			}
			// Every chunk's deadline is "now at that chunk" plus idle, so a
			// transfer that keeps moving keeps extending it.
			for i, d := range wd[1:] {
				if want := start.Add(time.Duration(i)*time.Second + idle); !d.Equal(want) {
					t.Errorf("deadline %d = %v, want %v", i, d, want)
				}
			}
			if w.Body.Len() != tt.payload {
				t.Errorf("body = %d bytes, want %d", w.Body.Len(), tt.payload)
			}
		})
	}
}

func TestWriteProgressDisabled(t *testing.T) {
	t.Parallel()
	for _, d := range []time.Duration{0, -time.Second} {
		t.Run(d.String(), func(t *testing.T) {
			t.Parallel()
			w := newDeadlineWriter(newFakeClock())
			var got http.ResponseWriter
			h := httpmw.WriteProgress(httpmw.WithWriteIdle(d))(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { got = w }))
			h.ServeHTTP(w, newRequest(t, http.MethodGet, "/", nil))
			if got != http.ResponseWriter(w) {
				t.Error("handler did not get the original writer")
			}
			if len(w.events()) != 0 {
				t.Errorf("events = %v, want none", w.events())
			}
		})
	}
}

func TestWriteProgressDefaults(t *testing.T) {
	t.Parallel()
	// A recorder has no deadlines: the guard must work and stay silent.
	w := httptest.NewRecorder()
	h := httpmw.WriteProgress(httpmw.WithWriteClock(nil))(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "hello")
	}))
	h.ServeHTTP(w, newRequest(t, http.MethodGet, "/", nil))
	if w.Body.String() != "hello" {
		t.Errorf("body = %q", w.Body.String())
	}
}

func TestWriteProgressWebSocket(t *testing.T) {
	t.Parallel()
	const ws = "Connection: Upgrade\r\nUpgrade: websocket\r\n"
	tests := []struct {
		name    string
		opts    []httpmw.WriteProgressOption
		raw     string
		guarded bool
	}{
		{"websocket headers exempt nothing by default", nil, "GET /ws HTTP/1.1\r\nHost: x\r\n" + ws + "\r\n", true},
		{"other case and lists", []httpmw.WriteProgressOption{httpmw.WithWriteWebSocketPaths("/ws")}, "GET /ws HTTP/1.1\r\nHost: x\r\nConnection: keep-alive, UPGRADE\r\nUpgrade: foo/1, WebSocket\r\n\r\n", false},
		{"another protocol", []httpmw.WriteProgressOption{httpmw.WithWriteWebSocketPaths("/ws")}, "GET /ws HTTP/1.1\r\nHost: x\r\nConnection: Upgrade\r\nUpgrade: h2c\r\n\r\n", true},
		{"upgrade without connection", []httpmw.WriteProgressOption{httpmw.WithWriteWebSocketPaths("/ws")}, "GET /ws HTTP/1.1\r\nHost: x\r\nUpgrade: websocket\r\n\r\n", true},
		{"no upgrade headers", []httpmw.WriteProgressOption{httpmw.WithWriteWebSocketPaths("/ws")}, "GET /ws HTTP/1.1\r\nHost: x\r\n\r\n", true},
		{"post with a body", []httpmw.WriteProgressOption{httpmw.WithWriteWebSocketPaths("/ws")}, "POST /ws HTTP/1.1\r\nHost: x\r\n" + ws + "Content-Length: 2\r\n\r\nab", true},
		{"chunked get", []httpmw.WriteProgressOption{httpmw.WithWriteWebSocketPaths("/ws")}, "GET /ws HTTP/1.1\r\nHost: x\r\n" + ws + "Transfer-Encoding: chunked\r\n\r\n0\r\n\r\n", true},
		{"http 1.0", []httpmw.WriteProgressOption{httpmw.WithWriteWebSocketPaths("/ws")}, "GET /ws HTTP/1.0\r\n" + ws + "\r\n", true},
		{"listed path", []httpmw.WriteProgressOption{httpmw.WithWriteWebSocketPaths("/ws")}, "GET /ws HTTP/1.1\r\nHost: x\r\n" + ws + "\r\n", false},
		{"unlisted path", []httpmw.WriteProgressOption{httpmw.WithWriteWebSocketPaths("/other")}, "GET /ws HTTP/1.1\r\nHost: x\r\n" + ws + "\r\n", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			req, err := http.ReadRequest(bufio.NewReader(strings.NewReader(tt.raw)))
			if err != nil {
				t.Fatal(err)
			}
			req = req.WithContext(t.Context())
			w := newDeadlineWriter(newFakeClock())
			var got http.ResponseWriter
			opts := append([]httpmw.WriteProgressOption{httpmw.WithWriteIdle(time.Second)}, tt.opts...)
			httpmw.WriteProgress(opts...)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { got = w })).ServeHTTP(w, req)
			if guarded := got != http.ResponseWriter(w); guarded != tt.guarded {
				t.Fatalf("guarded = %v, want %v", guarded, tt.guarded)
			}
			if !tt.guarded && len(w.events()) != 0 {
				t.Errorf("a skipped request touched the connection: %v", w.events())
			}
		})
	}
}

// A handler that hijacks the connection is released: no deadline is set
// after it returns, and a late write on the hijacked connection works.
func TestWriteProgressHijackedConnectionIsReleased(t *testing.T) {
	t.Parallel()
	clock := newFakeClock()
	w := newDeadlineWriter(clock)
	h := httpmw.WriteProgress(httpmw.WithWriteIdle(time.Minute), httpmw.WithWriteClock(clock.Now))(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		c, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Errorf("Hijack: %v", err)
			return
		}
		_ = c.Close()
	}))
	h.ServeHTTP(w, newRequest(t, http.MethodGet, "/", nil))
	// The initial reset, then the clear done by Hijack: nothing after.
	if got, want := w.events(), []string{"wd", "wd", "hijack"}; !slices.Equal(got, want) {
		t.Fatalf("events = %v, want %v", got, want)
	}
}

func TestWriteProgressControllerAndInterfaces(t *testing.T) {
	t.Parallel()
	clock := newFakeClock()
	w := newDeadlineWriter(clock)
	var flushErr, hijackErr error
	var hijackedConn bool
	h := httpmw.WriteProgress(httpmw.WithWriteIdle(time.Minute), httpmw.WithWriteClock(clock.Now))(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		f, ok := w.(http.Flusher)
		if !ok {
			t.Error("guarded writer is not an http.Flusher")
			return
		}
		f.Flush()
		rc := http.NewResponseController(w)
		flushErr = rc.Flush()
		hj, ok := w.(http.Hijacker)
		if !ok {
			t.Error("guarded writer is not an http.Hijacker")
			return
		}
		c, _, err := hj.Hijack()
		hijackErr = err
		if c != nil {
			hijackedConn = true
			_ = c.Close()
		}
		if u, ok := w.(interface{ Unwrap() http.ResponseWriter }); !ok || u.Unwrap() == nil {
			t.Error("Unwrap missing")
		}
	}))
	h.ServeHTTP(w, newRequest(t, http.MethodGet, "/", nil))
	if flushErr != nil || hijackErr != nil || !hijackedConn || !w.hijacked {
		t.Fatalf("flush=%v hijack=%v conn=%v hijacked=%v", flushErr, hijackErr, hijackedConn, w.hijacked)
	}
	// Flush and Hijack both set or clear deadlines first.
	got := w.events()
	want := []string{"wd", "wd", "flush", "wd", "flush", "wd", "hijack"}
	if !slices.Equal(got, want) {
		t.Fatalf("events = %v, want %v", got, want)
	}
	if wd := w.writeDeadlines(); !wd[1].Equal(clock.Now().Add(time.Minute)) || !wd[2].Equal(clock.Now().Add(time.Minute)) || !wd[3].IsZero() {
		t.Errorf("deadlines = %v", wd)
	}
}

func TestWriteProgressErrors(t *testing.T) {
	t.Parallel()
	// A recorder cannot be hijacked and a plain writer cannot flush: the
	// errors say so and wrap http.ErrNotSupported.
	var hijackErr, flushErr error
	var plain struct{ http.ResponseWriter }
	plain.ResponseWriter = httptest.NewRecorder()
	h := httpmw.WriteProgress(httpmw.WithWriteIdle(time.Second))(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hj, _ := w.(http.Hijacker)
		_, _, hijackErr = hj.Hijack()
		fl, _ := w.(interface{ FlushError() error })
		flushErr = fl.FlushError()
	}))
	h.ServeHTTP(plain, newRequest(t, http.MethodGet, "/", nil))
	if !errors.Is(hijackErr, http.ErrNotSupported) || !errors.Is(flushErr, http.ErrNotSupported) {
		t.Errorf("hijack=%v flush=%v, want ErrNotSupported", hijackErr, flushErr)
	}
}

// A client that stops reading is cut off within the idle time: the
// handler's write fails with a timeout instead of blocking forever. Real
// time is unavoidable here (a net.Pipe deadline fires on the runtime clock);
// the idle time is generous so a loaded runner does not make it flaky, and
// the test waits on the deadline error, never on a sleep.
func TestWriteProgressStalledReaderIsCut(t *testing.T) {
	t.Parallel()
	errc := make(chan error, 1)
	ps := newPipeServer(t, httpmw.WriteProgress(httpmw.WithWriteIdle(200*time.Millisecond), httpmw.WithWriteChunk(1<<10))(
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, err := w.Write(bytes.Repeat([]byte("x"), 1<<20))
			errc <- err
		})))
	c := ps.dial(t)
	if _, err := io.WriteString(c, "GET / HTTP/1.1\r\nHost: x\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	// The client never reads.
	err := <-errc
	if !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("write error = %v, want a deadline error", err)
	}
}

// A slow reader that keeps reading gets the whole response: every chunk is
// accepted under a fresh deadline.
func TestWriteProgressProgressingReaderIsNotCut(t *testing.T) {
	t.Parallel()
	const n = 256 << 10
	errc := make(chan error, 1)
	ps := newPipeServer(t, httpmw.WriteProgress(httpmw.WithWriteIdle(30*time.Second), httpmw.WithWriteChunk(4<<10))(
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Length", strconv.Itoa(n))
			_, err := w.Write(bytes.Repeat([]byte("x"), n))
			errc <- err
		})))
	c := ps.dial(t)
	go func() { _, _ = io.WriteString(c, "GET / HTTP/1.1\r\nHost: x\r\n\r\n") }()
	res, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	// Read in small steps, as a slow client does.
	got, err := io.CopyBuffer(io.Discard, struct{ io.Reader }{res.Body}, make([]byte, 1<<10))
	if err != nil || got != n {
		t.Fatalf("read %d of %d bytes, err %v", got, n, err)
	}
	if err := <-errc; err != nil {
		t.Fatalf("handler write: %v", err)
	}
}
