package redact_test

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/redact"
)

var update = flag.Bool("update", false, "rewrite golden files")

type tokenHolder struct{ value string }

func (h tokenHolder) LogValue() slog.Value { return slog.StringValue(h.value) }

// logAll writes one fixed set of records through h.
func logAll(h slog.Handler, r *redact.Redactor) {
	r.Add("registered-db-pass")
	log := slog.New(h)
	log.Info("connecting with Bearer "+fake("", 16),
		"user", "alice",
		"password", "hunter2",
		"token_count", 3,
		"ttl_token", 2*time.Minute,
		"otp", 123456,
		"upstream", "postgres://app:registered-db-pass@db.example.com/app",
		"err", errors.New("auth failed for "+fake("ghp_", 36)),
		"holder", tokenHolder{value: "Bearer " + fake("", 12)},
		"list", []string{"ok", "registered-db-pass"},
		"plain", []int{1, 2},
		"nothing", nil,
		"secret", redact.NewSecret("never"),
	)
	log.WithGroup("credentials").Info("group", "user", "bob", "expires_in", 60, "value", "abc")
	log.Info("nested", slog.Group("oauth", slog.String("code", "c0de"), slog.String("access_token", "t0k")))
	log.With("api_key", "k3y").Warn("with attrs", "status_code", 401)
}

func TestReplaceAttrGolden(t *testing.T) {
	t.Parallel()
	for _, format := range []string{"json", "text"} {
		t.Run(format, func(t *testing.T) {
			t.Parallel()
			r := redact.New(redact.WithExactKeys("code"))
			opts := &slog.HandlerOptions{ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
				if len(groups) == 0 && a.Key == slog.TimeKey {
					return slog.Attr{}
				}
				return r.ReplaceAttr(groups, a)
			}}
			var buf bytes.Buffer
			var h slog.Handler = slog.NewJSONHandler(&buf, opts)
			if format == "text" {
				h = slog.NewTextHandler(&buf, opts)
			}
			logAll(h, r)
			golden(t, filepath.Join("testdata", "slog."+format+".golden"), buf.Bytes())
			for _, leak := range []string{"hunter2", "registered-db-pass", "123456", "c0de", "t0k", "k3y", "never", fake("", 12)} {
				if strings.Contains(buf.String(), leak) {
					t.Errorf("output contains %q", leak)
				}
			}
		})
	}
}

func golden(t *testing.T, path string, got []byte) {
	t.Helper()
	if *update {
		if err := os.WriteFile(path, got, 0o600); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s differs (run go test -update):\n got:\n%s\nwant:\n%s", path, got, want)
	}
}

func TestReplaceAttr(t *testing.T) {
	t.Parallel()
	r := redact.New()
	errText := fmt.Errorf("wrap: %w", errors.New("plain failure"))
	src := &slog.Source{Function: "f", File: "a.go", Line: 1}
	tests := []struct {
		name   string
		groups []string
		in     slog.Attr
		want   slog.Value
	}{
		{"time passes", nil, slog.Time(slog.TimeKey, time.Unix(0, 0).UTC()), slog.TimeValue(time.Unix(0, 0).UTC())},
		{"time key with a string is masked", nil, slog.String(slog.TimeKey, "Bearer "+fake("", 12)), slog.StringValue("Bearer [REDACTED]")},
		{"level key with a string is masked", nil, slog.String(slog.LevelKey, fake("ghp_", 24)), slog.StringValue("ghp_[REDACTED]")},
		{"source key with a string is masked", nil, slog.String(slog.SourceKey, "postgres://u:pw12345@h/db"), slog.StringValue("postgres://u:[REDACTED]@h/db")},
		{"source passes", nil, slog.Any(slog.SourceKey, src), slog.AnyValue(src)},
		{"level passes", nil, slog.Any(slog.LevelKey, slog.LevelInfo), slog.AnyValue(slog.LevelInfo)},
		{"message masked", nil, slog.String(slog.MessageKey, "password=x1"), slog.StringValue("password=[REDACTED]")},
		{"message key in group", []string{"g"}, slog.String(slog.MessageKey, "password=x1"), slog.StringValue("password=[REDACTED]")},
		{"sensitive string", nil, slog.String("password", "x"), slog.StringValue(redact.Redacted)},
		{"sensitive int kept", nil, slog.Int("token_count", 3), slog.Int64Value(3)},
		{"sensitive uint kept", nil, slog.Uint64("token_bytes", 3), slog.Uint64Value(3)},
		{"sensitive float kept", nil, slog.Float64("secret_ratio", 0.5), slog.Float64Value(0.5)},
		{"sensitive bool kept", nil, slog.Bool("has_password", true), slog.BoolValue(true)},
		{"sensitive time kept", nil, slog.Time("token_expiry", time.Unix(0, 0).UTC()), slog.TimeValue(time.Unix(0, 0).UTC())},
		{"exact int hidden", nil, slog.Int("pin", 1234), slog.StringValue(redact.Redacted)},
		{"sensitive group", []string{"auth", "credentials"}, slog.String("user", "bob"), slog.StringValue(redact.Redacted)},
		{"sensitive any", nil, slog.Any("api_key", []byte("k")), slog.StringValue(redact.Redacted)},
		{"error unchanged", nil, slog.Any("err", errText), slog.AnyValue(errText)},
		{"nil any", nil, slog.Any("x", nil), slog.AnyValue(nil)},
		{"int unchanged", nil, slog.Int("n", 5), slog.Int64Value(5)},
		{"stringer masked", nil, slog.Any("u", stringer("Bearer "+fake("", 12))), slog.StringValue("Bearer [REDACTED]")},
		{"log valuer resolved", nil, slog.Any("h", tokenHolder{"password=p"}), slog.StringValue("password=[REDACTED]")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got := r.ReplaceAttr(tt.groups, tt.in)
			if got.Key != tt.in.Key || !got.Value.Equal(tt.want) {
				t.Errorf("ReplaceAttr = %v, want %s=%v", got, tt.in.Key, tt.want)
			}
		})
	}
}

type stringer string

func (s stringer) String() string { return string(s) }
