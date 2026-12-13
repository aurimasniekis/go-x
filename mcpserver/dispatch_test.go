package mcpserver_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/aurimasniekis/go-x/mcpserver"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestInProcess(t *testing.T) {
	t.Parallel()
	var seen *http.Request
	var seenBody string
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = r
		b, _ := io.ReadAll(r.Body)
		seenBody = string(b)
		switch r.URL.Path {
		case "/v1/silent":
			return // no WriteHeader, no body: 200
		case "/v1/big":
			_, _ = w.Write([]byte("0123456789"))
			_, _ = w.Write([]byte("abc"))
			return
		case "/v1/panic":
			panic("boom")
		}
		w.Header().Set("X-Seen", "yes")
		w.WriteHeader(http.StatusAccepted)
		w.WriteHeader(http.StatusTeapot) // ignored
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	var hooked string
	d := mcpserver.InProcess(h, mcpserver.WithPathPrefix("/v1/"), mcpserver.WithMaxResponseBytes(12),
		mcpserver.WithRequestHook(func(r *http.Request, call mcpserver.Request) {
			hooked = call.Tool
			r.Header.Set("Via", "mcp")
		}))
	ctx := t.Context()

	resp, err := d.Do(ctx, mcpserver.Request{
		Method: http.MethodPost, Path: "/items/a%2Fb", Query: url.Values{"q": {"x y"}},
		Header: http.Header{"Authorization": {"Bearer t"}}, Body: []byte(`{"a":1}`), Tool: "make_item",
	})
	if err != nil {
		t.Fatal(err)
	}
	want := mcpserver.Response{Status: http.StatusAccepted, Header: http.Header{"X-Seen": {"yes"}}, Body: []byte(`{"ok":true}`)}
	if diff := cmp.Diff(want, resp); diff != "" {
		t.Errorf("response (-want +got):\n%s", diff)
	}
	if got := seen.URL.EscapedPath() + "?" + seen.URL.RawQuery; got != "/v1/items/a%2Fb?q=x+y" {
		t.Errorf("URL = %s", got)
	}
	if seen.Host != "mcp.invalid" || seen.RemoteAddr != "" || seen.RequestURI != "/v1/items/a%2Fb?q=x+y" {
		t.Errorf("host %q, remote %q, request URI %q", seen.Host, seen.RemoteAddr, seen.RequestURI)
	}
	if seenBody != `{"a":1}` || seen.Header.Get("Authorization") != "Bearer t" || seen.Header.Get("Via") != "mcp" || hooked != "make_item" {
		t.Errorf("body %q, headers %v, hook saw %q", seenBody, seen.Header, hooked)
	}

	resp, err = d.Do(ctx, mcpserver.Request{Method: http.MethodGet, Path: "/silent"})
	if err != nil || resp.Status != http.StatusOK || len(resp.Body) != 0 || resp.Truncated {
		t.Errorf("silent = %+v, %v", resp, err)
	}
	resp, err = d.Do(ctx, mcpserver.Request{Method: http.MethodGet, Path: "/big"})
	if err != nil || resp.Status != http.StatusOK || resp.Body != nil || !resp.Truncated {
		t.Errorf("big = %+v, %v", resp, err)
	}
	if _, err := d.Do(ctx, mcpserver.Request{Method: http.MethodGet, Path: "/panic"}); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Errorf("panic err = %v", err)
	}
	if _, err := d.Do(ctx, mcpserver.Request{Method: "BAD METHOD", Path: "/"}); err == nil {
		t.Error("an invalid method was dispatched")
	}
}

