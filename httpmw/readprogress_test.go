package httpmw_test

import (
	"bufio"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/httpmw"
)

// bodyRequest builds a request with a body of the given protocol major.
func bodyRequest(tb testing.TB, major int, body string) *http.Request {
	tb.Helper()
	r := newRequest(tb, http.MethodPost, "/", strings.NewReader(body))
	r.ProtoMajor = major
	return r
}

func TestReadProgressDeadlines(t *testing.T) {
	t.Parallel()
	const idle = 10 * time.Second
	tests := []struct {
		name    string
		opts    []httpmw.ReadProgressOption
		handler func(clock *fakeClock, w http.ResponseWriter, r *http.Request)
		// want are the read deadlines relative to the clock's start; a nil
		// entry means the zero time.
		want []*time.Duration
	}{
		{
			name: "idle per read, cleared at the end",
			handler: func(clock *fakeClock, _ http.ResponseWriter, r *http.Request) {
				buf := make([]byte, 2)
				_, _ = r.Body.Read(buf)
				clock.Advance(3 * time.Second)
				_, _ = r.Body.Read(buf)
				clock.Advance(3 * time.Second)
				_, _ = io.ReadAll(r.Body)
			},
			want: []*time.Duration{new(idle), new(3*time.Second + idle), new(6*time.Second + idle), new(6*time.Second + idle), nil},
		},
		{
			name: "handler deadline is the bound",
			handler: func(clock *fakeClock, w http.ResponseWriter, r *http.Request) {
				_ = http.NewResponseController(w).SetReadDeadline(clock.Now().Add(4 * time.Second))
				_, _ = io.ReadAll(r.Body)
			},
			// The bound is applied at once; each read (data, then EOF) uses the
			// sooner time, and EOF clears it.
			want: []*time.Duration{new(4 * time.Second), new(4 * time.Second), new(4 * time.Second), nil},
		},
		{
			name: "handler deadline later than idle",
			handler: func(clock *fakeClock, w http.ResponseWriter, r *http.Request) {
				_ = http.NewResponseController(w).SetReadDeadline(clock.Now().Add(time.Hour))
				_, _ = io.ReadAll(r.Body)
			},
			want: []*time.Duration{new(time.Hour), new(idle), new(idle), nil},
		},
		{
			name: "handler clears the bound",
			opts: []httpmw.ReadProgressOption{httpmw.WithBodyBound(time.Second)},
			handler: func(clock *fakeClock, w http.ResponseWriter, r *http.Request) {
				_ = http.NewResponseController(w).SetReadDeadline(time.Time{})
				_, _ = io.ReadAll(r.Body)
			},
			want: []*time.Duration{new(idle), new(idle), nil},
		},
		{
			name: "default body bound from the first read",
			opts: []httpmw.ReadProgressOption{httpmw.WithBodyBound(4 * time.Second)},
			handler: func(clock *fakeClock, _ http.ResponseWriter, r *http.Request) {
				buf := make([]byte, 2)
				_, _ = r.Body.Read(buf)
				clock.Advance(3 * time.Second)
				_, _ = r.Body.Read(buf)
			},
			want: []*time.Duration{new(4 * time.Second), new(4 * time.Second)},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			clock := newFakeClock()
			start := clock.Now()
			w := newDeadlineWriter(clock)
			opts := append([]httpmw.ReadProgressOption{httpmw.WithReadIdle(idle), httpmw.WithReadClock(clock.Now)}, tt.opts...)
			h := httpmw.ReadProgress(opts...)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				tt.handler(clock, w, r)
			}))
			h.ServeHTTP(w, bodyRequest(t, 1, "hello world, a body"))
			got := w.readDeadlines()
			// A trailing deadline of now, set after the handler returned on
			// an unread body, is covered by its own test.
			if len(got) < len(tt.want) {
				t.Fatalf("read deadlines = %v, want %d of them", got, len(tt.want))
			}
			for i, want := range tt.want {
				var wantT time.Time
				if want != nil {
					wantT = start.Add(*want)
				}
				if !got[i].Equal(wantT) {
					t.Errorf("deadline %d = %v, want %v", i, got[i], wantT)
				}
			}
		})
	}
}

