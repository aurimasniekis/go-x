package core_test

import (
	"bytes"
	"encoding/json"
	"net"
	"testing"

	"github.com/aurimasniekis/go-x/herdr/core"
	"github.com/aurimasniekis/go-x/herdr/core/internal/fakecore"
)

// newClient connects a Client to a fake core and closes both at the end of
// the test.
func newClient(t *testing.T, hello fakecore.Hello, h fakecore.Handler, opts ...core.Option) (*core.Client, *fakecore.Core) {
	t.Helper()
	conn, fake := fakecore.Pipe(hello, h)
	c, err := core.NewClient(t.Context(), conn, opts...)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() {
		_ = c.Close()
		<-fake.Done()
	})
	return c, fake
}

// replyWith answers every request for method with result and records its
// params.
func replyWith(method string, result any, got *json.RawMessage) fakecore.Handler {
	return func(c *fakecore.Core, r fakecore.Request) bool {
		if r.Method != method {
			return false
		}
		if got != nil {
			*got = r.Params
		}
		_ = c.Reply(r, result)
		return true
	}
}

// next receives the next request from the fake, failing the test if the
// fake stopped.
func next(t *testing.T, fake *fakecore.Core) fakecore.Request {
	t.Helper()
	r, ok := <-fake.Requests()
	if !ok {
		t.Fatal("fake core stopped")
	}
	return r
}

// mustJSON compares the JSON encoding of got with want, ignoring layout.
func mustJSON(t *testing.T, got json.RawMessage, want string) {
	t.Helper()
	var a, b any
	if err := json.Unmarshal(got, &a); err != nil {
		t.Fatalf("got is not JSON: %s", got)
	}
	if err := json.Unmarshal([]byte(want), &b); err != nil {
		t.Fatalf("want is not JSON: %s", want)
	}
	ga, _ := json.Marshal(a)
	gb, _ := json.Marshal(b)
	if !bytes.Equal(ga, gb) {
		t.Fatalf("params\n got %s\nwant %s", ga, gb)
	}
}

func netPipe() (net.Conn, net.Conn) { return net.Pipe() }
