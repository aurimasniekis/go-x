package jevtest

import (
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"sync"
	"testing"
)

// APIKey is the bearer token a [Server] accepts unless [WithAPIKey] says
// otherwise.
const APIKey = "jevtest-key"

// Question is a question as the server received it.
type Question struct {
	// Type is "noul", "choice" or "score".
	Type string
	// Instructions is the question text.
	Instructions string
	// Criteria is the raw criteria: an object for choice and noul, an
	// array for score; nil when none were sent.
	Criteria json.RawMessage
}

// Call is one request the server received.
type Call struct {
	// Header holds the request headers.
	Header http.Header
	// Model is the requested model.
	Model string
	// State is the raw state.
	State json.RawMessage
	// Questions are the questions by name.
	Questions map[string]Question
	// Body is the request body as sent.
	Body []byte
	// LongContext reports whether the long-context header was set.
	LongContext bool
}

// Reply is what a [Server] answers one call with.
type Reply struct {
	// Status is the HTTP status; zero means 200.
	Status int
	// Header holds extra response headers, such as Retry-After.
	Header http.Header
	// Body is the response body: a json.RawMessage, string or []byte is
	// sent as it is, anything else is JSON encoded.
	Body any
	// Hang makes the server wait for the client to give up, to model a
	// stalled service, before the status and body are used.
	Hang bool
}

// Server is a fake Jev service. Create it with [NewServer].
type Server struct {
	// URL is the base URL for jev.WithBaseURL.
	URL string

	srv    *httptest.Server
	key    string
	mu     sync.Mutex
	queue  []Reply
	handle func(Call) Reply
	calls  []Call
	models []Model
}

// Model is one entry of the fake model list.
type Model struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	ReleaseDate string `json:"release_date"`
}

// Option configures a [Server].
type Option func(*Server)

// WithAPIKey sets the bearer token the server accepts; the default is
// [APIKey].
func WithAPIKey(key string) Option { return func(s *Server) { s.key = key } }

// WithModels sets the list GET /v1/models returns; the default is a single
// "jev-latest" alias.
func WithModels(m ...Model) Option { return func(s *Server) { s.models = m } }

// NewServer starts a fake server that is closed when t finishes.
func NewServer(tb testing.TB, opts ...Option) *Server {
	tb.Helper()
	s := Start(opts...)
	tb.Cleanup(s.Close)
	return s
}

// Start starts a fake server without a test, for examples and programs.
// Call [Server.Close] when done.
func Start(opts ...Option) *Server {
	s := &Server{key: APIKey, models: []Model{{Name: "jev-latest", Description: "General-purpose system one model.", ReleaseDate: "2026-09-15"}}}
	for _, o := range opts {
		o(s)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/systemone", s.systemOne)
	mux.HandleFunc("GET /v1/models", s.listModels)
	s.srv = httptest.NewServer(mux)
	s.URL = s.srv.URL
	return s
}

// Close shuts the server down. NewServer registers it to run when the test
// ends; call it earlier to model a service that is gone.
func (s *Server) Close() { s.srv.Close() }

// Enqueue appends replies, each used for one call, ahead of the default
// behavior.
func (s *Server) Enqueue(r ...Reply) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.queue = append(s.queue, r...)
}

// Handle sets a function that computes the reply of every call that has no
// queued reply. nil restores the uniform default.
func (s *Server) Handle(f func(Call) Reply) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.handle = f
}

// Calls returns a copy of the system-one calls received so far.
func (s *Server) Calls() []Call {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Call(nil), s.calls...)
}

func (s *Server) authorized(w http.ResponseWriter, r *http.Request) bool {
	if r.Header.Get("Authorization") != "Bearer "+s.key {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"detail": "Invalid API key"}, nil)
		return false
	}
	return true
}

func (s *Server) listModels(w http.ResponseWriter, r *http.Request) {
	if !s.authorized(w, r) {
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"models": s.models}, nil)
}

