package anthropic_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/llm/anthropic"
	"github.com/aurimasniekis/go-x/llm/core"
)

// FuzzStream feeds arbitrary bytes to the stream decoder. Whatever the
// server sends, the stream must end (an event stream or an error, never a
// panic or a hang), and a successful Collect must be internally valid.
func FuzzStream(f *testing.F) {
	for _, s := range []string{
		"",
		"event: ping\ndata: {}\n\n",
		"data: {\"type\":\"message_start\",\"message\":{\"id\":\"m\"}}\n\ndata: {\"type\":\"message_stop\"}\n\n",
		"data: {\"type\":\"message_start\",\"message\":{}}\n\ndata: {\"type\":\"content_block_delta\",\"index\":0}\n\n",
		"data: {\"type\":\"message_start\",\"message\":{}}\n\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"thinking\",\"signature\":\"s\"}}\n\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\ndata: {\"type\":\"message_stop\"}\n\n",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, data string) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, data)
		}))
		defer srv.Close()
		c := anthropic.New(anthropic.WithBaseURL(srv.URL), anthropic.WithMaxEventSize(1<<16))
		req := &core.Request{Model: "m", Messages: []core.Message{core.User(strings.Repeat("x", 3))}}
		resp, err := core.Collect(c.Stream(t.Context(), req))
		if err == nil && resp.Stop == "" {
			t.Fatalf("a successful stream has no stop reason: %+v", resp)
		}
	})
}
