package sse_test

import (
	"bufio"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/clock"
	"github.com/aurimasniekis/go-x/sse"
)

// plainWriter is a ResponseWriter without Flush or Unwrap.
type plainWriter struct{ h http.Header }

func (p *plainWriter) Header() http.Header         { return p.h }
func (p *plainWriter) Write(b []byte) (int, error) { return len(b), nil }
func (p *plainWriter) WriteHeader(int)             {}

// wrapped hides the recorder's Flush behind Unwrap, like middleware does.
type wrapped struct {
	http.ResponseWriter
}

func (w wrapped) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// failWriter fails every write after the headers.
type failWriter struct{ *httptest.ResponseRecorder }

func (failWriter) Write([]byte) (int, error) { return 0, errors.New("broken pipe") }

func (failWriter) WriteString(string) (int, error) { return 0, errors.New("broken pipe") }

func TestNewWriter(t *testing.T) {
	t.Parallel()
	t.Run("headers and flush", func(t *testing.T) {
		t.Parallel()
		rec := httptest.NewRecorder()
		if _, err := sse.NewWriter(rec); err != nil {
			t.Fatal(err)
		}
		for k, want := range map[string]string{
			"Content-Type":      "text/event-stream",
			"Cache-Control":     "no-store",
			"X-Accel-Buffering": "no",
		} {
			if got := rec.Header().Get(k); got != want {
				t.Errorf("%s = %q, want %q", k, got, want)
			}
		}
		if !rec.Flushed || rec.Code != http.StatusOK {
			t.Errorf("flushed=%v code=%d", rec.Flushed, rec.Code)
		}
	})
	t.Run("through Unwrap", func(t *testing.T) {
		t.Parallel()
		rec := httptest.NewRecorder()
		if _, err := sse.NewWriter(wrapped{rec}); err != nil {
			t.Fatal(err)
		}
		if !rec.Flushed {
			t.Error("not flushed")
		}
	})
	t.Run("no flusher", func(t *testing.T) {
		t.Parallel()
		_, err := sse.NewWriter(&plainWriter{h: http.Header{}})
		if !errors.Is(err, sse.ErrNoFlush) {
			t.Fatalf("err = %v, want ErrNoFlush", err)
		}
	})
	t.Run("nil clock", func(t *testing.T) {
		t.Parallel()
		_, err := sse.NewWriter(httptest.NewRecorder(), sse.WithClock(nil))
		if !errors.Is(err, sse.ErrInvalidOption) {
			t.Fatalf("err = %v, want ErrInvalidOption", err)
		}
	})
}

func TestEventFraming(t *testing.T) {
	t.Parallel()
	type payload struct {
		N int `json:"n"`
	}
	tests := []struct {
		name  string
		event string
		id    string
		data  any
		want  string
	}{
		{"full", "change", "7", "hello", "event: change\nid: 7\ndata: hello\n\n"},
		{"data only", "", "", "x", "data: x\n\n"},
		{"nil data", "ping", "", nil, "event: ping\ndata: \n\n"},
		{"bytes", "", "", []byte("raw"), "data: raw\n\n"},
		{"json", "e", "", payload{N: 3}, "event: e\ndata: {\"n\":3}\n\n"},
		{"multi-line lf", "", "", "a\nb\n\nc", "data: a\ndata: b\ndata: \ndata: c\n\n"},
		{"multi-line crlf and cr", "", "", "a\r\nb\rc", "data: a\ndata: b\ndata: c\n\n"},
		{"trailing newline", "", "", "a\n", "data: a\ndata: \n\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			rec := httptest.NewRecorder()
			w, err := sse.NewWriter(rec)
			if err != nil {
				t.Fatal(err)
			}
			if err := w.Event(tt.event, tt.id, tt.data); err != nil {
				t.Fatal(err)
			}
			if got := rec.Body.String(); got != tt.want {
				t.Errorf("body = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestEventErrors(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, event, id string
		data            any
		is              error
	}{
		{"newline in name", "a\nb", "", "x", sse.ErrInvalidField},
		{"newline in id", "", "1\r2", "x", sse.ErrInvalidField},
		{"nul in id", "", "1\x002", "x", sse.ErrInvalidField},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			rec := httptest.NewRecorder()
			w, _ := sse.NewWriter(rec)
			if err := w.Event(tt.event, tt.id, tt.data); !errors.Is(err, tt.is) {
				t.Fatalf("err = %v, want %v", err, tt.is)
			}
			if rec.Body.Len() != 0 {
				t.Errorf("wrote %q", rec.Body.String())
			}
		})
	}
	t.Run("unencodable", func(t *testing.T) {
		t.Parallel()
		w, _ := sse.NewWriter(httptest.NewRecorder())
		if err := w.Event("", "", make(chan int)); err == nil {
			t.Fatal("want error")
		}
	})
	t.Run("write failure", func(t *testing.T) {
		t.Parallel()
		w, err := sse.NewWriter(failWriter{httptest.NewRecorder()})
		if err != nil {
			t.Fatal(err)
		}
		if err := w.Event("", "", "x"); err == nil {
			t.Fatal("want error")
		}
	})
}

func TestCommentAndRetry(t *testing.T) {
	t.Parallel()
	rec := httptest.NewRecorder()
	w, _ := sse.NewWriter(rec)
	_ = w.Comment("one\ntwo")
	_ = w.Retry(1500 * time.Millisecond)
	_ = w.Retry(-time.Second)
	want := ": one\n: two\n\nretry: 1500\n\nretry: 0\n\n"
	if got := rec.Body.String(); got != want {
		t.Errorf("body = %q, want %q", got, want)
	}
}

func TestLastEventID(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		header string
		url    string
		want   string
	}{
		{"none", "", "/s", ""},
		{"header", "42", "/s", "42"},
		{"query fallback", "", "/s?lastEventId=9", "9"},
		{"header wins", "1", "/s?lastEventId=9", "1"},
		{"nul rejected", "a\x00b", "/s", ""},
		{"opaque", "abc-123:x", "/s", "abc-123:x"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, tt.url, nil)
			if tt.header != "" {
				r.Header["Last-Event-Id"] = []string{tt.header}
			}
			if got := sse.LastEventID(r); got != tt.want {
				t.Errorf("LastEventID = %q, want %q", got, tt.want)
			}
		})
	}
}

