package apperr

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Media types of the two error bodies.
const (
	// ProblemMediaType is the media type of an RFC 9457 problem document.
	ProblemMediaType = "application/problem+json"
	// EnvelopeMediaType is the media type of an [Envelope] body.
	EnvelopeMediaType = "application/json"
)

// Problem is an RFC 9457 problem details document with two extension
// members: code, the stable [Code], and errors, the per-field problems.
// Build one from an error with [ProblemWriter.Problem], send it with
// [Problem.Write], and turn one a client received back into an error with
// [Problem.Err].
//
// It encodes as JSON with the standard members first, then code and
// errors, then Extensions in key order; empty members are left out. It
// decodes leniently, as RFC 9457 asks: a standard member with the wrong JSON
// type is ignored, errors also accepts RFC 9457's {detail,pointer} entries,
// and unknown members land in Extensions.
type Problem struct {
	// Type is a URI reference that identifies the problem type;
	// "about:blank" when the status alone says enough.
	Type string
	// Title is a short summary of the problem type; for about:blank, the
	// status's reason phrase.
	Title string
	// Status is the HTTP status code.
	Status int
	// Detail explains this occurrence. It is shown to clients.
	Detail string
	// Instance is a URI reference that identifies this occurrence.
	Instance string
	// Code is the stable machine-readable code (the "code" member).
	Code Code
	// Errors lists per-field problems (the "errors" member).
	Errors []FieldError
	// Extensions holds further members. Names of the members above are
	// ignored when encoding.
	Extensions map[string]any
	// RetryAfter, when positive, is sent as the Retry-After header in whole
	// seconds, rounded up. It is not part of the body.
	RetryAfter time.Duration
}

// problemJSON is the wire form of Problem's standard and extension members.
type problemJSON struct {
	Type     string       `json:"type,omitempty"`
	Title    string       `json:"title,omitempty"`
	Status   int          `json:"status,omitempty"`
	Detail   string       `json:"detail,omitempty"`
	Instance string       `json:"instance,omitempty"`
	Code     Code         `json:"code,omitempty"`
	Errors   []FieldError `json:"errors,omitempty"`
}

// reserved reports whether name is a member Problem encodes itself.
func reserved(name string) bool {
	switch name {
	case "type", "title", "status", "detail", "instance", "code", "errors":
		return true
	default:
		return false
	}
}

