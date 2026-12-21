package httpmw

import (
	"encoding/json"
	"errors"
	"net/http"
)

// ErrInvalidPrefix is returned (wrapped) by [ParsePrefixes] for an entry that
// is neither an IP address nor a CIDR prefix.
var ErrInvalidPrefix = errors.New("httpmw: invalid prefix")

// ErrorFunc writes an error response with the given HTTP status. [Recover]
// calls it with 500 after a panic, and [LimitBody] and [LimitBodyFunc] with 413
// for a body that is declared too large. Supply your own to render errors in
// the application's envelope; nil means [Problem].
type ErrorFunc func(w http.ResponseWriter, r *http.Request, status int)

// problem is the RFC 9457 body [Problem] writes.
type problem struct {
	Type   string `json:"type"`
	Title  string `json:"title"`
	Status int    `json:"status"`
}

// Problem is the default [ErrorFunc]. It writes an RFC 9457 problem document
// (Content-Type application/problem+json) with type "about:blank", the
// status's standard text as title, and the status:
//
//	{"type":"about:blank","title":"Internal Server Error","status":500}
//
// It never includes details of the failure.
func Problem(w http.ResponseWriter, _ *http.Request, status int) {
	title := http.StatusText(status)
	if title == "" {
		title = "Error"
	}
	body, err := json.Marshal(problem{Type: "about:blank", Title: title, Status: status})
	if err != nil { // unreachable: the struct always marshals
		body = []byte(`{"type":"about:blank"}`)
	}
	h := w.Header()
	h.Set("Content-Type", "application/problem+json")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Del("Content-Length")
	w.WriteHeader(status)
	_, _ = w.Write(append(body, '\n'))
}
