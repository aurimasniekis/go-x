package mcpserver_test

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/aurimasniekis/go-x/mcpserver"
)

// newNotesServer serves the fixture tools over the fake API in process.
func newNotesServer(t *testing.T, api *notesAPI, opts ...mcpserver.Option) *mcpserver.Server {
	t.Helper()
	opts = append([]mcpserver.Option{mcpserver.WithCredentials(fixedToken)}, opts...)
	s, err := mcpserver.New(&mcp.Implementation{Name: "notes", Version: "v1"}, notesTools(t),
		mcpserver.InProcess(api.Handler(), mcpserver.WithPathPrefix("/api")), opts...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return s
}

func call(t *testing.T, cs *mcp.ClientSession, name string, args any) *mcp.CallToolResult {
	t.Helper()
	res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("CallTool %s: %v", name, err)
	}
	return res
}

func TestToolsListGolden(t *testing.T) {
	t.Parallel()
	cs := connect(t, newNotesServer(t, newNotesAPI()).MCP())
	res, err := cs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	got, err := json.MarshalIndent(res.Tools, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "tools_list.golden.json", append(got, '\n'))
}

func TestMarkdownGolden(t *testing.T) {
	t.Parallel()
	s := newNotesServer(t, newNotesAPI(), mcpserver.WithResource(mcpserver.Resource{
		URI: "notes://me", Name: "me", Title: "Who you are", Description: "The user the token | acts as.", Path: "/me",
	}))
	golden(t, "tools.golden.md", []byte(s.Markdown()))
}

func TestCallTool(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		tool    string
		args    any
		isError bool
		want    map[string]any // a subset of the structured content
		text    string         // a substring of the text content
	}{
		{
			name: "read", tool: "get_note", args: map[string]any{"id": "n1"},
			want: map[string]any{"id": "n1", "title": "first"},
		},
		{
			name: "query array and number", tool: "list_notes", args: map[string]any{"tag": []string{"a", "b"}, "limit": 10},
			want: map[string]any{"tags": []any{"a", "b"}, "limit": "10"},
		},
		{
			name: "create", tool: "create_note", args: map[string]any{"body": map[string]any{"title": "new"}},
			want: map[string]any{"id": "n2", "title": "new", "rev": float64(1)},
		},
		{
			name: "problem details", tool: "get_note", args: map[string]any{"id": "nope"}, isError: true,
			want: map[string]any{"error": map[string]any{
				"code": "not_found", "message": "no note nope", "status": float64(404),
				"details": map[string]any{"type": "about:blank", "title": "Not Found", "status": float64(404), "detail": "no note nope"},
			}},
		},
		{
			name: "error envelope and retry after", tool: "update_note", args: map[string]any{"id": "n1", "if_match": "\"9\"", "body": map[string]any{"title": "x"}}, isError: true,
			want: map[string]any{"error": map[string]any{
				"code": "stale", "message": "the note changed since you read it (retry after 0 seconds)",
				"status": float64(412), "retry_after": float64(0),
				"details": map[string]any{"error": map[string]any{"code": "stale", "message": "the note changed since you read it"}},
			}},
		},
		{
			name: "schema minLength", tool: "create_note", args: map[string]any{"body": map[string]any{"title": "", "text": "t"}}, isError: true,
			want: map[string]any{"error": map[string]any{"code": "invalid_arguments"}},
		},
		{
			name: "schema refusal", tool: "get_note", args: map[string]any{"id": "n1", "extra": true}, isError: true,
			want: map[string]any{"error": map[string]any{"code": "invalid_arguments"}},
		},
		{
			name: "missing required", tool: "get_note", args: map[string]any{}, isError: true,
			want: map[string]any{"error": map[string]any{"code": "invalid_arguments"}},
		},
		{
			name: "dot path", tool: "get_note", args: map[string]any{"id": ".."}, isError: true,
			want: map[string]any{"error": map[string]any{"code": "invalid_arguments"}}, text: "must not be empty",
		},
		{name: "no content", tool: "delete_note", args: map[string]any{"id": "n1"}, text: "Done (HTTP 204, no content)."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cs := connect(t, newNotesServer(t, newNotesAPI()).MCP())
			res := call(t, cs, tt.tool, tt.args)
			if res.IsError != tt.isError {
				t.Fatalf("isError = %v, want %v: %v", res.IsError, tt.isError, textOf(res))
			}
			if tt.want != nil {
				got := structured(t, res)
				if diff := cmp.Diff(tt.want, got, subset(tt.want)); diff != "" {
					t.Errorf("structured content (-want +got):\n%s", diff)
				}
			}
			if !strings.Contains(textOf(res), tt.text) {
				t.Errorf("text %q does not contain %q", textOf(res), tt.text)
			}
		})
	}
}

