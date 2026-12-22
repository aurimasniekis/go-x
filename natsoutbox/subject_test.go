package natsoutbox_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/natsoutbox"
	"github.com/aurimasniekis/go-x/outbox"
)

func TestValidateSubject(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, subject string
		ok            bool
	}{
		{"one token", "a", true},
		{"tokens", "evt.shop.order-created.42", true},
		{"literal star inside a token", "a.b*c", true},
		{"unicode", "a.ū", true},
		{"longest", strings.Repeat("a", natsoutbox.MaxSubjectLength), true},
		{"empty", "", false},
		{"too long", strings.Repeat("a", natsoutbox.MaxSubjectLength+1), false},
		{"leading dot", ".a", false},
		{"trailing dot", "a.", false},
		{"empty token", "a..b", false},
		{"space", "a b", false},
		{"line break", "a\r\nPUB x", false},
		{"NUL", "a\x00", false},
		{"invalid UTF-8", "a\xff", false},
		{"star", "a.*", false},
		{"full wildcard", ">", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := natsoutbox.ValidateSubject(tt.subject)
			if (err == nil) != tt.ok || !tt.ok && !errors.Is(err, natsoutbox.ErrInvalidSubject) {
				t.Errorf("ValidateSubject(%q) = %v, want ok %v", tt.subject, err, tt.ok)
			}
		})
	}
}

func TestSanitizeToken(t *testing.T) {
	t.Parallel()
	tests := map[string]string{
		"":          "_",
		"abc-1_X":   "abc-1_X",
		"a.b c*>d":  "a_b_c__d",
		"a\tb\r\n":  "a_b__",
		"x\xffy":    "x_y",
		"user:id/9": "user:id/9",
	}
	for in, want := range tests {
		if got := natsoutbox.SanitizeToken(in); got != want {
			t.Errorf("SanitizeToken(%q) = %q, want %q", in, got, want)
		}
	}
}

func FuzzSanitizeToken(f *testing.F) {
	for _, s := range []string{"", "a.b", "*", ">", " ", "\x00", "\xff", "ū"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		got := natsoutbox.SanitizeToken(s)
		if len(got) > natsoutbox.MaxSubjectLength {
			return
		}
		if strings.Contains(got, ".") || natsoutbox.ValidateSubject(got) != nil {
			t.Errorf("SanitizeToken(%q) = %q, not one valid token", s, got)
		}
	})
}

func TestEventSubject(t *testing.T) {
	t.Parallel()
	subject, err := natsoutbox.EventSubject("shop")
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name, typ, subject, want string
	}{
		{"type and tokens", "order.created", "eu.42", "evt.shop.order.created.eu.42"},
		{"app prefix and version", "shop.order.created.v12", "42", "evt.shop.order.created.42"},
		{"one-token type", "ping", "1", "evt.shop.ping.1"},
		{"not a version", "order.vip", "1", "evt.shop.order.vip.1"},
		{"bare v", "order.v", "1", "evt.shop.order.v.1"},
		{"only a version-like type", "v1", "1", "evt.shop.v1.1"},
		{"sanitized", "order created.*", "a b.>", "evt.shop.order_created._.a_b._"},
		{"no type", "", "1", ""},
		{"no subject", "ping", "", ""},
		{"empty type token", "a..b", "1", ""},
		{"empty subject token", "ping", "1.", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := subject(outbox.Message{Type: tt.typ, Subject: tt.subject})
			if tt.want == "" {
				if !errors.Is(err, natsoutbox.ErrInvalidSubject) {
					t.Errorf("subject = %q, %v, want ErrInvalidSubject", got, err)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Errorf("subject = %q, %v, want %q", got, err, tt.want)
			}
		})
	}
	for _, app := range []string{"", "a.b", "a b", "*"} {
		if _, err := natsoutbox.EventSubject(app); !errors.Is(err, natsoutbox.ErrInvalidOption) {
			t.Errorf("EventSubject(%q) = %v, want ErrInvalidOption", app, err)
		}
	}
}

func BenchmarkPublishSubject(b *testing.B) {
	subject, err := natsoutbox.EventSubject("shop")
	if err != nil {
		b.Fatal(err)
	}
	m := outbox.Message{Type: "shop.order.created.v1", Subject: "eu.42"}
	for b.Loop() {
		if _, err := subject(m); err != nil {
			b.Fatal(err)
		}
	}
}