// syncWriter lets a test observe frames as they are flushed.
func TestHeartbeatFakeClock(t *testing.T) {
	t.Parallel()
	fake := clock.NewFake(time.Unix(0, 0))
	rec := httptest.NewRecorder()
	w, err := sse.NewWriter(rec, sse.WithClock(fake))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- w.Heartbeat(ctx, 10*time.Second) }()

	for i := 1; i <= 2; i++ {
		if err := fake.AwaitWaiters(ctx, 1); err != nil {
			t.Fatal(err)
		}
		fake.Advance(10 * time.Second)
		// The next timer is registered only after the frame was written.
		if err := fake.AwaitWaiters(ctx, 1); err != nil {
			t.Fatal(err)
		}
		if got, want := strings.Count(rec.Body.String(), ": heartbeat\n\n"), i; got != want {
			t.Fatalf("heartbeats = %d, want %d", got, want)
		}
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("Heartbeat = %v, want nil", err)
	}
}

func TestHeartbeatEdges(t *testing.T) {
	t.Parallel()
	t.Run("non-positive interval", func(t *testing.T) {
		t.Parallel()
		w, _ := sse.NewWriter(httptest.NewRecorder())
		if err := w.Heartbeat(t.Context(), 0); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("write error", func(t *testing.T) {
		t.Parallel()
		fake := clock.NewFake(time.Unix(0, 0))
		w, _ := sse.NewWriter(failWriter{httptest.NewRecorder()}, sse.WithClock(fake))
		done := make(chan error, 1)
		go func() { done <- w.Heartbeat(t.Context(), time.Second) }()
		if err := fake.AwaitWaiters(t.Context(), 1); err != nil {
			t.Fatal(err)
		}
		fake.Advance(time.Second)
		if err := <-done; err == nil {
			t.Fatal("want write error")
		}
	})
}

// TestSlowReader streams over a real connection and checks that each event
// reaches a client that reads one frame at a time, before the next is sent.
func TestSlowReader(t *testing.T) {
	t.Parallel()
	sent := make(chan struct{})
	proceed := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		w, err := sse.NewWriter(rw)
		if err != nil {
			return
		}
		for _, id := range []string{"1", "2", "3"} {
			if err := w.Event("tick", id, "n"+id); err != nil {
				return
			}
			sent <- struct{}{}
			select {
			case <-proceed:
			case <-r.Context().Done():
				return
			}
		}
	}))
	t.Cleanup(srv.Close)

	req, _ := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL, nil)
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("Content-Type = %q", ct)
	}
	sc := bufio.NewScanner(resp.Body)
	for _, id := range []string{"1", "2", "3"} {
		<-sent
		var lines []string
		for sc.Scan() && sc.Text() != "" {
			lines = append(lines, sc.Text())
		}
		want := "event: tick|id: " + id + "|data: n" + id
		if got := strings.Join(lines, "|"); got != want {
			t.Fatalf("frame = %q, want %q", got, want)
		}
		proceed <- struct{}{}
	}
}
