package trust

import (
	"bytes"
	"context"
	"net/http"
	"time"
)

// Handler serves the current bundle as PEM with an ETag, for anything that
// polls. It answers GET and HEAD, and 304 to a matching If-None-Match. current
// is called for every request, must be safe for concurrent use and must not be
// nil.
//
// If current fails or returns an empty bundle the answer is 503, without the
// error; wrap current to log it. A client can only rely on the answer if it
// already has a way to trust the server.
func Handler(current func(ctx context.Context) (Bundle, error)) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, http.StatusText(http.StatusMethodNotAllowed), http.StatusMethodNotAllowed)
			return
		}
		b, err := current(r.Context())
		if err != nil || b.Len() == 0 {
			http.Error(w, http.StatusText(http.StatusServiceUnavailable), http.StatusServiceUnavailable)
			return
		}
		h := w.Header()
		h.Set("Content-Type", "application/x-pem-file")
		h.Set("Cache-Control", "no-cache")
		h.Set("ETag", `"`+b.Digest()+`"`)
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(b.PEM()))
	})
}
