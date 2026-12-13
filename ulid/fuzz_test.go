package ulid_test

import (
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/ulid"
)

// FuzzParse checks that Parse never panics, that whatever it accepts
// round-trips through String, and that binary encoding agrees.
func FuzzParse(f *testing.F) {
	for _, v := range vectors {
		f.Add(v.text)
		f.Add(strings.ToLower(v.text))
	}
	f.Add("80000000000000000000000000")
	f.Add("01ARZ3NDEKTSV4RRFFQ69G5FAI")
	f.Add("")
	f.Fuzz(func(t *testing.T, s string) {
		u, err := ulid.Parse(s)
		if err != nil {
			return
		}
		// Exact, not EqualFold: String must be the canonical uppercase form.
		if got, want := u.String(), strings.ToUpper(s); got != want {
			t.Fatalf("Parse(%q).String() = %q, want %q", s, got, want)
		}
		again, err := ulid.Parse(u.String())
		if err != nil || again != u {
			t.Fatalf("re-parse of %q = %v, %v", u, again, err)
		}
		bin, _ := u.MarshalBinary()
		var fromBin ulid.ULID
		if err := fromBin.UnmarshalBinary(bin); err != nil || fromBin != u {
			t.Fatalf("binary round trip of %v = %v, %v", u, fromBin, err)
		}
	})
}

// FuzzSplitID checks that SplitID and ParseID never panic, and that
// whatever they accept round-trips to the canonical lowercase form.
func FuzzSplitID(f *testing.F) {
	f.Add(userText)
	f.Add("ord_01HF7YAT0004HMASW9NF6YY093")
	f.Add("a_7zzzzzzzzzzzzzzzzzzzzzzzzz")
	f.Add("01hf7yat0004hmasw9nf6yy093")
	f.Add("usr__01hf7yat0004hmasw9nf6yy09")
	f.Add("_")
	f.Fuzz(func(t *testing.T, s string) {
		p, u, err := ulid.SplitID(s)
		if err != nil {
			return
		}
		want := strings.ToLower(s)
		if p != "" {
			want = string(p) + "_" + strings.ToLower(s[len(p)+1:])
		}
		var got string
		if p == "" {
			got = ulid.IDFrom[eventKind](u).String()
		} else {
			got = string(p) + "_" + strings.ToLower(u.String())
		}
		if !u.IsZero() && got != want {
			t.Fatalf("SplitID(%q) = %q, %v; renders %q, want %q", s, p, u, got, want)
		}
		if p == "usr" {
			id, err := ulid.ParseID[userKind](s)
			if err != nil || id.ULID() != u {
				t.Fatalf("ParseID[userKind](%q) = %v, %v; SplitID accepted it", s, id, err)
			}
		}
	})
}

// FuzzValidPrefixed checks that ValidPrefixed never panics and agrees with
// ParseID, SplitID and NewPrefixed.
func FuzzValidPrefixed(f *testing.F) {
	f.Add("usr", userText)
	f.Add("usr", "usr_01HF7YAT0004HMASW9NF6YY093")
	f.Add("ord", userText)
	f.Add("usr", "usr_00000000000000000000000000")
	f.Add("", "01hf7yat0004hmasw9nf6yy093")
	f.Add("USR", "USR_01hf7yat0004hmasw9nf6yy093")
	f.Fuzz(func(t *testing.T, prefix, s string) {
		if !ulid.ValidPrefixed(prefix, s) {
			return
		}
		if err := ulid.Prefix(prefix).Validate(); err != nil {
			t.Fatalf("ValidPrefixed(%q, %q) accepted an invalid prefix: %v", prefix, s, err)
		}
		p, u, err := ulid.SplitID(s)
		if err != nil || string(p) != prefix || u.IsZero() {
			t.Fatalf("ValidPrefixed(%q, %q) but SplitID = %q, %v, %v", prefix, s, p, u, err)
		}
		if prefix == "usr" {
			if _, err := ulid.ParseID[userKind](s); err != nil {
				t.Fatalf("ValidPrefixed(%q, %q) but ParseID: %v", prefix, s, err)
			}
		}
		if again, err := ulid.NewPrefixed(prefix); err != nil || !ulid.ValidPrefixed(prefix, again) {
			t.Fatalf("NewPrefixed(%q) = %q, %v", prefix, again, err)
		}
	})
}
