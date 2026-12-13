package mcpserver_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/aurimasniekis/go-x/mcpserver"
)

// govTools are tools of every class, backed by a handler that counts calls.
func govTools() []mcpserver.Tool {
	mk := func(name string, c mcpserver.Class, method string) mcpserver.Tool {
		return mcpserver.Tool{Name: name, Class: c, Method: method, Path: "/" + name}
	}
	del := mk("wipe", mcpserver.ClassDestructive, http.MethodDelete)
	del.ApprovalRequired = true
	return []mcpserver.Tool{
		mk("get_a", mcpserver.ClassRead, http.MethodGet),
		mk("get_secret", mcpserver.ClassSensitiveRead, http.MethodGet),
		mk("put_a", mcpserver.ClassWrite, http.MethodPut),
		mk("admin_dump", mcpserver.ClassExcluded, http.MethodGet),
		del,
	}
}

type callCounter struct {
	mu    sync.Mutex
	paths []string
}

func (c *callCounter) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		c.paths = append(c.paths, r.URL.Path)
		c.mu.Unlock()
		_, _ = w.Write([]byte("{}"))
	})
}

func (c *callCounter) seen() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.paths)
}

func newGov(t *testing.T, opts ...mcpserver.Option) (*mcpserver.Server, *callCounter) {
	t.Helper()
	api := &callCounter{}
	s, err := mcpserver.New(nil, govTools(), mcpserver.InProcess(api.Handler()), opts...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return s, api
}

func names(tools []mcpserver.Tool) []string {
	out := make([]string, len(tools))
	for i := range tools {
		out[i] = tools[i].Name
	}
	return out
}

func TestExcludedClass(t *testing.T) {
	t.Parallel()
	s, api := newGov(t)
	if got, want := names(s.Tools()), []string{"get_a", "get_secret", "put_a", "wipe"}; !slices.Equal(got, want) {
		t.Errorf("Tools = %v, want %v", got, want)
	}
	if strings.Contains(s.Markdown(), "admin_dump") {
		t.Error("Markdown lists an excluded tool")
	}
	cs := connect(t, s.MCP())
	list, err := cs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tl := range list.Tools {
		if tl.Name == "admin_dump" {
			t.Error("an excluded tool is listed")
		}
	}
	if _, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "admin_dump"}); err == nil || !strings.Contains(err.Error(), "unknown tool") {
		t.Errorf("excluded call err = %v, want unknown tool", err)
	}
	if len(api.seen()) != 0 {
		t.Errorf("the API saw %v", api.seen())
	}
}

func TestExcludedStillChecked(t *testing.T) {
	t.Parallel()
	bad := mcpserver.Tool{Name: "x", Class: mcpserver.ClassExcluded, Method: "NOPE", Path: "/x"}
	if _, err := mcpserver.New(nil, []mcpserver.Tool{bad}, mcpserver.InProcess(http.NotFoundHandler())); !errors.Is(err, mcpserver.ErrInvalidTool) {
		t.Errorf("err = %v, want ErrInvalidTool", err)
	}
}

func TestClassTraits(t *testing.T) {
	t.Parallel()
	tools := govTools()
	tools = append(tools, mcpserver.Tool{Name: "audit", Class: "audited", Method: http.MethodGet, Path: "/audit", Description: "Read the log."})
	s, err := mcpserver.New(nil, tools, mcpserver.InProcess(http.NotFoundHandler()),
		mcpserver.WithClassTraits("audited", mcpserver.ClassTraits{Tag: "[audited read]", ReadOnly: true}))
	if err != nil {
		t.Fatal(err)
	}
	list, err := connect(t, s.MCP()).ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]*mcp.Tool{}
	for _, tl := range list.Tools {
		got[tl.Name] = tl
	}
	cases := []struct {
		tool, prefix string
		readOnly     bool
		destructive  bool
	}{
		{"get_a", "[read-only] ", true, false},
		{"get_secret", "[read-only, sensitive data] ", true, false},
		{"put_a", "[changes data]", false, false},
		{"wipe", "[DESTRUCTIVE", false, true},
		{"audit", "[audited read] Read the log.", true, false},
	}
	for _, c := range cases {
		t.Run(c.tool, func(t *testing.T) {
			t.Parallel()
			tl := got[c.tool]
			if tl == nil {
				t.Fatal("not listed")
			}
			if !strings.HasPrefix(tl.Description, strings.TrimSpace(c.prefix)) {
				t.Errorf("description = %q, want prefix %q", tl.Description, c.prefix)
			}
			if tl.Annotations.ReadOnlyHint != c.readOnly || *tl.Annotations.DestructiveHint != c.destructive {
				t.Errorf("annotations = %+v", tl.Annotations)
			}
		})
	}
}

