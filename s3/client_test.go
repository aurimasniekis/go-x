package s3_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/netpolicy"
	"github.com/aurimasniekis/go-x/redact"
	"github.com/aurimasniekis/go-x/s3"
	"github.com/aurimasniekis/go-x/s3/s3test"
)

const (
	bucket    = "test-bucket"
	accessKey = "AKIATEST"
)

var styles = []struct {
	name      string
	pathStyle bool
}{
	{"path-style", true},
	{"virtual-hosted", false},
}

type env struct {
	srv *s3test.Server
	c   *s3.Client
}

func setup(t *testing.T, pathStyle bool, opts ...s3.ClientOption) env {
	t.Helper()
	srv := s3test.New(t, accessKey)
	return env{srv, srv.Client(t, bucket, pathStyle, opts...)}
}

func read(t *testing.T, body io.ReadCloser) string {
	t.Helper()
	defer func() { _ = body.Close() }()
	b, err := io.ReadAll(body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return string(b)
}

func put(t *testing.T, c *s3.Client, key, data string) {
	t.Helper()
	if err := c.Put(t.Context(), key, strings.NewReader(data), int64(len(data)), nil); err != nil {
		t.Fatalf("Put %q: %v", key, err)
	}
}

func collect[T any](t *testing.T, seq func(func(T, error) bool)) []T {
	t.Helper()
	var out []T
	for v, err := range seq {
		if err != nil {
			t.Fatalf("iterate: %v", err)
		}
		out = append(out, v)
	}
	return out
}

func TestConformance(t *testing.T) {
	t.Parallel()
	for _, st := range styles {
		t.Run(st.name, func(t *testing.T) {
			t.Parallel()
			srv := s3test.New(t, accessKey)
			s3test.Run(t, func(t *testing.T) *s3.Client {
				t.Helper()
				return srv.Client(t, bucket, st.pathStyle)
			})
		})
	}
}

func TestPutGet(t *testing.T) {
	t.Parallel()
	data := bytes.Repeat([]byte("object data "), 1000)
	sum := sha256.Sum256(data)
	for _, st := range styles {
		t.Run(st.name, func(t *testing.T) {
			t.Parallel()
			e := setup(t, st.pathStyle)
			ctx := t.Context()
			keys := []string{"plain", "dir/sub/file.bin", "with space/a+b=c&d", "ünï/çødé", "~tilde/.dot"}
			for _, key := range keys {
				if err := e.c.Put(ctx, key, bytes.NewReader(data), int64(len(data)), sum[:]); err != nil {
					t.Fatalf("Put %q: %v", key, err)
				}
				body, n, err := e.c.Get(ctx, key)
				if err != nil {
					t.Fatalf("Get %q: %v", key, err)
				}
				if got := read(t, body); got != string(data) || n != int64(len(data)) {
					t.Errorf("Get %q returned %d bytes (size %d), want %d", key, len(got), n, len(data))
				}
				if stored, ok := e.srv.Object(bucket, key); !ok || !bytes.Equal(stored, data) {
					t.Errorf("server holds %d bytes for %q (found %v)", len(stored), key, ok)
				}
			}
			put(t, e.c, "empty", "")
			if o, err := e.c.Stat(ctx, "empty"); err != nil || o.Size != 0 {
				t.Errorf("Stat(empty) = %+v, %v", o, err)
			}
		})
	}
}

func TestPutErrors(t *testing.T) {
	t.Parallel()
	e := setup(t, true)
	tests := []struct {
		name string
		key  string
		size int64
		hash []byte
		want error
	}{
		{"empty key", "", 1, nil, s3.ErrInvalidOption},
		{"negative size", "k", -1, nil, s3.ErrInvalidOption},
		{"too large", "k", s3.MaxPutSize + 1, nil, s3.ErrInvalidOption},
		{"short hash", "k", 1, []byte{1, 2}, s3.ErrInvalidOption},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := e.c.Put(t.Context(), tt.key, strings.NewReader("x"), tt.size, tt.hash)
			if !errors.Is(err, tt.want) {
				t.Fatalf("Put = %v, want %v", err, tt.want)
			}
		})
	}
	if n := e.srv.Requests(); n != 0 {
		t.Errorf("invalid Put sent %d requests", n)
	}

	t.Run("hash mismatch", func(t *testing.T) {
		t.Parallel()
		wrong := sha256.Sum256([]byte("other"))
		err := e.c.Put(t.Context(), "k", strings.NewReader("x"), 1, wrong[:])
		var se *s3.Error
		if !errors.As(err, &se) || se.Code != "XAmzContentSHA256Mismatch" || se.Status != http.StatusBadRequest {
			t.Fatalf("Put = %v, want XAmzContentSHA256Mismatch", err)
		}
	})
	t.Run("nil reader", func(t *testing.T) {
		t.Parallel()
		if err := e.c.Put(t.Context(), "nil-reader", nil, 0, nil); err != nil {
			t.Fatalf("Put(nil reader, 0) = %v", err)
		}
	})
}

