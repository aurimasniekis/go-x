package jevtest_test

import (
	"bytes"
	"net/http"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/llm/jev"
	"github.com/aurimasniekis/go-x/llm/jev/jevtest"
)

func post(t *testing.T, s *jevtest.Server, key, body string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, s.URL+"/v1/systemone", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+key)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var b bytes.Buffer
	_, _ = b.ReadFrom(resp.Body)
	return resp.StatusCode, b.String()
}

func TestServer(t *testing.T) {
	t.Parallel()
	const good = `{"model":"m","state":"x","questions":{"q":{"type":"noul"},"c":{"type":"choice","criteria":{"b":"","a":""}},"s":{"type":"score","criteria":["l","h"]},"z":{"type":"box"}}}`
	tests := []struct {
		name   string
		key    string
		body   string
		status int
		has    string
	}{
		{"unauthorized", "nope", good, 401, "Invalid API key"},
		{"invalid body", jevtest.APIKey, "{", 422, "Field required"},
		{"no questions", jevtest.APIKey, `{"model":"m","state":"x","questions":{}}`, 422, "missing"},
		{"uniform answers", jevtest.APIKey, good, 200, `"choice":"a"`},
		{"unknown type is echoed", jevtest.APIKey, good, 200, `"type":"box"`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := jevtest.NewServer(t, jevtest.WithAPIKey(jevtest.APIKey))
			status, body := post(t, s, tc.key, tc.body)
			if status != tc.status || !strings.Contains(body, tc.has) {
				t.Errorf("status %d body %s, want %d containing %q", status, body, tc.status, tc.has)
			}
		})
	}
}

func TestReplyBodies(t *testing.T) {
	t.Parallel()
	for name, body := range map[string]any{"bytes": []byte("b"), "raw string": "b", "nil": nil} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := jevtest.NewServer(t)
			s.Enqueue(jevtest.Reply{Status: http.StatusAccepted, Body: body})
			status, got := post(t, s, jevtest.APIKey, `{"model":"m","state":"x","questions":{"q":{"type":"noul"}}}`)
			want := "b"
			if body == nil {
				want = ""
			}
			if status != http.StatusAccepted || got != want {
				t.Errorf("status %d body %q", status, got)
			}
		})
	}
}

func TestRun(t *testing.T) {
	t.Parallel()
	jevtest.Run(t, func(t *testing.T, s *jevtest.Server) *jev.Client {
		t.Helper()
		c, err := jev.New(jevtest.APIKey, jev.WithBaseURL(s.URL), jev.WithMaxAttempts(1))
		if err != nil {
			t.Fatal(err)
		}
		return c
	})
}
