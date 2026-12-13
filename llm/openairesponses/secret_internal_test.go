package openairesponses

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/redact"
)

func TestScrubbedFormatKeepsUnwrap(t *testing.T) {
	t.Parallel()
	base := errors.New("boom sk-hidden-value")
	err := scrubbed{err: base, key: redact.NewSecret("sk-hidden-value")}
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