func TestGetRange(t *testing.T) {
	t.Parallel()
	const content = "0123456789abcdefghij"
	tests := []struct {
		name   string
		off, n int64
		want   string
		wantN  int64
	}{
		{"start", 0, 4, "0123", 4},
		{"middle", 10, 5, "abcde", 5},
		{"to end", 15, -1, "fghij", 5},
		{"whole", 0, -1, content, 20},
		{"past end clamps", 18, 100, "ij", 2},
		{"empty", 3, 0, "", 0},
	}
	for _, st := range styles {
		t.Run(st.name, func(t *testing.T) {
			t.Parallel()
			e := setup(t, st.pathStyle)
			put(t, e.c, "range", content)
			for _, tt := range tests {
				body, n, err := e.c.GetRange(t.Context(), "range", tt.off, tt.n)
				if err != nil {
					t.Fatalf("%s: GetRange: %v", tt.name, err)
				}
				if got := read(t, body); got != tt.want || n != tt.wantN {
					t.Errorf("%s: GetRange = %q (%d), want %q (%d)", tt.name, got, n, tt.want, tt.wantN)
				}
			}
			if e.srv.Ranges() == 0 {
				t.Error("server saw no Range header")
			}

			_, _, err := e.c.GetRange(t.Context(), "range", 20, -1)
			var se *s3.Error
			if !errors.As(err, &se) || se.Status != http.StatusRequestedRangeNotSatisfiable {
				t.Errorf("GetRange past the end = %v, want HTTP 416", err)
			}
			if _, _, err := e.c.GetRange(t.Context(), "missing", 0, 1); !errors.Is(err, s3.ErrNotFound) {
				t.Errorf("GetRange of missing = %v, want ErrNotFound", err)
			}
			if _, _, err := e.c.GetRange(t.Context(), "range", -1, 1); !errors.Is(err, s3.ErrInvalidOption) {
				t.Errorf("GetRange(-1) = %v, want ErrInvalidOption", err)
			}
			if _, _, err := e.c.GetRange(t.Context(), "", 0, 1); !errors.Is(err, s3.ErrInvalidOption) {
				t.Errorf("GetRange(empty key) = %v, want ErrInvalidOption", err)
			}
		})
	}
}

// roundTripFunc is a stub transport for server behavior the fake cannot
// produce.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func stubClient(t *testing.T, rt roundTripFunc) *s3.Client {
	t.Helper()
	c, err := s3.New(baseConfig("https://s3.example.com"), s3.WithHTTPClient(&http.Client{Transport: rt}))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func baseConfig(endpoint string) s3.Config {
	return s3.Config{Endpoint: endpoint, Bucket: bucket, AccessKey: accessKey, SecretKey: redact.NewSecret("secret")}
}

func reply(status int, hdr http.Header, body string) *http.Response {
	if hdr == nil {
		hdr = http.Header{}
	}
	return &http.Response{StatusCode: status, Header: hdr, Body: io.NopCloser(strings.NewReader(body)), ContentLength: int64(len(body))}
}

func TestGetRangeIgnored(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		off     int64
		wantErr error
	}{
		{"whole object at zero is accepted", 0, nil},
		{"200 for a later offset is refused", 5, s3.ErrRangeNotHonored},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c := stubClient(t, func(*http.Request) (*http.Response, error) { return reply(200, nil, "whole"), nil })
			body, _, err := c.GetRange(t.Context(), "k", tt.off, -1)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("GetRange = %v, want %v", err, tt.wantErr)
			}
			if err == nil {
				_ = body.Close()
			}
		})
	}
}

