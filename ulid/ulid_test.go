package ulid_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/ulid"
)

// vectors were computed independently of this package (Python big-integer
// base32 of timestamp || entropy). The first is the example from the ULID
// specification.
var vectors = []struct {
	text      string
	timestamp uint64
	hex       string
}{
	{"01ARZ3NDEKTSV4RRFFQ69G5FAV", 1469922850259, "01563e3ab5d3d6764c61efb99302bd5b"},
	{"7ZZZZZZZZZZZZZZZZZZZZZZZZZ", ulid.MaxTimestamp, "ffffffffffffffffffffffffffffffff"},
	{"00000000010000000000000001", 1, "00000000000100000000000000000001"},
	{"01HF7YAT0004HMASW9NF6YY093", 1700000000000, "018bcfe568000123456789abcdef0123"},
	{"00000000000000000000000000", 0, "00000000000000000000000000000000"},
}

func hexOf(u ulid.ULID) string {
	const digits = "0123456789abcdef"
	var b strings.Builder
	for _, c := range u {
		b.WriteByte(digits[c>>4])
		b.WriteByte(digits[c&15])
	}
	return b.String()
}

func TestVectors(t *testing.T) {
	t.Parallel()
	for _, v := range vectors {
		u, err := ulid.Parse(v.text)
		if err != nil {
			t.Fatalf("Parse(%q): %v", v.text, err)
		}
		if got := hexOf(u); got != v.hex {
			t.Errorf("Parse(%q) bytes = %s, want %s", v.text, got, v.hex)
		}
		if got := u.Timestamp(); got != v.timestamp {
			t.Errorf("Parse(%q).Timestamp() = %d, want %d", v.text, got, v.timestamp)
		}
		if got := u.String(); got != v.text {
			t.Errorf("String() = %q, want %q", got, v.text)
		}
		lower, err := ulid.Parse(strings.ToLower(v.text))
		if err != nil || lower != u {
			t.Errorf("Parse(lowercase %q) = %v, %v; want %v", v.text, lower, err, u)
		}
	}
}

func TestParseErrors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		input string
		want  error
	}{
		{"empty", "", ulid.ErrInvalidLength},
		{"short", "01ARZ3NDEKTSV4RRFFQ69G5FA", ulid.ErrInvalidLength},
		{"long", "01ARZ3NDEKTSV4RRFFQ69G5FAVX", ulid.ErrInvalidLength},
		{"letter I", "01ARZ3NDEKTSV4RRFFQ69G5FAI", ulid.ErrInvalidCharacters},
		{"letter L", "01ARZ3NDEKTSV4RRFFQ69G5FAL", ulid.ErrInvalidCharacters},
		{"letter O", "O1ARZ3NDEKTSV4RRFFQ69G5FAV", ulid.ErrInvalidCharacters},
		{"letter U", "01ARZ3NDEKTSV4RRFFQ69G5FAU", ulid.ErrInvalidCharacters},
		{"punctuation", "01ARZ3NDEKTSV4RRFFQ69G5FA-", ulid.ErrInvalidCharacters},
		{"multibyte", "01ARZ3NDEKTSV4RRFFQ69G5Fé", ulid.ErrInvalidCharacters},
		{"overflow", "80000000000000000000000000", ulid.ErrOverflow},
		{"overflow max", "ZZZZZZZZZZZZZZZZZZZZZZZZZZ", ulid.ErrOverflow},
		{"invalid beats overflow", "8000000000000000000000000U", ulid.ErrInvalidCharacters},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			u, err := ulid.Parse(tt.input)
			if !errors.Is(err, tt.want) {
				t.Errorf("Parse(%q) error = %v, want %v", tt.input, err, tt.want)
			}
			if !u.IsZero() {
				t.Errorf("Parse(%q) returned non-zero ULID %v on error", tt.input, u)
			}
		})
	}
}

func TestMustParse(t *testing.T) {
	t.Parallel()
	if got := ulid.MustParse(vectors[0].text); got.String() != vectors[0].text {
		t.Errorf("MustParse = %v", got)
	}
	defer func() {
		r := recover()
		err, ok := r.(error)
		if !ok || !errors.Is(err, ulid.ErrInvalidLength) {
			t.Errorf("MustParse(bad) panicked with %v, want ErrInvalidLength", r)
		}
	}()
	ulid.MustParse("bad")
}

