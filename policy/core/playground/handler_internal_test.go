package playground

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The text of an error the handler does not know stays in the process.
func TestUnknownErrorIsHidden(t *testing.T) {
	t.Parallel()
	h, err := New()
	if err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	h.fail(w, errors.New("something private"))
	body := w.Body.String()
	if w.Code != http.StatusInternalServerError || !strings.Contains(body, `"code":"internal"`) || strings.Contains(body, "something") {
		t.Errorf("%d %s", w.Code, body)
	}
}
