package kube_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/workload/kubernetes/internal/kube"
)

func client(t *testing.T, h http.HandlerFunc) *kube.Client {
	t.Helper()
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	c, err := kube.New(s.URL+"/", nil, 10*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestNew(t *testing.T) {
	t.Parallel()
	for _, base := range []string{"", "cluster:6443", "ftp://cluster", "https://", "https://u:p@cluster", "https://cluster?a=1", "https://cluster#x", "://"} {
		if _, err := kube.New(base, nil, time.Second); !errors.Is(err, kube.ErrInvalidURL) {
			t.Errorf("New(%q) = %v", base, err)
		}
	}
}

func TestErrors(t *testing.T) {
	t.Parallel()
	c := client(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/exists":
			w.WriteHeader(http.StatusConflict)
			_, _ = io.WriteString(w, `{"reason":"AlreadyExists","message":"there"}`)
		case "/conflict":
			w.WriteHeader(http.StatusConflict)
			_, _ = io.WriteString(w, `{"reason":"Conflict","message":"changed"}`)
		case "/forbidden":
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, "no\nforged line "+strings.Repeat("a", 1000))
		case "/redirect":
			http.Redirect(w, r, "/exists", http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	})
	tests := []struct {
		path                                  string
		notFound, conflict, exists, forbidden bool
	}{
		{path: "/exists", conflict: true, exists: true},
		{path: "/conflict", conflict: true},
		{path: "/forbidden", forbidden: true},
		{path: "/missing", notFound: true},
		{path: "/redirect"},
	}
	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			t.Parallel()
			err := c.Get(t.Context(), tt.path, nil)
			if err == nil {
				t.Fatal("no error")
			}
			got := []bool{kube.IsNotFound(err), kube.IsConflict(err), kube.IsExists(err), kube.IsForbidden(err)}
			want := []bool{tt.notFound, tt.conflict, tt.exists, tt.forbidden}
			if !slices.Equal(got, want) {
				t.Errorf("%v: got %v, want %v", err, got, want)
			}
			if strings.Contains(err.Error(), "\n") || len(err.Error()) > 500 {
				t.Errorf("the text of the server is not cleaned: %q", err)
			}
		})
	}
}

func TestDelete(t *testing.T) {
	t.Parallel()
	bodies := make(chan string, 2)
	c := client(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		bodies <- string(body)
		http.NotFound(w, r)
	})
	if err := c.Delete(t.Context(), "/x", "uid-1", 0); err != nil {
		t.Fatalf("an object that is gone = %v", err)
	}
	if b := <-bodies; !strings.Contains(b, `"preconditions":{"uid":"uid-1"}`) || !strings.Contains(b, `"gracePeriodSeconds":0`) {
		t.Errorf("body = %s", b)
	}
	if err := c.Delete(t.Context(), "/x", "", -1); err != nil {
		t.Fatal(err)
	}
	if b := <-bodies; strings.Contains(b, "preconditions") || strings.Contains(b, "gracePeriodSeconds") {
		t.Errorf("body = %s", b)
	}
}

func TestList(t *testing.T) {
	t.Parallel()
	c := client(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		switch {
		case r.URL.Path == "/endless":
			_, _ = io.WriteString(w, `{"metadata":{"continue":"again"},"items":[]}`)
		case r.URL.Path == "/large":
			_, _ = w.Write(bytes.Repeat([]byte(" "), 9<<20))
		case r.URL.Path == "/broken":
			_, _ = io.WriteString(w, `{"items":[1]}`)
		case q.Get("labelSelector") != "a=b":
			w.WriteHeader(http.StatusBadRequest)
		case q.Get("continue") == "":
			_, _ = io.WriteString(w, `{"metadata":{"continue":"two"},"items":[{"n":1}]}`)
		default:
			_, _ = io.WriteString(w, `{"items":[{"n":2}]}`)
		}
	})
	type item struct{ N int }
	got, err := kube.List[item](t.Context(), c, "/items", "a=b")
	if err != nil || !slices.Equal(got, []item{{1}, {2}}) {
		t.Errorf("List = %v, %v", got, err)
	}
	for _, path := range []string{"/endless", "/large"} {
		if _, err := kube.List[item](t.Context(), c, path, ""); !errors.Is(err, kube.ErrTooLarge) {
			t.Errorf("List(%s) = %v", path, err)
		}
	}
	if _, err := kube.List[item](t.Context(), c, "/broken", ""); err == nil {
		t.Error("a malformed item passed")
	}
}

func TestRaw(t *testing.T) {
	t.Parallel()
	c := client(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "0123456789") })
	var out bytes.Buffer
	if err := c.Raw(t.Context(), "/log", nil, &out, 4); err != nil || out.String() != "0123" {
		t.Errorf("Raw = %q, %v", out.String(), err)
	}
}

// TestWatch goes through what ends a watch: each time the caller is told that
// something may have changed.
func TestWatch(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var versions []string
	lists, watches := 0, 0
	c := client(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		if r.URL.Query().Get("watch") == "" {
			lists++
			_ = json.NewEncoder(w).Encode(map[string]any{"metadata": map[string]string{"resourceVersion": "10"}})
			return
		}
		watches++
		versions = append(versions, r.URL.Query().Get("resourceVersion"))
		switch watches {
		case 1: // an event, a bookmark, and the server ends the stream
			_, _ = io.WriteString(w, `{"type":"MODIFIED","object":{"metadata":{"resourceVersion":"11"}}}`+"\n"+
				`{"type":"BOOKMARK","object":{"metadata":{"resourceVersion":"12"}}}`)
		case 2: // too old, as an event
			_, _ = io.WriteString(w, `{"type":"ERROR","object":{"code":410}}`)
		case 3: // too old, as a status
			w.WriteHeader(http.StatusGone)
		default:
			w.WriteHeader(http.StatusInternalServerError)
		}
	})
	changes := 0
	err := c.Watch(t.Context(), "/pods", nil, func() { changes++ }, func(context.Context) bool { return true })
	var answer *kube.APIError
	if !errors.As(err, &answer) || answer.Status != http.StatusInternalServerError {
		t.Fatalf("Watch = %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	// The second watch continues at the bookmark; each new start is a list.
	if want := []string{"10", "12", "10", "10", "10", "10"}; !slices.Equal(versions, want) {
		t.Errorf("versions = %v, want %v", versions, want)
	}
	// Five lists and one event.
	if lists != 5 || changes != 6 {
		t.Errorf("lists = %d, changes = %d", lists, changes)
	}
}

func TestWatchEnds(t *testing.T) {
	t.Parallel()
	c := client(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, `{}`) })
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	err := c.Watch(ctx, "/pods", nil, func() {}, func(context.Context) bool {
		cancel()
		return false
	})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("Watch = %v", err)
	}
}