func TestClassErrors(t *testing.T) {
	t.Parallel()
	d := mcpserver.InProcess(http.NotFoundHandler())
	unknown := mcpserver.Tool{Name: "x", Class: "mystery", Method: "GET", Path: "/x"}
	badName := mcpserver.Tool{Name: "x", Class: "Not Valid", Method: "GET", Path: "/x"}
	tests := []struct {
		name  string
		tools []mcpserver.Tool
		opts  []mcpserver.Option
		want  error
	}{
		{"unknown class", []mcpserver.Tool{unknown}, nil, mcpserver.ErrInvalidTool},
		{"malformed class", []mcpserver.Tool{badName}, nil, mcpserver.ErrInvalidTool},
		{"redeclare predefined", nil, []mcpserver.Option{mcpserver.WithClassTraits(mcpserver.ClassRead, mcpserver.ClassTraits{})}, mcpserver.ErrInvalidOption},
		{"declare malformed", nil, []mcpserver.Option{mcpserver.WithClassTraits("A b", mcpserver.ClassTraits{})}, mcpserver.ErrInvalidOption},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := mcpserver.New(nil, tc.tools, d, tc.opts...); !errors.Is(err, tc.want) {
				t.Errorf("err = %v, want %v", err, tc.want)
			}
		})
	}
	for class, want := range map[mcpserver.Class]bool{"read": true, "a1_b": true, "": false, "1a": false, "A": false, "a-b": false, mcpserver.Class(strings.Repeat("a", 33)): false} {
		if got := class.Valid(); got != want {
			t.Errorf("Class(%q).Valid() = %v", class, got)
		}
	}
	if c, ok := mcpserver.ParseClass(" Sensitive_Read "); !ok || c != mcpserver.ClassSensitiveRead {
		t.Errorf("ParseClass = %q, %v", c, ok)
	}
}

type principalKey struct{}

// asPrincipal puts the X-Principal header in the request context, as
// application middleware would after authenticating.
func asPrincipal(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), principalKey{}, r.Header.Get("X-Principal"))))
	})
}

func principalFilter(ctx context.Context, t mcpserver.Tool) bool {
	switch p, _ := ctx.Value(principalKey{}).(string); p {
	case "admin":
		return true
	case "reader":
		return t.Class == mcpserver.ClassRead
	}
	return false
}

func rpc(method, params string) string {
	return `{"jsonrpc":"2.0","id":1,"method":"` + method + `","params":` + params + `}`
}

type callCase struct {
	tool string
	ok   bool
}

func TestToolFilterPerPrincipal(t *testing.T) {
	t.Parallel()
	s, api := newGov(t, mcpserver.WithToolFilter(principalFilter))
	h := asPrincipal(s.Handler(mcpserver.HandlerOptions{AllowUnauthenticated: true}))
	as := func(p string) func(*http.Request) { return func(r *http.Request) { r.Header.Set("X-Principal", p) } }

	listed := func(p string) []string {
		t.Helper()
		w := post(h, rpc("tools/list", "{}"), as(p))
		var resp struct {
			Result struct{ Tools []struct{ Name string } }
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("%v: %s", err, w.Body)
		}
		var out []string
		for _, tl := range resp.Result.Tools {
			out = append(out, tl.Name)
		}
		return out
	}
	tests := []struct {
		principal string
		want      []string
		callable  []callCase
	}{
		{"admin", []string{"get_a", "get_secret", "put_a", "wipe"}, []callCase{{"get_a", true}, {"put_a", true}}},
		{"reader", []string{"get_a"}, []callCase{{"get_a", true}, {"put_a", false}, {"get_secret", false}}},
		{"nobody", nil, []callCase{{"get_a", false}}},
	}
	for _, tc := range tests {
		if got := listed(tc.principal); !slices.Equal(got, tc.want) {
			t.Errorf("%s lists %v, want %v", tc.principal, got, tc.want)
		}
		for _, c := range tc.callable {
			w := post(h, rpc("tools/call", `{"name":"`+c.tool+`","arguments":{}}`), as(tc.principal))
			hidden := strings.Contains(w.Body.String(), "unknown tool")
			if hidden == c.ok {
				t.Errorf("%s calls %s: callable=%v, answer %s", tc.principal, c.tool, !hidden, w.Body)
			}
			if !c.ok {
				// A hidden tool answers exactly like a name that does not exist.
				missing := post(h, rpc("tools/call", `{"name":"nonexistent_tool","arguments":{}}`), as(tc.principal))
				if got, want := strings.ReplaceAll(w.Body.String(), c.tool, "X"), strings.ReplaceAll(missing.Body.String(), "nonexistent_tool", "X"); got != want {
					t.Errorf("%s calls hidden %s: %s, unlike an unknown tool: %s", tc.principal, c.tool, got, want)
				}
			}
		}
		ctx := context.WithValue(t.Context(), principalKey{}, tc.principal)
		if got := names(s.ToolsFor(ctx)); !slices.Equal(got, tc.want) && len(got)+len(tc.want) != 0 {
			t.Errorf("ToolsFor(%s) = %v, want %v", tc.principal, got, tc.want)
		}
	}
	if got := api.seen(); !slices.Equal(got, []string{"/get_a", "/put_a", "/get_a"}) {
		t.Errorf("the API saw %v", got)
	}
}