func TestRemote(t *testing.T) {
	t.Parallel()
	var seen *http.Request
	var seenBody string
	body := `{"id":"1"}`
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		seen = r
		if r.Body != nil {
			b, _ := io.ReadAll(r.Body)
			seenBody = string(b)
		}
		if r.URL.Path == "/api/v2/down" {
			return nil, errors.New("dial tcp: connection refused")
		}
		return &http.Response{
			StatusCode: http.StatusCreated, Header: http.Header{"Location": {"/x/1"}},
			Body: io.NopCloser(strings.NewReader(body)), Request: r,
		}, nil
	})}
	d := mcpserver.Remote("https://api.example.com/api/", client, mcpserver.WithPathPrefix("/v2"),
		mcpserver.WithRequestHook(func(r *http.Request, _ mcpserver.Request) { r.Header.Set("Authorization", "Bearer fixed") }))
	resp, err := d.Do(t.Context(), mcpserver.Request{
		Method: http.MethodPut, Path: "/x/a%20b", Query: url.Values{"n": {"1", "2"}},
		Header: http.Header{"If-Match": {"*"}}, Body: []byte(`{"v":1}`),
	})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Status != http.StatusCreated || string(resp.Body) != body || resp.Header.Get("Location") != "/x/1" {
		t.Errorf("response = %+v", resp)
	}
	if got := seen.URL.String(); got != "https://api.example.com/api/v2/x/a%20b?n=1&n=2" {
		t.Errorf("URL = %s", got)
	}
	if seen.Method != http.MethodPut || seenBody != `{"v":1}` || seen.Header.Get("If-Match") != "*" || seen.Header.Get("Authorization") != "Bearer fixed" {
		t.Errorf("request %s %q %v", seen.Method, seenBody, seen.Header)
	}

	small := mcpserver.Remote("https://api.example.com/api/v2", client, mcpserver.WithMaxResponseBytes(4))
	resp, err = small.Do(t.Context(), mcpserver.Request{Method: http.MethodGet, Path: "/x"})
	if err != nil || !resp.Truncated || resp.Body != nil || resp.Status != http.StatusCreated {
		t.Errorf("truncated = %+v, %v", resp, err)
	}

	_, err = d.Do(t.Context(), mcpserver.Request{Method: http.MethodGet, Path: "/down"})
	if err == nil || !strings.Contains(err.Error(), "could not be completed") {
		t.Errorf("down err = %v", err)
	}
	if _, err := d.Do(t.Context(), mcpserver.Request{Method: "BAD METHOD", Path: "/"}); err == nil {
		t.Error("an invalid method was sent")
	}
}

func TestRemoteDoesNotFollowRedirects(t *testing.T) {
	t.Parallel()
	var hosts []string
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		hosts = append(hosts, r.URL.Host+" "+r.Header.Get("X-Api-Key"))
		return &http.Response{
			StatusCode: http.StatusFound, Header: http.Header{"Location": {"https://other.example.net/x"}},
			Body: io.NopCloser(strings.NewReader("")), Request: r,
		}, nil
	})}
	d := mcpserver.Remote("https://app.example.com", client,
		mcpserver.WithRequestHook(func(r *http.Request, _ mcpserver.Request) { r.Header.Set("X-Api-Key", "secret") }))
	resp, err := d.Do(t.Context(), mcpserver.Request{Method: http.MethodGet, Path: "/x"})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Status != http.StatusFound || resp.Header.Get("Location") == "" {
		t.Errorf("response = %+v, want the 302 returned as is", resp)
	}
	if len(hosts) != 1 || !strings.HasPrefix(hosts[0], "app.example.com") {
		t.Errorf("requests = %v, want one, to the base host only", hosts)
	}
	if client.CheckRedirect != nil {
		t.Error("the caller's client was modified")
	}
}

func TestRemoteReadError(t *testing.T) {
	t.Parallel()
	client := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(io.MultiReader(bytes.NewReader([]byte("{")), errReader{})), Request: r}, nil
	})}
	_, err := mcpserver.Remote("https://api.example.com", client).Do(context.Background(), mcpserver.Request{Method: http.MethodGet, Path: "/"})
	if err == nil || !strings.Contains(err.Error(), "read response") {
		t.Errorf("err = %v", err)
	}
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("reset") }