func TestNotFound(t *testing.T) {
	t.Parallel()
	for _, st := range styles {
		t.Run(st.name, func(t *testing.T) {
			t.Parallel()
			e := setup(t, st.pathStyle)
			ctx := t.Context()
			_, _, getErr := e.c.Get(ctx, "nope")
			_, statErr := e.c.Stat(ctx, "nope")
			for name, err := range map[string]error{"Get": getErr, "Stat": statErr} {
				var se *s3.Error
				if !errors.Is(err, s3.ErrNotFound) || !errors.As(err, &se) || se.Status != http.StatusNotFound {
					t.Errorf("%s = %v, want a 404 *Error matching ErrNotFound", name, err)
				}
			}
			var se *s3.Error
			errors.As(getErr, &se)
			if se.Code != "NoSuchKey" || se.RequestID == "" {
				t.Errorf("Get error = %+v, want code NoSuchKey and a request ID", se)
			}
			if !strings.Contains(getErr.Error(), "NoSuchKey") || !strings.Contains(getErr.Error(), se.RequestID) {
				t.Errorf("Error() = %q", getErr)
			}
			var he *s3.Error
			errors.As(statErr, &he)
			if he.Code != "" {
				t.Errorf("HEAD error code = %q, want empty", he.Code)
			}
		})
	}
}

func TestErrorKinds(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name         string
		err          *s3.Error
		wantNotFound bool
		wantText     string
	}{
		{"no such key", &s3.Error{Status: 404, Code: "NoSuchKey", Message: "gone", RequestID: "R1"}, true, "s3: NoSuchKey: gone (HTTP 404, request R1)"},
		{"head 404", &s3.Error{Status: 404}, true, "s3: HTTP 404 (Not Found)"},
		{"no such bucket", &s3.Error{Status: 404, Code: "NoSuchBucket"}, false, "s3: NoSuchBucket (HTTP 404)"},
		{"forbidden", &s3.Error{Status: 403, Code: "AccessDenied", Message: "no", RequestID: "R2"}, false, "s3: AccessDenied: no (HTTP 403, request R2)"},
		{"bare status with id", &s3.Error{Status: 500, RequestID: "R3"}, false, "s3: HTTP 500 (Internal Server Error, request R3)"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := errors.Is(tt.err, s3.ErrNotFound); got != tt.wantNotFound {
				t.Errorf("Is(ErrNotFound) = %v, want %v", got, tt.wantNotFound)
			}
			if got := tt.err.Error(); got != tt.wantText {
				t.Errorf("Error() = %q, want %q", got, tt.wantText)
			}
		})
	}
}

func TestDelete(t *testing.T) {
	t.Parallel()
	for _, st := range styles {
		t.Run(st.name, func(t *testing.T) {
			t.Parallel()
			e := setup(t, st.pathStyle)
			put(t, e.c, "doomed", "x")
			if err := e.c.Delete(t.Context(), "doomed"); err != nil {
				t.Fatal(err)
			}
			if _, ok := e.srv.Object(bucket, "doomed"); ok {
				t.Error("object still stored")
			}
			if err := e.c.Delete(t.Context(), "doomed"); err != nil {
				t.Errorf("second Delete = %v", err)
			}
			if err := e.c.Delete(t.Context(), ""); !errors.Is(err, s3.ErrInvalidOption) {
				t.Errorf("Delete(empty) = %v", err)
			}
			e.srv.Fail(func(*http.Request) int { return 500 })
			if err := e.c.Delete(t.Context(), "doomed"); err == nil {
				t.Error("Delete hid a 500")
			}
		})
	}
}

func TestStat(t *testing.T) {
	t.Parallel()
	for _, st := range styles {
		t.Run(st.name, func(t *testing.T) {
			t.Parallel()
			e := setup(t, st.pathStyle)
			e.srv.SetObject(bucket, "dir/obj", []byte("12345"))
			mod := time.Date(2020, 6, 7, 8, 9, 10, 0, time.UTC)
			e.srv.SetModTime(bucket, "dir/obj", mod)
			e.srv.SetModTime(bucket, "unknown", mod) // no-op
			o, err := e.c.Stat(t.Context(), "dir/obj")
			if err != nil {
				t.Fatal(err)
			}
			if want := (s3.Object{Key: "dir/obj", Size: 5, LastModified: mod}); o != want {
				t.Errorf("Stat = %+v, want %+v", o, want)
			}
			if _, err := e.c.Stat(t.Context(), ""); !errors.Is(err, s3.ErrInvalidOption) {
				t.Errorf("Stat(empty) = %v", err)
			}
		})
	}
}