func (s *Server) systemOne(w http.ResponseWriter, r *http.Request) {
	if !s.authorized(w, r) {
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "unreadable body"}, nil)
		return
	}
	var req struct {
		Model     string              `json:"model"`
		State     json.RawMessage     `json:"state"`
		Questions map[string]Question `json:"questions"`
	}
	if err := json.Unmarshal(body, &req); err != nil || len(req.Questions) == 0 || len(req.State) == 0 {
		writeJSON(w, http.StatusUnprocessableEntity, map[string]any{"detail": []map[string]any{{"loc": []any{"body"}, "msg": "Field required", "type": "missing"}}}, nil)
		return
	}
	call := Call{Header: r.Header.Clone(), Model: req.Model, State: req.State, Questions: req.Questions, Body: body, LongContext: r.Header.Get("TypeSafe-Danger-Zone-Long-Context") == "true"}

	s.mu.Lock()
	s.calls = append(s.calls, call)
	var reply Reply
	switch {
	case len(s.queue) > 0:
		reply, s.queue = s.queue[0], s.queue[1:]
		s.mu.Unlock()
	case s.handle != nil:
		h := s.handle
		s.mu.Unlock()
		reply = h(call)
	default:
		s.mu.Unlock()
		reply = defaultReply(call)
	}
	if reply.Hang {
		<-r.Context().Done()
		return
	}
	status := reply.Status
	if status == 0 {
		status = http.StatusOK
	}
	writeJSON(w, status, reply.Body, reply.Header)
}

func writeJSON(w http.ResponseWriter, status int, body any, h http.Header) {
	maps.Copy(w.Header(), h)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	switch b := body.(type) {
	case nil:
	case json.RawMessage:
		_, _ = w.Write(b)
	case []byte:
		_, _ = w.Write(b)
	case string:
		_, _ = w.Write([]byte(b))
	default:
		_ = json.NewEncoder(w).Encode(b)
	}
}

// Answer is the answer to one question in an [OK] reply; build it with
// [Noul], [Choice] or [Score], or pass any JSON-encodable map to model a
// reply this package has no helper for.
type Answer any

// Noul is a Noul answer with the probability p of yes.
func Noul(p float64) Answer { return map[string]any{"type": "noul", "noul": p} }

// Choice is a Choice answer: chosen is the pick, confidence the service's
// confidence and probs the probability of every option.
func Choice(chosen string, confidence float64, probs map[string]float64) Answer {
	return map[string]any{"type": "choice", "choice": chosen, "confidence": confidence, "probabilities": probs}
}

// Score is a Score answer over the given level descriptions: score is the
// expected score, probs the probability of each level in order.
func Score(score, confidence float64, levels []string, probs []float64) Answer {
	legend, p := map[string]string{}, map[string]float64{}
	for i, l := range levels {
		legend[strconv.Itoa(i)] = l
	}
	for i, v := range probs {
		p[strconv.Itoa(i)] = v
	}
	return map[string]any{"type": "score", "score": score, "confidence": confidence, "legend": legend, "probabilities": p}
}

// OK builds a successful reply for model with the given answers by question
// name and token counts.
func OK(model string, in, out int64, answers map[string]Answer) Reply {
	return Reply{Body: map[string]any{
		"model":   model,
		"answers": answers,
		"usage":   map[string]int64{"input_tokens": in, "output_tokens": out},
	}}
}

// Fail builds an error reply with a string detail, the shape of HTTP 400 and
// 401 failures.
func Fail(status int, detail string) Reply {
	return Reply{Status: status, Body: map[string]any{"detail": detail}}
}

// Invalid builds an HTTP 422 reply with one validation item at loc.
func Invalid(loc []any, msg, typ string) Reply {
	return Reply{Status: http.StatusUnprocessableEntity, Body: map[string]any{"detail": []map[string]any{{"loc": loc, "msg": msg, "type": typ}}}}
}

// defaultReply answers every question uniformly.
func defaultReply(c Call) Reply {
	answers := map[string]Answer{}
	for name, q := range c.Questions {
		switch q.Type {
		case "noul":
			answers[name] = Noul(0.5)
		case "choice":
			var crit map[string]json.RawMessage
			_ = json.Unmarshal(q.Criteria, &crit)
			keys := make([]string, 0, len(crit))
			for k := range crit {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			probs := map[string]float64{}
			for _, k := range keys {
				probs[k] = 1 / float64(len(keys))
			}
			if len(keys) > 0 {
				answers[name] = Choice(keys[0], 1/float64(len(keys)), probs)
			}
		case "score":
			var levels []string
			_ = json.Unmarshal(q.Criteria, &levels)
			probs := make([]float64, len(levels))
			for i := range probs {
				probs[i] = 1 / float64(len(levels))
			}
			answers[name] = Score(float64(len(levels)-1)/2, 1/float64(max(len(levels), 1)), levels, probs)
		default:
			answers[name] = map[string]any{"type": q.Type}
		}
	}
	return OK(c.Model, int64(len(c.Body)/4), 0, answers)
}
