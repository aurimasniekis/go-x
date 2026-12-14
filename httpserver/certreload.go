package httpserver

import (
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"time"
)

// ErrInvalidOption is returned by [NewCertReloader] for an empty file name
// or a nil option value.
var ErrInvalidOption = errors.New("httpserver: invalid option")

// CertReloader serves a TLS certificate and key read from a pair of files,
// and picks up replacements without a restart. Use [CertReloader.TLSConfig]
// as [Config.TLS] (or as an [http.Server]'s TLSConfig).
//
// On every handshake, [CertReloader.GetCertificate] compares the files'
// modification times and sizes with those of the last load attempt and
// re-reads the pair only when either changed, so an unchanged pair costs two
// stat calls. [CertReloader.Reload] forces a re-read, for example from a
// SIGHUP handler. No goroutine or timer runs.
//
// A pair that fails to load (unreadable, malformed, key not matching the
// certificate, or caught half-written) never replaces the certificate in use:
// handshakes keep getting the last good one and the error is reported to the
// logger and callback given at construction. A failed attempt is not repeated
// until a file changes again, so a broken pair is reported once, not on every
// handshake. Replace the key file and then the certificate file, or both
// atomically (write a temporary file and rename it); a window in which the
// two do not match is reported as an error and cleared by the next change.
//
// A CertReloader is safe for concurrent use. It must be created with
// [NewCertReloader]; its zero value has no certificate.
type CertReloader struct {
	certFile, keyFile string
	logger            *slog.Logger
	onError           func(error)

	mu      sync.Mutex
	cert    *tls.Certificate
	seen    fileState // state at the last load attempt
	hasSeen bool
}

// fileState is what the reloader compares to notice a change.
type fileState struct {
	cert, key fileStamp
}

type fileStamp struct {
	mod     time.Time
	size    int64
	missing bool
}

// CertReloaderOption configures a [CertReloader].
type CertReloaderOption func(*CertReloader) error

// WithCertLogger makes the reloader log successful reloads at Info level and
// failed ones at Error level to l. Without it (or with a nil l) it is silent.
func WithCertLogger(l *slog.Logger) CertReloaderOption {
	return func(r *CertReloader) error {
		r.logger = l
		return nil
	}
}

// WithCertErrorFunc registers fn to receive every reload error from a
// handshake-triggered check: the error wraps the underlying cause and the
// previous certificate stays in use. fn runs on the handshake goroutine
// without any lock held, so it must be fast and safe for concurrent use.
// [NewCertReloader] returns its initial error instead of calling fn, and
// [CertReloader.Reload] returns its error to the caller. A nil fn yields
// [ErrInvalidOption].
func WithCertErrorFunc(fn func(error)) CertReloaderOption {
	return func(r *CertReloader) error {
		if fn == nil {
			return fmt.Errorf("%w: nil error func", ErrInvalidOption)
		}
		r.onError = fn
		return nil
	}
}

// NewCertReloader loads the PEM certificate chain in certFile and its private
// key in keyFile and returns a reloader serving them. It reads local files
// and so takes no context.
//
// It returns [ErrInvalidOption] for an empty file name, and the load error
// (wrapping the cause) when the pair cannot be read or does not match: a
// server must not start without its first certificate.
func NewCertReloader(certFile, keyFile string, opts ...CertReloaderOption) (*CertReloader, error) {
	if certFile == "" || keyFile == "" {
		return nil, fmt.Errorf("%w: empty certificate or key file name", ErrInvalidOption)
	}
	r := &CertReloader{certFile: certFile, keyFile: keyFile}
	for _, opt := range opts {
		if opt == nil {
			return nil, fmt.Errorf("%w: nil option", ErrInvalidOption)
		}
		if err := opt(r); err != nil {
			return nil, err
		}
	}
	if err := r.Reload(); err != nil {
		return nil, err
	}
	return r, nil
}

// TLSConfig returns a new [tls.Config] whose GetCertificate is
// [CertReloader.GetCertificate] and whose MinVersion is TLS 1.2. Adjust the
// copy as needed; every config from one reloader shares its certificate.
func (r *CertReloader) TLSConfig() *tls.Config {
	return &tls.Config{
		MinVersion:     tls.VersionTLS12,
		GetCertificate: r.GetCertificate,
	}
}

// GetCertificate implements [tls.Config.GetCertificate]. It re-reads the
// files first if they changed since the last attempt, and always returns the
// newest certificate that loaded successfully; it never returns an error.
// It is safe for concurrent use.
func (r *CertReloader) GetCertificate(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	cert, err := r.refresh(false)
	if err != nil {
		r.report(err)
	}
	return cert, nil
}

// Reload re-reads the certificate and key files now, whether or not they
// changed. On success the new pair is served from the next handshake on. On
// failure it returns the error and keeps serving the previous certificate.
// It reads local files and so takes no context.
func (r *CertReloader) Reload() error {
	_, err := r.refresh(true)
	return err
}

// refresh returns the current certificate, loading the files first when force
// is set or they changed since the last attempt. A load error is returned
// alongside the certificate still in use (nil for the very first load).
func (r *CertReloader) refresh(force bool) (*tls.Certificate, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	state := r.stat()
	if !force && r.hasSeen && state == r.seen {
		return r.cert, nil
	}
	// Record the state seen before reading: a change during the read makes
	// the next check differ and reload again.
	r.seen, r.hasSeen = state, true
	c, err := tls.LoadX509KeyPair(r.certFile, r.keyFile)
	if err != nil {
		return r.cert, fmt.Errorf("httpserver: load certificate %q and key %q: %w", r.certFile, r.keyFile, err)
	}
	r.cert = &c
	if r.logger != nil {
		r.logger.Info("tls certificate loaded", slog.String("cert", r.certFile))
	}
	return r.cert, nil
}

func (r *CertReloader) stat() fileState {
	return fileState{cert: stamp(r.certFile), key: stamp(r.keyFile)}
}

func stamp(name string) fileStamp {
	fi, err := os.Stat(name)
	if err != nil {
		return fileStamp{missing: true}
	}
	return fileStamp{mod: fi.ModTime(), size: fi.Size()}
}

func (r *CertReloader) report(err error) {
	if r.logger != nil {
		r.logger.Error("tls certificate reload failed; keeping previous certificate", slog.Any("err", err))
	}
	if r.onError != nil {
		r.onError(err)
	}
}
