package playground

import (
	"bytes"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strconv"
	"time"

	"github.com/aurimasniekis/go-x/policy/core"
	"github.com/aurimasniekis/go-x/policy/core/internal/document"
	"github.com/aurimasniekis/go-x/policy/core/policytest"
)

// The codes of error answers.
const (
	CodeBadRequest       = "bad_request"        // 400, or 415 for a body that is not JSON
	CodeRequestTooLarge  = "request_too_large"  // 413
	CodeBusy             = "busy"               // 429
	CodeDeadline         = "deadline"           // 503
	CodeInvalidPolicy    = "invalid_policy"     // 422
	CodeInvalidSchema    = "invalid_schema"     // 422
	CodeInvalidSuite     = "invalid_suite"      // 422
	CodeTooManyRules     = "too_many_rules"     // 422
	CodeTooManyCases     = "too_many_cases"     // 422
	CodeResponseTooLarge = "response_too_large" // 422
	CodeInternal         = "internal"           // 500
)

// Request is the body of every route. Each route reads the members it names.
type Request struct {
	// Set is the policies of validate, evaluate, explain and test.
	Set *Set `json:"set,omitempty"`
	// Before and After are the policies of compare.
	Before *Set `json:"before,omitempty"`
	After  *Set `json:"after,omitempty"`
	// Schema is the schema of the input, in the form policy.ParseSchema reads.
	// Without one, Dynamic must be true.
	Schema  jsontext.Value `json:"schema,omitempty"`
	Dynamic bool           `json:"dynamic,omitzero"`
	// Input and Now are for evaluate and explain.
	Input any       `json:"input,omitempty"`
	Now   time.Time `json:"now,omitzero"`
	// Suite is the test file of test and compare, as policytest.ParseJSON reads
	// it. compare ignores the expectations.
	Suite jsontext.Value `json:"suite,omitempty"`
}

// Set is policy.Set with each policy as a JSON object or a string of YAML.
type Set struct {
	Layers []Layer `json:"layers"`
}

// Layer is one layer of a Set.
type Layer struct {
	Name     string           `json:"name"`
	Mode     policy.Mode      `json:"mode"`
	Policies []jsontext.Value `json:"policies"`
}

// Response is the body of every answer. Only the members of the route are set,
// and empty ones are left out. With Error there is no Decision.
type Response struct {
	Revision   string                 `json:"revision,omitempty"` // validate, evaluate, explain, test
	Decision   *policy.Decision       `json:"decision,omitempty"`
	Trace      *policy.Trace          `json:"trace,omitempty"`
	Report     *policytest.Report     `json:"report,omitempty"`
	Comparison *policytest.Comparison `json:"comparison,omitempty"`
	// Error is why there is no result. evaluate and explain answer 200 with the
	// codes "indeterminate" and "invalid_input": that is what the policies do
	// with this input.
	Error *Error `json:"error,omitempty"`
	// Problems says what is wrong and where, in every answer with status 422.
	// Document is the JSON Pointer of the part of the request it is about, such
	// as /set/layers/0/policies/1. Line, column and path are within that part:
	// within the text of a policy given as a string of YAML, else within the
	// JSON value as sent.
	Problems *[]policy.Problem `json:"problems,omitempty"`
	// Vocabulary is the answer of vocabulary.
	Vocabulary *policy.Vocabulary `json:"vocabulary,omitempty"`
}

// Error says what went wrong.
type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// failure is an error answer with its status.
type failure struct {
	status   int
	code     string
	message  string
	problems []policy.Problem
}

func (f *failure) Error() string { return f.message }

func unprocessable(code, message string) error {
	return &failure{status: http.StatusUnprocessableEntity, code: code, message: message}
}

// refused is the answer for an err about the part of the request at document.
func refused(code, document string, err error, sources ...*policy.Source) error {
	return &failure{
		status: http.StatusUnprocessableEntity, code: code, message: err.Error(),
		problems: at(document, policy.Problems(err, sources...)),
	}
}