// subset ignores map keys of got that want does not have.
func subset(want map[string]any) cmp.Option {
	_ = want
	return cmp.FilterPath(func(p cmp.Path) bool {
		mi, ok := p.Last().(cmp.MapIndex)
		if !ok {
			return false
		}
		vx, _ := mi.Values()
		return !vx.IsValid()
	}, cmp.Ignore())
}

// errCode returns the code of a tool error result.
func errCode(t *testing.T, res *mcp.CallToolResult) string {
	t.Helper()
	e, _ := structured(t, res)["error"].(map[string]any)
	code, _ := e["code"].(string)
	return code
}

func textOf(res *mcp.CallToolResult) string {
	var b strings.Builder
	for _, c := range res.Content {
		if tc, ok := c.(*mcp.TextContent); ok {
			b.WriteString(tc.Text)
		}
	}
	return b.String()
}

func TestRequestMapping(t *testing.T) {
	t.Parallel()
	api := newNotesAPI()
	cs := connect(t, newNotesServer(t, api).MCP())
	res := call(t, cs, "update_note", map[string]any{"id": "n1", "if_match": "\"1\"", "body": map[string]any{"title": "renamed", "text": "big 12345678901234567890"}})
	if res.IsError {
		t.Fatalf("update failed: %s", textOf(res))
	}
	r := api.lastRequest()
	if got := r.Header.Get("If-Match"); got != "\"1\"" {
		t.Errorf("If-Match = %q", got)
	}
	if got := r.Header.Get("Content-Type"); got != "application/json" {
		t.Errorf("Content-Type = %q", got)
	}
	if got := r.Header.Get("Accept"); got != "application/json" {
		t.Errorf("Accept = %q", got)
	}

	call(t, cs, "edit_note", map[string]any{"id": "a/b c", "body": map[string]any{}})
	r = api.lastRequest()
	if got := r.URL.EscapedPath(); got != "/api/notes/a%2Fb%20c" {
		t.Errorf("escaped path = %q", got)
	}
	if got := r.Header.Get("Content-Type"); got != "application/merge-patch+json" {
		t.Errorf("PATCH Content-Type = %q", got)
	}
	if r.Method != http.MethodPatch {
		t.Errorf("method = %s", r.Method)
	}
}

func TestCredentials(t *testing.T) {
	t.Parallel()
	api := newNotesAPI()
	// Without WithCredentials, an in-memory call has no Authorization header.
	s, err := mcpserver.New(nil, notesTools(t), mcpserver.InProcess(api.Handler(), mcpserver.WithPathPrefix("/api")))
	if err != nil {
		t.Fatal(err)
	}
	res := call(t, connect(t, s.MCP()), "get_note", map[string]any{"id": "n1"})
	if !res.IsError || errCode(t, res) != "unauthenticated" {
		t.Errorf("result = %s, want unauthenticated", textOf(res))
	}
}

func TestCredentialsOverrideHeaderArgs(t *testing.T) {
	t.Parallel()
	var got string
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Header.Get("X-Api-Key")
		_, _ = w.Write([]byte("{}"))
	})
	tool := mcpserver.Tool{
		Name: "probe", Class: mcpserver.ClassRead, Method: http.MethodGet, Path: "/probe",
		Params: []mcpserver.Param{{Name: "key", In: mcpserver.InHeader, Header: "X-Api-Key"}},
	}
	s, err := mcpserver.New(nil, []mcpserver.Tool{tool}, mcpserver.InProcess(h),
		mcpserver.WithCredentials(func(context.Context, *mcp.CallToolRequest) http.Header {
			return http.Header{"X-Api-Key": {"caller"}}
		}))
	if err != nil {
		t.Fatal(err)
	}
	call(t, connect(t, s.MCP()), "probe", map[string]any{"key": "model-chosen"})
	if got != "caller" {
		t.Errorf("API saw X-Api-Key = %q, want the caller's", got)
	}
}

