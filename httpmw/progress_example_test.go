package httpmw_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/httpmw"
)

// WriteProgress gives every response write an idle deadline: a client that
// stops reading is cut off after the idle time, while a slow one that keeps
// reading is never limited. It bounds progress, not total time, so downloads
// and event streams need no special casing. Here the guard sits in front of a
// handler on a recorder, which has no connection and so no deadlines; in a
// real server the write fails with a timeout when the client stalls.
func ExampleWriteProgress() {
	guard := httpmw.WriteProgress(
		httpmw.WithWriteIdle(20*time.Second), // each piece must reach the client in 20 s
		httpmw.WithWriteChunk(16<<10),        // pieces of at most 16 KiB
	)
	handler := guard(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, err := io.WriteString(w, "a large report")
		fmt.Println("write error:", err)
	}))

	w := httptest.NewRecorder()
	handler.ServeHTTP(w, httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/report", nil))
	fmt.Println(w.Code, w.Body)
	// Output:
	// write error: <nil>
	// 200 a large report
}

// ReadProgress gives every read of the request body an idle deadline, so a
// client that declares a body and stops sending is cut off, and marks the
// response Connection: close when the handler answered without reading the
// body.
func ExampleReadProgress() {
	guard := httpmw.ReadProgress(httpmw.WithReadIdle(10 * time.Second))
	handler := guard(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("deny") != "" {
			http.Error(w, "forbidden", http.StatusForbidden) // body left unread
			return
		}
		b, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "slow client", http.StatusRequestTimeout)
			return
		}
		_, _ = fmt.Fprintf(w, "got %d bytes", len(b))
	}))

	for _, target := range []string{"/upload", "/upload?deny=1"} {
		w := httptest.NewRecorder()
		r := httptest.NewRequestWithContext(context.Background(), http.MethodPost, target, strings.NewReader("payload"))
		handler.ServeHTTP(w, r)
		fmt.Printf("%d %q close=%v\n", w.Code, strings.TrimSpace(w.Body.String()), w.Header().Get("Connection") == "close")
	}
	// Output:
	// 200 "got 7 bytes" close=false
	// 403 "forbidden" close=true
}