func TestListPagination(t *testing.T) {
	t.Parallel()
	for _, st := range styles {
		t.Run(st.name, func(t *testing.T) {
			t.Parallel()
			e := setup(t, st.pathStyle)
			var want []string
			for i := range 7 {
				key := fmt.Sprintf("logs/%02d", i)
				want = append(want, key)
				e.srv.SetObject(bucket, key, []byte(strings.Repeat("x", i)))
			}
			e.srv.SetObject(bucket, "other/1", nil)
			e.srv.PageSize(3)
			before := e.srv.Requests()

			objs := collect[s3.Object](t, e.c.List(t.Context(), "logs/"))
			var keys []string
			for i, o := range objs {
				keys = append(keys, o.Key)
				if o.Size != int64(i) || !o.LastModified.Equal(s3test.ModTime()) {
					t.Errorf("object %+v: want size %d and mod time %v", o, i, s3test.ModTime())
				}
			}
			if !slices.Equal(keys, want) {
				t.Errorf("List = %v, want %v", keys, want)
			}
			if pages := e.srv.Requests() - before; pages != 3 {
				t.Errorf("List made %d requests, want 3 pages", pages)
			}

			// Stopping early stops the requests.
			before = e.srv.Requests()
			for _, err := range e.c.List(t.Context(), "") {
				if err != nil {
					t.Fatal(err)
				}
				break
			}
			if n := e.srv.Requests() - before; n != 1 {
				t.Errorf("early break made %d requests, want 1", n)
			}

			if got := collect[s3.Object](t, e.c.List(t.Context(), "nothing/")); len(got) != 0 {
				t.Errorf("List(nothing/) = %v", got)
			}
		})
	}
}

func TestListPrefixes(t *testing.T) {
	t.Parallel()
	for _, st := range styles {
		t.Run(st.name, func(t *testing.T) {
			t.Parallel()
			e := setup(t, st.pathStyle)
			for _, k := range []string{"a/1", "a/2", "a/x/3", "b/1", "c/1", "d/1", "root"} {
				e.srv.SetObject(bucket, k, []byte("."))
			}
			e.srv.PageSize(2)
			got := collect[string](t, e.c.ListPrefixes(t.Context(), ""))
			if want := []string{"a/", "b/", "c/", "d/"}; !slices.Equal(got, want) {
				t.Errorf("ListPrefixes = %v, want %v", got, want)
			}
			got = collect[string](t, e.c.ListPrefixes(t.Context(), "a/"))
			if want := []string{"a/x/"}; !slices.Equal(got, want) {
				t.Errorf("ListPrefixes(a/) = %v, want %v", got, want)
			}
			for _, err := range e.c.ListPrefixes(t.Context(), "") {
				if err != nil {
					t.Fatal(err)
				}
				break
			}
		})
	}
}

func TestListErrors(t *testing.T) {
	t.Parallel()
	t.Run("server error", func(t *testing.T) {
		t.Parallel()
		e := setup(t, true)
		e.srv.Fail(func(*http.Request) int { return 503 })
		for _, seq := range []func() (error, bool){
			func() (error, bool) {
				for _, err := range e.c.List(t.Context(), "") {
					return err, true
				}
				return nil, false
			},
			func() (error, bool) {
				for _, err := range e.c.ListPrefixes(t.Context(), "") {
					return err, true
				}
				return nil, false
			},
		} {
			err, ok := seq()
			var se *s3.Error
			if !ok || !errors.As(err, &se) || se.Status != 503 {
				t.Errorf("iteration = %v, %v, want a 503 *Error", err, ok)
			}
		}
	})
	t.Run("repeated token", func(t *testing.T) {
		t.Parallel()
		const page = "<ListBucketResult><IsTruncated>true</IsTruncated><NextContinuationToken>same</NextContinuationToken></ListBucketResult>"
		c := stubClient(t, func(*http.Request) (*http.Response, error) { return reply(200, nil, page), nil })
		var last error
		for _, err := range c.List(t.Context(), "") {
			last = err
		}
		if !errors.Is(last, s3.ErrListLoop) {
			t.Errorf("List = %v, want ErrListLoop", last)
		}
	})
	t.Run("bad xml", func(t *testing.T) {
		t.Parallel()
		c := stubClient(t, func(*http.Request) (*http.Response, error) { return reply(200, nil, "<not-closed"), nil })
		for _, err := range c.List(t.Context(), "") {
			if err == nil {
				t.Fatal("no error for malformed listing")
			}
		}
	})
	t.Run("canceled", func(t *testing.T) {
		t.Parallel()
		e := setup(t, true)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		for _, err := range e.c.List(ctx, "") {
			if !errors.Is(err, context.Canceled) {
				t.Errorf("List = %v, want context.Canceled", err)
			}
		}
	})
}

