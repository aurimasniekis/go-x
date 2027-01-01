package approval

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Limits on an [Operation].
const (
	// MaxOperationBytes is the largest canonical form of an operation.
	MaxOperationBytes = 64 << 10
	// MaxIdentityBytes is the longest tenant, requester, executor,
	// originator or owner, and the longest actor of a vote.
	MaxIdentityBytes = 1 << 10
	// MaxDepth is the deepest nesting of lists and maps in Parameters.
	MaxDepth = 32
)

// digestDomain separates these digests from SHA-256 sums of other things.
const digestDomain = "go-x/approval/operation/v1\x00"

// Operation is exactly what is being approved. Its digest (SHA-256 over a domain
// string and canonical JSON) binds the approval: any other operation needs another.
//
// Parameters may hold only nil, bool, string, the integer and float types,
// [json.Number], []any, []string, map[string]any and map[string]string.
// Other types are refused, because their JSON form could leave out part of the
// value. Strings must be valid UTF-8.
type Operation struct {
	Tenant    string `json:"tenant,omitempty"`
	Requester string `json:"requester"` // who asks
	// Executor is the identity that runs the operation, when that is not
	// the requester.
	Executor string `json:"executor,omitempty"`
	// Originator is the human the operation is done for.
	Originator string `json:"originator,omitempty"`
	// Owner is the owner of the workload.
	Owner      string         `json:"owner,omitempty"`
	Action     string         `json:"action"`
	Resource   string         `json:"resource"`
	Parameters map[string]any `json:"parameters,omitempty"` // everything that changes the effect
}

// Canonical returns the canonical JSON of the operation: object keys in the
// byte order of their UTF-8 form, no spaces, only the escapes JSON requires,
// an empty tenant, executor, originator and owner and empty parameters left
// out.
//
// Integers are written in decimal and floats as encoding/json writes them, so
// int 1 and float64 1 are equal. A [json.Number] is written as it is spelled,
// so "1.0" and "1" are different operations.
//
// It returns an error wrapping [ErrInvalidOperation] when Requester or Action
// is empty, a value is not allowed or a limit is exceeded.
func (o Operation) Canonical() ([]byte, error) {
	_, b, err := o.normalize()
	return b, err
}

// Digest returns "sha256:" and the hex SHA-256 of the domain string
// "go-x/approval/operation/v1", a zero byte and [Operation.Canonical]. It
// returns the errors of Canonical.
func (o Operation) Digest() (string, error) {
	b, err := o.Canonical()
	if err != nil {
		return "", err
	}
	return digestOf(b), nil
}

// Summary renders what an approver is asked to agree to, from the same
// canonical data as the digest, one field per line. Characters that are not
// printable, such as line breaks and direction overrides, are shown as escapes.
// Letters that only look alike are not detected. For an operation that cannot
// be digested it returns the errors of [Operation.Canonical].
func (o Operation) Summary() (string, error) {
	n, b, err := o.normalize()
	if err != nil {
		return "", err
	}
	var s strings.Builder
	line := func(name string, v any) {
		var e encoder
		e.printable = true
		e.value(v)
		s.WriteString(name)
		s.WriteString(": ")
		s.Write(e.buf.Bytes())
		s.WriteByte('\n')
	}
	optional := func(name, v string) {
		if v != "" {
			line(name, v)
		}
	}
	optional("tenant", n.Tenant)
	line("requester", n.Requester)
	optional("executor", n.Executor)
	optional("originator", n.Originator)
	optional("owner", n.Owner)
	line("action", n.Action)
	line("resource", n.Resource)
	if len(n.Parameters) > 0 {
		line("parameters", n.Parameters)
	}
	s.WriteString("digest: ")
	s.WriteString(digestOf(b))
	s.WriteByte('\n')
	return s.String(), nil
}

func digestOf(canonical []byte) string {
	h := sha256.New()
	h.Write([]byte(digestDomain))
	h.Write(canonical)
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}

