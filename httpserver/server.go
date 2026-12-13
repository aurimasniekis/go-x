package httpserver

import (
	"crypto/tls"
	"log/slog"
	"net/http"
	"time"
)

// Defaults that [New] uses for a zero [Config] field, and that [Group] uses
// for a zero [Group.ShutdownTimeout].
const (
	// DefaultReadHeaderTimeout bounds reading a request's headers. It is the
	// main defense against slow-header (Slowloris) clients.
	DefaultReadHeaderTimeout = 10 * time.Second
	// DefaultReadTimeout bounds reading a whole request, body included.
	DefaultReadTimeout = 30 * time.Second
	// DefaultWriteTimeout bounds the time from the end of reading the
	// request headers to the end of writing the response.
	DefaultWriteTimeout = 60 * time.Second
	// DefaultIdleTimeout bounds how long a keep-alive connection waits for
	// its next request.
	DefaultIdleTimeout = 120 * time.Second
	// DefaultMaxHeaderBytes caps the size of a request's headers, request
	// line included (64 KiB; net/http's own default is 1 MiB).
	DefaultMaxHeaderBytes = 64 << 10
	// DefaultShutdownTimeout is how long [Group.Run] waits for in-flight
	// requests to finish before it closes the remaining connections.
	DefaultShutdownTimeout = 15 * time.Second
)

// Config holds the settings [New] copies into an [http.Server]. It is plain
// data, so an application can embed it in its own configuration file type.
//
// Every duration follows one rule: zero means the package default (the
// Default* constants), a negative value means no limit, and a positive value
// is used as it is. Turning a timeout off server-wide is rarely right; a
// handler that streams or accepts large uploads can lift its own deadlines
// with [http.ResponseController] instead (see the streaming guide).
type Config struct {
	// Addr is the TCP address to listen on, such as ":8080" or
	// "127.0.0.1:0". Empty means ":http", or ":https" when TLS is set,
	// as in net/http.
	Addr string

	// ReadHeaderTimeout bounds reading the request headers. Zero means
	// [DefaultReadHeaderTimeout].
	ReadHeaderTimeout time.Duration
	// ReadTimeout bounds reading the whole request. Zero means
	// [DefaultReadTimeout].
	ReadTimeout time.Duration
	// WriteTimeout bounds writing the response. Zero means
	// [DefaultWriteTimeout].
	WriteTimeout time.Duration
	// IdleTimeout bounds the wait for the next request on a keep-alive
	// connection. Zero means [DefaultIdleTimeout].
	IdleTimeout time.Duration

	// MaxHeaderBytes caps the request header size. Zero means
	// [DefaultMaxHeaderBytes]; a negative value means net/http's default
	// ([http.DefaultMaxHeaderBytes], 1 MiB).
	MaxHeaderBytes int

	// TLS, when set, makes the server serve HTTPS. [New] stores a clone,
	// with MinVersion raised to TLS 1.2 when it is unset. The config must
	// provide the certificate (Certificates or GetCertificate).
	TLS *tls.Config

	// Logger, when set, receives net/http's own error messages (handler
	// panics, TLS handshake failures, accept errors) at [slog.LevelWarn].
	// When nil, the server keeps net/http's default, which writes them to
	// the standard log package; this package itself never logs.
	Logger *slog.Logger
}

// New returns an [http.Server] that serves h with the timeouts, header limit
// and TLS settings of cfg, filling every zero field with its default (see
// [Config]). A nil h serves 404 Not Found to every request rather than
// [http.DefaultServeMux], so handlers registered globally by imported
// packages (such as net/http/pprof) are never exposed by accident.
//
// New does not listen or serve. Run the server with a [Group], which also
// sets its BaseContext, or call its own Serve methods. The returned server
// can be adjusted before it starts serving.
func New(h http.Handler, cfg Config) *http.Server {
	if h == nil {
		h = http.NotFoundHandler()
	}
	srv := &http.Server{
		Addr:              cfg.Addr,
		Handler:           h,
		ReadHeaderTimeout: duration(cfg.ReadHeaderTimeout, DefaultReadHeaderTimeout),
		ReadTimeout:       duration(cfg.ReadTimeout, DefaultReadTimeout),
		WriteTimeout:      duration(cfg.WriteTimeout, DefaultWriteTimeout),
		IdleTimeout:       duration(cfg.IdleTimeout, DefaultIdleTimeout),
		MaxHeaderBytes:    headerBytes(cfg.MaxHeaderBytes),
	}
	if cfg.TLS != nil {
		tc := cfg.TLS.Clone()
		if tc.MinVersion == 0 {
			tc.MinVersion = tls.VersionTLS12
		}
		srv.TLSConfig = tc
	}
	if cfg.Logger != nil {
		srv.ErrorLog = slog.NewLogLogger(cfg.Logger.Handler(), slog.LevelWarn)
	}
	return srv
}

// duration applies the zero-means-default, negative-means-none rule. In
// http.Server a zero timeout means no timeout.
func duration(v, def time.Duration) time.Duration {
	switch {
	case v == 0:
		return def
	case v < 0:
		return 0
	default:
		return v
	}
}

func headerBytes(v int) int {
	switch {
	case v == 0:
		return DefaultMaxHeaderBytes
	case v < 0:
		return http.DefaultMaxHeaderBytes
	default:
		return v
	}
}