func TestRedirectRefused(t *testing.T) {
	t.Parallel()
	for _, st := range styles {
		for _, status := range []int{301, 307} {
			t.Run(fmt.Sprintf("%s/%d", st.name, status), func(t *testing.T) {
				t.Parallel()
				e := setup(t, st.pathStyle)
				e.srv.Fail(func(*http.Request) int { return status })
				_, _, err := e.c.Get(t.Context(), "k")
				var se *s3.Error
				if !errors.As(err, &se) || se.Status != status {
					t.Fatalf("Get = %v, want an *Error with status %d", err, status)
				}
				if err := e.c.Put(t.Context(), "k", strings.NewReader("x"), 1, nil); !errors.As(err, &se) || se.Status != status {
					t.Errorf("Put = %v, want status %d", err, status)
				}
				if n := e.srv.Requests(); n != 2 {
					t.Errorf("server saw %d requests, want 2 (a followed redirect would add more)", n)
				}
			})
		}
	}
	t.Run("custom http client", func(t *testing.T) {
		t.Parallel()
		hits := 0
		hc := &http.Client{
			Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				hits++
				return reply(302, http.Header{"Location": {"https://elsewhere.example.com/"}}, ""), nil
			}),
			CheckRedirect: func(*http.Request, []*http.Request) error { return nil }, // tries to follow
		}
		c, err := s3.New(baseConfig("https://s3.example.com"), s3.WithHTTPClient(hc))
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := c.Get(t.Context(), "k"); err == nil || hits != 1 {
			t.Errorf("Get = %v after %d requests, want a 302 error after 1", err, hits)
		}
	})
}

func TestNetworkPolicy(t *testing.T) {
	t.Parallel()
	srv := s3test.New(t, accessKey)

	t.Run("loopback literal refused by default", func(t *testing.T) {
		t.Parallel()
		cfg := srv.Config(bucket, true)
		cfg.Policy = nil
		if _, err := s3.New(cfg); !errors.Is(err, netpolicy.ErrBlockedAddress) {
			t.Fatalf("New = %v, want ErrBlockedAddress", err)
		}
	})
	t.Run("host name resolving to loopback refused at connect", func(t *testing.T) {
		t.Parallel()
		cfg := srv.Config(bucket, true)
		cfg.Endpoint = strings.Replace(srv.URL(), "127.0.0.1", "localhost", 1)
		cfg.Policy = nil
		c, err := s3.New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := c.Get(t.Context(), "k"); !errors.Is(err, netpolicy.ErrBlockedAddress) {
			t.Fatalf("Get = %v, want ErrBlockedAddress", err)
		}
		if n := srv.Requests(); n != 0 {
			t.Errorf("a refused address still reached the server (%d requests)", n)
		}
	})
	t.Run("plain http refused by default", func(t *testing.T) {
		t.Parallel()
		cfg := baseConfig("http://s3.example.com")
		if _, err := s3.New(cfg); !errors.Is(err, netpolicy.ErrScheme) {
			t.Fatalf("New = %v, want ErrScheme", err)
		}
		cfg.Policy = &netpolicy.Policy{AllowHTTP: func(string) bool { return true }}
		if _, err := s3.New(cfg); err != nil {
			t.Fatalf("New with AllowHTTP = %v", err)
		}
	})
	t.Run("untrusted certificate refused", func(t *testing.T) {
		t.Parallel()
		cfg := srv.Config(bucket, true)
		cfg.CABundlePEM = nil
		c, err := s3.New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := c.Get(t.Context(), "k"); err == nil {
			t.Fatal("Get succeeded without trusting the server certificate")
		}
	})
	t.Run("policy is not modified", func(t *testing.T) {
		t.Parallel()
		p := &netpolicy.Policy{AllowPrivate: true}
		cfg := srv.Config(bucket, true)
		cfg.Policy = p
		if _, err := s3.New(cfg); err != nil {
			t.Fatal(err)
		}
		if len(p.ExtraRoots) != 0 {
			t.Errorf("New added %d roots to the caller's Policy", len(p.ExtraRoots))
		}
	})
}

