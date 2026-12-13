package openaichat_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/llm/core"
	"github.com/aurimasniekis/go-x/llm/openaichat"
)

// fixedNow is the clock of every test that parses dates.
var fixedNow = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

// newClient starts a server running h and returns a client of dialect d
// pointed at it, with the key "test-key".
func newClient(t *testing.T, d openaichat.Dialect, h http.Handler, opts ...openaichat.Option) *openaichat.Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	all := append([]openaichat.Option{
		openaichat.WithDialect(d), openaichat.WithBaseURL(srv.URL), openaichat.WithAPIKey("test-key"),
		openaichat.WithClock(func() time.Time { return fixedNow }),
	}, opts...)
	c, err := openaichat.New(all...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return c
}

// fixture returns the bytes of testdata/<name>.
func fixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// serveFixture answers every request with the fixture and content type.
func serveFixture(t *testing.T, name, contentType string) http.Handler {
	t.Helper()
	data := fixture(t, name)
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", contentType)
		_, _ = w.Write(data)
	})
}

func simpleRequest() *core.Request {
	return &core.Request{Model: "m", Messages: []core.Message{core.User("hi")}}
}

// summarize renders a response compactly for comparison.
func summarize(r *core.Response) string {
	var parts []string
	for _, p := range r.Parts {
		switch p.Kind {
		case core.PartText:
			parts = append(parts, fmt.Sprintf("text:%q", p.Text))
		case core.PartReasoning:
			parts = append(parts, fmt.Sprintf("reasoning:%q", p.Reasoning.Text))
		case core.PartRefusal:
			parts = append(parts, fmt.Sprintf("refusal:%q", p.Text))
		case core.PartToolCall:
			parts = append(parts, fmt.Sprintf("call:%s:%s:%s", p.ToolCall.ID, p.ToolCall.Name, p.ToolCall.Arguments))
		case core.PartImage, core.PartDocument, core.PartToolResult, core.PartSealed:
			parts = append(parts, "other:"+string(p.Kind))
		}
	}
	return strings.Join(parts, " ") + " stop=" + string(r.Stop) + " " + summarizeUsage(r.Usage)
}

func summarizeUsage(u core.Usage) string {
	f := func(name string, p *int64) string {
		if p == nil {
			return name + "=nil"
		}
		return fmt.Sprintf("%s=%d", name, *p)
	}
	return strings.Join([]string{
		f("in", u.Input), f("out", u.Output), f("cr", u.CacheRead), f("cw", u.CacheWrite), f("rs", u.Reasoning),
	}, " ")
}
