package s3test_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"slices"
	"testing"

	"github.com/aurimasniekis/go-x/s3/s3test"
)

// exampleTB is the part of testing.TB an Example can offer: cleanups run
// when the example ends.
type exampleTB struct {
	testing.TB
	cleanups []func()
}

func (e *exampleTB) Helper()                   {}
func (e *exampleTB) Cleanup(f func())          { e.cleanups = append(e.cleanups, f) }
func (e *exampleTB) Fatalf(f string, a ...any) { panic(fmt.Sprintf(f, a...)) }
func (e *exampleTB) close() {
	for _, f := range slices.Backward(e.cleanups) {
		f()
	}
}

// A fake bucket answers a client in either addressing style. Here a client
// stores an object, and a second one, using the virtual-hosted style, reads
// it back. In a test, pass the *testing.T to [s3test.New] instead of the
// stand-in used here.
func Example() {
	t := &exampleTB{}
	defer t.close()
	ctx := context.Background()
	srv := s3test.New(t, "AKIAEXAMPLE")

	pathStyle := srv.Client(t, "backups", true)
	data := []byte("hello")
	if err := pathStyle.Put(ctx, "greeting.txt", bytes.NewReader(data), int64(len(data)), nil); err != nil {
		fmt.Println("put:", err)
		return
	}

	virtual := srv.Client(t, "backups", false)
	body, size, err := virtual.Get(ctx, "greeting.txt")
	if err != nil {
		fmt.Println("get:", err)
		return
	}
	defer func() { _ = body.Close() }()
	got, _ := io.ReadAll(body)
	fmt.Println(string(got), size, srv.Keys("backups"))
	// Output: hello 5 [greeting.txt]
}
