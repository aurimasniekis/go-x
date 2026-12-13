package ulid_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/ulid"
)

// Kinds used by the tests.
type (
	userKind  struct{}
	orderKind struct{}
	eventKind struct{} // no prefix
	badKind   struct{}
)

func (userKind) Prefix() ulid.Prefix  { return "usr" }
func (orderKind) Prefix() ulid.Prefix { return "ord" }
func (eventKind) Prefix() ulid.Prefix { return "" }
func (badKind) Prefix() ulid.Prefix   { return "Bad" }

type (
	userID  = ulid.ID[userKind]
	orderID = ulid.ID[orderKind]
)

const userText = "usr_01hf7yat0004hmasw9nf6yy093"

func TestPrefixValidate(t *testing.T) {
	t.Parallel()
	valid := []ulid.Prefix{"a", "usr", "x509", ulid.Prefix(strings.Repeat("a", ulid.MaxPrefixLen))}
	for _, p := range valid {
		if err := p.Validate(); err != nil {
			t.Errorf("Prefix(%q).Validate() = %v, want nil", p, err)
		}
	}
	invalid := []ulid.Prefix{"", "Usr", "1usr", "us_r", "us-r", "usr ", "ü", ulid.Prefix(strings.Repeat("a", ulid.MaxPrefixLen+1))}
	for _, p := range invalid {
		if err := p.Validate(); !errors.Is(err, ulid.ErrInvalidPrefix) {
			t.Errorf("Prefix(%q).Validate() = %v, want ErrInvalidPrefix", p, err)
		}
	}
}

func TestValidateKind(t *testing.T) {
	t.Parallel()
	if err := ulid.ValidateKind[userKind](); err != nil {
		t.Errorf("ValidateKind[userKind]() = %v", err)
	}
	if err := ulid.ValidateKind[eventKind](); err != nil {
		t.Errorf("ValidateKind[eventKind]() = %v, want nil for an empty prefix", err)
	}
	if err := ulid.ValidateKind[badKind](); !errors.Is(err, ulid.ErrInvalidPrefix) {
		t.Errorf("ValidateKind[badKind]() = %v, want ErrInvalidPrefix", err)
	}
}

func TestNewID(t *testing.T) {
	t.Parallel()
	id := ulid.NewID[userKind]()
	if id.Prefix() != "usr" || id.IsZero() {
		t.Errorf("NewID() = %v", id)
	}
	if _, err := ulid.ParseID[userKind](id.String()); err != nil {
		t.Errorf("NewID() produced an unparsable ID %q: %v", id, err)
	}
	defer func() {
		r := recover()
		if err, ok := r.(error); !ok || !errors.Is(err, ulid.ErrInvalidPrefix) {
			t.Errorf("NewID with invalid prefix panicked with %v", r)
		}
	}()
	ulid.NewID[badKind]()
}