func TestReadProgressUnreadBody(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		major     int
		handler   http.HandlerFunc
		wantClose bool
		wantNow   bool // a read deadline of "now" after the handler returned
	}{
		{"refusal without reading", 1, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusUnauthorized) }, true, true},
		{"write without reading", 1, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "no") }, true, true},
		{"flush without reading", 1, func(w http.ResponseWriter, _ *http.Request) { _ = http.NewResponseController(w).Flush() }, true, true},
		{"returns without responding", 1, func(http.ResponseWriter, *http.Request) {}, false, true},
		{"body read to the end", 1, func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			_, _ = io.WriteString(w, "ok")
		}, false, false},
		{"partly read", 1, func(w http.ResponseWriter, r *http.Request) {
			_, _ = r.Body.Read(make([]byte, 1))
			w.WriteHeader(http.StatusRequestEntityTooLarge)
		}, true, true},
		{"interim response then read", 1, func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusContinue)
			_, _ = io.Copy(io.Discard, r.Body)
			w.WriteHeader(http.StatusOK)
		}, false, false},
		{"http/2 unread", 2, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusUnauthorized) }, false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			clock := newFakeClock()
			w := newDeadlineWriter(clock)
			httpmw.ReadProgress(httpmw.WithReadIdle(time.Minute), httpmw.WithReadClock(clock.Now))(tt.handler).
				ServeHTTP(w, bodyRequest(t, tt.major, "0123456789"))
			if got := w.Header().Get("Connection") == "close"; got != tt.wantClose {
				t.Errorf("Connection: close = %v, want %v", got, tt.wantClose)
			}
			rd := w.readDeadlines()
			gotNow := len(rd) > 0 && rd[len(rd)-1].Equal(clock.Now())
			if gotNow != tt.wantNow {
				t.Errorf("deadline of now after the handler = %v, want %v (deadlines %v)", gotNow, tt.wantNow, rd)
			}
		})
	}
}

func TestReadProgressNoBodyAndDisabled(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		opts []httpmw.ReadProgressOption
		req  func(testing.TB) *http.Request
	}{
		{"get without a body", nil, func(tb testing.TB) *http.Request {
			tb.Helper()
			return newRequest(tb, http.MethodGet, "/", http.NoBody)
		}},
		{"nil body", nil, func(tb testing.TB) *http.Request {
			tb.Helper()
			r := newRequest(tb, http.MethodGet, "/", nil)
			r.Body = nil
			return r
		}},
		{"disabled", []httpmw.ReadProgressOption{httpmw.WithReadIdle(0)}, func(tb testing.TB) *http.Request {
			tb.Helper()
			return bodyRequest(tb, 1, "x")
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			w := newDeadlineWriter(newFakeClock())
			var got http.ResponseWriter
			httpmw.ReadProgress(tt.opts...)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { got = w })).
				ServeHTTP(w, tt.req(t))
			if got != http.ResponseWriter(w) || len(w.events()) != 0 {
				t.Errorf("writer replaced or connection touched: %v", w.events())
			}
		})
	}
}

func TestReadProgressWriterInterfaces(t *testing.T) {
	t.Parallel()
	clock := newFakeClock()
	w := newDeadlineWriter(clock)
	var flushErr, hijackErr error
	h := httpmw.ReadProgress(httpmw.WithReadClock(nil), httpmw.WithReadClock(clock.Now))(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		flushErr = http.NewResponseController(w).Flush()
		hj, _ := w.(http.Hijacker)
		c, _, err := hj.Hijack()
		hijackErr = err
		if c != nil {
			_ = c.Close()
		}
		if u, ok := w.(interface{ Unwrap() http.ResponseWriter }); !ok || u.Unwrap() == nil {
			t.Error("Unwrap missing")
		}
	}))
	h.ServeHTTP(w, bodyRequest(t, 1, "body"))
	if flushErr != nil || hijackErr != nil || !w.hijacked {
		t.Fatalf("flush=%v hijack=%v hijacked=%v", flushErr, hijackErr, w.hijacked)
	}
	// Hijack clears the read deadline, and nothing touches the hijacked
	// connection afterwards.
	rd := w.readDeadlines()
	if len(rd) != 1 || !rd[0].IsZero() {
		t.Errorf("read deadlines = %v, want one zero", rd)
	}
	if got := w.Header().Get("Connection"); got != "close" {
		t.Errorf("Connection = %q, want close (flush with the body unread)", got)
	}

	// Without hijack or flush support the errors wrap ErrNotSupported.
	var plain struct{ http.ResponseWriter }
	plain.ResponseWriter = httptest.NewRecorder()
	var hErr, fErr error
	httpmw.ReadProgress()(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hj, _ := w.(http.Hijacker)
		_, _, hErr = hj.Hijack()
		fl, _ := w.(interface{ FlushError() error })
		fErr = fl.FlushError()
	})).ServeHTTP(plain, bodyRequest(t, 1, "x"))
	if !errors.Is(hErr, http.ErrNotSupported) || !errors.Is(fErr, http.ErrNotSupported) {
		t.Errorf("hijack=%v flush=%v, want ErrNotSupported", hErr, fErr)
	}
}