func TestToolFilterHelpers(t *testing.T) {
	t.Parallel()
	byName := map[string]mcpserver.Tool{}
	for _, tl := range govTools() {
		byName[tl.Name] = tl
	}
	preset := mcpserver.AnyOf(mcpserver.AllowClasses(mcpserver.ClassRead, mcpserver.ClassWrite), mcpserver.AllowNames("get_secret"))
	tests := []struct {
		name   string
		filter mcpserver.ToolFilter
		want   []string
	}{
		{"classes", mcpserver.AllowClasses(mcpserver.ClassRead), []string{"get_a"}},
		{"names", mcpserver.AllowNames("wipe", "put_a"), []string{"put_a", "wipe"}},
		{"preset plus named", preset, []string{"get_a", "get_secret", "put_a"}},
		{"nothing", mcpserver.AnyOf(), nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, _ := newGov(t, mcpserver.WithToolFilter(tc.filter))
			got := names(s.ToolsFor(t.Context()))
			if !slices.Equal(got, tc.want) && len(got)+len(tc.want) != 0 {
				t.Errorf("ToolsFor = %v, want %v", got, tc.want)
			}
		})
	}
	s, _ := newGov(t)
	if got := len(s.ToolsFor(t.Context())); got != 4 {
		t.Errorf("without a filter ToolsFor has %d tools, want 4", got)
	}
}

func TestApproval(t *testing.T) {
	t.Parallel()
	hold := mcpserver.Approval{Verdict: mcpserver.ApprovalHold, Message: "ask Alice", Details: map[string]any{"request_id": "r1"}}
	tests := []struct {
		name     string
		approver mcpserver.Approver
		tool     string
		code     string
		outcome  mcpserver.Outcome
		ran      bool
	}{
		{"not required skips the approver", func(context.Context, mcpserver.ApprovalRequest) mcpserver.Approval {
			return mcpserver.Approval{Verdict: mcpserver.ApprovalRefuse}
		}, "put_a", "", mcpserver.OutcomeOK, true},
		{"allow", func(context.Context, mcpserver.ApprovalRequest) mcpserver.Approval { return mcpserver.Approval{} }, "wipe", "", mcpserver.OutcomeOK, true},
		{"refuse", func(context.Context, mcpserver.ApprovalRequest) mcpserver.Approval {
			return mcpserver.Approval{Verdict: mcpserver.ApprovalRefuse, Message: "no"}
		}, "wipe", mcpserver.CodeApprovalRefused, mcpserver.OutcomeRefused, false},
		{"refuse default message", func(context.Context, mcpserver.ApprovalRequest) mcpserver.Approval {
			return mcpserver.Approval{Verdict: mcpserver.ApprovalRefuse}
		}, "wipe", mcpserver.CodeApprovalRefused, mcpserver.OutcomeRefused, false},
		{"hold", func(context.Context, mcpserver.ApprovalRequest) mcpserver.Approval { return hold }, "wipe", mcpserver.CodeApprovalRequired, mcpserver.OutcomeHeld, false},
		{"hold default message", func(context.Context, mcpserver.ApprovalRequest) mcpserver.Approval {
			return mcpserver.Approval{Verdict: mcpserver.ApprovalHold}
		}, "wipe", mcpserver.CodeApprovalRequired, mcpserver.OutcomeHeld, false},
		{"no approver fails closed", nil, "wipe", mcpserver.CodeApprovalRequired, mcpserver.OutcomeRefused, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var info mcpserver.CallInfo
			opts := []mcpserver.Option{mcpserver.WithObserver(func(_ context.Context, c mcpserver.CallInfo) { info = c })}
			if tc.approver != nil {
				opts = append(opts, mcpserver.WithApprover(tc.approver))
			}
			s, api := newGov(t, opts...)
			res := call(t, connect(t, s.MCP()), tc.tool, map[string]any{})
			if tc.code == "" && res.IsError || tc.code != "" && errCode(t, res) != tc.code {
				t.Errorf("result = %s, want code %q", textOf(res), tc.code)
			}
			if info.Outcome != tc.outcome {
				t.Errorf("outcome = %q, want %q", info.Outcome, tc.outcome)
			}
			if ran := len(api.seen()) == 1; ran != tc.ran {
				t.Errorf("API called = %v, want %v", ran, tc.ran)
			}
		})
	}
}