func TestOpenAPIAuthorizationHeaderArgRefused(t *testing.T) {
	t.Parallel()
	tools := notesTools(t)
	tools[0].Params = append(tools[0].Params, mcpserver.Param{Name: "auth", In: mcpserver.InHeader, Header: "Authorization"})
	if _, err := mcpserver.New(nil, tools, mcpserver.InProcess(newNotesAPI().Handler())); !errors.Is(err, mcpserver.ErrInvalidTool) {
		t.Errorf("err = %v, want ErrInvalidTool", err)
	}
}

func TestEnvelopeShape(t *testing.T) {
	t.Parallel()
	cs := connect(t, newNotesServer(t, newNotesAPI(), mcpserver.WithResultShape(mcpserver.ShapeEnvelope)).MCP())
	res := call(t, cs, "get_note", map[string]any{"id": "n1"})
	got := structured(t, res)
	want := map[string]any{
		"status": float64(200), "etag": "\"1\"", "truncated": false,
		"body": map[string]any{"id": "n1", "title": "first", "tags": []any{"a"}, "rev": float64(1)},
	}
	if diff := cmp.Diff(want, got); diff != "" || res.IsError {
		t.Errorf("envelope (-want +got):\n%s", diff)
	}
	res = call(t, cs, "create_note", map[string]any{"body": map[string]any{"title": "x"}})
	if got := structured(t, res)["location"]; got != "/api/notes/n2" {
		t.Errorf("location = %v", got)
	}
	res = call(t, cs, "get_note", map[string]any{"id": "gone"})
	if !res.IsError || structured(t, res)["status"] != float64(404) {
		t.Errorf("404 envelope = %s", textOf(res))
	}
}

func TestErrorMapper(t *testing.T) {
	t.Parallel()
	cs := connect(t, newNotesServer(t, newNotesAPI(), mcpserver.WithErrorMapper(func(tl mcpserver.Tool, r mcpserver.Response) *mcp.CallToolResult {
		if r.Status == http.StatusNotFound {
			return mcpserver.ErrorResult("no_such_note", tl.Name+" found nothing", map[string]any{"code": "ignored"})
		}
		return nil
	})).MCP())
	got := structured(t, call(t, cs, "get_note", map[string]any{"id": "x"}))
	want := map[string]any{"error": map[string]any{"code": "no_such_note", "message": "get_note found nothing"}}
	if diff := cmp.Diff(want, got); diff != "" {
		t.Errorf("mapped error (-want +got):\n%s", diff)
	}
	got = structured(t, call(t, cs, "update_note", map[string]any{"id": "n1", "if_match": "1", "body": map[string]any{"title": "t"}}))
	if code, _ := got["error"].(map[string]any)["code"].(string); code != "stale" {
		t.Errorf("default mapping = %v", got)
	}
}

