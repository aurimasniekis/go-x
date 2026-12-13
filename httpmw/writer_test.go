package httpmw_test

import (
	"bufio"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/httpmw"
)

// plainWriter is a ResponseWriter without Flush, Hijack or ReadFrom.
type plainWriter struct {
	h    http.Header
	code int
	body strings.Builder
}

func (p *plainWriter) Header() http.Header         { return p.h }
func (p *plainWriter) WriteHeader(code int)        { p.code = code }
func (p *plainWriter) Write(b []byte) (int, error) { return p.body.Write(b) }

func TestStatusWriterStatus(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		do    func(w http.ResponseWriter)
		want  int
		bytes int64
	}{
		{name: "nothing", do: func(http.ResponseWriter) {}, want: 0},
		{name: "write implies 200", do: func(w http.ResponseWriter) { _, _ = w.Write([]byte("abc")) }, want: 200, bytes: 3},
		{name: "explicit status", do: func(w http.ResponseWriter) { w.WriteHeader(http.StatusNotFound) }, want: 404},
		{name: "first status wins", do: func(w http.ResponseWriter) {
			w.WriteHeader(http.StatusCreated)
			w.WriteHeader(http.StatusInternalServerError)
		}, want: 201},
		{name: "early hints not final", do: func(w http.ResponseWriter) { w.WriteHeader(http.StatusEarlyHints); w.WriteHeader(http.StatusNoContent) }, want: 204},
		{name: "continue not final", do: func(w http.ResponseWriter) { w.WriteHeader(http.StatusContinue); w.WriteHeader(http.StatusAccepted) }, want: 202},
		{name: "switching protocols is final", do: func(w http.ResponseWriter) { w.WriteHeader(http.StatusSwitchingProtocols) }, want: 101},
		{name: "flush implies 200", do: func(w http.ResponseWriter) { w.(http.Flusher).Flush() }, want: 200}, //nolint:errcheck // StatusWriter always implements Flusher
		{
			name: "read from",
			do: func(w http.ResponseWriter) {
				_, _ = w.(io.ReaderFrom).ReadFrom(strings.NewReader("hello")) //nolint:errcheck // StatusWriter always implements ReaderFrom
			},
			want: 200, bytes: 5,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			rec := httptest.NewRecorder()
			sw := httpmw.NewStatusWriter(rec)
			tt.do(sw)
			if sw.Status() != tt.want || sw.BytesWritten() != tt.bytes {
				t.Errorf("status=%d bytes=%d, want %d %d", sw.Status(), sw.BytesWritten(), tt.want, tt.bytes)
			}
			if int64(rec.Body.Len()) != tt.bytes {
				t.Errorf("recorder got %d bytes", rec.Body.Len())
			}
		})
	}
}

func TestStatusWriterWrapping(t *testing.T) {
	t.Parallel()
	rec := httptest.NewRecorder()
	sw := httpmw.NewStatusWriter(rec)
	if httpmw.NewStatusWriter(sw) != sw {
		t.Error("NewStatusWriter re-wrapped a *StatusWriter")
	}
	if sw.Unwrap() != rec {
		t.Error("Unwrap does not return the wrapped writer")
	}
	if err := http.NewResponseController(sw).Flush(); err != nil || !rec.Flushed {
		t.Errorf("ResponseController.Flush = %v, flushed=%v", err, rec.Flushed)
	}
}

func TestStatusWriterUnsupported(t *testing.T) {
	t.Parallel()
	sw := httpmw.NewStatusWriter(&plainWriter{h: http.Header{}})
	if err := sw.FlushError(); !errors.Is(err, http.ErrNotSupported) {
		t.Errorf("FlushError = %v, want ErrNotSupported", err)
	}
	sw.Flush()
	if sw.Status() != 0 {
		t.Errorf("failed flush set status %d", sw.Status())
	}
	if _, _, err := sw.Hijack(); !errors.Is(err, http.ErrNotSupported) {
		t.Errorf("Hijack = %v, want ErrNotSupported", err)
	}
	if sw.Hijacked() {
		t.Error("failed hijack marked as hijacked")
	}
	n, err := sw.ReadFrom(strings.NewReader("abc"))
	if n != 3 || err != nil || sw.BytesWritten() != 3 {
		t.Errorf("ReadFrom = %d, %v; bytes %d", n, err, sw.BytesWritten())
	}
}

// TestStatusWriterLoopback drives a real server on 127.0.0.1 to check that
// streaming and hijacking work through StatusWriter.
func TestStatusWriterLoopback(t *testing.T) {
	t.Parallel()
	var recs []httpmw.Record
	recorded := make(chan struct{}, 2)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /stream", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "a")
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Errorf("flush: %v", err)
		}
		_, _ = io.WriteString(w, "b")
	})
	mux.HandleFunc("GET /hijack", func(w http.ResponseWriter, _ *http.Request) {
		conn, brw, err := w.(http.Hijacker).Hijack() //nolint:errcheck // StatusWriter always implements Hijacker
		if err != nil {
			t.Errorf("hijack: %v", err)
			return
		}
		defer func() { _ = conn.Close() }()
		_, _ = brw.WriteString("HTTP/1.1 200 OK\r\nContent-Length: 2\r\nConnection: close\r\n\r\nhi")
		_ = brw.Flush()
	})
	srv := httptest.NewServer(httpmw.AccessLog(httpmw.AccessLogConfig{Hook: func(rec *httpmw.Record) {
		recs = append(recs, *rec)
		recorded <- struct{}{}
	}})(mux))
	defer srv.Close()

	for _, path := range []string{"/stream", "/hijack"} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(bufio.NewReader(resp.Body))
		_ = resp.Body.Close()
		if path == "/stream" && string(body) != "ab" || path == "/hijack" && string(body) != "hi" {
			t.Errorf("%s body = %q", path, body)
		}
		<-recorded
	}
	if recs[0].Status != 200 || recs[0].Bytes != 2 || recs[0].Pattern != "GET /stream" {
		t.Errorf("stream record = %+v", recs[0])
	}
	if !recs[1].Hijacked || recs[1].Status != 0 {
		t.Errorf("hijack record = %+v", recs[1])
	}
}
