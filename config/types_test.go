package config_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/aurimasniekis/go-x/config"
)

func TestParseDuration(t *testing.T) {
	t.Parallel()
	tests := []struct {
		in      string
		want    time.Duration
		wantErr bool
	}{
		{in: "30s", want: 30 * time.Second},
		{in: " 5m ", want: 5 * time.Minute},
		{in: "1h30m", want: 90 * time.Minute},
		{in: "7d", want: 7 * 24 * time.Hour},
		{in: "1d12h", want: 36 * time.Hour},
		{in: "-1d12h", want: -36 * time.Hour},
		{in: "+2h", want: 2 * time.Hour},
		{in: "0", want: 0},
		{in: "1.5s", want: 1500 * time.Millisecond},
		{in: "30", wantErr: true},
		{in: "", wantErr: true},
		{in: "-", wantErr: true},
		{in: "d", wantErr: true},
		{in: "1.5d", wantErr: true},
		{in: "1d-2h", wantErr: true},
		{in: "--1s", wantErr: true},
		{in: "-+1s", wantErr: true},
		{in: "+-1s", wantErr: true},
		{in: "-", wantErr: true},
		{in: "+", wantErr: true},
		{in: "-1d-2h", wantErr: true},
		{in: "1dx", wantErr: true},
		{in: "abc", wantErr: true},
		{in: "106752d", wantErr: true},
		{in: "106751d23h59m59s", wantErr: true},
		{in: "99999999999999999999d", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			t.Parallel()
			got, err := config.ParseDuration(tt.in)
			if tt.wantErr {
				if !errors.Is(err, config.ErrInvalidValue) {
					t.Fatalf("ParseDuration(%q) = %v, %v; want ErrInvalidValue", tt.in, got, err)
				}
				return
			}
			if err != nil || time.Duration(got) != tt.want {
				t.Fatalf("ParseDuration(%q) = %v, %v; want %v", tt.in, got, err, tt.want)
			}
		})
	}
}

func TestDurationText(t *testing.T) {
	t.Parallel()
	tests := []struct {
		d    time.Duration
		want string
	}{
		{0, "0s"},
		{90 * time.Second, "1m30s"},
		{5 * time.Minute, "5m"},
		{2 * time.Hour, "2h"},
		{90 * time.Minute, "1h30m"},
		{48 * time.Hour, "48h"},
		{1500 * time.Millisecond, "1.5s"},
	}
	for _, tt := range tests {
		t.Run(tt.want, func(t *testing.T) {
			t.Parallel()
			d := config.Duration(tt.d)
			if got := d.String(); got != tt.want {
				t.Errorf("String() = %q, want %q", got, tt.want)
			}
			var back config.Duration
			text, _ := d.MarshalText()
			if err := back.UnmarshalText(text); err != nil || back != d {
				t.Errorf("round trip = %v, %v", back, err)
			}
		})
	}
	var d config.Duration
	if err := d.UnmarshalText([]byte("x")); err == nil {
		t.Error("UnmarshalText(x) = nil")
	}
	out, err := json.Marshal(struct{ D config.Duration }{config.Duration(time.Minute)})
	if err != nil || string(out) != `{"D":"1m"}` {
		t.Errorf("json = %s, %v", out, err)
	}
}

func TestParseByteSize(t *testing.T) {
	t.Parallel()
	tests := []struct {
		in      string
		want    config.ByteSize
		wantErr bool
	}{
		{in: "0", want: 0},
		{in: "512", want: 512},
		{in: "512B", want: 512},
		{in: "64KB", want: 64000},
		{in: "64kb", want: 64000},
		{in: "1.5KiB", want: 1536},
		{in: " 10 GB ", want: 10 * config.GB},
		{in: "1MiB", want: config.MiB},
		{in: "2TiB", want: 2 * config.TiB},
		{in: "1PB", want: config.PB},
		{in: "3PiB", want: 3 * config.PiB},
		{in: "1MB", want: config.MB},
		{in: "1TB", want: config.TB},
		{in: "1GiB", want: config.GiB},
		{in: "7EiB", want: 7 * config.EiB},
		{in: "9EB", want: 9 * config.EB},
		{in: "8EiB", wantErr: true},
		{in: "0.1B", wantErr: true},
		{in: "1.", wantErr: true},
		{in: ".5KB", wantErr: true},
		{in: "-1", want: -1},
		{in: "-8EiB", want: config.ByteSize(-1 << 63)},
		{in: "--1", wantErr: true},
		{in: "-", wantErr: true},
		{in: "1" + strings.Repeat("0", 5000), wantErr: true},
		{in: "1K", wantErr: true},
		{in: "1 parsec", wantErr: true},
		{in: "", wantErr: true},
		{in: "1.2.3", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			t.Parallel()
			got, err := config.ParseByteSize(tt.in)
			if tt.wantErr {
				if !errors.Is(err, config.ErrInvalidValue) {
					t.Fatalf("ParseByteSize(%q) = %v, %v; want ErrInvalidValue", tt.in, got, err)
				}
				return
			}
			if err != nil || got != tt.want {
				t.Fatalf("ParseByteSize(%q) = %v, %v; want %v", tt.in, int64(got), err, int64(tt.want))
			}
		})
	}
}