func TestRateLimit(t *testing.T) {
	t.Parallel()
	clock := &fakeClock{now: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
	limiter := newWindowLimiter(clock, 2, time.Minute)
	var mu sync.Mutex
	var outcomes []mcpserver.Outcome
	cs := connect(t, newNotesServer(t, newNotesAPI(),
		mcpserver.WithLimiter(limiter, nil),
		mcpserver.WithClock(clock.Now),
		mcpserver.WithObserver(func(_ context.Context, c mcpserver.CallInfo) {
			mu.Lock()
			defer mu.Unlock()
			outcomes = append(outcomes, c.Outcome)
		})).MCP())
	args := map[string]any{"id": "n1"}
	call(t, cs, "get_note", args)
	call(t, cs, "get_note", args)
	res := call(t, cs, "get_note", args)
	want := map[string]any{"error": map[string]any{"code": "rate_limited", "message": "too many tool calls; retry in 60 seconds", "retry_after": float64(60)}}
	if diff := cmp.Diff(want, structured(t, res)); diff != "" {
		t.Errorf("limited (-want +got):\n%s", diff)
	}
	clock.Advance(time.Minute)
	if res := call(t, cs, "get_note", args); res.IsError {
		t.Errorf("after the window: %s", textOf(res))
	}
	mu.Lock()
	defer mu.Unlock()
	if diff := cmp.Diff([]mcpserver.Outcome{"ok", "ok", "rate_limited", "ok"}, outcomes); diff != "" {
		t.Errorf("outcomes (-want +got):\n%s", diff)
	}
}

func TestObserver(t *testing.T) {
	t.Parallel()
	clock := &fakeClock{now: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)}
	var got []mcpserver.CallInfo
	unreachable := mcpserver.Remote("http://api.invalid", &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		clock.Advance(time.Second)
		return nil, errors.New("connection refused")
	})})
	tests := []struct {
		name string
		d    func(api *notesAPI) mcpserver.Dispatcher
		tool string
		args map[string]any
		want mcpserver.CallInfo
	}{
		{
			"ok", nil, "get_note",
			map[string]any{"id": "n1"},
			mcpserver.CallInfo{Tool: "get_note", Class: mcpserver.ClassRead, Outcome: mcpserver.OutcomeOK, Status: 200},
		},
		{
			"invalid", nil, "list_notes",
			map[string]any{"limit": 0},
			mcpserver.CallInfo{Tool: "list_notes", Class: mcpserver.ClassRead, Outcome: mcpserver.OutcomeInvalid},
		},
		{
			"error", nil, "get_note",
			map[string]any{"id": "zz"},
			mcpserver.CallInfo{Tool: "get_note", Class: mcpserver.ClassRead, Outcome: mcpserver.OutcomeError, Status: 404},
		},
		{
			"unavailable", func(*notesAPI) mcpserver.Dispatcher { return unreachable }, "delete_note",
			map[string]any{"id": "n1"},
			mcpserver.CallInfo{Tool: "delete_note", Class: mcpserver.ClassDestructive, Outcome: mcpserver.OutcomeUnavailable, Duration: time.Second},
		},
	}
	for _, tt := range tests {
		api := newNotesAPI()
		var d mcpserver.Dispatcher
		if tt.d != nil {
			d = tt.d(api)
		} else {
			d = mcpserver.InProcess(api.Handler(), mcpserver.WithPathPrefix("/api"))
		}
		s, err := mcpserver.New(nil, notesTools(t), d, mcpserver.WithCredentials(fixedToken), mcpserver.WithClock(clock.Now),
			mcpserver.WithObserver(func(_ context.Context, c mcpserver.CallInfo) { got = append(got, c) }))
		if err != nil {
			t.Fatal(err)
		}
		got = nil
		res := call(t, connect(t, s.MCP()), tt.tool, tt.args)
		if len(got) != 1 {
			t.Fatalf("%s: %d observations", tt.name, len(got))
		}
		if (got[0].Err != nil) != (tt.want.Outcome == mcpserver.OutcomeUnavailable) {
			t.Errorf("%s: Err = %v", tt.name, got[0].Err)
		}
		got[0].Err = nil
		if diff := cmp.Diff(tt.want, got[0]); diff != "" {
			t.Errorf("%s: CallInfo (-want +got):\n%s", tt.name, diff)
		}
		if tt.want.Outcome == mcpserver.OutcomeUnavailable && strings.Contains(textOf(res), "refused") {
			t.Errorf("the transport error reached the model: %s", textOf(res))
		}
	}
}

func TestDeniedOutcome(t *testing.T) {
	t.Parallel()
	api := newNotesAPI()
	var got mcpserver.CallInfo
	s, err := mcpserver.New(nil, notesTools(t), mcpserver.InProcess(api.Handler(), mcpserver.WithPathPrefix("/api")),
		mcpserver.WithObserver(func(_ context.Context, c mcpserver.CallInfo) { got = c }))
	if err != nil {
		t.Fatal(err)
	}
	call(t, connect(t, s.MCP()), "get_note", map[string]any{"id": "n1"})
	if got.Outcome != mcpserver.OutcomeDenied || got.Status != http.StatusUnauthorized {
		t.Errorf("CallInfo = %+v, want denied 401", got)
	}
}

func TestTruncated(t *testing.T) {
	t.Parallel()
	api := newNotesAPI()
	s, err := mcpserver.New(nil, notesTools(t),
		mcpserver.InProcess(api.Handler(), mcpserver.WithPathPrefix("/api"), mcpserver.WithMaxResponseBytes(10)),
		mcpserver.WithCredentials(fixedToken))
	if err != nil {
		t.Fatal(err)
	}
	cs := connect(t, s.MCP())
	res := call(t, cs, "get_note", map[string]any{"id": "n1"})
	if !res.IsError || errCode(t, res) != mcpserver.CodeTooLarge {
		t.Errorf("read = %s, want too_large", textOf(res))
	}
	res = call(t, cs, "create_note", map[string]any{"body": map[string]any{"title": "long enough"}})
	if res.IsError || textOf(res) != "Done (HTTP 201). The answer was too large to return; the resource is at /api/notes/n2." {
		t.Errorf("write = %q", textOf(res))
	}
}

