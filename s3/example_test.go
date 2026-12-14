package s3_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"testing"

	"github.com/aurimasniekis/go-x/netpolicy"
	"github.com/aurimasniekis/go-x/redact"
	"github.com/aurimasniekis/go-x/s3"
	"github.com/aurimasniekis/go-x/s3/s3test"
)

// exampleTB lets the examples run the fake server outside a test: it
// provides the testing.TB methods s3test needs.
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

// fixture returns a client for an empty fake bucket. In your own tests use
// the *testing.T instead of the stand-in.
func fixture() (*s3.Client, *s3test.Server, func()) {
	t := &exampleTB{}
	srv := s3test.New(t, "AKIAEXAMPLE")
	c := srv.Client(t, "backups", true)
	return c, srv, t.close
}

// Connect to a bucket on an S3-compatible service. The secret key is a
// redact.Secret, so it stays out of logs and errors. New makes no request.
func ExampleNew() {
	c, err := s3.New(s3.Config{
		Endpoint:  "https://s3.eu-central-1.amazonaws.com",
		Region:    "eu-central-1",
		Bucket:    "my-backups",
		AccessKey: "AKIAEXAMPLE",
		SecretKey: redact.NewSecret("wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"),
	})
	fmt.Println(c != nil, err)
	// Output: true <nil>
}

// A MinIO on a private network: path-style addressing and a policy that
// allows private addresses. Without the policy the endpoint is refused.
func ExampleNew_privateEndpoint() {
	cfg := s3.Config{
		Endpoint:  "https://10.0.0.5:9000",
		Bucket:    "backups",
		AccessKey: "minio",
		SecretKey: redact.NewSecret("minio-secret"),
		PathStyle: true,
	}
	_, err := s3.New(cfg)
	fmt.Println(errors.Is(err, netpolicy.ErrBlockedAddress))

	cfg.Policy = &netpolicy.Policy{AllowPrivate: true}
	_, err = s3.New(cfg)
	fmt.Println(err)
	// Output:
	// true
	// <nil>
}

// Put streams a reader of known size; passing its SHA-256 lets the service
// verify the upload. Get streams the object back.
func ExampleClient_Put() {
	c, _, done := fixture()
	defer done()
	ctx := context.Background()

	data := []byte("hello, bucket")
	if err := c.Put(ctx, "greeting.txt", bytes.NewReader(data), int64(len(data)), nil); err != nil {
		fmt.Println("put:", err)
		return
	}
	body, size, err := c.Get(ctx, "greeting.txt")
	if err != nil {
		fmt.Println("get:", err)
		return
	}
	defer func() { _ = body.Close() }()
	got, _ := io.ReadAll(body)
	fmt.Println(string(got), size)
	// Output: hello, bucket 13
}

// GetRange reads part of an object: here 5 bytes from offset 7. A negative
// length reads to the end.
func ExampleClient_GetRange() {
	c, srv, done := fixture()
	defer done()
	srv.SetObject("backups", "log.txt", []byte("0123456789abcdef"))

	body, n, err := c.GetRange(context.Background(), "log.txt", 7, 5)
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = body.Close() }()
	got, _ := io.ReadAll(body)
	fmt.Println(string(got), n)
	// Output: 789ab 5
}

// A missing object is an *Error that matches ErrNotFound.
func ExampleClient_Stat() {
	c, srv, done := fixture()
	defer done()
	srv.SetObject("backups", "present", []byte("12345"))
	ctx := context.Background()

	o, err := c.Stat(ctx, "present")
	fmt.Println(o.Key, o.Size, err)

	_, err = c.Stat(ctx, "absent")
	var se *s3.Error
	fmt.Println(errors.Is(err, s3.ErrNotFound), errors.As(err, &se), se.Status)
	// Output:
	// present 5 <nil>
	// true true 404
}

// List pages through every object under a prefix; the loop stops the
// requests when it ends. ListPrefixes lists the "folders" one level down.
func ExampleClient_List() {
	c, srv, done := fixture()
	defer done()
	for _, k := range []string{"2024/jan/a", "2024/jan/b", "2024/feb/a", "2025/x"} {
		srv.SetObject("backups", k, []byte(k))
	}
	srv.PageSize(2)
	ctx := context.Background()

	for o, err := range c.List(ctx, "2024/") {
		if err != nil {
			fmt.Println(err)
			return
		}
		fmt.Println(o.Key, o.Size)
	}
	for p, err := range c.ListPrefixes(ctx, "2024/") {
		if err != nil {
			fmt.Println(err)
			return
		}
		fmt.Println(p)
	}
	// Output:
	// 2024/feb/a 10
	// 2024/jan/a 10
	// 2024/jan/b 10
	// 2024/feb/
	// 2024/jan/
}

// Delete removes an object; deleting one that does not exist succeeds.
func ExampleClient_Delete() {
	c, srv, done := fixture()
	defer done()
	srv.SetObject("backups", "old", []byte("x"))
	ctx := context.Background()

	fmt.Println(c.Delete(ctx, "old"), c.Delete(ctx, "old"), srv.Keys("backups"))
	// Output: <nil> <nil> []
}
