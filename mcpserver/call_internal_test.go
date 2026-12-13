package mcpserver

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"unicode/utf8"
)

// FuzzBuildRequest checks that no argument value can leave its place in
// the request: a path argument stays one path segment, a header argument
// stays one header value, and a query argument stays in the query.
func FuzzBuildRequest(f *testing.F) {
	for _, seed := range []string{"n1", "a/b", "..", ".", "", "x?y#z", "{id}", "%2F", "a\r\nX-Evil: 1", "\x00", "日本"} {
		f.Add(seed, seed, seed)
	}
	t := &Tool{
		Name: "t", Class: ClassWrite, Method: http.MethodPost, Path: "/items/{id}/sub", Body: true,
		Params: []Param{{Name: "id", In: InPath}, {Name: "q", In: InQuery}, {Name: "etag", In: InHeader, Header: "If-Match"}},
	}
	f.Fuzz(func(t2 *testing.T, id, q, etag string) {
		if !utf8.ValidString(id) || !utf8.ValidString(q) || !utf8.ValidString(etag) {
			return // JSON arguments are always valid UTF-8
		}
		raw, err := json.Marshal(map[string]any{"id": id, "q": q, "etag": etag, "body": map[string]string{"v": id}})
		if err != nil {
			return
		}
		var a args
		if err := json.Unmarshal(raw, &a); err != nil {
			t2.Fatal(err)
		}
		r, err := buildRequest(t, a)
		if err != nil {
			return
		}
		seg, ok := strings.CutPrefix(r.Path, "/items/")
		if !ok || !strings.HasSuffix(seg, "/sub") {
			t2.Fatalf("path %q lost its shape", r.Path)
		}
		seg = strings.TrimSuffix(seg, "/sub")
		if strings.ContainsAny(seg, "/?#") || seg == "." || seg == ".." || seg == "" {
			t2.Fatalf("path segment %q of %q escapes", seg, id)
		}
		if got, err := url.PathUnescape(seg); err != nil || got != id {
			t2.Fatalf("segment %q unescapes to %q, %v; want %q", seg, got, err, id)
		}
		u, err := url.Parse("http://x" + r.Path + "?" + r.Query.Encode())
		if err != nil {
			t2.Fatalf("URL does not parse: %v", err)
		}
		if got := u.Query().Get("q"); got != q {
			t2.Fatalf("query q = %q, want %q", got, q)
		}
		if v := r.Header.Get("If-Match"); strings.ContainsAny(v, "\r\n\x00") || v != etag {
			t2.Fatalf("header %q from %q", v, etag)
		}
		if len(r.Header) != 3 { // Accept, Content-Type, If-Match
			t2.Fatalf("headers = %v", r.Header)
		}
	})
}

func TestScalar(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, in, want string
		wantErr        bool
	}{
		{"string", `"a b"`, "a b", false},
		{"number", " 12.5 ", "12.5", false},
		{"bool", "true", "true", false},
		{"object compacted", `{ "a" : 1 }`, `{"a":1}`, false},
		{"array compacted", "[ 1, 2 ]", "[1,2]", false},
		{"empty", "", "", true},
		{"bad string", `"abc`, "", true},
		{"bad object", `{"a":`, "", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := scalar(json.RawMessage(tt.in))
			if (err != nil) != tt.wantErr || got != tt.want {
				t.Errorf("scalar(%q) = %q, %v; want %q, error %v", tt.in, got, err, tt.want, tt.wantErr)
			}
		})
	}
}

func TestStatusCode(t *testing.T) {
	t.Parallel()
	tests := map[int]string{
		400: "bad_request", 401: "unauthenticated", 403: "forbidden", 404: "not_found",
		405: "method_not_allowed", 409: "conflict", 410: "gone", 412: "precondition_failed",
		413: "too_large", 422: "invalid", 428: "precondition_required", 429: "rate_limited",
		503: "unavailable", 418: "http_418",
	}
	for status, want := range tests {
		if got := statusCode(status); got != want {
			t.Errorf("statusCode(%d) = %q, want %q", status, got, want)
		}
	}
}
