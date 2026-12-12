package httpserver_test

import (
	"bytes"
	"crypto/tls"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/httpserver"
)

func TestNewTimeouts(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name                          string
		cfg                           httpserver.Config
		readHeader, read, write, idle time.Duration
		maxHeader                     int
	}{
		{
			name:       "zero config takes defaults",
			readHeader: httpserver.DefaultReadHeaderTimeout,
			read:       httpserver.DefaultReadTimeout,
			write:      httpserver.DefaultWriteTimeout,
			idle:       httpserver.DefaultIdleTimeout,
			maxHeader:  httpserver.DefaultMaxHeaderBytes,
		},
		{
			name: "positive values are used as given",
			cfg: httpserver.Config{
				ReadHeaderTimeout: time.Second, ReadTimeout: 2 * time.Second,
				WriteTimeout: 3 * time.Second, IdleTimeout: 4 * time.Second, MaxHeaderBytes: 4096,
			},
			readHeader: time.Second, read: 2 * time.Second, write: 3 * time.Second, idle: 4 * time.Second,
			maxHeader: 4096,
		},
		{
			name: "negative values turn limits off",
			cfg: httpserver.Config{
				ReadHeaderTimeout: -1, ReadTimeout: -1, WriteTimeout: -1, IdleTimeout: -1, MaxHeaderBytes: -1,
			},
			maxHeader: http.DefaultMaxHeaderBytes,
		},
		{
			name:       "only the write timeout off",
			cfg:        httpserver.Config{WriteTimeout: -time.Second},
			readHeader: httpserver.DefaultReadHeaderTimeout,
			read:       httpserver.DefaultReadTimeout,
			idle:       httpserver.DefaultIdleTimeout,
			maxHeader:  httpserver.DefaultMaxHeaderBytes,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			srv := httpserver.New(http.NotFoundHandler(), tt.cfg)
			if srv.ReadHeaderTimeout != tt.readHeader || srv.ReadTimeout != tt.read ||
				srv.WriteTimeout != tt.write || srv.IdleTimeout != tt.idle {
				t.Errorf("timeouts = %v/%v/%v/%v, want %v/%v/%v/%v",
					srv.ReadHeaderTimeout, srv.ReadTimeout, srv.WriteTimeout, srv.IdleTimeout,
					tt.readHeader, tt.read, tt.write, tt.idle)
			}
			if srv.MaxHeaderBytes != tt.maxHeader {
				t.Errorf("MaxHeaderBytes = %d, want %d", srv.MaxHeaderBytes, tt.maxHeader)
			}
		})
	}
}

func TestNewFields(t *testing.T) {
	t.Parallel()
	h := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) })
	srv := httpserver.New(h, httpserver.Config{Addr: "127.0.0.1:0"})
	if srv.Addr != "127.0.0.1:0" {
		t.Errorf("Addr = %q", srv.Addr)
	}
	if srv.TLSConfig != nil || srv.ErrorLog != nil || srv.BaseContext != nil {
		t.Error("TLSConfig, ErrorLog and BaseContext should stay unset")
	}
	rec := httptest.NewRecorder()
	srv.Handler.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil))
	if rec.Code != http.StatusTeapot {
		t.Errorf("handler status = %d, want %d", rec.Code, http.StatusTeapot)
	}
}

func TestNewNilHandlerServesNotFound(t *testing.T) {
	t.Parallel()
	srv := httpserver.New(nil, httpserver.Config{})
	if srv.Handler == nil {
		t.Fatal("Handler is nil, so net/http would fall back to DefaultServeMux")
	}
	rec := httptest.NewRecorder()
	srv.Handler.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/debug/pprof/", nil))
	if rec.Code != http.StatusNotFound {
		t.Errorf("status = %d, want 404", rec.Code)
	}
}

func TestNewTLS(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		min  uint16
		want uint16
	}{
		{name: "unset minimum becomes TLS 1.2", want: tls.VersionTLS12},
		{name: "explicit minimum is kept", min: tls.VersionTLS13, want: tls.VersionTLS13},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			in := &tls.Config{MinVersion: tt.min, ServerName: "example.com"}
			srv := httpserver.New(nil, httpserver.Config{TLS: in})
			if srv.TLSConfig == in {
				t.Fatal("TLSConfig is the caller's config, want a clone")
			}
			if srv.TLSConfig.MinVersion != tt.want {
				t.Errorf("MinVersion = %#x, want %#x", srv.TLSConfig.MinVersion, tt.want)
			}
			if srv.TLSConfig.ServerName != "example.com" {
				t.Errorf("ServerName = %q, settings were not copied", srv.TLSConfig.ServerName)
			}
			if in.MinVersion != tt.min {
				t.Error("New changed the caller's config")
			}
		})
	}
}

func TestNewLogger(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, nil))
	srv := httpserver.New(nil, httpserver.Config{Logger: logger})
	if srv.ErrorLog == nil {
		t.Fatal("ErrorLog is nil")
	}
	srv.ErrorLog.Print("http: TLS handshake error")
	if got := buf.String(); !strings.Contains(got, "level=WARN") || !strings.Contains(got, "TLS handshake error") {
		t.Errorf("log = %q, want a WARN record with the message", got)
	}
}