// normalize returns a deep copy of o that holds only nil, bool, string,
// json.Number, []any and map[string]any, and its canonical JSON.
func (o Operation) normalize() (Operation, []byte, error) {
	for _, f := range []struct {
		name, value string
		required    bool
		limit       int
	}{
		{"tenant", o.Tenant, false, MaxIdentityBytes},
		{"requester", o.Requester, true, MaxIdentityBytes},
		{"executor", o.Executor, false, MaxIdentityBytes},
		{"originator", o.Originator, false, MaxIdentityBytes},
		{"owner", o.Owner, false, MaxIdentityBytes},
		{"action", o.Action, true, MaxOperationBytes},
		{"resource", o.Resource, false, MaxOperationBytes},
	} {
		if f.required && f.value == "" {
			return Operation{}, nil, fmt.Errorf("%w: %s is empty", ErrInvalidOperation, f.name)
		}
		if !utf8.ValidString(f.value) {
			return Operation{}, nil, fmt.Errorf("%w: %s is not valid UTF-8", ErrInvalidOperation, f.name)
		}
		if len(f.value) > f.limit {
			return Operation{}, nil, fmt.Errorf("%w: %s is too large", ErrInvalidOperation, f.name)
		}
	}
	n := normalizer{budget: MaxOperationBytes}
	out := o
	out.Parameters = nil
	if len(o.Parameters) > 0 {
		v, err := n.value(o.Parameters, 1)
		if err != nil {
			return Operation{}, nil, err
		}
		out.Parameters, _ = v.(map[string]any)
	}
	obj := map[string]any{"requester": out.Requester, "action": out.Action, "resource": out.Resource}
	for name, v := range map[string]string{
		"tenant": out.Tenant, "executor": out.Executor, "originator": out.Originator, "owner": out.Owner,
	} {
		if v != "" {
			obj[name] = v
		}
	}
	if len(out.Parameters) > 0 {
		obj["parameters"] = out.Parameters
	}
	var e encoder
	e.value(obj)
	if e.buf.Len() > MaxOperationBytes {
		return Operation{}, nil, fmt.Errorf("%w: canonical form exceeds %d bytes", ErrInvalidOperation, MaxOperationBytes)
	}
	return out, e.buf.Bytes(), nil
}

var numberRE = regexp.MustCompile(`^-?(0|[1-9][0-9]*)(\.[0-9]+)?([eE][+-]?[0-9]+)?$`)

// normalizer copies parameter values. budget bounds the bytes the canonical
// form needs at least, so that a value that repeats one large part many times
// stops early.
type normalizer struct{ budget int }

func (n *normalizer) spend(size int) error {
	n.budget -= size
	if n.budget < 0 {
		return fmt.Errorf("%w: canonical form exceeds %d bytes", ErrInvalidOperation, MaxOperationBytes)
	}
	return nil
}

func (n *normalizer) text(s string) (string, error) {
	if err := n.spend(len(s) + 2); err != nil {
		return "", err
	}
	if !utf8.ValidString(s) {
		return "", fmt.Errorf("%w: a string in parameters is not valid UTF-8", ErrInvalidOperation)
	}
	return s, nil
}

func (n *normalizer) number(s string) (any, error) {
	if err := n.spend(len(s)); err != nil {
		return nil, err
	}
	return json.Number(s), nil
}

func (n *normalizer) float(f float64, bits int) (any, error) {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return nil, fmt.Errorf("%w: NaN and infinity are not JSON", ErrInvalidOperation)
	}
	var v any = f
	if bits == 32 {
		v = float32(f)
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidOperation, err)
	}
	return n.number(string(b))
}

