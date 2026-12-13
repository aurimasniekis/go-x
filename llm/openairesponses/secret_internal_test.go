package openairesponses

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
)

func TestSecretRedactsEverywhere(t *testing.T) {
	t.Parallel()
	s := secret("sk-hidden-value")
	text, err := s.MarshalText()
	if err != nil {
		t.Fatal(err)
	}
	js, err := json.Marshal(struct{ K secret }{s})
	if err != nil {
		t.Fatal(err)
	}
	outs := []string{
		s.String(), s.GoString(), string(text), string(js), s.LogValue().String(),
		fmt.Sprintf("%v|%+v|%#v|%s|%q", s, s, s, s, s),
		fmt.Sprint(slog.Any("k", s)),
	}
	for _, o := range outs {
		if strings.Contains(o, "hidden") {
			t.Errorf("leaked: %s", o)
		}
	}
	if s.String() != redacted {
		t.Errorf("String = %q", s.String())
	}
}

func TestScrubbedFormatKeepsUnwrap(t *testing.T) {
	t.Parallel()
	base := errors.New("boom sk-hidden-value")
	err := scrubbed{err: base, key: secret("sk-hidden-value")}
	for _, o := range []string{fmt.Sprintf("%v", err), fmt.Sprintf("%+v", err), fmt.Sprintf("%#v", err)} {
		if strings.Contains(o, "hidden") {
			t.Errorf("leaked: %s", o)
		}
	}
	if !errors.Is(err, base) {
		t.Error("Unwrap lost the original error")
	}
}

func TestClientStringAndLogValue(t *testing.T) {
	t.Parallel()
	c := New(WithAPIKey("sk-hidden-value"))
	if strings.Contains(c.String()+c.GoString()+c.LogValue().String(), "hidden") {
		t.Error("leaked")
	}
	if got := c.LogValue().String(); !strings.Contains(got, DefaultBaseURL) {
		t.Errorf("LogValue = %s", got)
	}
}
