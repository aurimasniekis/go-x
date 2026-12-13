package httpmw

import (
	"bufio"
	"fmt"
	"io"
	"net"
	"net/http"
)

// StatusWriter wraps an [http.ResponseWriter] and records the response status
// and the number of body bytes written, for access logs and metrics.
//
// It forwards Flush, Hijack and ReadFrom to the wrapped writer, and Unwrap
// lets [http.ResponseController] reach the wrapped writer's other features
// (deadlines, full-duplex). Like any ResponseWriter it must not be used by
// several goroutines at once.
type StatusWriter struct {
	http.ResponseWriter

	status   int
	bytes    int64
	hijacked bool
}

// NewStatusWriter wraps w. When w already is a *StatusWriter it is returned
// unchanged, so middleware stacked directly on each other share one record.
func NewStatusWriter(w http.ResponseWriter) *StatusWriter {
	if sw, ok := w.(*StatusWriter); ok {
		return sw
	}
	return &StatusWriter{ResponseWriter: w}
}

// Status returns the final status code sent: the first one given to
// WriteHeader that is 101 or at least 200 (other 1xx informational
// responses such as 103 Early Hints are not final), or 200 once the body was
// written or flushed without one. It is 0 while nothing has been sent.
func (s *StatusWriter) Status() int { return s.status }

// BytesWritten returns the number of body bytes written so far.
func (s *StatusWriter) BytesWritten() int64 { return s.bytes }

// Hijacked reports whether the connection was taken over with Hijack.
func (s *StatusWriter) Hijacked() bool { return s.hijacked }

// WriteHeader records a final status code and forwards the call.
func (s *StatusWriter) WriteHeader(code int) {
	if s.status == 0 && (code >= http.StatusOK || code == http.StatusSwitchingProtocols) {
		s.status = code
	}
	s.ResponseWriter.WriteHeader(code)
}

// Write writes body bytes, recording status 200 if no status was sent yet.
func (s *StatusWriter) Write(p []byte) (int, error) {
	s.started()
	n, err := s.ResponseWriter.Write(p)
	s.bytes += int64(n)
	return n, err //nolint:wrapcheck // a ResponseWriter's errors pass through unchanged
}

// ReadFrom copies src into the response, keeping the wrapped writer's
// io.ReaderFrom fast path (sendfile) when it has one.
func (s *StatusWriter) ReadFrom(src io.Reader) (int64, error) {
	s.started()
	var n int64
	var err error
	if rf, ok := s.ResponseWriter.(io.ReaderFrom); ok {
		// Hand src over as it is: io.Copy would hide an *os.File behind a
		// wrapper and the socket's sendfile path needs the file itself.
		n, err = rf.ReadFrom(src)
	} else {
		n, err = io.Copy(struct{ io.Writer }{s.ResponseWriter}, src)
	}
	s.bytes += n
	return n, err //nolint:wrapcheck // copy errors pass through unchanged
}

// Flush sends buffered data to the client. It does nothing when the wrapped
// writer cannot flush.
func (s *StatusWriter) Flush() { _ = s.FlushError() }

// FlushError is Flush that reports failure: an error wrapping
// [http.ErrNotSupported] when the wrapped writer cannot flush.
// [http.ResponseController.Flush] calls it.
func (s *StatusWriter) FlushError() error {
	if err := http.NewResponseController(s.ResponseWriter).Flush(); err != nil {
		return fmt.Errorf("httpmw: flush: %w", err)
	}
	s.started()
	return nil
}

// Hijack takes over the connection, as [http.Hijacker] does. It returns an
// error wrapping [http.ErrNotSupported] when the wrapped writer cannot be
// hijacked (HTTP/2, for one).
func (s *StatusWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, rw, err := http.NewResponseController(s.ResponseWriter).Hijack()
	if err != nil {
		return nil, nil, fmt.Errorf("httpmw: hijack: %w", err)
	}
	s.hijacked = true
	return conn, rw, nil
}

// Unwrap returns the wrapped writer, for [http.ResponseController].
func (s *StatusWriter) Unwrap() http.ResponseWriter { return s.ResponseWriter }

func (s *StatusWriter) started() {
	if s.status == 0 {
		s.status = http.StatusOK
	}
}
