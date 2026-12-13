package httpmw

import (
	"context"
	"log/slog"
	"net/http"
	"net/netip"
	"time"
)

// Record describes one finished request, for [AccessLogConfig.Hook] and
// [AccessLogConfig.Level].
type Record struct {
	// Start is when the request reached AccessLog, in UTC.
	Start time.Time
	// Duration is how long the rest of the chain took.
	Duration time.Duration
	// Method is the request method.
	Method string
	// Path is the request's URL path, after [AccessLogConfig.RedactPath].
	// The query string is never recorded: it often carries tokens.
	Path string
	// Pattern is the http.ServeMux pattern that matched ("GET /items/{id}"),
	// or "" (see [AccessLog]). Prefer it to Path for metric labels.
	Pattern string
	// Status is the status sent: 200 when the handler returned without
	// writing anything, 0 when it panicked before sending a status or
	// hijacked the connection.
	Status int
	// Bytes is the number of response body bytes written.
	Bytes int64
	// RequestID is [RequestIDFrom] of the request context ("" without one).
	RequestID string
	// ClientIP is [ClientIPFrom] of the request context (invalid without
	// one).
	ClientIP netip.Addr
	// Panicked is true when the handler panicked through AccessLog (a panic
	// [Recover] handled inside AccessLog is a normal 500 instead).
	Panicked bool
	// Hijacked is true when the handler took over the connection.
	Hijacked bool
}

// AccessLogConfig configures [AccessLog]. The zero value logs nothing.
type AccessLogConfig struct {
	// Logger receives one record per request. Default: nil, no log.
	Logger *slog.Logger

	// Hook is called with every request's Record after the request is
	// finished, also when the handler panicked; use it for metrics. It runs
	// on the request's goroutine and receives its own copy: changing the
	// record does not change what is logged or what Level sees.
	// Default: nil.
	Hook func(rec *Record)

	// ECS switches the log attributes to Elastic Common Schema field names
	// ("http.request.method", "url.path", "http.route",
	// "http.response.status_code", "http.response.body.bytes",
	// "http.request.id", "client.ip") and reports the duration as integer
	// nanoseconds in "event.duration", as ECS requires, instead of
	// "duration_ms".
	// "panicked" and "hijacked" keep their names. The slog handler decides
	// whether dotted keys stay flat (the JSON handler does). Default:
	// false, the plain names described at [AccessLog].
	ECS bool

	// RedactPath rewrites the URL path before it is put in the [Record],
	// the hook and the log. Use it when path segments carry secrets, such
	// as /reset/{token} or /invite/{code}: return the matched pattern, or
	// the path with the secret segment masked. Default: nil, the raw path
	// is recorded. It must be safe for concurrent use.
	RedactPath func(path string) string

	// Level picks the log level of a request. Default: [DefaultLevel].
	// Return a level below the logger's to skip a request, such as health
	// checks.
	Level func(rec *Record) slog.Level

	// Now returns the current time, for tests. Default: time.Now.
	Now func() time.Time
}

// DefaultLevel is the default [AccessLogConfig.Level]: error for a panic and
// for status 500 and above, info for everything else.
func DefaultLevel(rec *Record) slog.Level {
	if rec.Panicked || rec.Status >= http.StatusInternalServerError {
		return slog.LevelError
	}
	return slog.LevelInfo
}

// AccessLog returns middleware that records every request after it finishes,
// including requests whose handler panics (the panic continues after the
// record). It logs the message "http request" with the attributes method,
// path, pattern (when set), status, bytes, duration_ms, request_id (when
// set), client_ip (when set), and panicked and hijacked (when true). It
// never logs the query string, headers or bodies. The path is logged as
// requested: when segments carry secrets (reset or invite tokens), set
// [AccessLogConfig.RedactPath].
//
// Put [RequestID] and [Resolver.Middleware] outside AccessLog, so the
// record has the request ID and client address, and AccessLog directly
// around the http.ServeMux (or with only middleware between that does not
// replace the *http.Request, such as [Recover] and [LimitBody]): ServeMux
// sets the matched pattern on the request it receives, and AccessLog only
// sees it on its own request value.
//
// The returned middleware is safe for concurrent use if the hooks are.
func AccessLog(cfg AccessLogConfig) func(http.Handler) http.Handler {
	now := cfg.Now
	if now == nil {
		now = time.Now
	}
	path := func(p string) string { return p }
	if cfg.RedactPath != nil {
		path = cfg.RedactPath
	}
	level := cfg.Level
	if level == nil {
		level = DefaultLevel
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := now()
			sw := NewStatusWriter(w)
			completed := false
			defer func(ctx context.Context) {
				rec := Record{
					Start:     start.UTC(),
					Duration:  now().Sub(start),
					Method:    r.Method,
					Path:      path(r.URL.Path),
					Pattern:   r.Pattern,
					Status:    sw.Status(),
					Bytes:     sw.BytesWritten(),
					RequestID: RequestIDFrom(ctx),
					ClientIP:  ClientIPFrom(ctx),
					Panicked:  !completed,
					Hijacked:  sw.Hijacked(),
				}
				if rec.Status == 0 && completed && !rec.Hijacked {
					rec.Status = http.StatusOK
				}
				if cfg.Hook != nil {
					hookRec := rec
					cfg.Hook(&hookRec)
				}
				if cfg.Logger != nil {
					logRecord(ctx, cfg.Logger, level(&rec), &rec, cfg.ECS)
				}
			}(r.Context())
			next.ServeHTTP(sw, r)
			completed = true
		})
	}
}

// logKeys holds the attribute names logRecord writes.
type logKeys struct {
	method, path, pattern, status, bytes, requestID, clientIP string
}

func keysFor(ecs bool) logKeys {
	if ecs {
		return logKeys{
			"http.request.method", "url.path", "http.route", "http.response.status_code",
			"http.response.body.bytes", "http.request.id", "client.ip",
		}
	}
	return logKeys{"method", "path", "pattern", "status", "bytes", "request_id", "client_ip"}
}

func logRecord(ctx context.Context, log *slog.Logger, lvl slog.Level, rec *Record, ecs bool) {
	if !log.Enabled(ctx, lvl) {
		return
	}
	const maxAttrs = 11
	attrs := make([]slog.Attr, 0, maxAttrs)
	k := keysFor(ecs)
	attrs = append(attrs, slog.String(k.method, rec.Method), slog.String(k.path, rec.Path))
	if rec.Pattern != "" {
		attrs = append(attrs, slog.String(k.pattern, rec.Pattern))
	}
	attrs = append(attrs, slog.Int(k.status, rec.Status), slog.Int64(k.bytes, rec.Bytes))
	if ecs {
		attrs = append(attrs, slog.Int64("event.duration", rec.Duration.Nanoseconds()))
	} else {
		attrs = append(attrs, slog.Float64("duration_ms", float64(rec.Duration.Microseconds())/1000))
	}
	if rec.RequestID != "" {
		attrs = append(attrs, slog.String(k.requestID, rec.RequestID))
	}
	if rec.ClientIP.IsValid() {
		attrs = append(attrs, slog.String(k.clientIP, rec.ClientIP.String()))
	}
	if rec.Panicked {
		attrs = append(attrs, slog.Bool("panicked", true))
	}
	if rec.Hijacked {
		attrs = append(attrs, slog.Bool("hijacked", true))
	}
	log.LogAttrs(ctx, lvl, "http request", attrs...)
}
