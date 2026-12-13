package redact_test

import (
	"bytes"
	"encoding"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/redact"
)

const hidden = "hunter2-correct-horse"

type login struct {
	User string                `json:"user"`
	Pass redact.Secret[string] `json:"pass"`
}

func TestSecretFormatting(t *testing.T) {
	t.Parallel()
	s := redact.NewSecret(hidden)
	l := login{User: "alice", Pass: s}
	tests := []struct {
		name string
		got  string
	}{
		{"v", fmt.Sprintf("%v", s)},
		{"plus v", fmt.Sprintf("%+v", s)},
		{"sharp v", fmt.Sprintf("%#v", s)},
		{"s", fmt.Sprintf("%s", s)},
		{"q", fmt.Sprintf("%q", s)},
		{"x", fmt.Sprintf("%x", s)},
		{"d", fmt.Sprintf("%d", s)},
		{"width", fmt.Sprintf("%40s", s)},
		{"pointer", fmt.Sprintf("%v", &s)},
		{"struct", fmt.Sprintf("%+v", l)},
		{"sharp struct", fmt.Sprintf("%#v", l)},
		{"String", s.String()},
		{"GoString", s.GoString()},
		{"Sprint", fmt.Sprint(s)},
		{"Sprintln", fmt.Sprintln(s)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if strings.Contains(tt.got, hidden) || !strings.Contains(tt.got, redact.Redacted) {
				t.Errorf("got %q, want %q and no secret", tt.got, redact.Redacted)
			}
		})
	}
}

func TestSecretEncoding(t *testing.T) {
	t.Parallel()
	l := login{User: "alice", Pass: redact.NewSecret(hidden)}

	j, err := json.Marshal(l)
	if err != nil {
		t.Fatal(err)
	}
	if want := `{"user":"alice","pass":"[REDACTED]"}`; string(j) != want {
		t.Errorf("json = %s, want %s", j, want)
	}

	txt, err := l.Pass.MarshalText()
	if err != nil || string(txt) != redact.Redacted {
		t.Errorf("MarshalText = %q, %v", txt, err)
	}

	for _, newHandler := range []func(*bytes.Buffer) slog.Handler{
		func(b *bytes.Buffer) slog.Handler { return slog.NewJSONHandler(b, nil) },
		func(b *bytes.Buffer) slog.Handler { return slog.NewTextHandler(b, nil) },
	} {
		var buf bytes.Buffer
		slog.New(newHandler(&buf)).Info("login", "pass", l.Pass, "login", l)
		if out := buf.String(); strings.Contains(out, hidden) || !strings.Contains(out, redact.Redacted) {
			t.Errorf("slog output leaks or lacks placeholder: %s", out)
		}
	}
}

type holder struct {
	user string
	pw   redact.Secret[string]
}

type outer struct {
	Name  string
	inner holder
	ptr   *holder
}

func TestSecretUnexportedField(t *testing.T) {
	t.Parallel()
	s := redact.NewSecret(hidden)
	h := holder{user: "alice", pw: s}
	o := outer{Name: "n", inner: h, ptr: &h}
	tests := []struct {
		name string
		got  string
	}{
		{"v", fmt.Sprintf("%v", h)},
		{"plus v", fmt.Sprintf("%+v", h)},
		{"sharp v", fmt.Sprintf("%#v", h)},
		{"pointer to struct", fmt.Sprintf("%+v", &h)},
		{"nested plus v", fmt.Sprintf("%+v", o)},
		{"nested sharp v", fmt.Sprintf("%#v", o)},
		{"p on secret", fmt.Sprintf("%p", s)},
		{"slice", fmt.Sprintf("%+v", []holder{h})},
		{"map", fmt.Sprintf("%#v", map[string]holder{"k": h})},
		{"slog text", slogOut(slog.NewTextHandler, "cfg", h)},
		{"slog text nested", slogOut(slog.NewTextHandler, "cfg", o)},
		{"slog json", slogOut(slog.NewJSONHandler, "cfg", h)},
		{"slog json nested", slogOut(slog.NewJSONHandler, "cfg", o)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if strings.Contains(tt.got, hidden) {
				t.Errorf("output leaks the secret: %s", tt.got)
			}
		})
	}
}