func TestNew(t *testing.T) {
	t.Parallel()
	before := time.Now().UnixMilli()
	a, b := ulid.New(), ulid.New()
	after := time.Now().UnixMilli()
	if a == b {
		t.Errorf("New() returned the same ULID twice: %v", a)
	}
	for _, u := range []ulid.ULID{a, b} {
		ts := int64(u.Timestamp())
		if ts < before || ts > after {
			t.Errorf("New() timestamp %d outside [%d, %d]", ts, before, after)
		}
	}
}

func TestTime(t *testing.T) {
	t.Parallel()
	u := ulid.MustParse(vectors[3].text)
	want := time.UnixMilli(1700000000000)
	if got := u.Time(); !got.Equal(want) {
		t.Errorf("Time() = %v, want %v", got, want)
	}
}

func TestCompareAndIsZero(t *testing.T) {
	t.Parallel()
	low := ulid.MustParse("01ARZ3NDEKTSV4RRFFQ69G5FAV")
	high := ulid.MustParse("01HF7YAT0004HMASW9NF6YY093")
	same := low
	if low.Compare(high) != -1 || high.Compare(low) != 1 || low.Compare(same) != 0 {
		t.Error("Compare does not order ULIDs by their text form")
	}
	if !(ulid.ULID{}).IsZero() || low.IsZero() {
		t.Error("IsZero is wrong")
	}
}

func TestTextAndBinaryRoundTrip(t *testing.T) {
	t.Parallel()
	u := ulid.MustParse(vectors[0].text)

	text, err := u.MarshalText()
	if err != nil || string(text) != vectors[0].text {
		t.Fatalf("MarshalText() = %q, %v", text, err)
	}
	var fromText ulid.ULID
	if err := fromText.UnmarshalText(text); err != nil || fromText != u {
		t.Errorf("UnmarshalText = %v, %v", fromText, err)
	}
	if err := fromText.UnmarshalText([]byte("nope")); !errors.Is(err, ulid.ErrInvalidLength) {
		t.Errorf("UnmarshalText(bad) error = %v", err)
	}

	appended, err := u.AppendText([]byte("id="))
	if err != nil || string(appended) != "id="+vectors[0].text {
		t.Errorf("AppendText = %q, %v", appended, err)
	}

	bin, err := u.MarshalBinary()
	if err != nil || len(bin) != ulid.Len {
		t.Fatalf("MarshalBinary() = %x, %v", bin, err)
	}
	var fromBin ulid.ULID
	if err := fromBin.UnmarshalBinary(bin); err != nil || fromBin != u {
		t.Errorf("UnmarshalBinary = %v, %v", fromBin, err)
	}
	if err := fromBin.UnmarshalBinary(bin[:15]); !errors.Is(err, ulid.ErrInvalidLength) {
		t.Errorf("UnmarshalBinary(short) error = %v", err)
	}
	appendedBin, err := u.AppendBinary([]byte{0xAA})
	if err != nil || len(appendedBin) != 17 || appendedBin[0] != 0xAA {
		t.Errorf("AppendBinary = %x, %v", appendedBin, err)
	}
}

func TestJSON(t *testing.T) {
	t.Parallel()
	type record struct {
		ID ulid.ULID `json:"id"`
	}
	in := record{ID: ulid.MustParse(vectors[0].text)}
	data, err := json.Marshal(in)
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"id":"` + vectors[0].text + `"}`; string(data) != want {
		t.Errorf("json.Marshal = %s, want %s", data, want)
	}
	var out record
	if err := json.Unmarshal(data, &out); err != nil || out != in {
		t.Errorf("json.Unmarshal = %+v, %v", out, err)
	}
	if err := json.Unmarshal([]byte(`{"id":"bogus"}`), &out); !errors.Is(err, ulid.ErrInvalidLength) {
		t.Errorf("json.Unmarshal(bad) error = %v", err)
	}
}

func TestSQL(t *testing.T) {
	t.Parallel()
	u := ulid.MustParse(vectors[0].text)
	v, err := u.Value()
	if err != nil || v != vectors[0].text {
		t.Errorf("Value() = %v, %v", v, err)
	}
	bin, _ := u.MarshalBinary()
	tests := []struct {
		name    string
		src     any
		want    ulid.ULID
		wantErr error
	}{
		{"string", vectors[0].text, u, nil},
		{"lowercase bytes", []byte(strings.ToLower(vectors[0].text)), u, nil},
		{"binary", bin, u, nil},
		{"null", nil, ulid.ULID{}, nil},
		{"bad string", "x", ulid.ULID{}, ulid.ErrInvalidLength},
		{"int", 42, ulid.ULID{}, ulid.ErrScanType},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := ulid.MustParse("7ZZZZZZZZZZZZZZZZZZZZZZZZZ") // overwritten on success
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
