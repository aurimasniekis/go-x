package s3test_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/s3/s3test"
)

func TestServerRejectsBadRequests(t *testing.T) {
	t.Parallel()
	srv := s3test.New(t, "AKIATEST")
	srv.SetObject("bucket-one", "k", []byte("v"))
	hc := srv.HTTPClient()
	tests := []struct {
		name   string
		method string
		url    string
		auth   string
		want   int
	}{
		{"unsigned", http.MethodGet, srv.URL() + "/bucket-one/k", "", 403},
		{
			"wrong key", http.MethodGet, srv.URL() + "/bucket-one/k",
			"AWS4-HMAC-SHA256 Credential=OTHER/20240102/r/s3/aws4_request, SignedHeaders=host, Signature=00", 403,
		},
		{
			"bad signature", http.MethodGet, srv.URL() + "/bucket-one/k",
			"AWS4-HMAC-SHA256 Credential=AKIATEST/20240102/r/s3/aws4_request, SignedHeaders=host, Signature=00", 403,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			req, err := http.NewRequestWithContext(t.Context(), tt.method, tt.url, strings.NewReader(""))
			if err != nil {
				t.Fatal(err)
			}
			if tt.auth != "" {
				req.Header.Set("Authorization", tt.auth)
				req.Header.Set("X-Amz-Date", "20240102T030405Z")
				req.Header.Set("X-Amz-Content-Sha256", "UNSIGNED-PAYLOAD")
			}
			resp, err := hc.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			if resp.StatusCode != tt.want {
				t.Errorf("status = %d, want %d", resp.StatusCode, tt.want)
			}
		})
	}
}

func TestServerAccessors(t *testing.T) {
	t.Parallel()
	srv := s3test.New(t, "AKIATEST")
	if srv.AccessKey() != "AKIATEST" || len(srv.CAPEM()) == 0 || !strings.Contains(srv.VirtualURL(), s3test.Domain) {
		t.Error("accessors returned unexpected values")
	}
	srv.PageSize(0) // resets to the default
	srv.SetObject("b-1", "x", []byte("1"))
	if got, ok := srv.Object("b-1", "x"); !ok || string(got) != "1" {
		t.Errorf("Object = %q, %v", got, ok)
	}
	if _, ok := srv.Object("b-1", "missing"); ok {
		t.Error("Object found a missing key")
	}
}
