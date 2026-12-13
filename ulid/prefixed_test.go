package ulid_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/ulid"
)

func TestNewPrefixed(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		prefix  string
		wantErr bool
	}{
		{"short", "usr", false},
		{"digits", "a1b2", false},
		{"longest", strings.Repeat("a", ulid.MaxPrefixLen), false},
		{"empty", "", true},
		{"too long", strings.Repeat("a", ulid.MaxPrefixLen+1), true},
		{"upper", "USR", true},
		{"leading digit", "1usr", true},
		{"separator", "usr_x", true},
		{"dash", "us-r", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s, err := ulid.NewPrefixed(tt.prefix)
			if tt.wantErr {
				if !errors.Is(err, ulid.ErrInvalidPrefix) || s != "" {
					t.Fatalf("NewPrefixed(%q) = %q, %v; want ErrInvalidPrefix", tt.prefix, s, err)
				}
				if ulid.ValidPrefixed(tt.prefix, "usr_01hf7yat0004hmasw9nf6yy093") {
					t.Fatalf("ValidPrefixed accepted invalid prefix %q", tt.prefix)
				}
				return
			}
			if err != nil {
				t.Fatalf("NewPrefixed(%q): %v", tt.prefix, err)
			}
			if !ulid.ValidPrefixed(tt.prefix, s) {
				t.Fatalf("ValidPrefixed(%q, %q) = false", tt.prefix, s)
			}
			p, u, err := ulid.SplitID(s)
			if err != nil || string(p) != tt.prefix || u.IsZero() {
				t.Fatalf("SplitID(%q) = %q, %v, %v", s, p, u, err)
			}
			if s != tt.prefix+"_"+strings.ToLower(u.String()) {
				t.Fatalf("NewPrefixed(%q) = %q, not canonical lowercase", tt.prefix, s)
			}
		})
	}
}

func TestNewPrefixedMatchesTypedAPI(t *testing.T) {
	t.Parallel()
	s, err := ulid.NewPrefixed("usr")
	if err != nil {
		t.Fatal(err)
	}
	id, err := ulid.ParseID[User](s)
	if err != nil {
		t.Fatalf("ParseID[User](%q): %v", s, err)
	}
	if id.String() != s {
		t.Fatalf("typed round trip = %q, want %q", id, s)
	}
	if ulid.ValidPrefixed("ord", s) {
		t.Fatalf("ValidPrefixed(ord, %q) = true", s)
	}
	typed := ulid.NewID[User]().String()
	if !ulid.ValidPrefixed("usr", typed) {
		t.Fatalf("ValidPrefixed(usr, %q) = false for a typed ID", typed)
	}
}

func TestMustNewPrefixed(t *testing.T) {
	t.Parallel()
	if s := ulid.MustNewPrefixed("usr"); !ulid.ValidPrefixed("usr", s) {
		t.Fatalf("MustNewPrefixed = %q", s)
	}
	defer func() {
		if recover() == nil {
			t.Fatal("MustNewPrefixed(\"\") did not panic")
		}
	}()
	ulid.MustNewPrefixed("")
}

func TestGeneratorNewPrefixed(t *testing.T) {
	t.Parallel()
	now := time.UnixMilli(1_700_000_000_000)
	g := ulid.NewGenerator(
		ulid.WithClock(func() time.Time { return now }),
		ulid.WithEntropy(func(b []byte) {
			for i := range b {
				b[i] = byte(i)
			}
		}),
	)
	a, err := g.NewPrefixed("ord")
	if err != nil {
		t.Fatal(err)
	}
	b, err := g.NewPrefixed("ord")
	if err != nil {
		t.Fatal(err)
	}
	if a >= b {
		t.Fatalf("not increasing within a millisecond: %q, %q", a, b)
	}
	_, u, err := ulid.SplitID(a)
	if err != nil || !u.Time().Equal(now) {
		t.Fatalf("SplitID(%q) time = %v, %v; want %v", a, u.Time(), err, now)
	}
	at, err := g.NewPrefixedAt("ord", now.Add(time.Hour))
	if err != nil || at <= b {
		t.Fatalf("NewPrefixedAt = %q, %v", at, err)
	}
	if s, err := g.NewPrefixed("Bad"); !errors.Is(err, ulid.ErrInvalidPrefix) || s != "" {
		t.Fatalf("NewPrefixed(Bad) = %q, %v", s, err)
	}
}

func TestValidPrefixed(t *testing.T) {
	t.Parallel()
	const good = "usr_01hf7yat0004hmasw9nf6yy093"
	tests := []struct {
		name   string
		prefix string
		s      string
		want   bool
	}{
		{"valid", "usr", good, true},
		{"upper-case ULID", "usr", "usr_01HF7YAT0004HMASW9NF6YY093", true},
		{"wrong prefix", "ord", good, false},
		{"prefix of prefix", "us", good, false},
		{"bare ULID", "usr", "01hf7yat0004hmasw9nf6yy093", false},
		{"empty prefix, bare ULID", "", "01hf7yat0004hmasw9nf6yy093", false},
		{"empty string", "usr", "", false},
		{"zero ULID", "usr", "usr_00000000000000000000000000", false},
		{"short ULID", "usr", "usr_01hf7yat0004hmasw9nf6yy09", false},
		{"bad character", "usr", "usr_01hf7yat0004hmasw9nf6yy09u", false},
		{"overflow", "usr", "usr_80000000000000000000000000", false},
		{"upper-case prefix text", "usr", "USR_01hf7yat0004hmasw9nf6yy093", false},
		{"double separator", "usr", "usr__01hf7yat0004hmasw9nf6yy09", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := ulid.ValidPrefixed(tt.prefix, tt.s); got != tt.want {
				t.Fatalf("ValidPrefixed(%q, %q) = %v, want %v", tt.prefix, tt.s, got, tt.want)
			}
		})
	}
}
