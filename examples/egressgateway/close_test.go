package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// slowPage starts a node whose page has a request that runs on in do, and
// returns once that request is inside.
func slowPage(t *testing.T, pages time.Duration, do func(*http.Request)) (*Node, *logs) {
	t.Helper()
	entered := make(chan struct{})
	n, l := start(t, func(c *Config) {
		c.times.pages = pages
		c.wrapPage = func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/slow" {
					next.ServeHTTP(w, r)
					return
				}
				close(entered)
				do(r)
			})
		}
	})
	req, err := http.NewRequestWithContext(timeout(t), http.MethodGet, n.pageURL+"/slow", http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	client := pageClient(t)
	answered := make(chan struct{})
	go func() {
		defer close(answered)
		// Close cuts the connection: the error is expected.
		if resp, err := client.Do(req); err == nil {
			_ = resp.Body.Close()
		}
	}()
	t.Cleanup(func() { <-answered })
	select {
	case <-entered:
	case <-timeout(t).Done():
		t.Fatal("the request did not arrive")
	}
	return n, l
}

func TestCloseWaitsForPageRequests(t *testing.T) {
	t.Parallel()
	var node atomic.Pointer[Node]
	var stateWasThere atomic.Bool
	n, _ := slowPage(t, 0, func(r *http.Request) {
		// Close has cut the connection. The handler is not done with that.
		<-r.Context().Done()
		<-time.After(200 * time.Millisecond)
		_, err := os.Stat(node.Load().dir)
		stateWasThere.Store(err == nil)
	})
	node.Store(n)
	n.Close()
	if !stateWasThere.Load() {
		t.Fatal("Close did not wait for the request, or removed the state under it")
	}
}

func TestCloseDoesNotWaitForever(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	n, l := slowPage(t, 50*time.Millisecond, func(*http.Request) { <-release })
	// Before the cleanup that waits for the client.
	t.Cleanup(func() { close(release) })
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		n.Close()
	}()
	select {
	case <-closed:
	case <-timeout(t).Done():
		t.Fatal("Close waits for a request that does not end")
	}
	if !strings.Contains(l.String(), "page requests are still running") {
		t.Errorf("not logged:\n%s", l)
	}
}

func TestRequestsAfterTheWaitAreRefused(t *testing.T) {
	t.Parallel()
	var q requests
	h := q.track(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("served") }))
	if !q.wait(time.Minute) {
		t.Fatal("nothing runs, and the wait timed out")
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/", http.NoBody))
	if w.Code != http.StatusServiceUnavailable {
		t.Errorf("status %d", w.Code)
	}
}