func TestNewValidation(t *testing.T) {
	t.Parallel()
	mod := func(f func(*s3.Config)) s3.Config {
		cfg := baseConfig("https://s3.example.com")
		f(&cfg)
		return cfg
	}
	tests := []struct {
		name string
		cfg  s3.Config
		opts []s3.ClientOption
		want error
	}{
		{"valid", mod(func(*s3.Config) {}), nil, nil},
		{"valid with trailing slash", mod(func(c *s3.Config) { c.Endpoint += "/" }), nil, nil},
		{"valid with port and region", mod(func(c *s3.Config) { c.Endpoint += ":9000"; c.Region = "auto" }), nil, nil},
		{"empty endpoint", mod(func(c *s3.Config) { c.Endpoint = "" }), nil, s3.ErrInvalidOption},
		{"endpoint with path", mod(func(c *s3.Config) { c.Endpoint += "/base" }), nil, s3.ErrInvalidOption},
		{"endpoint with query", mod(func(c *s3.Config) { c.Endpoint += "?x=1" }), nil, s3.ErrInvalidOption},
		{"endpoint with user", mod(func(c *s3.Config) { c.Endpoint = "https://u:p@s3.example.com" }), nil, s3.ErrInvalidOption},
		{"endpoint without host", mod(func(c *s3.Config) { c.Endpoint = "https://" }), nil, s3.ErrInvalidOption},
		{"bad scheme", mod(func(c *s3.Config) { c.Endpoint = "ftp://s3.example.com" }), nil, netpolicy.ErrScheme},
		{"short bucket", mod(func(c *s3.Config) { c.Bucket = "ab" }), nil, s3.ErrInvalidOption},
		{"upper-case bucket", mod(func(c *s3.Config) { c.Bucket = "MyBucket" }), nil, s3.ErrInvalidOption},
		{"bucket with edge hyphen", mod(func(c *s3.Config) { c.Bucket = "bucket-" }), nil, s3.ErrInvalidOption},
		{"bucket with edge dot", mod(func(c *s3.Config) { c.Bucket = ".bucket" }), nil, s3.ErrInvalidOption},
		{"bucket with dots path style", mod(func(c *s3.Config) { c.Bucket = "my.bucket-1"; c.PathStyle = true }), nil, nil},
		{"no access key", mod(func(c *s3.Config) { c.AccessKey = "" }), nil, s3.ErrInvalidOption},
		{"no secret key", mod(func(c *s3.Config) { c.SecretKey = redact.Secret[string]{} }), nil, s3.ErrInvalidOption},
		{"garbage CA", mod(func(c *s3.Config) { c.CABundlePEM = []byte("not pem") }), nil, s3.ErrInvalidOption},
		{"broken CA", mod(func(c *s3.Config) {
			c.CABundlePEM = []byte("-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----\n")
		}), nil, s3.ErrInvalidOption},
		{"nil clock", mod(func(*s3.Config) {}), []s3.ClientOption{s3.WithClock(nil)}, s3.ErrInvalidOption},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c, err := s3.New(tt.cfg, tt.opts...)
			if !errors.Is(err, tt.want) {
				t.Fatalf("New = %v, want %v", err, tt.want)
			}
			if (c == nil) != (tt.want != nil) {
				t.Errorf("client = %v for error %v", c, err)
			}
		})
	}
}

