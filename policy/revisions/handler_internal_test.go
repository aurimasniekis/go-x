package revisions

import (
	"net/http"
	"net/http/httptest"
	"testing"

	_ "modernc.org/sqlite" // the SQLite driver sqlitedb opens by default

	"github.com/aurimasniekis/go-x/sqlitedb/sqlitetest"
)

// A request ends its subscription to wake-ups with it, whatever its name.
func TestHandlerUnsubscribes(t *testing.T) {
	t.Parallel()
	db := sqlitetest.Open(t, sqlitetest.Exempt("revisions.install"))
	if err := Install(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	s, err := New(db)
	if err != nil {
		t.Fatal(err)
	}
	h := Handler(s, func(*http.Request) (string, error) { return "a", nil })
	for _, name := range []string{"rules", "other"} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/?name="+name, nil))
		if w.Code != http.StatusNotFound {
			t.Fatalf("status %d", w.Code)
		}
	}
	s.waiters.mu.Lock()
	defer s.waiters.mu.Unlock()
	if len(s.waiters.subs) != 0 {
		t.Fatalf("%d names still subscribed", len(s.waiters.subs))
	}
}