func TestByteSizeText(t *testing.T) {
	t.Parallel()
	tests := []struct {
		b    config.ByteSize
		want string
	}{
		{0, "0B"},
		{512, "512B"},
		{1500, "1500B"},
		{3000, "3KB"},
		{2048, "2KiB"},
		{config.MiB, "1MiB"},
		{10 * config.GB, "10GB"},
		{-2048, "-2KiB"},
		{config.ByteSize(-1 << 63), "-8EiB"},
	}
	for _, tt := range tests {
		t.Run(tt.want, func(t *testing.T) {
			t.Parallel()
			if got := tt.b.String(); got != tt.want {
				t.Errorf("String() = %q, want %q", got, tt.want)
			}
			var back config.ByteSize
			text, _ := tt.b.MarshalText()
			if err := back.UnmarshalText(text); err != nil || back != tt.b {
				t.Errorf("round trip = %v, %v", back, err)
			}
		})
	}
	var b config.ByteSize
	if err := b.UnmarshalText([]byte("x")); err == nil {
		t.Error("UnmarshalText(x) = nil")
	}
}

func TestSecretNeverPrints(t *testing.T) {
	t.Parallel()
	const value = "hunter2-value"
	s := config.NewSecret(value)
	var outputs []string
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%X", "%d", "%10s"} {
		outputs = append(outputs, fmt.Sprintf(verb, s))
	}
	outputs = append(outputs, fmt.Sprint(s), fmt.Sprintf("%+v", struct{ S config.Secret }{s}), s.String(), s.GoString())
	j, err := json.Marshal(struct{ S config.Secret }{s})
	if err != nil {
		t.Fatal(err)
	}
	y, err := yaml.Marshal(struct{ S config.Secret }{s})
	if err != nil {
		t.Fatal(err)
	}
	var logged bytes.Buffer
	slog.New(slog.NewJSONHandler(&logged, nil)).Info("x", "secret", s)
	slog.New(slog.NewTextHandler(&logged, nil)).Info("x", "secret", s, "group", struct{ S config.Secret }{s})
	outputs = append(outputs, string(j), string(y), logged.String())
	for _, out := range outputs {
		if strings.Contains(out, value) || strings.Contains(out, fmt.Sprintf("%x", value)) {
			t.Errorf("output shows the secret: %q", out)
		}
	}
	if string(j) != `{"S":"[REDACTED]"}` {
		t.Errorf("json = %s", j)
	}
	if got := fmt.Sprintf("%#v", s); got != `config.Secret("[REDACTED]")` {
		t.Errorf("%%#v = %s", got)
	}
}

func TestSecret(t *testing.T) {
	t.Parallel()
	var zero config.Secret
	if zero.IsSet() || zero.String() != "" || zero.Value() != "" || fmt.Sprint(zero) != "" {
		t.Errorf("zero secret = %q", zero.String())
	}
	s := config.NewSecret("abc")
	if !s.IsSet() || s.Value() != "abc" || !s.Equal("abc") || s.Equal("abd") || s.Equal("ab") {
		t.Error("Secret methods disagree")
	}
}

type exportedHolder struct {
	S config.Secret
}

type unexportedHolder struct {
	name string
	s    config.Secret
}

func TestSecretNestedNeverPrints(t *testing.T) {
	t.Parallel()
	const val = "hunter2"
	s := config.NewSecret(val)
	hidden := []any{
		s, &s,
		exportedHolder{S: s},
		&exportedHolder{S: s},
		unexportedHolder{name: "a", s: s},
		&unexportedHolder{name: "a", s: s},
		[]config.Secret{s},
		map[string]config.Secret{"k": s},
		struct{ in unexportedHolder }{in: unexportedHolder{s: s}},
	}
	for i, v := range hidden {
		for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%X", "%d", "%p", "%T", "%#x", "%10v"} {
			if got := fmt.Sprintf(verb, v); strings.Contains(got, val) || strings.Contains(got, "6875") {
				t.Errorf("case %d: Sprintf(%q) leaked: %s", i, verb, got)
			}
		}
		if got := fmt.Sprintln(v); strings.Contains(got, val) {
			t.Errorf("case %d: Sprintln leaked: %s", i, got)
		}
		var text, js bytes.Buffer
		slog.New(slog.NewTextHandler(&text, nil)).Info("m", slog.Any("v", v), slog.Any("w", v))
		slog.New(slog.NewJSONHandler(&js, nil)).Info("m", slog.Any("v", v), slog.Any("w", v))
		if strings.Contains(text.String(), val) || strings.Contains(js.String(), val) {
			t.Errorf("case %d: slog leaked: %s %s", i, text.String(), js.String())
		}
		if b, err := json.Marshal(v); err == nil && strings.Contains(string(b), val) {
			t.Errorf("case %d: json leaked: %s", i, b)
		}
	}
}

func TestSecretNotComparable(t *testing.T) {
	t.Parallel()
	if reflect.TypeFor[config.Secret]().Comparable() {
		t.Error("Secret is comparable")
	}
	if reflect.TypeFor[unexportedHolder]().Comparable() {
		t.Error("a struct holding a Secret is comparable")
	}
}
