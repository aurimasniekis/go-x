package humakit_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/humakit"
)

// Problem turns an application error into a huma StatusError: the code picks
// the status, and unclassified errors never leak their message.
func ExampleProblem() {
	p := humakit.Problem(apperr.New(apperr.CodeReauthRequired, "confirm your password"))
	fmt.Println(p.GetStatus(), p.Code, p.Error())

	p = humakit.Problem(errors.New("select failed: connection string secret"))
	fmt.Println(p.GetStatus(), p.Code, p.Error())
	// Output:
	// 401 reauth_required confirm your password
	// 500 internal_error internal error
}

// Install makes huma's own errors, such as request validation, use the same
// problem shape. It changes huma's global NewError, so call it once at
// start-up.
func ExampleInstall() {
	humakit.Install()
	err := huma.NewError(http.StatusUnprocessableEntity, "validation failed",
		&huma.ErrorDetail{Message: "expected length >= 3", Location: "body.name"})
	p := err.(*humakit.ProblemError) //nolint:errcheck // The example shows the type Install produces.
	fmt.Println(p.Code, p.Errors[0].Field)
	// Output: validation_failed body.name
}

// SetExtension adds RFC 9457 extension members, such as a request ID or a
// retry hint, at the top level of the body. Standard member names are
// refused.
func ExampleProblemError_SetExtension() {
	p := humakit.Problem(&apperr.Error{Code: apperr.CodeRateLimited, Message: "slow down"})
	if err := p.SetExtension("request_id", "req-42"); err != nil {
		fmt.Println(err)
	}
	b, _ := json.Marshal(p)
	fmt.Println(string(b))

	fmt.Println(p.SetExtension("status", 200))
	// Output:
	// {"type":"about:blank","title":"Too Many Requests","status":429,"code":"rate_limited","detail":"slow down","request_id":"req-42"}
	// humakit: invalid extension member name: "status"
}

// DocumentExtensions describes extension members in the OpenAPI schema of the
// problem type, from the fields of a struct.
func ExampleDocumentExtensions() {
	humakit.Install()
	api := humago.New(http.NewServeMux(), huma.DefaultConfig("demo", "1.0.0"))

	type problemExtensions struct {
		RequestID         string `json:"request_id" doc:"Identifier to quote in a bug report"`
		RetryAfterSeconds int    `json:"retry_after_seconds" doc:"Wait this long before retrying"`
	}
	if err := humakit.DocumentExtensions[problemExtensions](api); err != nil {
		fmt.Println(err)
	}

	props := api.OpenAPI().Components.Schemas.Map()["ProblemError"].Properties
	fmt.Println(props["request_id"].Type, props["request_id"].Description)
	fmt.Println(props["retry_after_seconds"].Type)
	// Output:
	// string Identifier to quote in a bug report
	// integer
}

// IfMatch compares the request's If-Match header with the resource's current
// ETag: missing is 428, stale is 412. A tag that a compressing proxy made weak
// or gave a coding suffix still matches.
func ExampleIfMatch() {
	current := humakit.ETag(map[string]string{"name": "demo", "rev": "2"})

	fmt.Println(humakit.IfMatch(current, current))
	fmt.Println(humakit.IfMatch("W/"+current, current)) // weakened by a proxy
	fmt.Println(humakit.Problem(humakit.IfMatch(`"old"`, current)).Status)
	fmt.Println(humakit.Problem(humakit.IfMatch("", current)).Status)
	// Output:
	// <nil>
	// <nil>
	// 412
	// 428
}

// TagItems fills the embedded etag field of list items from their version, so
// a client echoes it as If-Match without computing a tag itself.
func ExampleTagItems() {
	type note struct {
		humakit.ETagField
		ID      string `json:"id"`
		Version int64  `json:"version"`
	}
	notes := humakit.TagItems(
		[]note{{ID: "n1", Version: 3}},
		func(n note) any { return n.Version },
	)
	b, _ := json.Marshal(notes[0])
	fmt.Println(string(b))
	fmt.Println(humakit.IfMatch(notes[0].ETag, humakit.ETag(int64(3))))
	// Output:
	// {"etag":"\"4e07408562bedb8b60ce05c1decfe3ad\"","id":"n1","version":3}
	// <nil>
}

// Paginate trims one extra row into the next cursor; DecodeCursor reads it
// back in the next request.
func ExamplePaginate() {
	type item struct{ ID string }
	rows := []item{{"a"}, {"b"}, {"c"}} // fetched with limit+1
	page := humakit.Paginate(rows, 2, func(i item) (string, string) { return "", i.ID })
	fmt.Println(len(page.Items))

	_, id, _ := humakit.DecodeCursor(page.NextCursor)
	fmt.Println(id)
	// Output:
	// 2
	// b
}

// Idempotent runs the function once per key and replays its result for a
// repeat of the same request.
func ExampleIdempotent() {
	store, _ := humakit.NewMemoryIdempotencyStore()
	ix := &humakit.Idempotency{Store: store}
	ctx := context.Background()
	runs := 0
	create := func() (string, error) { runs++; return fmt.Sprintf("order-%d", runs), nil }

	for range 2 {
		id, replayed, _ := humakit.Idempotent(ctx, ix, "user-1:create-order", "retry-key-0001", map[string]int{"qty": 2}, create)
		fmt.Println(id, replayed)
	}
	// Output:
	// order-1 false
	// order-1 true
}

// RequireRules refuses every operation that has no rule, and MissingRules
// lists them at start-up.
func ExampleRequireRules() {
	mux := http.NewServeMux()
	api := humago.New(mux, huma.DefaultConfig("demo", "1.0.0"))
	rules := map[string]string{"list-things": "read"}
	humakit.RequireRules(api, rules, func(huma.Context, string) error { return nil })

	for _, id := range []string{"list-things", "drop-things"} {
		huma.Register(api, huma.Operation{OperationID: id, Method: http.MethodGet, Path: "/" + id},
			func(context.Context, *struct{}) (*struct{}, error) { return &struct{}{}, nil })
	}
	status := func(path string) int {
		req := httptest.NewRequestWithContext(context.Background(), http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec.Code
	}
	fmt.Println(status("/list-things"))
	fmt.Println(status("/drop-things"))
	fmt.Println(humakit.MissingRules(api, rules))
	// Output:
	// 204
	// 403
	// [drop-things]
}

// NewSchemaNamer prefixes schema names with their package so equal type
// names from different packages do not collide.
func ExampleNewSchemaNamer() {
	namer := humakit.NewSchemaNamer()
	fmt.Println(namer(reflect.TypeFor[huma.ErrorDetail](), ""))
	// Output: HumaErrorDetail
}