// TestResourceCredentialsRequest: a credentials function written for tool
// calls reads req.Params; a resource read must not crash it.
func TestResourceCredentialsRequest(t *testing.T) {
	t.Parallel()
	api := newNotesAPI()
	s := newNotesServer(t, api,
		mcpserver.WithCredentials(func(_ context.Context, req *mcp.CallToolRequest) http.Header {
			return http.Header{"Authorization": {token}, "X-Tool": {req.Params.Name}}
		}),
		mcpserver.WithResource(mcpserver.Resource{URI: "notes://me", Name: "me", Path: "/me"}))
	cs := connect(t, s.MCP())
	if _, err := cs.ReadResource(t.Context(), &mcp.ReadResourceParams{URI: "notes://me"}); err != nil {
		t.Fatal(err)
	}
	if got := api.lastRequest().Header.Get("X-Tool"); got != "" {
		t.Errorf("X-Tool = %q, want empty", got)
	}
}

// TestRemoteErrorsHideArguments: a transport failure must not carry the
// request URL, with its query and path arguments, into logs or CallInfo.
func TestRemoteErrorsHideArguments(t *testing.T) {
	t.Parallel()
	const secret = "SECRET-ARG"
	d := mcpserver.Remote("http://api.invalid", &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("connection refused") // the client adds the *url.Error with the URL
	})})
	var logs strings.Builder
	var info mcpserver.CallInfo
	tools, err := mcpserver.New(&mcp.Implementation{Name: "n", Version: "v1"}, notesTools(t), d,
		mcpserver.WithCredentials(fixedToken),
		mcpserver.WithLogger(slog.New(slog.NewTextHandler(&logs, nil))),
		mcpserver.WithObserver(func(_ context.Context, c mcpserver.CallInfo) { info = c }),
		mcpserver.WithResource(mcpserver.Resource{URI: "notes://q", Name: "q", Path: "/search", Query: url.Values{"q": {secret}}}))
	if err != nil {
		t.Fatal(err)
	}
	cs := connect(t, tools.MCP())
	res := call(t, cs, "get_note", map[string]any{"id": secret})
	if code := errCode(t, res); code != mcpserver.CodeUnavailable {
		t.Fatalf("code = %q", code)
	}
	_, _ = cs.ReadResource(t.Context(), &mcp.ReadResourceParams{URI: "notes://q"})
	if info.Err == nil || strings.Contains(info.Err.Error(), secret) || strings.Contains(info.Err.Error(), "api.invalid") {
		t.Errorf("CallInfo.Err = %v", info.Err)
	}
	if !strings.Contains(info.Err.Error(), "connection refused") {
		t.Errorf("CallInfo.Err lost its cause: %v", info.Err)
	}
	if logs.Len() == 0 || strings.Contains(logs.String(), secret) || strings.Contains(logs.String(), "api.invalid") {
		t.Errorf("log = %q", logs.String())
	}
}

func TestInstructions(t *testing.T) {
	t.Parallel()
	cs := connect(t, newNotesServer(t, newNotesAPI(), mcpserver.WithInstructions("be careful")).MCP())
	if got := cs.InitializeResult().Instructions; got != "be careful" {
		t.Errorf("instructions = %q", got)
	}
}

func TestServeStdioStopsWithContext(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := newNotesServer(t, newNotesAPI()).ServeStdio(ctx); err != nil {
		t.Errorf("ServeStdio on a canceled context = %v, want nil", err)
	}
}

func TestResources(t *testing.T) {
	t.Parallel()
	api := newNotesAPI()
	s := newNotesServer(t, api, mcpserver.WithResource(mcpserver.Resource{URI: "notes://me", Name: "me", Path: "/me"}),
		mcpserver.WithResource(mcpserver.Resource{URI: "notes://missing", Name: "missing", Path: "/missing"}))
	cs := connect(t, s.MCP())
	res, err := cs.ReadResource(t.Context(), &mcp.ReadResourceParams{URI: "notes://me"})
	if err != nil {
		t.Fatal(err)
	}
	if got := res.Contents[0]; got.Text != `{"user":"alice"}` || got.MIMEType != "application/json" {
		t.Errorf("contents = %+v", got)
	}
	if _, err := cs.ReadResource(t.Context(), &mcp.ReadResourceParams{URI: "notes://missing"}); err == nil || !strings.Contains(err.Error(), "HTTP 404") {
		t.Errorf("missing resource err = %v", err)
	}
}

