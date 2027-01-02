package gateway

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

type deadlineRecorder struct {
	*httptest.ResponseRecorder
	reads int
}

func (r *deadlineRecorder) SetReadDeadline(time.Time) error { r.reads++; return nil }

// A cut of an ended flow that has not run yet is carried out before a refusal,
// and reads that were failed end the connection, also of a response that
// starts.
func TestAConnectionWhoseReadsFailed(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name      string
		ended     bool
		http1     bool
		read      bool
		reads     int
		header    string
		keepAsSet bool
	}{
		{name: "pending cut, body unread", ended: true, http1: true, reads: 1, header: "close"},
		{name: "pending cut, body read", ended: true, http1: true, read: true, keepAsSet: true},
		{name: "pending cut over HTTP/2", ended: true, reads: 1},
		{name: "no cut, body unread", http1: true},
		{name: "no cut, body read", http1: true, read: true, keepAsSet: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			w := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
			c := &clientConn{rc: http.NewResponseController(w), http1: tt.http1, bodyRead: func() bool { return tt.read }}
			ref := refuseUpstream()
			c.refusing(tt.ended, w, ref)
			if w.reads != tt.reads || w.Header().Get("Connection") != tt.header || ref.keepDeadline != tt.keepAsSet {
				t.Errorf("%d deadlines, Connection %q, keep %t", w.reads, w.Header().Get("Connection"), ref.keepDeadline)
			}
		})
	}
	t.Run("a response that starts", func(t *testing.T) {
		t.Parallel()
		w := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
		c := &clientConn{rc: http.NewResponseController(w), http1: true, bodyRead: func() bool { return true }}
		c.failReads()
		c.streaming(w.Header())
		if got := w.Header().Get("Connection"); got != "close" {
			t.Errorf("Connection %q", got)
		}
	})
}