func slogOut[H slog.Handler](newHandler func(io.Writer, *slog.HandlerOptions) H, key string, v any) string {
	var buf bytes.Buffer
	slog.New(newHandler(&buf, nil)).Info("m", key, v)
	return buf.String()
}

func TestSecretZeroUnexported(t *testing.T) {
	t.Parallel()
	var h holder
	if got := fmt.Sprintf("%+v %v", h, h.pw); strings.Contains(got, "panic") {
		t.Errorf("zero value prints badly: %s", got)
	}
	if h.pw.Reveal() != "" {
		t.Error("zero Secret reveals a value")
	}
	if got := h.pw.String(); got != redact.Redacted {
		t.Errorf("String = %q", got)
	}
}

type textValue struct{ s string }

func (v *textValue) UnmarshalText(b []byte) error {
	if len(b) == 0 {
		return errors.New("empty")
	}
	v.s = strings.ToUpper(string(b))
	return nil
}

func TestSecretUnmarshalText(t *testing.T) {
	t.Parallel()
	var s redact.Secret[string]
	if err := s.UnmarshalText([]byte(hidden)); err != nil || s.Reveal() != hidden {
		t.Errorf("string: %q, %v", s.Reveal(), err)
	}
	var b redact.Secret[[]byte]
	in := []byte("abc")
	if err := b.UnmarshalText(in); err != nil {
		t.Fatal(err)
	}
	in[0] = 'z'
	if string(b.Reveal()) != "abc" {
		t.Errorf("bytes not copied: %q", b.Reveal())
	}
	var tv redact.Secret[textValue]
	if err := tv.UnmarshalText([]byte("abc")); err != nil || tv.Reveal().s != "ABC" {
		t.Errorf("TextUnmarshaler: %+v, %v", tv.Reveal(), err)
	}
	if err := tv.UnmarshalText(nil); err == nil {
		t.Error("TextUnmarshaler error not returned")
	}
	var n redact.Secret[int]
	if err := n.UnmarshalText([]byte(hidden)); err == nil || strings.Contains(err.Error(), hidden) {
		t.Errorf("unsupported type error = %v", err)
	}
	var _ encoding.TextUnmarshaler = &s
}

func TestSecretReveal(t *testing.T) {
	t.Parallel()
	if got := redact.NewSecret(hidden).Reveal(); got != hidden {
		t.Errorf("Reveal = %q", got)
	}
	var zero redact.Secret[int]
	if zero.Reveal() != 0 {
		t.Error("zero Secret does not hold zero")
	}
}

func TestSecretUnmarshalJSON(t *testing.T) {
	t.Parallel()
	var cfg struct {
		Key   redact.Secret[string] `json:"key"`
		Ports redact.Secret[[]int]  `json:"ports"`
	}
	if err := json.Unmarshal([]byte(`{"key":"abc","ports":[1,2]}`), &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Key.Reveal() != "abc" || len(cfg.Ports.Reveal()) != 2 {
		t.Errorf("decoded %q %v", cfg.Key.Reveal(), cfg.Ports.Reveal())
	}

	tests := []struct {
		name, input string
	}{
		{"wrong type", `{"key": 31337}`},
		{"syntax", `{"key": "abc}`},
		{"bad literal", `{"key": t31337}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var v struct {
				Key redact.Secret[string] `json:"key"`
			}
			err := json.Unmarshal([]byte(tt.input), &v)
			if err == nil {
				t.Fatal("no error")
			}
			if strings.Contains(err.Error(), "31337") {
				t.Errorf("error leaks the value: %v", err)
			}
		})
	}

	var direct redact.Secret[string]
	err := direct.UnmarshalJSON([]byte(`"unterminated`))
	if err == nil || strings.Contains(err.Error(), "unterminated") {
		t.Errorf("UnmarshalJSON error = %v", err)
	}
	var when redact.Secret[time.Time]
	if err := when.UnmarshalJSON([]byte(`"31337"`)); err == nil || strings.Contains(err.Error(), "31337") {
		t.Errorf("time error = %v", err)
	}
	if err := direct.UnmarshalJSON([]byte(`{"a":1}`)); err == nil {
		t.Error("object into string: no error")
	}
}