func TestNewErrors(t *testing.T) {
	t.Parallel()
	d := mcpserver.InProcess(http.NotFoundHandler())
	valid := mcpserver.Tool{Name: "get", Class: mcpserver.ClassRead, Method: "GET", Path: "/x/{id}", Params: []mcpserver.Param{{Name: "id", In: "path"}}}
	with := func(f func(*mcpserver.Tool)) []mcpserver.Tool {
		tl := valid
		tl.Params = append([]mcpserver.Param(nil), valid.Params...)
		f(&tl)
		return []mcpserver.Tool{tl}
	}
	tests := []struct {
		name  string
		tools []mcpserver.Tool
		want  string
	}{
		{"no name", with(func(tl *mcpserver.Tool) { tl.Name = "" }), "1 to 128"},
		{"bad name", with(func(tl *mcpserver.Tool) { tl.Name = "get note" }), "contains"},
		{"no class", with(func(tl *mcpserver.Tool) { tl.Class = "" }), "no class"},
		{"bad method", with(func(tl *mcpserver.Tool) { tl.Method = "FETCH" }), "unknown method"},
		{"relative path", with(func(tl *mcpserver.Tool) { tl.Path = "x/{id}" }), "does not start with /"},
		{"unmatched brace", with(func(tl *mcpserver.Tool) { tl.Path = "/x/{id" }), "unmatched {"},
		{"stray brace", with(func(tl *mcpserver.Tool) { tl.Path = "/x/id}/{id}" }), "unmatched }"},
		{"placeholder without param", with(func(tl *mcpserver.Tool) { tl.Path = "/x/{id}/{sub}" }), "{sub} has no path parameter"},
		{"param not in path", with(func(tl *mcpserver.Tool) { tl.Params = append(tl.Params, mcpserver.Param{Name: "other", In: "path"}) }), "is not in the path"},
		{"duplicate param", with(func(tl *mcpserver.Tool) { tl.Params = append(tl.Params, mcpserver.Param{Name: "id", In: "query"}) }), "appears twice"},
		{"bad location", with(func(tl *mcpserver.Tool) { tl.Params = append(tl.Params, mcpserver.Param{Name: "c", In: "cookie"}) }), "not path, query or header"},
		{"bad header", with(func(tl *mcpserver.Tool) {
			tl.Params = append(tl.Params, mcpserver.Param{Name: "h", In: "header", Header: "Bad Header"})
		}), "invalid header name"},
		{"authorization header arg", with(func(tl *mcpserver.Tool) {
			tl.Params = append(tl.Params, mcpserver.Param{Name: "a", In: "header", Header: "authorization"})
		}), "reserved"},
		{"cookie header arg", with(func(tl *mcpserver.Tool) {
			tl.Params = append(tl.Params, mcpserver.Param{Name: "a", In: "header", Header: "Cookie"})
		}), "reserved"},
		{"content header arg", with(func(tl *mcpserver.Tool) {
			tl.Params = append(tl.Params, mcpserver.Param{Name: "a", In: "header", Header: "Content-Length"})
		}), "reserved"},
		{"host header arg", with(func(tl *mcpserver.Tool) {
			tl.Params = append(tl.Params, mcpserver.Param{Name: "a", In: "header", Header: "Host"})
		}), "reserved"},
		{"proxy auth header arg", with(func(tl *mcpserver.Tool) {
			tl.Params = append(tl.Params, mcpserver.Param{Name: "a", In: "header", Header: "Proxy-Authorization"})
		}), "reserved"},
		{"te header arg", with(func(tl *mcpserver.Tool) {
			tl.Params = append(tl.Params, mcpserver.Param{Name: "a", In: "header", Header: "TE"})
		}), "reserved"},
		{"upgrade header arg", with(func(tl *mcpserver.Tool) {
			tl.Params = append(tl.Params, mcpserver.Param{Name: "a", In: "header", Header: "upgrade"})
		}), "reserved"},
		{"keep-alive header arg", with(func(tl *mcpserver.Tool) {
			tl.Params = append(tl.Params, mcpserver.Param{Name: "a", In: "header", Header: "Keep-Alive"})
		}), "reserved"},
		{"proxy-connection header arg", with(func(tl *mcpserver.Tool) {
			tl.Params = append(tl.Params, mcpserver.Param{Name: "a", In: "header", Header: "PROXY-CONNECTION"})
		}), "reserved"},
		{"trailer header arg", with(func(tl *mcpserver.Tool) {
			tl.Params = append(tl.Params, mcpserver.Param{Name: "a", In: "header", Header: "Trailer"})
		}), "reserved"},
		{"body param", with(func(tl *mcpserver.Tool) {
			tl.Body = true
			tl.Params = append(tl.Params, mcpserver.Param{Name: "body", In: "query"})
		}), "invalid parameter name"},
		{"not an object schema", with(func(tl *mcpserver.Tool) { tl.InputSchema = &jsonschema.Schema{Type: "string"} }), "type object"},
		{"unresolvable schema", with(func(tl *mcpserver.Tool) {
			tl.InputSchema = &jsonschema.Schema{Type: "object", Ref: "#/$defs/missing"}
		}), "input schema"},
		{"duplicate", []mcpserver.Tool{valid, valid}, "two tools are named"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := mcpserver.New(nil, tt.tools, d)
			if !errors.Is(err, mcpserver.ErrInvalidTool) || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("err = %v, want ErrInvalidTool mentioning %q", err, tt.want)
			}
		})
	}
	if _, err := mcpserver.New(nil, nil, nil); err == nil {
		t.Error("New without a dispatcher succeeded")
	}
	if _, err := mcpserver.New(nil, nil, d, mcpserver.WithResource(mcpserver.Resource{URI: "a://b", Path: "rel"})); err == nil {
		t.Error("New with a relative resource path succeeded")
	}
}

