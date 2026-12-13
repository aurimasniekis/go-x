package redact_test

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/redact"
)

// FuzzText checks that Text never panics and that its output never contains
// a registered secret. Secrets that could overlap the placeholder itself
// (they contain '[' or ']' or are part of "[REDACTED]") are excluded from
// the leak check: masking necessarily writes those characters.
func FuzzText(f *testing.F) {
	f.Add("Authorization: Bearer abcdefghijkl", "abcdefghijkl")
	f.Add("postgres://u:pw1234@h/db?password=x&code=y", "pw1234")
	f.Add("-----BEGIN PRIVATE KEY-----\nAAAA", "AAAA")
	f.Add("]]]", "]]")
	f.Add(`password="hunter2 x" next`, "hunter2 x")
	f.Add("token='abcdef' x", "abcdef")
	f.Add(`err: password=\\"a\\\\\\"b\\"`, "a")
	f.Add("aaaa", "aa")
	f.Add("abcdef", "cdef")
	f.Add("ghp_0123456789abcdef0123 sk-", "sk-")
	f.Add(`{"token":"a\"b"}`, "b")
	f.Add(`{"error":"password=\"hunter2\""}`, "hunter2")
	f.Add(`{"Authorization":"Basic dXNlcjpwYXNz"}`, "dXNlcjpwYXNz")
	f.Add(`password="abc`, "abc")
	f.Add(`password=\"abc`, "abc")
	f.Fuzz(func(t *testing.T, input, secret string) {
		r := redact.New()
		r.Add(secret)
		out := r.Text(input)
		if secret == "" || overlapsMask(secret) {
			return
		}
		if strings.Contains(out, secret) {
			t.Errorf("Text(%q) = %q contains registered secret %q", input, out, secret)
		}
	})
}

// FuzzReplaceAttr checks that ReplaceAttr never panics and never returns a
// registered secret under any key.
func FuzzReplaceAttr(f *testing.F) {
	f.Add("password", "value", "group")
	f.Add("msg", "Bearer abcdefghij", "")
	f.Add("token_count", "3", "credentials")
	f.Fuzz(func(t *testing.T, key, value, group string) {
		r := redact.New()
		r.Add(value)
		var groups []string
		if group != "" {
			groups = []string{group}
		}
		a := r.ReplaceAttr(groups, slog.String(key, value))
		if a.Key != key {
			t.Errorf("key changed from %q to %q", key, a.Key)
		}
		if groups == nil && (key == slog.TimeKey || key == slog.LevelKey || key == slog.SourceKey) {
			return
		}
		if overlapsMask(value) {
			return
		}
		if strings.Contains(a.Value.String(), value) {
			t.Errorf("ReplaceAttr(%q, %q) = %q leaks the value", key, value, a.Value)
		}
	})
}

// overlapsMask reports whether s could appear in masked output only because
// of the placeholder: it contains a bracket, or is part of "[REDACTED]".
func overlapsMask(s string) bool {
	return strings.ContainsAny(s, "[]") ||
		strings.Contains(redact.Redacted, s) //nolint:gocritic // s inside the placeholder, not the reverse
}

func BenchmarkText(b *testing.B) {
	r := redact.New()
	r.Add("registered-secret-one", "registered-secret-two")
	inputs := map[string]string{
		"clean":  "request finished method=GET path=/v1/items status=200 duration=12ms",
		"secret": "dial postgres://app:registered-secret-one@db/app failed: Bearer " + fake("", 24),
	}
	for name, in := range inputs {
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				_ = r.Text(in)
			}
		})
	}
}

// BenchmarkTextLongLine runs Text on 100 KB lines made of many values; the
// time per byte should not grow with the line length.
func BenchmarkTextLongLine(b *testing.B) {
	r := redact.New()
	for name, unit := range adversarial() {
		in := strings.Repeat(unit, 100<<10/len(unit))
		b.Run(name, func(b *testing.B) {
			b.SetBytes(int64(len(in)))
			for b.Loop() {
				_ = r.Text(in)
			}
		})
	}
}

func BenchmarkReplaceAttr(b *testing.B) {
	r := redact.New()
	var buf bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{ReplaceAttr: r.ReplaceAttr}))
	b.ReportAllocs()
	for b.Loop() {
		buf.Reset()
		log.Info("request finished", "method", "GET", "path", "/v1/items", "status", 200, "password", "x")
	}
}