// at fills in the document of the problems that name none.
func at(document string, problems []policy.Problem) []policy.Problem {
	for i := range problems {
		if problems[i].Document == "" {
			problems[i].Document = document
		}
	}
	return problems
}

func badRequest(msg string) error {
	return &failure{status: http.StatusBadRequest, code: CodeBadRequest, message: msg}
}

// Handler serves the playground.
type Handler struct {
	engine *policy.Engine
	cfg    config
	slots  chan struct{}
	mux    *http.ServeMux
}

// New returns a Handler. Errors wrap ErrInvalidOption, and also
// policy.ErrInvalidOption or policy.ErrInvalidSchema where the engine refuses a
// declaration or a limit.
func New(opts ...Option) (*Handler, error) {
	cfg := config{
		limits: DefaultLimits(), clock: time.Now,
		timeout: DefaultTimeout, concurrent: DefaultMaxConcurrent,
		maxRequest: DefaultMaxRequestBytes, maxResponse: DefaultMaxResponseBytes,
		maxRules: DefaultMaxRules, maxCases: DefaultMaxCases,
	}
	for _, opt := range opts {
		if err := opt(&cfg); err != nil {
			return nil, err
		}
	}
	engine, err := policy.New(append([]policy.Option{policy.WithLimits(cfg.limits)}, cfg.engine...)...)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidOption, err)
	}
	h := &Handler{engine: engine, cfg: cfg, slots: make(chan struct{}, cfg.concurrent), mux: http.NewServeMux()}
	for name, run := range map[string]action{
		"validate": h.validate, "evaluate": h.evaluate, "explain": h.explain,
		"test": h.test, "compare": h.compare, "vocabulary": h.vocabulary,
	} {
		h.mux.Handle("POST /"+name, h.route(run))
	}
	return h, nil
}

// ServeHTTP implements http.Handler.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) { h.mux.ServeHTTP(w, r) }

type action func(context.Context, *Request) (Response, error)

func (h *Handler) route(run action) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Requiring this type keeps other sites' pages from posting here
		// without a preflight, which the handler does not answer.
		if t, _, err := mime.ParseMediaType(r.Header.Get("Content-Type")); err != nil || t != "application/json" {
			h.fail(w, &failure{status: http.StatusUnsupportedMediaType, code: CodeBadRequest, message: "Content-Type must be application/json"})
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, int64(h.cfg.maxRequest)))
		if err != nil {
			if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
				h.fail(w, &failure{
					status: http.StatusRequestEntityTooLarge, code: CodeRequestTooLarge,
					message: fmt.Sprintf("the request is over %d bytes", h.cfg.maxRequest),
				})
				return
			}
			h.fail(w, badRequest("the request cannot be read"))
			return
		}
		status, out, err := h.work(r.Context(), run, body)
		if err != nil {
			h.fail(w, err)
			return
		}
		send(w, status, out)
	})
}

// work does one request while holding a slot, and encodes the answer before the
// slot is free again.
func (h *Handler) work(ctx context.Context, run action, body []byte) (int, []byte, error) {
	select {
	case h.slots <- struct{}{}:
		defer func() { <-h.slots }()
	default:
		return 0, nil, &failure{status: http.StatusTooManyRequests, code: CodeBusy, message: "too many requests at once"}
	}
	ctx, cancel := context.WithTimeout(ctx, h.cfg.timeout)
	defer cancel()
	var req Request
	if err := document.Unmarshal(body, &req); err != nil {
		return 0, nil, badRequest(err.Error())
	}
	res, err := run(ctx, &req)
	// Whatever came out of a request that ran out of time is not an answer.
	if ctx.Err() != nil {
		return 0, nil, &failure{status: http.StatusServiceUnavailable, code: CodeDeadline, message: "the request took too long"}
	}
	if err != nil {
		return 0, nil, err
	}
	out := &limited{max: h.cfg.maxResponse}
	if err := json.MarshalWrite(out, res, json.Deterministic(true)); err != nil {
		if out.full {
			return 0, nil, h.tooLarge()
		}
		return 0, nil, fmt.Errorf("playground: encode: %w", err)
	}
	return http.StatusOK, out.buf.Bytes(), nil
}