func TestSplitID(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		input      string
		wantPrefix ulid.Prefix
		wantULID   string
		wantErr    error
	}{
		{"lowercase", userText, "usr", "01HF7YAT0004HMASW9NF6YY093", nil},
		{"uppercase ULID", "ord_01HF7YAT0004HMASW9NF6YY093", "ord", "01HF7YAT0004HMASW9NF6YY093", nil},
		{"bare ULID", "01hf7yat0004hmasw9nf6yy093", "", "01HF7YAT0004HMASW9NF6YY093", nil},
		{"no separator", "usr01hf7yat0004hmasw9nf6yy093", "", "", ulid.ErrInvalidLength},
		{"wrong separator", "usr-01hf7yat0004hmasw9nf6yy093", "", "", ulid.ErrInvalidLength},
		{"empty prefix", "_01hf7yat0004hmasw9nf6yy093", "", "", ulid.ErrInvalidPrefix},
		{"uppercase prefix", "USR_01hf7yat0004hmasw9nf6yy093", "", "", ulid.ErrInvalidPrefix},
		{"short ULID", "usr_01hf7yat0004hmasw9nf6yy09", "", "", ulid.ErrInvalidLength},
		{"double separator", "usr__01hf7yat0004hmasw9nf6yy093", "", "", ulid.ErrInvalidLength},
		{"bad character", "usr_01hf7yat0004hmasw9nf6yy09u", "", "", ulid.ErrInvalidCharacters},
		{"overflow", "usr_81hf7yat0004hmasw9nf6yy093", "", "", ulid.ErrOverflow},
		{"empty", "", "", "", ulid.ErrInvalidLength},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			p, u, err := ulid.SplitID(tt.input)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("SplitID(%q) error = %v, want %v", tt.input, err, tt.wantErr)
			}
			if err != nil {
				if p != "" || !u.IsZero() {
					t.Errorf("SplitID(%q) returned values on error: %q, %v", tt.input, p, u)
				}
				return
			}
			if p != tt.wantPrefix || u.String() != tt.wantULID {
				t.Errorf("SplitID(%q) = %q, %v; want %q, %s", tt.input, p, u, tt.wantPrefix, tt.wantULID)
			}
		})
	}
}

// TestSplitIDLengthHint checks that text too long for a bare ULID and
// without a separator names the missing separator, while other length
// errors keep the plain message.
func TestSplitIDLengthHint(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		input    string
		wantHint bool
	}{
		{"wrong separator", "usr-01hf7yat0004hmasw9nf6yy093", true},
		{"no separator", "usr01hf7yat0004hmasw9nf6yy093", true},
		{"one character long", "01hf7yat0004hmasw9nf6yy0930", true},
		{"short bare ULID", "01hf7yat0004hmasw9nf6yy09", false},
		{"short after separator", "usr_01hf7yat0004hmasw9nf6yy09", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := ulid.ParseID[userKind](tt.input)
			if !errors.Is(err, ulid.ErrInvalidLength) {
				t.Fatalf("ParseID(%q) error = %v, want ErrInvalidLength", tt.input, err)
			}
			if got := strings.Contains(err.Error(), "no '_' separator"); got != tt.wantHint {
				t.Errorf("ParseID(%q) error = %q, separator hint %v, want %v", tt.input, err, got, tt.wantHint)
			}
		})
	}
}

func TestParseID(t *testing.T) {
	t.Parallel()
	id, err := ulid.ParseID[userKind]("usr_01HF7YAT0004HMASW9NF6YY093")
	if err != nil || id.String() != userText {
		t.Errorf("ParseID = %v, %v", id, err)
	}
	if _, err := ulid.ParseID[orderKind](userText); !errors.Is(err, ulid.ErrPrefixMismatch) {
		t.Errorf("ParseID[orderKind](user ID) error = %v, want ErrPrefixMismatch", err)
	}
	if _, err := ulid.ParseID[userKind]("usr_bad"); !errors.Is(err, ulid.ErrInvalidLength) {
		t.Errorf("ParseID(bad) error = %v, want ErrInvalidLength", err)
	}
}

func TestMustParseID(t *testing.T) {
	t.Parallel()
	if got := ulid.MustParseID[userKind](userText); got.String() != userText {
		t.Errorf("MustParseID = %v", got)
	}
	defer func() {
		if r := recover(); r == nil {
			t.Error("MustParseID(bad) did not panic")
		}
	}()
	ulid.MustParseID[orderKind](userText)
}

