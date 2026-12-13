package metrics_test

import (
	"bytes"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/aurimasniekis/go-x/metrics"
	"github.com/aurimasniekis/go-x/metrics/metricstest"
)

// blockingCollector blocks every collection until release is closed, and
// signals entered once a collection has started.
type blockingCollector struct {
	desc    *prometheus.Desc
	entered chan struct{}
	release chan struct{}
}

func newBlockingCollector() *blockingCollector {
	return &blockingCollector{
		desc:    prometheus.NewDesc("app_blocking", "Blocks until released.", nil, nil),
		entered: make(chan struct{}, 8),
		release: make(chan struct{}),
	}
}

func (b *blockingCollector) Describe(ch chan<- *prometheus.Desc) { ch <- b.desc }

func (b *blockingCollector) Collect(ch chan<- prometheus.Metric) {
	b.entered <- struct{}{}
	<-b.release
	ch <- prometheus.MustNewConstMetric(b.desc, prometheus.GaugeValue, 1)
}

func TestScrapeConcurrencyLimit(t *testing.T) {
	t.Parallel()
	m := newMetrics(t, metrics.WithScrapeLimits(-1, 1))
	bc := newBlockingCollector()
	if err := m.Register(bc); err != nil {
		t.Fatal(err)
	}
	h := m.Handler()
	done := make(chan int, 1)
	go func() {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", nil))
		done <- rec.Code
	}()
	<-bc.entered // the first scrape holds the only slot

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("second concurrent scrape status = %d, want 503", rec.Code)
	}

	close(bc.release)
	if code := <-done; code != http.StatusOK {
		t.Errorf("first scrape status = %d, want 200", code)
	}
}

func TestScrapeTimeoutLimit(t *testing.T) {
	t.Parallel()
	m := newMetrics(t, metrics.WithScrapeLimits(20*time.Millisecond, -1))
	bc := newBlockingCollector()
	if err := m.Register(bc); err != nil {
		t.Fatal(err)
	}
	defer close(bc.release)
	rec := httptest.NewRecorder()
	m.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", nil))
	if rec.Code != http.StatusServiceUnavailable {
		t.Errorf("slow scrape status = %d, want 503", rec.Code)
	}
}

// readerFromRecorder is a response writer with a ReadFrom of its own.
type readerFromRecorder struct {
	*httptest.ResponseRecorder
	readFrom bool
}

func (r *readerFromRecorder) ReadFrom(src io.Reader) (int64, error) {
	r.readFrom = true
	return io.Copy(struct{ io.Writer }{r.ResponseRecorder}, src)
}

func TestHTTPMiddlewareKeepsReaderFrom(t *testing.T) {
	t.Parallel()
	m := newMetrics(t)
	rw := &readerFromRecorder{ResponseRecorder: httptest.NewRecorder()}
	h := m.HTTPMiddleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		rf, ok := w.(io.ReaderFrom)
		if !ok {
			t.Error("wrapped writer does not implement io.ReaderFrom")
			return
		}
		if _, err := rf.ReadFrom(strings.NewReader("hello")); err != nil {
			t.Error(err)
		}
	}))
	h.ServeHTTP(rw, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/x", nil))
	if !rw.readFrom {
		t.Error("underlying ReadFrom was not used")
	}
	if got := rw.Body.String(); got != "hello" {
		t.Errorf("body = %q, want hello", got)
	}
	if v := metricstest.Value(t, m.Registry(), "app_http_requests_total", "code", "2xx"); v != 1 {
		t.Errorf("2xx count = %v, want 1", v)
	}
}

// plainWriter implements only http.ResponseWriter, without ReadFrom.
type plainWriter struct {
	h    http.Header
	body bytes.Buffer
}

func (p *plainWriter) Header() http.Header         { return p.h }
func (p *plainWriter) WriteHeader(int)             {}
func (p *plainWriter) Write(b []byte) (int, error) { return p.body.Write(b) }

func TestHTTPMiddlewareReadFromFallback(t *testing.T) {
	t.Parallel()
	m := newMetrics(t)
	pw := &plainWriter{h: http.Header{}}
	h := m.HTTPMiddleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if _, err := io.Copy(w, strings.NewReader("data")); err != nil {
			t.Error(err)
		}
	}))
	h.ServeHTTP(pw, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/x", nil))
	if pw.body.String() != "data" {
		t.Errorf("body = %q, want data", pw.body.String())
	}
}

// failWriter fails every write with errBoom.
type failWriter struct{ plainWriter }

var errBoom = errors.New("boom")

func (*failWriter) Write([]byte) (int, error) { return 0, errBoom }

func TestHTTPMiddlewareWriteErrorUnwrapped(t *testing.T) {
	t.Parallel()
	m := newMetrics(t)
	fw := &failWriter{plainWriter{h: http.Header{}}}
	h := m.HTTPMiddleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if _, err := w.Write([]byte("x")); err != errBoom { //nolint:errorlint // the point is identity
			t.Errorf("Write error = %v, want the writer's own error unchanged", err)
		}
	}))
	h.ServeHTTP(fw, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/x", nil))
}