// tooLarge is the answer for one over the response limit.
func (h *Handler) tooLarge() error {
	return unprocessable(CodeResponseTooLarge, fmt.Sprintf("the answer is over %d bytes", h.cfg.maxResponse))
}

// limited is a buffer that stops at max bytes.
type limited struct {
	buf  bytes.Buffer
	max  int
	full bool
}

var errFull = errors.New("playground: response too large")

func (l *limited) Write(p []byte) (int, error) {
	if len(p) > l.max-l.buf.Len() {
		l.full = true
		return 0, errFull
	}
	n, err := l.buf.Write(p)
	if err != nil {
		return n, fmt.Errorf("playground: %w", err)
	}
	return n, nil
}

func (h *Handler) fail(w http.ResponseWriter, err error) {
	f, ok := errors.AsType[*failure](err)
	if !ok {
		f = &failure{status: http.StatusInternalServerError, code: CodeInternal, message: "the request failed"}
	}
	res := Response{Error: &Error{Code: f.code, Message: f.message}}
	if f.status == http.StatusUnprocessableEntity {
		problems := f.problems
		if len(problems) == 0 {
			// A bound of the handler is not about one place.
			problems = []policy.Problem{policy.Problem(document.Clean(document.Problem{Message: f.message}))}
		}
		res.Problems = &problems
	}
	// A message can quote a request in the middle of a character.
	out, err := json.Marshal(res, jsontext.AllowInvalidUTF8(true))
	if err != nil {
		out = nil
	}
	if f.status == http.StatusTooManyRequests {
		w.Header().Set("Retry-After", "1")
	}
	send(w, f.status, out)
}

func send(w http.ResponseWriter, status int, body []byte) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	// A client that has gone cannot be told anything.
	_, _ = w.Write(body)
}

func (h *Handler) schema(req *Request) (*policy.Schema, error) {
	switch {
	case len(req.Schema) > 0 && req.Dynamic:
		return nil, badRequest("give a schema or dynamic, not both")
	case req.Dynamic:
		return policy.Dynamic(), nil
	case len(req.Schema) == 0:
		return nil, badRequest("a schema is needed, or \"dynamic\": true")
	}
	s, err := policy.ParseSchema(req.Schema)
	if err != nil {
		return nil, refused(CodeInvalidSchema, "/schema", err)
	}
	return s, nil
}

// compile parses the policies of a set and compiles them.
func (h *Handler) compile(ctx context.Context, name string, set *Set, schema *policy.Schema) (*policy.Program, error) {
	if set == nil {
		return nil, badRequest(name + " is needed")
	}
	out, err := h.parseSet(ctx, name, set)
	if err != nil {
		return nil, err
	}
	program, err := h.engine.Compile(ctx, out, schema)
	switch {
	case errors.Is(err, policy.ErrInvalidSchema):
		return nil, refused(CodeInvalidSchema, "/schema", err)
	case err != nil:
		// Only a refused set pays for the positions.
		return nil, refused(CodeInvalidPolicy, "/"+name, err, sources(name, set)...)
	}
	return program, nil
}