func TestApprovalRequestAndDetails(t *testing.T) {
	t.Parallel()
	var got mcpserver.ApprovalRequest
	s, _ := newGov(t, mcpserver.WithApprover(func(_ context.Context, r mcpserver.ApprovalRequest) mcpserver.Approval {
		got = r
		return mcpserver.Approval{Verdict: mcpserver.ApprovalHold, Message: "ask Alice", Details: map[string]any{"request_id": "r1"}}
	}))
	cs := connect(t, s.MCP())
	res := call(t, cs, "wipe", map[string]any{})
	if got.Tool.Name != "wipe" || got.Request == nil || string(got.Arguments) != "{}" {
		t.Errorf("request = %+v", got)
	}
	e, ok := structured(t, res)["error"].(map[string]any)
	if !ok || e["message"] != "ask Alice" || e["request_id"] != "r1" {
		t.Errorf("error = %v", e)
	}
	list, err := cs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tl := range list.Tools {
		if tl.Name == "wipe" && (tl.Meta["mcpserver/approval_required"] != true || !strings.HasSuffix(tl.Description, "Needs approval before it runs.")) {
			t.Errorf("wipe = %q %v", tl.Description, tl.Meta)
		}
	}
}

func TestApprovalAfterValidation(t *testing.T) {
	t.Parallel()
	asked := false
	tool := mcpserver.Tool{
		Name: "rm", Class: mcpserver.ClassDestructive, Method: http.MethodDelete, Path: "/rm/{id}",
		Params: []mcpserver.Param{{Name: "id", In: mcpserver.InPath}}, ApprovalRequired: true,
	}
	s, err := mcpserver.New(nil, []mcpserver.Tool{tool}, mcpserver.InProcess(http.NotFoundHandler()),
		mcpserver.WithApprover(func(context.Context, mcpserver.ApprovalRequest) mcpserver.Approval {
			asked = true
			return mcpserver.Approval{}
		}))
	if err != nil {
		t.Fatal(err)
	}
	res := call(t, connect(t, s.MCP()), "rm", map[string]any{})
	if errCode(t, res) != mcpserver.CodeInvalidArguments || asked {
		t.Errorf("result = %s, approver asked = %v", textOf(res), asked)
	}
}

func TestMinProtocolVersion(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, floor, header string
		status              int
	}{
		{"no floor", "", "2024-11-05", http.StatusOK},
		{"no header is 2025-03-26", "2025-06-18", "", http.StatusBadRequest},
		{"no header meets an old floor", "2025-03-26", "", http.StatusOK},
		{"equal", "2025-06-18", "2025-06-18", http.StatusOK},
		{"newer", "2025-06-18", "2025-11-25", http.StatusOK},
		{"older", "2025-06-18", "2025-03-26", http.StatusBadRequest},
		{"much older", "2025-06-18", "2024-11-05", http.StatusBadRequest},
		{"malformed", "2025-06-18", "latest", http.StatusBadRequest},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s, _ := newGov(t)
			h := s.Handler(mcpserver.HandlerOptions{AllowUnauthenticated: true, MinProtocolVersion: tc.floor})
			w := post(h, rpc("tools/list", "{}"), func(r *http.Request) {
				if tc.header != "" {
					r.Header.Set("Mcp-Protocol-Version", tc.header)
				}
			})
			if w.Code != tc.status {
				t.Fatalf("status = %d, want %d: %s", w.Code, tc.status, w.Body)
			}
			if tc.status == http.StatusBadRequest && !strings.Contains(w.Body.String(), "protocol version "+tc.floor+" or later") {
				t.Errorf("body = %s", w.Body)
			}
		})
	}
}