func TestSecretNeverInErrors(t *testing.T) {
	t.Parallel()
	const secret = "super-secret-value-12345"
	srv := s3test.New(t, accessKey)
	cfg := srv.Config(bucket, true)
	cfg.SecretKey = redact.NewSecret(secret) // wrong: the server rejects it
	c, err := s3.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = c.Get(t.Context(), "k")
	var se *s3.Error
	if !errors.As(err, &se) || se.Code != "SignatureDoesNotMatch" || se.Status != http.StatusForbidden || se.RequestID == "" {
		t.Fatalf("Get = %v, want SignatureDoesNotMatch with a request ID", err)
	}
	if strings.Contains(fmt.Sprintf("%v %+v %#v", err, cfg, cfg), secret) {
		t.Error("the secret key leaked into formatted output")
	}
}

func TestWithClockAndHeaderTimeout(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var dates []string
	e := setup(t, true,
		s3.WithClock(func() time.Time { return time.Date(2024, 2, 3, 4, 5, 6, 0, time.UTC) }),
		s3.WithHeaderTimeout(5*time.Second),
	)
	e.srv.Fail(func(r *http.Request) int {
		mu.Lock()
		defer mu.Unlock()
		dates = append(dates, r.Header.Get("X-Amz-Date"))
		return 0
	})
	put(t, e.c, "k", "v")
	if _, err := e.c.Stat(t.Context(), "k"); err != nil {
		t.Fatal(err)
	}
	if want := []string{"20240203T040506Z", "20240203T040506Z"}; !slices.Equal(dates, want) {
		t.Errorf("signing dates = %v, want %v", dates, want)
	}
}

func TestConcurrentUse(t *testing.T) {
	t.Parallel()
	e := setup(t, true)
	put(t, e.c, "shared", "payload")
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Go(func() {
			key := fmt.Sprintf("k%d", i)
			put(t, e.c, key, key)
			body, _, err := e.c.Get(t.Context(), key)
			if err != nil {
				t.Errorf("Get %s: %v", key, err)
				return
			}
			if got := read(t, body); got != key {
				t.Errorf("Get %s = %q", key, got)
			}
		})
	}
	wg.Wait()
}

func TestFindingRegressions(t *testing.T) {
	t.Parallel()
	listPage := func(trunc bool, token string) string {
		s := "<ListBucketResult><IsTruncated>" + strconv.FormatBool(trunc) + "</IsTruncated>"
		if token != "" {
			s += "<NextContinuationToken>" + token + "</NextContinuationToken>"
		}
		return s + "<Contents><Key>a</Key><Size>1</Size></Contents></ListBucketResult>"
	}
	t.Run("200 larger than the range is refused", func(t *testing.T) {
		t.Parallel()
		c := stubClient(t, func(*http.Request) (*http.Response, error) { return reply(200, nil, "whole-object"), nil })
		if _, _, err := c.GetRange(t.Context(), "k", 0, 3); !errors.Is(err, s3.ErrRangeNotHonored) {
			t.Fatalf("err = %v, want ErrRangeNotHonored", err)
		}
	})
	t.Run("200 within the range is accepted", func(t *testing.T) {
		t.Parallel()
		c := stubClient(t, func(*http.Request) (*http.Response, error) { return reply(200, nil, "abc"), nil })
		body, n, err := c.GetRange(t.Context(), "k", 0, 10)
		if err != nil || n != 3 {
			t.Fatalf("GetRange = %d, %v", n, err)
		}
		_ = body.Close()
	})
	t.Run("206 starting elsewhere is refused", func(t *testing.T) {
		t.Parallel()
		c := stubClient(t, func(*http.Request) (*http.Response, error) {
			return reply(206, http.Header{"Content-Range": {"bytes 0-2/10"}}, "abc"), nil
		})
		if _, _, err := c.GetRange(t.Context(), "k", 5, 3); !errors.Is(err, s3.ErrRangeNotHonored) {
			t.Fatalf("err = %v, want ErrRangeNotHonored", err)
		}
	})
	t.Run("range end overflow reads to the end", func(t *testing.T) {
		t.Parallel()
		var got string
		c := stubClient(t, func(r *http.Request) (*http.Response, error) {
			got = r.Header.Get("Range")
			return reply(206, nil, "x"), nil
		})
		body, _, err := c.GetRange(t.Context(), "k", 5, math.MaxInt64)
		if err != nil {
			t.Fatal(err)
		}
		_ = body.Close()
		if got != "bytes=5-" {
			t.Errorf("Range = %q, want bytes=5-", got)
		}
	})
	t.Run("alternating tokens end the listing", func(t *testing.T) {
		t.Parallel()
		calls := 0
		c := stubClient(t, func(*http.Request) (*http.Response, error) {
			calls++
			tok := "A"
			if calls%2 == 0 {
				tok = "B"
			}
			return reply(200, nil, listPage(true, tok)), nil
		})
		var last error
		for _, err := range c.List(t.Context(), "") {
			last = err
		}
		if !errors.Is(last, s3.ErrListLoop) || calls > 4 {
			t.Errorf("err = %v after %d calls, want ErrListLoop", last, calls)
		}
	})
	t.Run("truncated without token is an error", func(t *testing.T) {
		t.Parallel()
		c := stubClient(t, func(*http.Request) (*http.Response, error) { return reply(200, nil, listPage(true, "")), nil })
		var last error
		for _, err := range c.List(t.Context(), "") {
			last = err
		}
		if !errors.Is(last, s3.ErrListIncomplete) {
			t.Errorf("err = %v, want ErrListIncomplete", last)
		}
	})
	t.Run("Get reports unknown size as -1", func(t *testing.T) {
		t.Parallel()
		c := stubClient(t, func(*http.Request) (*http.Response, error) {
			r := reply(200, nil, "abc")
			r.ContentLength = -1
			return r, nil
		})
		body, n, err := c.Get(t.Context(), "k")
		if err != nil || n != -1 {
			t.Fatalf("Get = %d, %v", n, err)
		}
		_ = body.Close()
	})
	t.Run("secret does not print", func(t *testing.T) {
		t.Parallel()
		cfg := baseConfig("https://s3.example.com")
		cfg.SecretKey = redact.NewSecret("hunter2-secret")
		c, err := s3.New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if s := fmt.Sprintf("%+v %#v", *c, *c); strings.Contains(s, "hunter2-secret") {
			t.Error("secret key printed in clear")
		}
	})
}

