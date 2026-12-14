package s3

import (
	"net/http"
	"net/url"
	"testing"
	"time"
)

// Test vectors from "Signature Calculations for the Authorization Header"
// in the Amazon S3 API reference (example credentials).
const (
	vecAccess = "AKIAIOSFODNN7EXAMPLE"                     //nolint:gosec // published AWS documentation example
	vecSecret = "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY" //nolint:gosec // published AWS documentation example
)

func TestSignVectors(t *testing.T) {
	t.Parallel()
	now := time.Date(2013, 5, 24, 0, 0, 0, 0, time.UTC)
	tests := []struct {
		name    string
		method  string
		url     string
		headers map[string]string
		payload string
		wantSig string
		wantHdr string
	}{
		{
			name:    "get object with range",
			method:  http.MethodGet,
			url:     "https://examplebucket.s3.amazonaws.com/test.txt",
			headers: map[string]string{"Range": "bytes=0-9"},
			payload: emptySHA256,
			wantHdr: "host;range;x-amz-content-sha256;x-amz-date",
			wantSig: "f0e8bdb87c964420e857bd35b5d6ed310bd44f0170aba48dd91039c6036bdb41",
		},
		{
			name:   "put object",
			method: http.MethodPut,
			url:    "https://examplebucket.s3.amazonaws.com/test%24file.text",
			headers: map[string]string{
				"Date":                "Fri, 24 May 2013 00:00:00 GMT",
				"X-Amz-Storage-Class": "REDUCED_REDUNDANCY",
			},
			payload: "44ce7dd67c959e0d3524ffac1771dfbba87d2b6b4b4e99e42034a8b803f8b072",
			wantHdr: "date;host;x-amz-content-sha256;x-amz-date;x-amz-storage-class",
			wantSig: "98ad721746da40c64f1a55b78f14c238d841ea1380cd77a1b5971af0ece108bd",
		},
		{
			name:    "get bucket lifecycle",
			method:  http.MethodGet,
			url:     "https://examplebucket.s3.amazonaws.com/?lifecycle",
			payload: emptySHA256,
			wantHdr: "host;x-amz-content-sha256;x-amz-date",
			wantSig: "fea454ca298b7da1c68078a5d1bdbfbbe0d65c699e0f91ac7a200a0136783543",
		},
		{
			name:    "list objects",
			method:  http.MethodGet,
			url:     "https://examplebucket.s3.amazonaws.com/?max-keys=2&prefix=J",
			payload: emptySHA256,
			wantHdr: "host;x-amz-content-sha256;x-amz-date",
			wantSig: "34b48302e7b5fa45bde8084f4b7868a86f0a534bc59db6670ed5711ef69dc6f7",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			req, err := http.NewRequestWithContext(t.Context(), tt.method, tt.url, nil)
			if err != nil {
				t.Fatal(err)
			}
			for k, v := range tt.headers {
				req.Header.Set(k, v)
			}
			sign(req, tt.payload, vecAccess, vecSecret, "us-east-1", now)
			want := "AWS4-HMAC-SHA256 Credential=" + vecAccess + "/20130524/us-east-1/s3/aws4_request, SignedHeaders=" +
				tt.wantHdr + ", Signature=" + tt.wantSig
			if got := req.Header.Get("Authorization"); got != want {
				t.Fatalf("Authorization =\n%s\nwant\n%s", got, want)
			}
		})
	}
}

func TestUriEncode(t *testing.T) {
	t.Parallel()
	tests := []struct {
		in        string
		keepSlash bool
		want      string
	}{
		{"a b/c", true, "a%20b/c"},
		{"a b/c", false, "a%20b%2Fc"},
		{"AZaz09-_.~", false, "AZaz09-_.~"},
		{"é+=", true, "%C3%A9%2B%3D"},
	}
	for _, tt := range tests {
		if got := uriEncode(tt.in, tt.keepSlash); got != tt.want {
			t.Errorf("uriEncode(%q, %v) = %q, want %q", tt.in, tt.keepSlash, got, tt.want)
		}
	}
}

func TestCanonicalQueryOrder(t *testing.T) {
	t.Parallel()
	q := url.Values{"a/b": {"2", "1"}, "a-b": {"x"}, "a": {"/", "-"}}
	// Sorted by encoded name, then encoded value: "%" (0x25) sorts before "-" (0x2D).
	want := "a=%2F&a=-&a%2Fb=1&a%2Fb=2&a-b=x"
	if got := canonicalQuery(q); got != want {
		t.Errorf("canonicalQuery = %q, want %q", got, want)
	}
}