func (n *normalizer) value(v any, depth int) (any, error) {
	switch x := v.(type) {
	case nil:
		return nil, n.spend(4)
	case bool:
		return x, n.spend(4)
	case string:
		return n.text(x)
	case json.Number:
		if !numberRE.MatchString(string(x)) {
			return nil, fmt.Errorf("%w: a json.Number is not a JSON number", ErrInvalidOperation)
		}
		return n.number(string(x))
	case int:
		return n.number(strconv.FormatInt(int64(x), 10))
	case int8:
		return n.number(strconv.FormatInt(int64(x), 10))
	case int16:
		return n.number(strconv.FormatInt(int64(x), 10))
	case int32:
		return n.number(strconv.FormatInt(int64(x), 10))
	case int64:
		return n.number(strconv.FormatInt(x, 10))
	case uint:
		return n.number(strconv.FormatUint(uint64(x), 10))
	case uint8:
		return n.number(strconv.FormatUint(uint64(x), 10))
	case uint16:
		return n.number(strconv.FormatUint(uint64(x), 10))
	case uint32:
		return n.number(strconv.FormatUint(uint64(x), 10))
	case uint64:
		return n.number(strconv.FormatUint(x, 10))
	case float32:
		return n.float(float64(x), 32)
	case float64:
		return n.float(x, 64)
	}
	if depth > MaxDepth {
		return nil, fmt.Errorf("%w: parameters are nested deeper than %d", ErrInvalidOperation, MaxDepth)
	}
	if err := n.spend(2); err != nil {
		return nil, err
	}
	var null any // a nil list or map
	switch x := v.(type) {
	case []any:
		if x == nil {
			return null, nil
		}
		return list(n, x, depth)
	case []string:
		if x == nil {
			return null, nil
		}
		return list(n, x, depth)
	case map[string]any:
		if x == nil {
			return null, nil
		}
		return object(n, x, depth)
	case map[string]string:
		if x == nil {
			return null, nil
		}
		return object(n, x, depth)
	}
	return nil, fmt.Errorf("%w: parameters hold a value of type %T", ErrInvalidOperation, v)
}

func list[T any](n *normalizer, in []T, depth int) (any, error) {
	out := make([]any, 0, min(len(in), 64))
	for _, v := range in {
		c, err := n.value(v, depth+1)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, nil
}

func object[T any](n *normalizer, in map[string]T, depth int) (any, error) {
	out := make(map[string]any, min(len(in), 64))
	for k, v := range in {
		if _, err := n.text(k); err != nil {
			return nil, err
		}
		c, err := n.value(v, depth+1)
		if err != nil {
			return nil, err
		}
		out[k] = c
	}
	return out, nil
}

// encoder writes normalized values as canonical JSON. With printable, every
// rune that is not printable is escaped too.
type encoder struct {
	buf       bytes.Buffer
	printable bool
}

func (e *encoder) value(v any) {
	switch x := v.(type) {
	case nil:
		e.buf.WriteString("null")
	case bool:
		e.buf.WriteString(strconv.FormatBool(x))
	case string:
		e.text(x)
	case json.Number:
		e.buf.WriteString(string(x))
	case []any:
		e.buf.WriteByte('[')
		for i, item := range x {
			if i > 0 {
				e.buf.WriteByte(',')
			}
			e.value(item)
		}
		e.buf.WriteByte(']')
	case map[string]any:
		e.buf.WriteByte('{')
		for i, k := range slices.Sorted(maps.Keys(x)) {
			if i > 0 {
				e.buf.WriteByte(',')
			}
			e.text(k)
			e.buf.WriteByte(':')
			e.value(x[k])
		}
		e.buf.WriteByte('}')
	}
}

func (e *encoder) text(s string) {
	e.buf.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '"' || r == '\\':
			e.buf.WriteByte('\\')
			e.buf.WriteRune(r)
		case r == '\b':
			e.buf.WriteString(`\b`)
		case r == '\f':
			e.buf.WriteString(`\f`)
		case r == '\n':
			e.buf.WriteString(`\n`)
		case r == '\r':
			e.buf.WriteString(`\r`)
		case r == '\t':
			e.buf.WriteString(`\t`)
		case r < 0x20:
			fmt.Fprintf(&e.buf, `\u%04x`, r)
		case e.printable && !unicode.IsPrint(r):
			if r > 0xffff {
				fmt.Fprintf(&e.buf, `\U%08x`, r)
			} else {
				fmt.Fprintf(&e.buf, `\u%04x`, r)
			}
		default:
			e.buf.WriteRune(r)
		}
	}
	e.buf.WriteByte('"')
}
