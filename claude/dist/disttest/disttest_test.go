package disttest_test

import (
	"io"
	"net/http"
	"testing"

	"github.com/aurimasniekis/go-x/claude/dist/disttest"
)

func get(t *testing.T, srv *disttest.Server, path string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.BaseURL()+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestServerServes(t *testing.T) {
	t.Parallel()
	srv := disttest.New(t)
	srv.Add("2.1.1", disttest.StubBinary("2.1.1"))
	srv.SetPointer("stable", "2.1.1")

	tests := []struct {
		name   string
		path   string
		status int
		body   string
	}{
		{"pointer", "/stable", http.StatusOK, "2.1.1\n"},
		{"unknown pointer", "/beta", http.StatusNotFound, ""},
		{"binary", "/2.1.1/" + disttest.Platform + "/claude", http.StatusOK, string(disttest.StubBinary("2.1.1"))},
		{"binary of another platform", "/2.1.1/darwin-arm64/claude", http.StatusNotFound, ""},
		{"unknown version", "/9.9.9/manifest.json", http.StatusNotFound, ""},
		{"too deep", "/2.1.1/a/b/c", http.StatusNotFound, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			status, body := get(t, srv, tc.path)
			if status != tc.status || (tc.body != "" && body != tc.body) {
				t.Fatalf("GET %s = %d %q, want %d %q", tc.path, status, body, tc.status, tc.body)
			}
		})
	}
	if status, _ := get(t, srv, "/2.1.1/manifest.json"); status != http.StatusOK || len(srv.Manifest("2.1.1")) == 0 {
		t.Fatal("manifest")
	}
}

func TestServerTamperAndHold(t *testing.T) {
	t.Parallel()
	srv := disttest.New(t)
	srv.Add("2.1.1", []byte("good"))
	srv.SetBinary("2.1.1", []byte("evil"))
	srv.SetManifest("2.1.1", []byte("{}"))
	if _, body := get(t, srv, "/2.1.1/"+disttest.Platform+"/claude"); body != "evil" {
		t.Fatalf("binary %q", body)
	}
	if _, body := get(t, srv, "/2.1.1/manifest.json"); body != "{}" {
		t.Fatalf("manifest %q", body)
	}

	srv.Hold("2.1.1")
	done := make(chan string, 1)
	go func() { _, body := get(t, srv, "/2.1.1/"+disttest.Platform+"/claude"); done <- body }()
	srv.Release()
	srv.Release() // idempotent
	if body := <-done; body != "evil" {
		t.Fatalf("held download %q", body)
	}
	srv.Hold() // every version
	srv.Release()
}

func TestManagerCleansUp(t *testing.T) {
	t.Parallel()
	t.Run("inner", func(t *testing.T) {
		t.Parallel()
		srv := disttest.New(t)
		srv.Add("2.1.1", disttest.StubBinary("2.1.1"))
		m := srv.Manager(t, t.TempDir()) // t.TempDir() can only be removed because Manager made the cache writable
		if _, err := m.Ensure(t.Context(), "2.1.1"); err != nil {
			t.Fatal(err)
		}
	})
}

func TestStubBinary(t *testing.T) {
	t.Parallel()
	if got := string(disttest.StubBinary("2.1.1")); got != "#!/bin/sh\necho '2.1.1 (Claude Code)'\n" {
		t.Fatalf("%q", got)
	}
}