func TestIDWithoutPrefix(t *testing.T) {
	t.Parallel()
	const text = "01hf7yat0004hmasw9nf6yy093"
	id, err := ulid.ParseID[eventKind]("01HF7YAT0004HMASW9NF6YY093")
	if err != nil || id.String() != text || id.Prefix() != "" {
		t.Errorf("ParseID[eventKind] = %q (prefix %q), %v; want %q", id, id.Prefix(), err, text)
	}
	if _, err := ulid.ParseID[eventKind](userText); !errors.Is(err, ulid.ErrPrefixMismatch) {
		t.Errorf("ParseID[eventKind](prefixed) error = %v, want ErrPrefixMismatch", err)
	}
	if _, err := ulid.ParseID[userKind](text); !errors.Is(err, ulid.ErrPrefixMismatch) {
		t.Errorf("ParseID[userKind](bare) error = %v, want ErrPrefixMismatch", err)
	}
	if fresh := ulid.NewID[eventKind]().String(); len(fresh) != ulid.EncodedLen {
		t.Errorf("NewID[eventKind]() = %q, want a bare ULID", fresh)
	}
	data, err := json.Marshal(id)
	if err != nil || string(data) != `"`+text+`"` {
		t.Errorf("json.Marshal = %s, %v", data, err)
	}
}

func TestIDFromAndAccessors(t *testing.T) {
	t.Parallel()
	u := ulid.MustParse("01HF7YAT0004HMASW9NF6YY093")
	id := ulid.IDFrom[userKind](u)
	if id.String() != userText || id.ULID() != u || !id.Time().Equal(u.Time()) {
		t.Errorf("IDFrom = %v", id)
	}
	if !ulid.IDFrom[userKind](ulid.ULID{}).IsZero() {
		t.Error("IDFrom(zero ULID) is not the zero ID")
	}
}

func TestIDCompare(t *testing.T) {
	t.Parallel()
	a := ulid.MustParseID[userKind]("usr_01hf7yat0004hmasw9nf6yy093")
	b := ulid.MustParseID[userKind]("usr_01hf7yat0004hmasw9nf6yy094")
	same := a
	if a.Compare(b) != -1 || b.Compare(a) != 1 || a.Compare(same) != 0 {
		t.Error("Compare does not order IDs by ULID")
	}
	if (a.Compare(b) < 0) != (a.String() < b.String()) {
		t.Error("Compare disagrees with string order")
	}
}

func TestIDZero(t *testing.T) {
	t.Parallel()
	var id userID
	if !id.IsZero() || id.String() != "" || id.Prefix() != "usr" {
		t.Errorf("zero ID: IsZero %v, String %q, Prefix %q", id.IsZero(), id, id.Prefix())
	}
	text, err := id.MarshalText()
	if err != nil || len(text) != 0 {
		t.Errorf("zero MarshalText = %q, %v", text, err)
	}
	v, err := id.Value()
	if err != nil || v != nil {
		t.Errorf("zero Value = %v, %v; want NULL", v, err)
	}
	if err := id.UnmarshalText(nil); err != nil || !id.IsZero() {
		t.Errorf("UnmarshalText(empty) = %v", err)
	}
}

