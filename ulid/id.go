package ulid

import (
	"database/sql/driver"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Separator joins the prefix and the ULID in an ID's text form.
const Separator = '_'

// MaxPrefixLen is the longest allowed prefix.
const MaxPrefixLen = 63

// Errors specific to prefixed IDs. They are wrapped with details, so
// compare with [errors.Is]. Parsing an ID can also return the ULID parse
// errors, such as [ErrInvalidLength].
var (
	// ErrInvalidPrefix means a prefix is empty, too long, or contains
	// characters other than lowercase letters and digits after a leading
	// letter. When parsing, it means the text before the separator breaks
	// these rules, as in "_01h..." (empty) or "USR_01h..." (upper case).
	// Text with no separator at all is not a prefix error: it is parsed
	// as a bare ULID.
	ErrInvalidPrefix = errors.New("ulid: invalid prefix")
	// ErrPrefixMismatch means an ID is well formed but has a different
	// prefix than its kind requires. That includes a bare ULID, whose
	// prefix is empty, given for a kind with a prefix, and a prefixed ID
	// given for a kind without one.
	ErrPrefixMismatch = errors.New("ulid: prefix mismatch")
	// ErrZeroID means text parsed as an ID has the all-zero ULID, which is
	// the zero ID, the "no ID" value: it prints as "" and is stored as
	// NULL, so accepting it would turn well-formed input into "no ID".
	// Only [ParseID] and the functions built on it return it.
	ErrZeroID = errors.New("ulid: zero ID")
)

// Prefix is the text that names the kind of entity an ID identifies, such
// as "usr" or "ord". A valid prefix is a lowercase letter followed by up to
// 62 lowercase letters or digits.
type Prefix string

// Validate reports whether p is a valid prefix.
func (p Prefix) Validate() error {
	if p == "" || len(p) > MaxPrefixLen {
		return fmt.Errorf("%w: %q must be 1 to %d characters", ErrInvalidPrefix, string(p), MaxPrefixLen)
	}
	if p[0] < 'a' || p[0] > 'z' {
		return fmt.Errorf("%w: %q must start with a lowercase letter", ErrInvalidPrefix, string(p))
	}
	for i := 1; i < len(p); i++ {
		if c := p[i]; (c < 'a' || c > 'z') && (c < '0' || c > '9') {
			return fmt.Errorf("%w: %q may contain only lowercase letters and digits", ErrInvalidPrefix, string(p))
		}
	}
	return nil
}

// Kind is implemented by the marker types that give typed IDs their
// prefix. Declare one empty struct per entity:
//
//	type User struct{}
//
//	func (User) Prefix() ulid.Prefix { return "usr" }
//
//	type UserID = ulid.ID[User]
//
// A kind whose Prefix returns "" has no prefix: its IDs are typed but
// render as the bare ULID.
//
// Prefix must return the same constant every time: "" or a valid prefix.
// Prefixes are part of a system's public contract: never change one once
// IDs with it have been stored or published. Check them in a test with
// [ValidateKind].
type Kind interface {
	Prefix() Prefix
}

// ValidateKind reports whether the prefix of kind K is valid or empty.
func ValidateKind[K Kind]() error {
	if p := prefixOf[K](); p != "" {
		return p.Validate()
	}
	return nil
}

func prefixOf[K Kind]() Prefix {
	var k K
	return k.Prefix()
}

// mustPrefixOf returns the prefix of K, panicking if it is invalid: kinds
// are declared in code, so an invalid prefix is a programming error.
func mustPrefixOf[K Kind]() {
	if err := ValidateKind[K](); err != nil {
		panic(err)
	}
}

// ID is a typed identifier: a ULID whose kind K fixes its prefix. Its text
// form is the prefix, "_" and the ULID in lowercase, for example
// "usr_01hf7yat0004hmasw9nf6yy093", or just the lowercase ULID when the
// kind has no prefix. IDs of one kind sort by creation time, both as
// values (see [ID.Compare]) and as strings.
//
// Because the kind is part of the type, an ID[Order] cannot be passed
// where an ID[User] is expected, and parsing checks the prefix.
//
// The zero ID is the "no ID" value: its text form is empty, it is stored
// in a database as NULL and it works with the omitzero JSON option.
type ID[K Kind] struct {
	ulid ULID
}

// NewID returns a new ID of kind K with a ULID from [New]. Use
// [NewIDWith] when IDs created in the same millisecond must sort in
// creation order.
//
// NewID panics if the prefix of K is invalid (see [ValidateKind]).
func NewID[K Kind]() ID[K] {
	mustPrefixOf[K]()
	return ID[K]{ulid: New()}
}

// NewIDWith returns a new ID of kind K from generator g for g's current
// time. It panics if the prefix of K is invalid or g is nil.
func NewIDWith[K Kind](g *Generator) ID[K] {
	return NewIDAt[K](g, g.now())
}

// NewIDAt returns a new ID of kind K from generator g whose time component
// is t. It panics if the prefix of K is invalid or t is out of range, as
// [Generator.NewAt] does.
func NewIDAt[K Kind](g *Generator, t time.Time) ID[K] {
	mustPrefixOf[K]()
	return ID[K]{ulid: g.NewAt(t)}
}

// IDFrom returns the ID of kind K with ULID u. Note that the zero ULID
// yields the zero ID.
func IDFrom[K Kind](u ULID) ID[K] {
	return ID[K]{ulid: u}
}

// ParseID parses the text form of an ID of kind K. The ULID part may be
// upper or lower case; the prefix must match exactly, and a kind without a
// prefix accepts only a bare ULID.
//
// It returns an error wrapping [ErrZeroID] for the all-zero ULID, because
// the zero ID means "no ID" and could not round-trip. Use [SplitID] to
// parse such text without this check.
func ParseID[K Kind](s string) (ID[K], error) {
	p, u, err := SplitID(s)
	if err != nil {
		return ID[K]{}, err
	}
	if want := prefixOf[K](); p != want {
		return ID[K]{}, fmt.Errorf("%w: got %q, want %q", ErrPrefixMismatch, string(p), string(want))
	}
	if u.IsZero() {
		return ID[K]{}, fmt.Errorf("%w: %q is the all-zero ULID, which is the \"no ID\" value", ErrZeroID, s)
	}
	return ID[K]{ulid: u}, nil
}

// MustParseID is like [ParseID] but panics if s is not a valid ID of kind
// K. Use it only for constants in code and tests.
func MustParseID[K Kind](s string) ID[K] {
	id, err := ParseID[K](s)
	if err != nil {
		panic(err)
	}
	return id
}

// SplitID parses the text form of an ID of any kind into its prefix and
// ULID. Text without a separator is parsed as a bare ULID with an empty
// prefix; when such text is longer than a ULID, the [ErrInvalidLength]
// error says that no separator was found, which is the usual cause (a
// typo such as "usr-01h..."). Use it where the kind is not known in
// advance, such as routing by prefix; use [ParseID] otherwise.
func SplitID(s string) (Prefix, ULID, error) {
	prefix, rest, ok := strings.Cut(s, string(Separator))
	if !ok {
		if len(s) > EncodedLen {
			return "", ULID{}, fmt.Errorf("%w: got %d characters with no %q separator, want a %d-character ULID or prefix%cULID",
				ErrInvalidLength, len(s), Separator, EncodedLen, Separator)
		}
		u, err := Parse(s)
		if err != nil {
			return "", ULID{}, err
		}
		return "", u, nil
	}
	p := Prefix(prefix)
	if err := p.Validate(); err != nil {
		return "", ULID{}, err
	}
	u, err := Parse(rest)
	if err != nil {
		return "", ULID{}, err
	}
	return p, u, nil
}

// Prefix returns the prefix of kind K, which may be empty.
func (ID[K]) Prefix() Prefix { return prefixOf[K]() }

// ULID returns the ULID of id.
func (id ID[K]) ULID() ULID { return id.ulid }

// Time returns the creation time encoded in id.
func (id ID[K]) Time() time.Time { return id.ulid.Time() }

// IsZero reports whether id is the zero ID.
func (id ID[K]) IsZero() bool { return id.ulid.IsZero() }

// Compare returns -1, 0 or +1 depending on whether id sorts before, equal
// to or after other.
func (id ID[K]) Compare(other ID[K]) int { return id.ulid.Compare(other.ulid) }

// String returns the text form, or "" for the zero ID.
func (id ID[K]) String() string {
	if id.IsZero() {
		return ""
	}
	b := make([]byte, 0, len(prefixOf[K]())+1+EncodedLen)
	b, _ = id.AppendText(b)
	return string(b)
}

// AppendText appends the text form to b; nothing for the zero ID. It
// implements [encoding.TextAppender].
func (id ID[K]) AppendText(b []byte) ([]byte, error) {
	if id.IsZero() {
		return b, nil
	}
	if p := prefixOf[K](); p != "" {
		b = append(b, p...)
		b = append(b, Separator)
	}
	return appendEncoded(b, &id.ulid, lowerAlphabet), nil
}

// MarshalText returns the text form. It implements
// [encoding.TextMarshaler].
func (id ID[K]) MarshalText() ([]byte, error) {
	return id.AppendText(nil)
}

// UnmarshalText parses the text form with [ParseID]. Empty text yields the
// zero ID; text with the all-zero ULID is an error wrapping [ErrZeroID]. It implements [encoding.TextUnmarshaler].
func (id *ID[K]) UnmarshalText(text []byte) error {
	if len(text) == 0 {
		*id = ID[K]{}
		return nil
	}
	parsed, err := ParseID[K](string(text))
	if err != nil {
		return err
	}
	*id = parsed
	return nil
}

// Scan implements [database/sql.Scanner]. It accepts the text form as a
// string or []byte; NULL yields the zero ID.
//
// Unlike [ULID.Scan], it does not accept the 16 raw bytes of a binary
// column: they do not carry the prefix, so the kind could not be checked.
// For 16 bytes it returns an error wrapping [ErrInvalidLength] that says
// so; scan such a column into a ULID and use [IDFrom].
func (id *ID[K]) Scan(src any) error {
	switch v := src.(type) {
	case nil:
		*id = ID[K]{}
		return nil
	case string:
		return id.UnmarshalText([]byte(v))
	case []byte:
		if len(v) == Len {
			return fmt.Errorf("%w: got %d bytes, the binary form of a ULID; an ID scans only its text form, which carries the prefix (scan into a ULID and use IDFrom)",
				ErrInvalidLength, Len)
		}
		return id.UnmarshalText(v)
	default:
		return fmt.Errorf("%w: %T", ErrScanType, src)
	}
}

// Value implements [database/sql/driver.Valuer]. The zero ID is stored as
// NULL; any other ID as its text form.
func (id ID[K]) Value() (driver.Value, error) {
	if id.IsZero() {
		return nil, nil //nolint:nilnil // A nil driver.Value is how database/sql stores NULL.
	}
	return id.String(), nil
}