// parseSet parses the policies of a set and bounds their rules. After a policy
// that cannot be parsed it goes on, to report the others too, until it has
// MaxProblems or too many rules.
func (h *Handler) parseSet(ctx context.Context, name string, set *Set) (policy.Set, error) {
	var bad *failure
	rules := 0
	out := policy.Set{Layers: make([]policy.Layer, len(set.Layers))}
	for i, l := range set.Layers {
		out.Layers[i] = policy.Layer{Name: l.Name, Mode: l.Mode}
		for j, raw := range l.Policies {
			if err := ctx.Err(); err != nil {
				return out, fmt.Errorf("playground: %w", err)
			}
			p, err := parse(raw)
			if err != nil {
				f, ok := errors.AsType[*failure](refused(CodeInvalidPolicy, place(name, i, j), err))
				switch {
				case !ok:
				case bad == nil:
					bad = f
				default:
					bad.problems = append(bad.problems, f.problems...)
				}
				if bad != nil && len(bad.problems) >= policy.MaxProblems {
					bad.problems = bad.problems[:policy.MaxProblems]
					return out, bad
				}
				continue
			}
			n := len(p.Rules)
			if p.Default != nil {
				n++
			}
			if rules += max(n, 1); rules > h.cfg.maxRules {
				if bad != nil {
					return out, bad
				}
				return out, unprocessable(CodeTooManyRules, fmt.Sprintf("the set has more than %d rules", h.cfg.maxRules))
			}
			out.Layers[i].Policies = append(out.Layers[i].Policies, p)
		}
	}
	if bad != nil {
		return out, bad
	}
	return out, nil
}

// place is the JSON Pointer of a policy of the request.
func place(name string, layer, index int) string {
	return "/" + name + "/layers/" + strconv.Itoa(layer) + "/policies/" + strconv.Itoa(index)
}

// sources gives the positions of the policies of a set that has been parsed.
func sources(name string, set *Set) []*policy.Source {
	var out []*policy.Source
	for i, l := range set.Layers {
		for j, raw := range l.Policies {
			var source *policy.Source
			var err error
			if text, ok := yamlText(raw); ok {
				_, source, err = policy.ParseYAMLSource(place(name, i, j), text)
			} else {
				_, source, err = policy.ParseJSONSource(place(name, i, j), raw)
			}
			if err == nil {
				out = append(out, source)
			}
		}
	}
	return out
}

// yamlText is the policy of a request given as a string.
func yamlText(raw jsontext.Value) ([]byte, bool) {
	var text string
	if raw.Kind() != '"' || json.Unmarshal(raw, &text) != nil {
		return nil, false
	}
	return []byte(text), true
}

func parse(raw jsontext.Value) (policy.Policy, error) {
	var (
		p   policy.Policy
		err error
	)
	if text, ok := yamlText(raw); ok {
		p, err = policy.ParseYAML(text)
	} else {
		p, err = policy.ParseJSON(raw)
	}
	if err != nil {
		return p, fmt.Errorf("playground: %w", err)
	}
	return p, nil
}

// vocabulary lists what the expressions of the request may use. The policies
// of the set, which may be left out, are parsed for their parameters only.
func (h *Handler) vocabulary(ctx context.Context, req *Request) (Response, error) {
	schema, err := h.schema(req)
	if err != nil {
		return Response{}, err
	}
	var policies []policy.Policy
	if req.Set != nil {
		set, err := h.parseSet(ctx, "set", req.Set)
		if err != nil {
			return Response{}, err
		}
		for _, l := range set.Layers {
			policies = append(policies, l.Policies...)
		}
	}
	// An answer holds at least these bytes, so nothing that would fit is refused.
	v, err := h.engine.Vocabulary(ctx, schema, h.cfg.maxResponse, policies...)
	switch {
	case errors.Is(err, policy.ErrVocabularyTooLarge):
		return Response{}, h.tooLarge()
	case errors.Is(err, policy.ErrInvalidSchema):
		return Response{}, refused(CodeInvalidSchema, "/schema", err)
	case err != nil:
		return Response{}, refused(CodeInvalidPolicy, "/set", err)
	}
	return Response{Vocabulary: &v}, nil
}

func (h *Handler) program(ctx context.Context, req *Request) (*policy.Program, error) {
	schema, err := h.schema(req)
	if err != nil {
		return nil, err
	}
	return h.compile(ctx, "set", req.Set, schema)
}

func (h *Handler) validate(ctx context.Context, req *Request) (Response, error) {
	p, err := h.program(ctx, req)
	if err != nil {
		return Response{}, err
	}
	return Response{Revision: p.Revision()}, nil
}

