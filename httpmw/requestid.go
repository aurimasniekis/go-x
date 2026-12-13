package httpmw

import (
	"context"
	"net/http"

	"github.com/aurimasniekis/go-x/ulid"
)

// RequestIDHeader is the default header [RequestID] reads and writes.
const RequestIDHeader = "X-Request-ID"

// MaxRequestIDLen is the longest incoming request ID [RequestID] accepts.
const MaxRequestIDLen = 64

// RequestIDConfig configures [RequestID]. The zero value is ready to use.
type RequestIDConfig struct {
	// Header is the request and response header that carries the ID.
	// Default: [RequestIDHeader] ("X-Request-ID").
	Header string

	// TrustIncoming accepts an ID the client sent in Header instead of
	// making a new one, when it is 1 to [MaxRequestIDLen] characters of
	// A-Z, a-z, 0-9, '.', '_' and '-' (anything else is replaced, so the ID
	// is always safe in logs and headers). Enable it only when a gateway you
	// control sets the header; any client can choose it otherwise.
	// Default: false, every request gets a new ID.
	TrustIncoming bool

	// New makes a request ID. Default: a new ULID in its canonical
	// 26-character form, such as "01HF7YAT0004HMASW9NF6YY093". An ID that
	// is empty or not 1 to [MaxRequestIDLen] characters of A-Z, a-z, 0-9,
	// '.', '_' and '-' is replaced by a new ULID, so the ID is always safe
	// in headers and logs.
	New func() string
}

type requestIDKey struct{}

// RequestID returns middleware that gives every request an ID: it stores the
// ID in the request context, where [RequestIDFrom] finds it, and sets it on
// the response header before calling the next handler.
//
// The returned middleware is safe for concurrent use if cfg.New is.
func RequestID(cfg RequestIDConfig) func(http.Handler) http.Handler {
	header := cfg.Header
	if header == "" {
		header = RequestIDHeader
	}
	newID := cfg.New
	if newID == nil {
		newID = defaultID
	} else if custom := newID; true {
		newID = func() string {
			if id := custom(); validRequestID(id) {
				return id
			}
			return defaultID()
		}
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			var id string
			if cfg.TrustIncoming {
				if v := r.Header.Get(header); validRequestID(v) {
					id = v
				}
			}
			if id == "" {
				id = newID()
			}
			w.Header().Set(header, id)
			next.ServeHTTP(w, r.WithContext(WithRequestID(r.Context(), id)))
		})
	}
}

// WithRequestID returns a copy of ctx that carries id as the request ID, for
// work that runs outside [RequestID] (background jobs, tests).
func WithRequestID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, requestIDKey{}, id)
}

// RequestIDFrom returns the request ID stored by [RequestID] or
// [WithRequestID], or "" when there is none.
func RequestIDFrom(ctx context.Context) string {
	id, _ := ctx.Value(requestIDKey{}).(string)
	return id
}

func defaultID() string { return ulid.New().String() }

func validRequestID(s string) bool {
	if s == "" || len(s) > MaxRequestIDLen {
		return false
	}
	for i := range len(s) {
		switch c := s[i]; {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '.', c == '_', c == '-':
		default:
			return false
		}
	}
	return true
}
