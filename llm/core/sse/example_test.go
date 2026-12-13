package sse_test

import (
	"fmt"
	"strings"

	"github.com/aurimasniekis/go-x/llm/core/sse"
)

// Events reads a text/event-stream body. Pass the response body of a
// streaming HTTP call; the size limit protects against runaway events.
func ExampleEvents() {
	body := strings.NewReader("event: delta\ndata: {\"text\":\"Hel\"}\n\n: keepalive\n\nevent: delta\ndata: {\"text\":\"lo\"}\n\ndata: [DONE]\n\n")
	for ev, err := range sse.Events(body, 1<<20) {
		if err != nil {
			fmt.Println("error:", err)
			return
		}
		fmt.Printf("%q %s\n", ev.Name, ev.Data)
	}
	// Output:
	// "delta" {"text":"Hel"}
	// "delta" {"text":"lo"}
	// "" [DONE]
}