func (h *Handler) evaluate(ctx context.Context, req *Request) (Response, error) {
	p, err := h.program(ctx, req)
	if err != nil {
		return Response{}, err
	}
	d, err := p.Evaluate(ctx, req.Input, h.at(req))
	return decided(p, d, nil, err), nil
}

func (h *Handler) explain(ctx context.Context, req *Request) (Response, error) {
	p, err := h.program(ctx, req)
	if err != nil {
		return Response{}, err
	}
	d, trace, err := p.Explain(ctx, req.Input, h.at(req))
	return decided(p, d, trace, err), nil
}

// decided is the answer of evaluate and explain. After an error there is no
// decision to show, only why.
func decided(p *policy.Program, d policy.Decision, trace *policy.Trace, err error) Response {
	res := Response{Revision: p.Revision(), Trace: trace, Error: evaluationError(err)}
	if res.Error == nil {
		res.Decision = &d
	}
	return res
}

func (h *Handler) at(req *Request) policy.EvalOption {
	if req.Now.IsZero() {
		return policy.At(h.cfg.clock())
	}
	return policy.At(req.Now)
}

// evaluationError describes what Evaluate returned. The context's error is
// answered by work.
func evaluationError(err error) *Error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, policy.ErrInvalidInput):
		return &Error{Code: string(policytest.OutcomeInvalidInput), Message: err.Error()}
	default:
		return &Error{Code: string(policytest.OutcomeIndeterminate), Message: err.Error()}
	}
}

func (h *Handler) suite(req *Request) (policytest.Suite, error) {
	if len(req.Suite) == 0 {
		return policytest.Suite{}, badRequest("suite is needed")
	}
	s, err := policytest.ParseJSON(req.Suite)
	if err != nil {
		return s, refused(CodeInvalidSuite, "/suite", err)
	}
	if len(s.Cases) > h.cfg.maxCases {
		return s, unprocessable(CodeTooManyCases, fmt.Sprintf("the suite has more than %d cases", h.cfg.maxCases))
	}
	return s, nil
}

// testOptions bounds what a run keeps by what an answer may hold.
func (h *Handler) testOptions() []policytest.Option {
	return []policytest.Option{policytest.WithClock(h.cfg.clock), policytest.WithMaxDetail(h.cfg.maxResponse)}
}

// testError is the answer for an err of running or comparing the suite.
func testError(suite jsontext.Value, err error) error {
	if errors.Is(err, policytest.ErrTooLarge) {
		return refused(CodeResponseTooLarge, "/suite", err)
	}
	// Only a run needs expectations, so the parser did not give the place.
	if e, ok := errors.AsType[*document.Error](err); ok {
		tree, _ := document.JSONTree(suite)
		err = document.Locate(e, tree, nil, nil, true)
	}
	return refused(CodeInvalidSuite, "/suite", err)
}

func (h *Handler) test(ctx context.Context, req *Request) (Response, error) {
	suite, err := h.suite(req)
	if err != nil {
		return Response{}, err
	}
	p, err := h.program(ctx, req)
	if err != nil {
		return Response{}, err
	}
	report, err := policytest.Run(ctx, p, suite, h.testOptions()...)
	if err != nil {
		return Response{}, testError(req.Suite, err)
	}
	return Response{Revision: p.Revision(), Report: &report}, nil
}

func (h *Handler) compare(ctx context.Context, req *Request) (Response, error) {
	suite, err := h.suite(req)
	if err != nil {
		return Response{}, err
	}
	schema, err := h.schema(req)
	if err != nil {
		return Response{}, err
	}
	before, err := h.compile(ctx, "before", req.Before, schema)
	if err != nil {
		return Response{}, err
	}
	after, err := h.compile(ctx, "after", req.After, schema)
	if err != nil {
		return Response{}, err
	}
	c, err := policytest.Compare(ctx, before, after, suite.Cases, h.testOptions()...)
	if err != nil {
		return Response{}, testError(req.Suite, err)
	}
	return Response{Comparison: &c}, nil
}