// A client that declares a body and stops sending is cut off: the handler's
// read fails with a timeout.
func TestReadProgressStalledBodyIsCut(t *testing.T) {
	t.Parallel()
	errc := make(chan error, 1)
	ps := newPipeServer(t, httpmw.ReadProgress(httpmw.WithReadIdle(200*time.Millisecond))(
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, err := io.ReadAll(r.Body)
			errc <- err
			w.WriteHeader(http.StatusRequestTimeout)
		})))
	c := ps.dial(t)
	if _, err := io.WriteString(c, "POST / HTTP/1.1\r\nHost: x\r\nContent-Length: 10\r\n\r\nab"); err != nil {
		t.Fatal(err)
	}
	if err := <-errc; !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("read error = %v, want a deadline error", err)
	}
}

// A body that arrives in pieces is read in full and the response keeps the
// connection alive.
func TestReadProgressProgressingBody(t *testing.T) {
	t.Parallel()
	got := make(chan string, 1)
	ps := newPipeServer(t, httpmw.ReadProgress(httpmw.WithReadIdle(30*time.Second))(
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, err := io.ReadAll(r.Body)
			if err != nil {
				got <- "error: " + err.Error()
				return
			}
			got <- string(b)
			_, _ = io.WriteString(w, "done")
		})))
	c := ps.dial(t)
	go func() {
		for _, part := range []string{"POST / HTTP/1.1\r\nHost: x\r\nContent-Length: 9\r\n\r\n", "abc", "def", "ghi"} {
			_, _ = io.WriteString(c, part)
		}
	}()
	res, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if body := <-got; body != "abcdefghi" {
		t.Fatalf("body = %q", body)
	}
	if res.Close || res.Header.Get("Connection") == "close" {
		t.Error("a fully read body must not close the connection")
	}
}

// A refusal that leaves the body unread closes the connection and does not
// wait for the rest of the body.
func TestReadProgressRefusalClosesConnection(t *testing.T) {
	t.Parallel()
	ps := newPipeServer(t, httpmw.ReadProgress(httpmw.WithReadIdle(time.Minute))(
		http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusUnauthorized)
		})))
	c := ps.dial(t)
	go func() { _, _ = io.WriteString(c, "POST / HTTP/1.1\r\nHost: x\r\nContent-Length: 1000\r\n\r\nab") }()
	res, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized || !res.Close {
		t.Errorf("status %d, Close %v; want 401 and close", res.StatusCode, res.Close)
	}
}

func TestProgressCombinedStack(t *testing.T) {
	t.Parallel()
	var seen []string
	h := httpmw.Chain(
		httpmw.AccessLog(httpmw.AccessLogConfig{Hook: func(r *httpmw.Record) { seen = append(seen, http.StatusText(r.Status)) }}),
		httpmw.ReadProgress(),
		httpmw.WriteProgress(),
		httpmw.LimitBody(1<<10, nil),
	)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		_ = http.NewResponseController(w).Flush()
		_, _ = w.Write(b)
		if err := http.NewResponseController(w).Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
			t.Error(err)
		}
	}))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, bodyRequest(t, 1, "echo"))
	if w.Body.String() != "echo" || !slices.Equal(seen, []string{"OK"}) {
		t.Errorf("body %q, log %v", w.Body.String(), seen)
	}
}