func TestKeyValidation(t *testing.T) {
	t.Parallel()
	tests := []struct {
		key  string
		want bool
	}{
		{"a/b", true},
		{"/lead", true},
		{"a..b", true},
		{"..", false},
		{".", false},
		{"../other/x", false},
		{"a/./b", false},
		{"a/..", false},
		{strings.Repeat("k", 1025), false},
		{strings.Repeat("k", 1024), true},
		{"bad\xff", false},
	}
	c := stubClient(t, func(*http.Request) (*http.Response, error) { return reply(200, nil, ""), nil })
	for _, tt := range tests {
		t.Run(fmt.Sprintf("%.20q", tt.key), func(t *testing.T) {
			t.Parallel()
			_, err := c.Stat(t.Context(), tt.key)
			if got := !errors.Is(err, s3.ErrInvalidOption); got != tt.want {
				t.Errorf("Stat(%.20q) valid = %v, want %v (%v)", tt.key, got, tt.want, err)
			}
		})
	}
}

func TestNewAddressingValidation(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		endpoint  string
		bucket    string
		pathStyle bool
		ok        bool
	}{
		{"dotted bucket virtual", "https://s3.example.com", "my.bucket", false, false},
		{"dotted bucket path", "https://s3.example.com", "my.bucket", true, true},
		{"IPv4 endpoint virtual", "https://192.0.2.1", "mybucket", false, false},
		{"IPv6 endpoint virtual", "https://[2001:db8::1]:9000", "mybucket", false, false},
		{"IP endpoint path", "https://192.0.2.1", "mybucket", true, true},
		{"double dot", "https://s3.example.com", "my..bucket", true, false},
		{"dot hyphen", "https://s3.example.com", "my.-bucket", true, false},
		{"hyphen dot", "https://s3.example.com", "my-.bucket", true, false},
		{"IP-shaped bucket", "https://s3.example.com", "192.168.5.4", true, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cfg := baseConfig(tt.endpoint)
			cfg.Bucket, cfg.PathStyle = tt.bucket, tt.pathStyle
			cfg.Policy = &netpolicy.Policy{AllowPrivate: true}
			_, err := s3.New(cfg)
			if tt.ok && err != nil || !tt.ok && !errors.Is(err, s3.ErrInvalidOption) {
				t.Errorf("New = %v, want ok=%v", err, tt.ok)
			}
		})
	}
}
