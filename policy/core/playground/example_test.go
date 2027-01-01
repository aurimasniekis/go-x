package playground_test

import (
	"context"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"

	"github.com/aurimasniekis/go-x/policy/core"
	"github.com/aurimasniekis/go-x/policy/core/playground"
)

// Mount the handler behind the application's own authentication and declare the
// obligation types its policies use.
func ExampleNew() {
	handler, err := playground.New(playground.WithObligationType("log", nil, policy.Repeat))
	if err != nil {
		log.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle("/playground/", http.StripPrefix("/playground", handler))

	body := `{"dynamic": true, "input": {"role": "admin"},
 "set": {"layers": [{"name": "main", "mode": "grant", "policies": [
  "apiVersion: policy/v1\nid: access\nrules: [{id: admins, when: role == 'admin', result: {effect: allow}}]"
 ]}]}}`
	r := httptest.NewRequestWithContext(context.Background(), http.MethodPost, "/playground/evaluate", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	fmt.Println(w.Code, strings.Contains(w.Body.String(), `"effect":"allow"`))
	// Output:
	// 200 true
}