// MarshalJSON encodes the problem as described on [Problem]. It fails only
// when an extension value cannot be encoded.
// It has a value receiver so that json.Marshal uses it for Problem values
// as well as pointers.
func (p Problem) MarshalJSON() ([]byte, error) {
	out, err := json.Marshal(problemJSON{
		Type: p.Type, Title: p.Title, Status: p.Status, Detail: p.Detail, Instance: p.Instance,
		Code: p.Code, Errors: p.Errors,
	})
	if err != nil {
		return nil, fmt.Errorf("apperr: encode problem: %w", err)
	}
	if len(p.Extensions) == 0 {
		return out, nil
	}
	var b bytes.Buffer
	b.Write(out[:len(out)-1]) // without the closing brace
	first := len(out) == 2    // "{}"
	for _, name := range slices.Sorted(maps.Keys(p.Extensions)) {
		if reserved(name) {
			continue
		}
		k, _ := json.Marshal(name) //nolint:errchkjson // a string always encodes.
		v, err := json.Marshal(p.Extensions[name])
		if err != nil {
			return nil, fmt.Errorf("apperr: encode problem member %s: %w", k, err)
		}
		if !first {
			b.WriteByte(',')
		}
		first = false
		b.Write(k)
		b.WriteByte(':')
		b.Write(v)
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// UnmarshalJSON decodes a problem document as described on [Problem],
// replacing every field except RetryAfter, which is not part of the body.
// It fails when data is not a JSON object.
func (p *Problem) UnmarshalJSON(data []byte) error {
	if string(bytes.TrimSpace(data)) == "null" {
		return nil // like encoding/json, null is a no-op
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return fmt.Errorf("apperr: decode problem: %w", err)
	}
	*p = Problem{RetryAfter: p.RetryAfter}
	for name, v := range raw {
		switch name {
		case "type":
			lenient(v, &p.Type)
		case "title":
			lenient(v, &p.Title)
		case "status":
			lenient(v, &p.Status)
		case "detail":
			lenient(v, &p.Detail)
		case "instance":
			lenient(v, &p.Instance)
		case "code":
			lenient(v, &p.Code)
		case "errors":
			p.Errors = decodeErrors(v)
		default:
			var x any
			if json.Unmarshal(v, &x) != nil {
				continue // for example a number too large for float64
			}
			if p.Extensions == nil {
				p.Extensions = map[string]any{}
			}
			p.Extensions[name] = x
		}
	}
	return nil
}

// decodeErrors decodes the "errors" member: entries of this package's
// {field,message} shape and of RFC 9457's example shape {detail,pointer}.
// Entries that say nothing are dropped.
func decodeErrors(v json.RawMessage) []FieldError {
	var list []struct {
		Field   string `json:"field"`
		Message string `json:"message"`
		Detail  string `json:"detail"`
		Pointer string `json:"pointer"`
	}
	if json.Unmarshal(v, &list) != nil {
		return nil
	}
	var out []FieldError
	for _, e := range list {
		fe := FieldError{Field: e.Field, Message: e.Message}
		if fe.Field == "" {
			fe.Field = strings.TrimPrefix(e.Pointer, "#/")
		}
		if fe.Message == "" {
			fe.Message = e.Detail
		}
		if fe.Field != "" || fe.Message != "" {
			out = append(out, fe)
		}
	}
	return out
}

// lenient decodes v into dst and leaves dst unchanged when v has another
// JSON type.
func lenient[T any](v json.RawMessage, dst *T) {
	var x T
	if json.Unmarshal(v, &x) == nil {
		*dst = x
	}
}

// Err returns the problem as an [*Error], for clients that received it:
// its Code (or, when empty, [CodeForStatus] of Status, and [CodeInternal]
// when that is empty too), Detail as the message (Title when Detail is
// empty), Errors as Fields and RetryAfter.
func (p *Problem) Err() *Error {
	code := p.Code
	if code == "" {
		code = CodeForStatus(p.Status)
	}
	if code == "" {
		code = CodeInternal
	}
	msg := p.Detail
	if msg == "" {
		msg = p.Title
	}
	return &Error{Code: code, Message: msg, Fields: slices.Clone(p.Errors), RetryAfter: p.RetryAfter}
}

// Write sends the problem as an application/problem+json response with
// Cache-Control: no-store, X-Content-Type-Options: nosniff and, when
// RetryAfter is positive, Retry-After. A Status outside 400 to 599 is sent
// as 500, and the body's status member says so. It returns an error when the body cannot be encoded (then it
// sends nothing) or written.
func (p *Problem) Write(w http.ResponseWriter) error {
	q := *p
	q.Status = errorStatus(p.Status)
	body, err := json.Marshal(q)
	if err != nil {
		return fmt.Errorf("apperr: write problem: %w", err)
	}
	return send(w, ProblemMediaType, q.Status, p.RetryAfter, body)
}

// Envelope is the alternative error body some APIs use instead of a problem
// document: {"error":{"code":"...","message":"...","details":{...}}}.
type Envelope struct {
	// Error is the error itself.
	Error EnvelopeBody `json:"error"`
}

// EnvelopeBody is the "error" member of an [Envelope].
type EnvelopeBody struct {
	// Code is the stable machine-readable code.
	Code Code `json:"code"`
	// Message is the text clients see.
	Message string `json:"message"`
	// Details holds optional structured details; see [Problem.Envelope].
	Details map[string]any `json:"details,omitempty"`
}

// Envelope returns the problem as an [Envelope]: Code, Detail as the
// message (Title when Detail is empty), and Details holding the Extensions
// plus a "fields" member with Errors when there are any and no extension
// is named "fields". An empty Code is replaced as in [Problem.Err]. Details is nil
// when there is nothing to put in it.
func (p *Problem) Envelope() Envelope {
	msg := p.Detail
	if msg == "" {
		msg = p.Title
	}
	var details map[string]any
	if len(p.Extensions) > 0 || len(p.Errors) > 0 {
		details = maps.Clone(p.Extensions)
		if details == nil {
			details = map[string]any{}
		}
		if _, taken := details["fields"]; len(p.Errors) > 0 && !taken {
			details["fields"] = slices.Clone(p.Errors)
		}
	}
	code := p.Code
	if code == "" {
		code = CodeForStatus(p.Status)
	}
	if code == "" {
		code = CodeInternal
	}
	return Envelope{Error: EnvelopeBody{Code: code, Message: msg, Details: details}}
}

// WriteEnvelope sends the problem's [Envelope] as an application/json
// response with the same status and headers as [Problem.Write].
func (p *Problem) WriteEnvelope(w http.ResponseWriter) error {
	body, err := json.Marshal(p.Envelope())
	if err != nil {
		return fmt.Errorf("apperr: encode error envelope: %w", err)
	}
	return send(w, EnvelopeMediaType, errorStatus(p.Status), p.RetryAfter, body)
}

// errorStatus returns status when it is a client or server error status
// (400 to 599) and 500 otherwise.
func errorStatus(status int) int {
	if status < 400 || status > 599 {
		return http.StatusInternalServerError
	}
	return status
}

// send writes an error response.
func send(w http.ResponseWriter, mediaType string, status int, retryAfter time.Duration, body []byte) error {
	h := w.Header()
	h.Set("Content-Type", mediaType)
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	if retryAfter > 0 {
		secs := retryAfter / time.Second
		if retryAfter%time.Second != 0 {
			secs++
		}
		h.Set("Retry-After", strconv.FormatInt(int64(secs), 10))
	}
	h.Del("Content-Length")
	w.WriteHeader(status)
	if _, err := w.Write(append(body, '\n')); err != nil {
		return fmt.Errorf("apperr: write error response: %w", err)
	}
	return nil
}