func TestMinProtocolVersionInitialize(t *testing.T) {
	t.Parallel()
	s, _ := newGov(t)
	h := s.Handler(mcpserver.HandlerOptions{AllowUnauthenticated: true, MinProtocolVersion: "2025-06-18"})
	init := rpc("initialize", `{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"c","version":"1"}}`)
	if w := post(h, init, nil); w.Code != http.StatusOK {
		t.Errorf("initialize without the header: status %d: %s", w.Code, w.Body)
	}
	for name, body := range map[string]string{"not json": "nope", "other method": rpc("tools/list", "{}")} {
		if w := post(h, body, nil); w.Code != http.StatusBadRequest {
			t.Errorf("%s without the header: status %d, want 400", name, w.Code)
		}
	}
	big := mcpserver.NewHandler(s.MCP(), mcpserver.HandlerOptions{AllowUnauthenticated: true, MinProtocolVersion: "2025-06-18", MaxRequestBytes: 10})
	if w := post(big, init, nil); w.Code == http.StatusOK {
		t.Errorf("an oversized initialize without the header passed")
	}
}

func TestMinProtocolVersionInvalid(t *testing.T) {
	t.Parallel()
	for _, floor := range []string{"2025-6-18", "latest", "2025-06-18T00:00"} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("floor %q did not panic", floor)
				}
			}()
			s, _ := newGov(t)
			s.Handler(mcpserver.HandlerOptions{AllowUnauthenticated: true, MinProtocolVersion: floor})
		}()
	}
}

func TestPanicsFailClosed(t *testing.T) {
	t.Parallel()
	boom := func(context.Context, mcpserver.ApprovalRequest) mcpserver.Approval { panic("boom") }
	s, api := newGov(t, mcpserver.WithApprover(boom))
	res := call(t, connect(t, s.MCP()), "wipe", map[string]any{})
	if got := errCode(t, res); got != mcpserver.CodeApprovalRefused || len(api.seen()) != 0 {
		t.Errorf("approver panic: code %q, API calls %v", got, api.seen())
	}

	logged := &strings.Builder{}
	filter := func(_ context.Context, tl mcpserver.Tool) bool {
		if tl.Name == "get_a" {
			panic("boom")
		}
		return true
	}
	s, _ = newGov(t, mcpserver.WithToolFilter(filter), mcpserver.WithLogger(slog.New(slog.NewTextHandler(logged, nil))))
	h := s.Handler(mcpserver.HandlerOptions{AllowUnauthenticated: true})
	if w := post(h, rpc("tools/list", "{}"), nil); strings.Contains(w.Body.String(), "get_a") || !strings.Contains(w.Body.String(), "put_a") {
		t.Errorf("tools/list = %s", w.Body)
	}
	if w := post(h, rpc("tools/call", `{"name":"get_a","arguments":{}}`), nil); !strings.Contains(w.Body.String(), "unknown tool") {
		t.Errorf("tools/call = %s", w.Body)
	}
	for _, tl := range s.ToolsFor(t.Context()) {
		if tl.Name == "get_a" {
			t.Errorf("ToolsFor offers the tool whose filter panicked")
		}
	}
	if !strings.Contains(logged.String(), "tool filter panicked") {
		t.Errorf("log = %q", logged)
	}
}

func TestClassTraitsContradiction(t *testing.T) {
	t.Parallel()
	_, err := mcpserver.New(nil, govTools(), mcpserver.InProcess((&callCounter{}).Handler()), mcpserver.WithClassTraits("both", mcpserver.ClassTraits{ReadOnly: true, Destructive: true}))
	if !errors.Is(err, mcpserver.ErrInvalidOption) {
		t.Errorf("err = %v, want ErrInvalidOption", err)
	}
}

func TestToolFilterHidesPaginationCursor(t *testing.T) {
	t.Parallel()
	tools := make([]mcpserver.Tool, 1100)
	for i := range tools {
		tools[i] = mcpserver.Tool{Name: fmt.Sprintf("t%04d", i), Class: mcpserver.ClassRead, Method: "GET", Path: "/x"}
	}
	s, err := mcpserver.New(nil, tools, mcpserver.InProcess((&callCounter{}).Handler()),
		mcpserver.WithToolFilter(func(_ context.Context, tl mcpserver.Tool) bool { return tl.Name == "t0000" }))
	if err != nil {
		t.Fatal(err)
	}
	w := post(s.Handler(mcpserver.HandlerOptions{AllowUnauthenticated: true}), rpc("tools/list", "{}"), nil)
	if strings.Contains(w.Body.String(), "nextCursor") || !strings.Contains(w.Body.String(), "t0000") {
		t.Errorf("tools/list = %.300s", w.Body)
	}
}
