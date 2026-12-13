package metrics

import (
	"slices"
	"sync"
	"unicode"
	"unicode/utf8"
)

// Other is the label value that replaces a value a label does not admit:
// one outside an [Enum], one a [Bounded] refuses, an unknown HTTP method
// or status, or an unknown [TxResult].
const Other = "other"

// MaxValueLen is the longest label value, in bytes, that [Bounded] and the
// built-in label normalization admit. Longer values become [Other].
const MaxValueLen = 128

// Enum admits a fixed set of label values and maps every other value to
// [Other]. Use it for labels whose values come from a closed list (results,
// kinds, providers), so that a stray value can never create a new series.
//
// The zero Enum admits nothing. An Enum is immutable after [NewEnum] and is
// safe for concurrent use.
type Enum struct {
	values map[string]struct{}
}

// NewEnum returns an Enum that admits exactly values. Empty strings are
// ignored, since Prometheus treats an empty label value as a missing label.
func NewEnum[T ~string](values ...T) Enum {
	e := Enum{values: make(map[string]struct{}, len(values))}
	for _, v := range values {
		if v != "" {
			e.values[string(v)] = struct{}{}
		}
	}
	return e
}

// Value returns v when the Enum admits it, and [Other] otherwise.
func (e Enum) Value(v string) string {
	if _, ok := e.values[v]; ok {
		return v
	}
	return Other
}

// Values returns the admitted values, sorted. Use it to initialize every
// series of a vector, so that each one is exported as 0 before its first
// event.
func (e Enum) Values() []string {
	out := make([]string, 0, len(e.values))
	for v := range e.values {
		out = append(out, v)
	}
	slices.Sort(out)
	return out
}

// Bounded admits label values that come from code or configuration (route
// templates, transaction names, job names), up to a fixed number of
// distinct values. A value is admitted when it is valid and either was
// admitted before or the limit has not been reached; every other value maps
// to [Other]. The empty string also maps to [Other].
//
// A value is valid when it is valid UTF-8 of at most [MaxValueLen] bytes
// without control characters, and the optional check given to [NewBounded]
// accepts it.
//
// Use [NewBounded]; the zero Bounded admits nothing. A Bounded is safe for
// concurrent use.
type Bounded struct {
	valid func(string) bool
	mu    sync.Mutex
	seen  map[string]struct{}
	limit int
}

// NewBounded returns a Bounded that admits at most limit distinct values.
// A limit of zero or less admits nothing. valid, when not nil, is an extra
// check every value must pass, for example a naming pattern.
func NewBounded(limit int, valid func(string) bool) *Bounded {
	return &Bounded{valid: valid, seen: make(map[string]struct{}), limit: limit}
}

// Value returns v when b admits it, and [Other] otherwise. It records newly
// admitted values against the limit.
func (b *Bounded) Value(v string) string {
	if !validValue(v) || (b.valid != nil && !b.valid(v)) {
		return Other
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, ok := b.seen[v]; ok {
		return v
	}
	if len(b.seen) >= b.limit {
		return Other
	}
	b.seen[v] = struct{}{}
	return v
}

// Len returns the number of distinct values b has admitted.
func (b *Bounded) Len() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.seen)
}

// validValue reports whether v is a non-empty, valid UTF-8 string of at most
// MaxValueLen bytes without control characters.
func validValue(v string) bool {
	if v == "" || len(v) > MaxValueLen || !utf8.ValidString(v) {
		return false
	}
	for _, r := range v {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}

// validName reports whether v is a lowercase dotted name such as
// "users.create" or "cleanup-sessions": it starts with a letter and holds
// only lowercase letters, digits, '.', '_' and '-'.
func validName(v string) bool {
	if v == "" || v[0] < 'a' || v[0] > 'z' {
		return false
	}
	for i := range len(v) {
		c := v[i]
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '.' && c != '_' && c != '-' {
			return false
		}
	}
	return true
}
