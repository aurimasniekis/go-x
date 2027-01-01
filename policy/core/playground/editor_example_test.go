package playground_test

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"

	"github.com/aurimasniekis/go-x/policy/core/playground"
)

// A refused request says where each problem is, for an editor to mark.
func ExampleHandler_problems() {
	handler, err := playground.New()
	if err != nil {
		log.Fatal(err)
	}
	body := `{"dynamic": true, "set": {"layers": [{"name": "main", "mode": "grant", "policies": [
  "apiVersion: policy/v1\nid: access\nrules:\n- id: admins\n  when: nope()\n  result: {effect: allow}\n"
 ]}]}}`
	r := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/validate", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	_, problems, _ := strings.Cut(w.Body.String(), `"problems":`)
	fmt.Println(w.Code, strings.TrimSuffix(problems, "}"))
	// Output:
	// 422 [{"document":"/set/layers/0/policies/0","layer":"main","policy":"access","rule":"admins","path":"/rules/0/when","line":5,"column":9,"message":"function nope is not available"}]
}