func TestHandRegistry(t *testing.T) {
	t.Parallel()
	api := newNotesAPI()
	tools := []mcpserver.Tool{{
		Name: "fetch_note", Title: "Fetch a note", Description: "Read one note.", Class: mcpserver.ClassRead,
		Method: http.MethodGet, Path: "/notes/{id}", Params: []mcpserver.Param{{Name: "id", In: mcpserver.InPath}},
		Permission: "notes:read", OpenWorld: true, Meta: map[string]any{"app/area": "notes"},
	}}
	s, err := mcpserver.New(nil, tools, mcpserver.InProcess(api.Handler(), mcpserver.WithPathPrefix("/api")), mcpserver.WithCredentials(fixedToken))
	if err != nil {
		t.Fatal(err)
	}
	tools[0].Params[0].Name = "changed" // New copied the tools
	got := s.Tools()
	if got[0].Params[0].Name != "id" || got[0].InputSchema == nil || got[0].InputSchema.Required[0] != "id" {
		t.Errorf("Tools() = %+v", got[0])
	}
	cs := connect(t, s.MCP())
	list, err := cs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	tl := list.Tools[0]
	if tl.Description != "[read-only] Read one note. Requires the notes:read permission." {
		t.Errorf("description = %q", tl.Description)
	}
	if tl.Meta["app/area"] != "notes" || tl.Meta["mcpserver/class"] != "read" || tl.Meta["mcpserver/permission"] != "notes:read" {
		t.Errorf("meta = %v", tl.Meta)
	}
	if !*tl.Annotations.OpenWorldHint || !tl.Annotations.ReadOnlyHint {
		t.Errorf("annotations = %+v", tl.Annotations)
	}
	if res := call(t, cs, "fetch_note", map[string]any{"id": "n1"}); res.IsError {
		t.Errorf("call: %s", textOf(res))
	}
}

func TestConcurrentCalls(t *testing.T) {
	t.Parallel()
	api := newNotesAPI()
	cs := connect(t, newNotesServer(t, api).MCP())
	var wg sync.WaitGroup
	errs := make(chan string, 40)
	for i := range 40 {
		wg.Go(func() {
			tool, args := "get_note", map[string]any{"id": "n1"}
			if i%2 == 0 {
				tool, args = "create_note", map[string]any{"body": map[string]any{"title": "t"}}
			}
			res, err := cs.CallTool(context.Background(), &mcp.CallToolParams{Name: tool, Arguments: args})
			if err != nil {
				errs <- err.Error()
			} else if res.IsError {
				errs <- textOf(res)
			}
		})
	}
	wg.Wait()
	close(errs)
	for e := range errs {
		t.Error(e)
	}
	if n := len(api.notes); n != 21 {
		t.Errorf("notes = %d, want 21", n)
	}
}
