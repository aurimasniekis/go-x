package mcpserver

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
)

// bodyArg is the argument that carries the request body.
const bodyArg = "body"

// argError is an argument problem, told to the model as it is.
type argError string

func (e argError) Error() string { return string(e) }

// args are a call's arguments: decoded for validation, raw for mapping, so
// numbers and the body reach the API exactly as the client sent them.
type args map[string]json.RawMessage

// parseArgs decodes raw, one JSON object or nothing, and validates it
// against schema.
func parseArgs(raw json.RawMessage, schema *jsonschema.Resolved) (args, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		raw = []byte("{}")
	}
	var out args
	var decoded map[string]any
	if err := json.Unmarshal(raw, &out); err != nil || out == nil {
		return nil, argError("the arguments must be one JSON object")
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		return nil, argError("the arguments must be one JSON object")
	}
	if err := schema.Validate(decoded); err != nil {
		return nil, fmt.Errorf("the arguments do not match the tool's input schema: %w", err)
	}
	return out, nil
}

// buildRequest maps validated arguments to the request of t.
func buildRequest(t *Tool, a args) (Request, error) {
	r := Request{Method: t.Method, Path: t.Path, Header: http.Header{"Accept": {"application/json"}}, Tool: t.Name}
	for _, p := range t.Params {
		v, ok := a[p.Name]
		if !ok || isNull(v) {
			if p.In == InPath {
				return Request{}, argError(fmt.Sprintf("the path argument %q is required", p.Name))
			}
			continue
		}
		switch p.In {
		case InPath:
			s, err := scalar(v)
			if err != nil {
				return Request{}, fmt.Errorf("argument %q: %w", p.Name, err)
			}
			if s == "" || s == "." || s == ".." {
				return Request{}, argError(fmt.Sprintf("the path argument %q must not be empty, \".\" or \"..\"", p.Name))
			}
			r.Path = strings.Replace(r.Path, "{"+p.Name+"}", url.PathEscape(s), 1)
		case InQuery:
			vals, err := values(v)
			if err != nil {
				return Request{}, fmt.Errorf("argument %q: %w", p.Name, err)
			}
			if r.Query == nil {
				r.Query = url.Values{}
			}
			r.Query[p.Name] = append(r.Query[p.Name], vals...)
		case InHeader:
			s, err := scalar(v)
			if err != nil {
				return Request{}, fmt.Errorf("argument %q: %w", p.Name, err)
			}
			if !validHeaderValue(s) {
				return Request{}, argError(fmt.Sprintf("argument %q: a header value must not contain control characters", p.Name))
			}
			r.Header.Set(p.Header, s)
		}
	}
	if t.Body && t.FlatBody {
		body := map[string]json.RawMessage{}
		for k, v := range a {
			if !slices.ContainsFunc(t.Params, func(p Param) bool { return p.Name == k }) {
				body[k] = v
			}
		}
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(body); err != nil {
			return Request{}, argError("the body arguments are not valid JSON")
		}
		r.Body = bytes.TrimSpace(buf.Bytes())
		r.Header.Set("Content-Type", contentType(t.BodyType))
	} else if t.Body {
		if v, ok := a[bodyArg]; ok && !isNull(v) {
			r.Body = []byte(v)
			r.Header.Set("Content-Type", contentType(t.BodyType))
		}
	}
	return r, nil
}

// contentType is the Content-Type of a body of type bt.
func contentType(bt string) string {
	if bt == "" {
		return "application/json"
	}
	return bt
}

func isNull(v json.RawMessage) bool { return bytes.Equal(bytes.TrimSpace(v), []byte("null")) }

// scalar returns the text of a string, number or boolean; an object or
// array is sent as its compact JSON.
func scalar(v json.RawMessage) (string, error) {
	v = bytes.TrimSpace(v)
	if len(v) == 0 {
		return "", argError("empty value")
	}
	switch v[0] {
	case '"':
		var s string
		if err := json.Unmarshal(v, &s); err != nil {
			return "", fmt.Errorf("invalid string: %w", err)
		}
		return s, nil
	case '{', '[':
		var b bytes.Buffer
		if err := json.Compact(&b, v); err != nil {
			return "", fmt.Errorf("invalid JSON: %w", err)
		}
		return b.String(), nil
	}
	return string(v), nil // a number or boolean, as sent
}

// values returns the query values of v: one per element of an array.
func values(v json.RawMessage) ([]string, error) {
	v = bytes.TrimSpace(v)
	if len(v) > 0 && v[0] == '[' {
		var elems []json.RawMessage
		if err := json.Unmarshal(v, &elems); err != nil {
			return nil, fmt.Errorf("invalid array: %w", err)
		}
		out := make([]string, 0, len(elems))
		for _, e := range elems {
			if isNull(e) {
				continue
			}
			s, err := scalar(e)
			if err != nil {
				return nil, err
			}
			out = append(out, s)
		}
		return out, nil
	}
	s, err := scalar(v)
	if err != nil {
		return nil, err
	}
	return []string{s}, nil
}

// validHeaderValue refuses control characters other than tab, so an
// argument cannot end the header or add another.
func validHeaderValue(s string) bool {
	for i := range len(s) {
		if c := s[i]; c < 0x20 && c != '\t' || c == 0x7f {
			return false
		}
	}
	return true
}
