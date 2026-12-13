package httpmw_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/httpmw"
)

// Over HTTP/2 the guards apply per read and per write, send no Connection
// header, and leave the stream working.
func TestProgressGuardsOverHTTP2(t *testing.T) {
	t.Parallel()
	var proto int
	h := httpmw.WriteProgress(httpmw.WithWriteIdle(time.Minute))(httpmw.ReadProgress(httpmw.WithReadIdle(time.Minute))(
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			proto = r.ProtoMajor
			b, _ := io.ReadAll(r.Body)
			_ = http.NewResponseController(w).Flush()
			_, _ = w.Write(b)
		})))
	srv := httptest.NewUnstartedServer(h)
	srv.EnableHTTP2 = true
	srv.StartTLS()
	t.Cleanup(srv.Close)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL, strings.NewReader("hello"))
	if err != nil {
		t.Fatal(err)
	}
	res, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	body, err := io.ReadAll(res.Body)
	if err != nil || string(body) != "hello" {
		t.Fatalf("body = %q, err %v", body, err)
	}
	if res.ProtoMajor != 2 || proto != 2 {
		t.Fatalf("protocol = %d (handler %d), want 2", res.ProtoMajor, proto)
	}
	if c := res.Header.Get("Connection"); c != "" {
		t.Errorf("Connection = %q, want none over HTTP/2", c)
	}
}