func TestIDJSON(t *testing.T) {
	t.Parallel()
	type record struct {
		ID    userID  `json:"id"`
		Order orderID `json:"order,omitzero"`
	}
	in := record{ID: ulid.MustParseID[userKind](userText)}
	data, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"id":"` + userText + `"}`; string(data) != want {
		t.Errorf("json.Marshal = %s, want %s", data, want)
	}
	var out record
	if err := json.Unmarshal(data, &out); err != nil || out != in {
		t.Errorf("json.Unmarshal = %+v, %v", out, err)
	}
	// A user ID in the order field is rejected by type.
	if err := json.Unmarshal([]byte(`{"order":"`+userText+`"}`), &out); !errors.Is(err, ulid.ErrPrefixMismatch) {
		t.Errorf("json.Unmarshal(wrong kind) error = %v, want ErrPrefixMismatch", err)
	}
}

// binaryOf returns the 16 raw bytes of the ULID text s.
func binaryOf(t *testing.T, s string) []byte {
	t.Helper()
	u := ulid.MustParse(s)
	return u[:]
}

// TestIDScanBinary checks that ID.Scan rejects the 16-byte binary form,
// which ULID.Scan accepts, with an error that says why.
func TestIDScanBinary(t *testing.T) {
	t.Parallel()
	u := ulid.MustParse(userText[4:])
	var back ulid.ULID
	if err := back.Scan(u[:]); err != nil || back != u {
		t.Fatalf("ULID.Scan(binary) = %v, %v; want %v", back, err, u)
	}
	for name, scan := range map[string]func([]byte) error{
		"prefixed kind": func(b []byte) error { var id userID; return id.Scan(b) },
		"kind without prefix": func(b []byte) error {
			var id ulid.ID[eventKind]
			return id.Scan(b)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := scan(u[:])
			if !errors.Is(err, ulid.ErrInvalidLength) {
				t.Fatalf("Scan(binary) error = %v, want ErrInvalidLength", err)
			}
			if !strings.Contains(err.Error(), "binary form") || !strings.Contains(err.Error(), "IDFrom") {
				t.Errorf("Scan(binary) error = %q, want it to explain the binary form", err)
			}
		})
	}
}

func TestIDSQL(t *testing.T) {
	t.Parallel()
	want := ulid.MustParseID[userKind](userText)
	v, err := want.Value()
	if err != nil || v != userText {
		t.Errorf("Value() = %v, %v", v, err)
	}
	tests := []struct {
		name    string
		src     any
		want    userID
		wantErr error
	}{
		{"string", userText, want, nil},
		{"bytes", []byte(userText), want, nil},
		{"null", nil, userID{}, nil},
		{"bad", "usr_", userID{}, ulid.ErrInvalidLength},
		{"wrong kind", "ord_01hf7yat0004hmasw9nf6yy093", userID{}, ulid.ErrPrefixMismatch},
		{"int", 7, userID{}, ulid.ErrScanType},
		{"binary", binaryOf(t, userText[4:]), userID{}, ulid.ErrInvalidLength},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var got userID
			err := got.Scan(tt.src)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("Scan(%v) error = %v, want %v", tt.src, err, tt.wantErr)
			}
			if err == nil && got != tt.want {
				t.Errorf("Scan(%v) = %v, want %v", tt.src, got, tt.want)
			}
		})
	}
}

func TestParseIDRefusesZero(t *testing.T) {
	t.Parallel()
	for _, s := range []string{"usr_00000000000000000000000000"} {
		if _, err := ulid.ParseID[userKind](s); !errors.Is(err, ulid.ErrZeroID) {
			t.Errorf("ParseID(%q) error = %v, want ErrZeroID", s, err)
		}
		var id ulid.ID[userKind]
		if err := id.UnmarshalText([]byte(s)); !errors.Is(err, ulid.ErrZeroID) {
			t.Errorf("UnmarshalText(%q) error = %v, want ErrZeroID", s, err)
		}
		if err := id.Scan(s); !errors.Is(err, ulid.ErrZeroID) {
			t.Errorf("Scan(%q) error = %v, want ErrZeroID", s, err)
		}
	}
	if _, err := ulid.ParseID[eventKind]("00000000000000000000000000"); !errors.Is(err, ulid.ErrZeroID) {
		t.Errorf("ParseID(bare zero) error = %v, want ErrZeroID", err)
	}
	var id ulid.ID[userKind]
	if err := id.Scan(nil); err != nil || !id.IsZero() {
		t.Errorf("Scan(nil) = %v, %v; want zero ID", id, err)
	}
	if err := id.UnmarshalText(nil); err != nil || !id.IsZero() {
		t.Errorf("UnmarshalText(empty) = %v, %v; want zero ID", id, err)
	}
	if _, _, err := ulid.SplitID("usr_00000000000000000000000000"); err != nil {
		t.Errorf("SplitID(zero) error = %v, want nil", err)
	}
}

func TestNewIDWithNilPanics(t *testing.T) {
	t.Parallel()
	defer func() {
		if recover() == nil {
			t.Error("NewIDWith(nil) did not panic")
		}
	}()
	ulid.NewIDWith[userKind](nil)
}
