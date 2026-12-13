package jev_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/backoff"
	"github.com/aurimasniekis/go-x/llm/core"
	"github.com/aurimasniekis/go-x/llm/jev"
	"github.com/aurimasniekis/go-x/llm/jev/jevtest"
)

type mood string

const (
	calm  mood = "calm"
	angry mood = "angry"
)

// instantClock fires every timer at once and records the waits.
type instantClock struct {
	mu    sync.Mutex
	now   time.Time
	waits []time.Duration
}

func (c *instantClock) Now() time.Time { return c.now }

func (c *instantClock) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.waits = append(c.waits, d)
	ch := make(chan time.Time, 1)
	ch <- c.now
	return ch
}

func newClient(t *testing.T, s *jevtest.Server, opts ...jev.Option) (*jev.Client, *instantClock) {
	t.Helper()
	clk := &instantClock{now: time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)}
	base := []jev.Option{jev.WithBaseURL(s.URL), jev.WithClock(clk), jev.WithBackoff(backoff.Policy{Base: time.Second, Factor: 2})}
	c, err := jev.New(jevtest.APIKey, append(base, opts...)...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return c, clk
}

func TestConformance(t *testing.T) {
	t.Parallel()
	jevtest.Run(t, func(t *testing.T, s *jevtest.Server) *jev.Client {
		t.Helper()
		c, _ := newClient(t, s, jev.WithMaxAttempts(1))
		return c
	})
}

func TestNewOptions(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		key  string
		opt  jev.Option
	}{
		{"empty key", "", nil},
		{"bad base url", "k", jev.WithBaseURL("ftp://x")},
		{"no host", "k", jev.WithBaseURL("http://")},
		{"empty model", "k", jev.WithModel("")},
		{"nil http client", "k", jev.WithHTTPClient(nil)},
		{"nil clock", "k", jev.WithClock(nil)},
		{"zero attempts", "k", jev.WithMaxAttempts(0)},
		{"bad policy", "k", jev.WithBackoff(backoff.Policy{Factor: 0.5})},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := jev.New(tc.key, tc.opt); !errors.Is(err, jev.ErrInvalidOption) {
				t.Errorf("err = %v, want ErrInvalidOption", err)
			}
		})
	}
	if _, err := jev.New("k", nil, jev.WithTimeout(0), jev.WithLongContext(true), jev.WithRetryAmbiguous(true)); err != nil {
		t.Errorf("valid options: %v", err)
	}
}

func TestDecideRejectsBadInput(t *testing.T) {
	t.Parallel()
	s := jevtest.NewServer(t)
	c, _ := newClient(t, s)
	noul := jev.Noul("a", "?")
	tests := []struct {
		name  string
		state jev.State
		qs    []jev.Question
		want  error
	}{
		{"zero state", jev.State{}, []jev.Question{noul}, jev.ErrInvalidState},
		{"scalar state", jev.Object(42), []jev.Question{noul}, jev.ErrInvalidState},
		{"unencodable state", jev.Object(make(chan int)), []jev.Question{noul}, jev.ErrInvalidState},
		{"no questions", jev.Text("x"), nil, jev.ErrInvalidQuestion},
		{"nil question", jev.Text("x"), []jev.Question{nil}, jev.ErrInvalidQuestion},
		{"empty name", jev.Text("x"), []jev.Question{jev.Noul("", "?")}, jev.ErrInvalidQuestion},
		{"duplicate name", jev.Text("x"), []jev.Question{noul, noul}, jev.ErrInvalidQuestion},
		{"choice without options", jev.Text("x"), []jev.Question{jev.Choice[mood]("c", "?")}, jev.ErrInvalidQuestion},
		{"choice empty value", jev.Text("x"), []jev.Question{jev.Choice("c", "?", jev.Opt(mood(""), ""))}, jev.ErrInvalidQuestion},
		{"choice duplicate value", jev.Text("x"), []jev.Question{jev.Choice("c", "?", jev.Opt(calm, ""), jev.Opt(calm, ""))}, jev.ErrInvalidQuestion},
		{"score without levels", jev.Text("x"), []jev.Question{jev.Score("s", "?")}, jev.ErrInvalidQuestion},
		{"score too many levels", jev.Text("x"), []jev.Question{jev.Score("s", "?", make([]string, jev.MaxScoreLevels+1)...)}, jev.ErrInvalidQuestion},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if _, err := c.Decide(t.Context(), tc.state, tc.qs...); !errors.Is(err, tc.want) {
				t.Errorf("err = %v, want %v", err, tc.want)
			}
		})
	}
	if n := len(s.Calls()); n != 0 {
		t.Errorf("server saw %d calls, want 0", n)
	}
}

func TestDecideWire(t *testing.T) {
	t.Parallel()
	s := jevtest.NewServer(t)
	c, _ := newClient(t, s, jev.WithModel("jev-1.14.0"), jev.WithLongContext(true))
	type msg struct {
		Message string `json:"message"`
	}
	_, err := c.Decide(t.Context(), jev.Object(msg{"hi"}),
		jev.Noul("n", "Is it?").WithCriteria("yes means x", ""),
		jev.Choice("c", "Which?", jev.Opt(calm, "quiet")),
		jev.Score("s", "How much?", "low", "high"),
	)
	if err != nil {
		t.Fatalf("Decide: %v", err)
	}
	call := s.Calls()[0]
	if call.Model != "jev-1.14.0" || string(call.State) != `{"message":"hi"}` || !call.LongContext {
		t.Errorf("call = model %q state %s long %v", call.Model, call.State, call.LongContext)
	}
	if got := call.Header.Get("Authorization"); got != "Bearer "+jevtest.APIKey {
		t.Errorf("Authorization = %q", got)
	}
	if got := string(call.Questions["n"].Criteria); got != `{"true":"yes means x"}` {
		t.Errorf("noul criteria = %s", got)
	}
	if got := string(call.Questions["c"].Criteria); got != `{"calm":"quiet"}` {
		t.Errorf("choice criteria = %s", got)
	}
	if got := string(call.Questions["s"].Criteria); got != `["low","high"]` {
		t.Errorf("score criteria = %s", got)
	}
}

func TestAnswerErrors(t *testing.T) {
	t.Parallel()
	choice := jev.Choice("c", "?", jev.Opt(calm, ""), jev.Opt(angry, ""))
	score := jev.Score("s", "?", "a", "b")
	noul := jev.Noul("n", "?")
	tests := []struct {
		name    string
		answers map[string]jevtest.Answer
		check   func(*jev.Result) error
		want    error
	}{
		{"missing", map[string]jevtest.Answer{"x": jevtest.Noul(1)}, func(r *jev.Result) error { _, err := noul.Answer(r); return err }, jev.ErrNoAnswer},
		{"wrong type", map[string]jevtest.Answer{"n": jevtest.Choice("calm", 1, nil)}, func(r *jev.Result) error { _, err := noul.Answer(r); return err }, jev.ErrAnswerMismatch},
		{"noul without value", map[string]jevtest.Answer{"n": map[string]any{"type": "noul"}}, func(r *jev.Result) error { _, err := noul.Answer(r); return err }, jev.ErrAnswerMismatch},
		{"unoffered choice", map[string]jevtest.Answer{"c": jevtest.Choice("happy", 1, map[string]float64{"happy": 1})}, func(r *jev.Result) error { _, err := choice.Answer(r); return err }, jev.ErrAnswerMismatch},
		{"unoffered probability", map[string]jevtest.Answer{"c": jevtest.Choice("calm", 1, map[string]float64{"calm": 0.5, "sad": 0.5})}, func(r *jev.Result) error { _, err := choice.Answer(r); return err }, jev.ErrAnswerMismatch},
		{"choice without value", map[string]jevtest.Answer{"c": map[string]any{"type": "choice"}}, func(r *jev.Result) error { _, err := choice.Answer(r); return err }, jev.ErrAnswerMismatch},
		{"score without value", map[string]jevtest.Answer{"s": map[string]any{"type": "score"}}, func(r *jev.Result) error { _, err := score.Answer(r); return err }, jev.ErrAnswerMismatch},
		{"extra level", map[string]jevtest.Answer{"s": jevtest.Score(0, 1, []string{"a", "b", "c"}, []float64{0, 0, 1})}, func(r *jev.Result) error { _, err := score.Answer(r); return err }, jev.ErrAnswerMismatch},
		{"garbage answer", map[string]jevtest.Answer{"n": "oops"}, func(r *jev.Result) error { _, err := noul.Answer(r); return err }, jev.ErrAnswerMismatch},
		{"wrong field type", map[string]jevtest.Answer{"n": map[string]any{"type": "noul", "noul": "high"}}, func(r *jev.Result) error { _, err := noul.Answer(r); return err }, jev.ErrAnswerMismatch},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := jevtest.NewServer(t)
			c, _ := newClient(t, s)
			s.Enqueue(jevtest.OK("m", 1, 1, tc.answers))
			res, err := c.Decide(t.Context(), jev.Text("x"), noul)
			if err != nil {
				t.Fatalf("Decide: %v", err)
			}
			err = tc.check(res)
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if errors.Is(tc.want, jev.ErrAnswerMismatch) && !errors.Is(err, core.ErrProtocol) {
				t.Errorf("mismatch %v does not match core.ErrProtocol", err)
			}
		})
	}
}

func TestAnswerValues(t *testing.T) {
	t.Parallel()
	s := jevtest.NewServer(t)
	c, _ := newClient(t, s)
	choice := jev.Choice("c", "?", jev.Opt(calm, ""), jev.Opt(angry, ""))
	score := jev.Score("s", "?", "a", "b", "c")
	s.Enqueue(jevtest.OK("jev-1", 1_000_000, 10, map[string]jevtest.Answer{
		"c": jevtest.Choice("calm", 0.7, map[string]float64{"calm": 0.6, "angry": 0.4}),
		"s": jevtest.Score(1, 0.5, []string{"a", "b", "c"}, []float64{0.25, 0.5, 0.25}),
	}))
	res, err := c.Decide(t.Context(), jev.Text("x"), choice, score)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Has("c") || res.Has("zzz") {
		t.Error("Has is wrong")
	}
	ca, _ := choice.Answer(res)
	r := ca.Ranked()
	if len(r) != 2 || r[0].Value != calm || r[1].Value != angry || ca.Confidence != 0.7 || len(ca.Raw) == 0 {
		t.Errorf("ranked = %+v, answer %+v", r, ca)
	}
	sa, _ := score.Answer(res)
	if sa.Normalized() != 0.5 || sa.Levels[1].Probability != 0.5 || sa.Levels[2].Description != "c" {
		t.Errorf("score = %+v", sa)
	}
	if (jev.ScoreAnswer{}).Normalized() != 0 {
		t.Error("empty score normalizes to nonzero")
	}
	cost, err := res.Cost(core.Pricing{Currency: "USD", Input: "0.042", Output: "0"})
	if err != nil || cost.Amount != 420_000_000 { // 1M tokens at 0.042 per M, in 1e-10 units
		t.Errorf("cost = %+v, %v", cost, err)
	}
}

func TestErrorClassification(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		reply  jevtest.Reply
		want   error
		status int
	}{
		{"401", jevtest.Fail(401, "Invalid API key"), core.ErrAuthentication, 401},
		{"422", jevtest.Invalid([]any{"body", "questions", "q", 0}, "Field required", "missing"), core.ErrInvalidRequest, 422},
		{"400 string", jevtest.Fail(400, "bad"), core.ErrInvalidRequest, 400},
		{"400 context", jevtest.Reply{Status: 400, Body: map[string]any{"detail": map[string]any{"type": "max_tokens_exceeded", "message": "too long"}}}, core.ErrContextLength, 400},
		{"413", jevtest.Fail(413, "big"), core.ErrContextLength, 413},
		{"500 plain", jevtest.Reply{Status: 500, Body: "boom"}, core.ErrUpstream, 500},
		{"unparsable 400", jevtest.Reply{Status: 400, Body: "<html>"}, core.ErrInvalidRequest, 400},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := jevtest.NewServer(t)
			c, _ := newClient(t, s, jev.WithMaxAttempts(1))
			s.Enqueue(tc.reply)
			_, err := c.Decide(t.Context(), jev.Text("x"), jev.Noul("n", "?"))
			var ce *core.Error
			if !errors.Is(err, tc.want) || !errors.As(err, &ce) || ce.Status != tc.status || ce.Provider != "jev" {
				t.Fatalf("err = %v (%+v), want %v", err, ce, tc.want)
			}
		})
	}
}

func TestValidationErrorDetails(t *testing.T) {
	t.Parallel()
	s := jevtest.NewServer(t)
	c, _ := newClient(t, s)
	s.Enqueue(jevtest.Invalid([]any{"body", "questions", "q", 0}, "Field required", "missing"))
	_, err := c.Decide(t.Context(), jev.Text("x"), jev.Noul("q", "?"))
	var ve *jev.ValidationError
	if !errors.As(err, &ve) || len(ve.Issues) != 1 {
		t.Fatalf("err = %v", err)
	}
	if i := ve.Issues[0]; i.Loc != "body.questions.q.0" || i.Message != "Field required" || i.Type != "missing" {
		t.Errorf("issue = %+v", i)
	}
	if !strings.Contains(ve.Error(), "body.questions.q.0: Field required") {
		t.Errorf("Error() = %q", ve.Error())
	}
	if n := len(s.Calls()); n != 1 {
		t.Errorf("validation errors must not be retried; %d calls", n)
	}
}

func TestKeyIsScrubbed(t *testing.T) {
	t.Parallel()
	s := jevtest.NewServer(t)
	c, _ := newClient(t, s, jev.WithMaxAttempts(1))
	s.Enqueue(jevtest.Fail(400, "key "+jevtest.APIKey+" is bad"))
	_, err := c.Decide(t.Context(), jev.Text("x"), jev.Noul("n", "?"))
	if err == nil || strings.Contains(err.Error(), jevtest.APIKey) {
		t.Errorf("err = %v, want the key scrubbed", err)
	}
}

func TestRetries(t *testing.T) {
	t.Parallel()
	ok := jevtest.OK("m", 1, 1, map[string]jevtest.Answer{"n": jevtest.Noul(0.1)})
	rate := jevtest.Reply{Status: 429, Header: http.Header{"Retry-After": {"7"}}, Body: map[string]any{"detail": "slow down"}}
	tests := []struct {
		name      string
		opts      []jev.Option
		replies   []jevtest.Reply
		wantCalls int
		wantErr   error
		wantWaits []time.Duration
	}{
		{"rate limit honors Retry-After", nil, []jevtest.Reply{rate, ok}, 2, nil, []time.Duration{7 * time.Second}},
		{"overloaded uses backoff", nil, []jevtest.Reply{jevtest.Fail(529, "busy"), jevtest.Fail(529, "busy"), ok}, 3, nil, []time.Duration{time.Second, 2 * time.Second}},
		{"attempts exhausted", []jev.Option{jev.WithMaxAttempts(2)}, []jevtest.Reply{rate, rate, ok}, 2, core.ErrRateLimited, []time.Duration{7 * time.Second}},
		{"retries off", []jev.Option{jev.WithMaxAttempts(1)}, []jevtest.Reply{rate, ok}, 1, core.ErrRateLimited, nil},
		{"auth is not retried", nil, []jevtest.Reply{jevtest.Fail(401, "no"), ok}, 1, core.ErrAuthentication, nil},
		{"500 retried", nil, []jevtest.Reply{{Status: 500, Body: "x"}, ok}, 2, nil, []time.Duration{time.Second}},
		{"gateway timeout is ambiguous", nil, []jevtest.Reply{{Status: 504, Body: "x"}, ok}, 1, core.ErrTimeout, nil},
		{"ambiguous retried when asked", []jev.Option{jev.WithRetryAmbiguous(true)}, []jevtest.Reply{{Status: 504, Body: "x"}, ok}, 2, nil, []time.Duration{time.Second}},
		{"bad reply is ambiguous", nil, []jevtest.Reply{{Body: "not json"}, ok}, 1, core.ErrProtocol, nil},
		{"empty answers", nil, []jevtest.Reply{{Body: `{"model":"m","answers":{}}`}}, 1, core.ErrProtocol, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := jevtest.NewServer(t)
			c, clk := newClient(t, s, tc.opts...)
			s.Enqueue(tc.replies...)
			res, err := c.Decide(t.Context(), jev.Text("x"), jev.Noul("n", "?"))
			if tc.wantErr == nil && err != nil {
				t.Fatalf("err = %v", err)
			}
			if tc.wantErr != nil && !errors.Is(err, tc.wantErr) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
			if tc.wantErr == nil && res.Model != "m" {
				t.Errorf("model = %q", res.Model)
			}
			if n := len(s.Calls()); n != tc.wantCalls {
				t.Errorf("calls = %d, want %d", n, tc.wantCalls)
			}
			if len(clk.waits) != len(tc.wantWaits) {
				t.Fatalf("waits = %v, want %v", clk.waits, tc.wantWaits)
			}
			for i, w := range tc.wantWaits {
				if clk.waits[i] != w {
					t.Errorf("wait %d = %v, want %v", i, clk.waits[i], w)
				}
			}
		})
	}
}

func TestRetryAfterDate(t *testing.T) {
	t.Parallel()
	s := jevtest.NewServer(t)
	c, clk := newClient(t, s)
	date := clk.now.Add(30 * time.Second).Format(http.TimeFormat)
	s.Enqueue(jevtest.Reply{Status: 429, Header: http.Header{"Retry-After": {date}}, Body: "{}"},
		jevtest.OK("m", 1, 1, map[string]jevtest.Answer{"n": jevtest.Noul(0.1)}))
	if _, err := c.Decide(t.Context(), jev.Text("x"), jev.Noul("n", "?")); err != nil {
		t.Fatal(err)
	}
	if len(clk.waits) != 1 || clk.waits[0] != 30*time.Second {
		t.Errorf("waits = %v", clk.waits)
	}
}

func TestNetworkFailures(t *testing.T) {
	t.Parallel()
	t.Run("connection refused is retried then reported", func(t *testing.T) {
		t.Parallel()
		clk := &instantClock{now: time.Now()}
		// A closed port: start a server, take its address, shut it down.
		dead := jevtest.NewServer(t)
		deadURL := dead.URL
		dead.Close()
		c, err := jev.New("k", jev.WithBaseURL(deadURL), jev.WithClock(clk), jev.WithMaxAttempts(2))
		if err != nil {
			t.Fatal(err)
		}
		_, err = c.Decide(t.Context(), jev.Text("x"), jev.Noul("n", "?"))
		if !errors.Is(err, core.ErrNetwork) {
			t.Fatalf("err = %v, want ErrNetwork", err)
		}
		if len(clk.waits) != 1 {
			t.Errorf("a refused dial is safe to retry; waits = %v", clk.waits)
		}
	})
	t.Run("canceled", func(t *testing.T) {
		t.Parallel()
		s := jevtest.NewServer(t)
		c, _ := newClient(t, s)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		_, err := c.Decide(ctx, jev.Text("x"), jev.Noul("n", "?"))
		if !errors.Is(err, core.ErrCanceled) {
			t.Errorf("err = %v, want canceled", err)
		}
	})
	t.Run("per-attempt timeout", func(t *testing.T) {
		t.Parallel()
		s := jevtest.NewServer(t)
		c, _ := newClient(t, s, jev.WithTimeout(50*time.Millisecond), jev.WithMaxAttempts(1))
		s.Enqueue(jevtest.Reply{Hang: true})
		_, err := c.Decide(t.Context(), jev.Text("x"), jev.Noul("n", "?"))
		var ce *core.Error
		if !errors.Is(err, core.ErrTimeout) || !errors.As(err, &ce) || !ce.Executed {
			t.Errorf("err = %v, want an ambiguous timeout", err)
		}
	})
}

func TestModels(t *testing.T) {
	t.Parallel()
	s := jevtest.NewServer(t, jevtest.WithModels(jevtest.Model{Name: "jev-latest", ReleaseDate: "2026-09-15"}))
	c, _ := newClient(t, s)
	got, err := c.Models(t.Context())
	if err != nil || len(got) != 1 || got[0].Name != "jev-latest" || got[0].ReleaseDate != "2026-09-15" {
		t.Errorf("Models = %+v, %v", got, err)
	}
	bad, err := jev.New("wrong", jev.WithBaseURL(s.URL))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bad.Models(t.Context()); !errors.Is(err, core.ErrAuthentication) {
		t.Errorf("err = %v, want ErrAuthentication", err)
	}
}

func TestConcurrentDecide(t *testing.T) {
	t.Parallel()
	s := jevtest.NewServer(t)
	c, _ := newClient(t, s)
	q := jev.Noul("n", "?")
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			if _, err := c.Decide(t.Context(), jev.Text("x"), q); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if n := len(s.Calls()); n != 8 {
		t.Errorf("calls = %d", n)
	}
}

func TestHandleAndDefaults(t *testing.T) {
	t.Parallel()
	s := jevtest.NewServer(t)
	c, _ := newClient(t, s)
	s.Handle(func(call jevtest.Call) jevtest.Reply {
		return jevtest.OK(call.Model, 5, 0, map[string]jevtest.Answer{"n": jevtest.Noul(0.25)})
	})
	res, err := c.Decide(t.Context(), jev.Text("x"), jev.Noul("n", "?"))
	if err != nil {
		t.Fatal(err)
	}
	if a, _ := jev.Noul("n", "?").Answer(res); a.Probability != 0.25 || a.Yes(0.5) || !a.Yes(0.25) {
		t.Errorf("answer = %+v", a)
	}
	s.Handle(nil)
	sc := jev.Score("s", "?", "a", "b", "c")
	res, err = c.Decide(t.Context(), jev.Text("x"), sc, jev.Noul("n", "?"))
	if err != nil {
		t.Fatal(err)
	}
	if a, err := sc.Answer(res); err != nil || a.Score != 1 || a.Levels[0].Probability < 0.33 {
		t.Errorf("default score = %+v, %v", a, err)
	}
	if res.Usage.Input == nil || *res.Usage.Input <= 0 {
		t.Errorf("usage = %+v", res.Usage)
	}
}

func TestKeyNotLeaked(t *testing.T) {
	t.Parallel()
	const key = "sk-secret-key-123"
	c, err := jev.New(key)
	if err != nil {
		t.Fatal(err)
	}
	var buf strings.Builder
	slog.New(slog.NewTextHandler(&buf, nil)).Info("x", "c", c)
	for _, s := range []string{fmt.Sprintf("%v", c), fmt.Sprintf("%+v", c), fmt.Sprintf("%#v", c), buf.String()} {
		if strings.Contains(s, key) {
			t.Errorf("key leaked in %q", s)
		}
	}
}

func TestContextEnds(t *testing.T) {
	t.Parallel()
	t.Run("expired deadline", func(t *testing.T) {
		t.Parallel()
		s := jevtest.NewServer(t)
		c, _ := newClient(t, s)
		ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
		defer cancel()
		_, err := c.Decide(ctx, jev.Text("x"), jev.Noul("n", "?"))
		if !errors.Is(err, core.ErrTimeout) {
			t.Errorf("err = %v, want ErrTimeout", err)
		}
	})
	t.Run("canceled during wait", func(t *testing.T) {
		t.Parallel()
		s := jevtest.NewServer(t)
		ctx, cancel := context.WithCancel(t.Context())
		clk := &cancelClock{cancel: cancel}
		clk.now = time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
		c, err := jev.New(jevtest.APIKey, jev.WithBaseURL(s.URL), jev.WithClock(clk), jev.WithBackoff(backoff.Policy{Base: time.Second, Factor: 2}))
		if err != nil {
			t.Fatal(err)
		}
		s.Enqueue(jevtest.Fail(http.StatusTooManyRequests, "slow down"))
		_, err = c.Decide(ctx, jev.Text("x"), jev.Noul("n", "?"))
		if !errors.Is(err, core.ErrCanceled) {
			t.Errorf("err = %v, want ErrCanceled", err)
		}
	})
}

// cancelClock cancels the caller's context when a retry wait starts and
// never fires the timer.
type cancelClock struct {
	instantClock
	cancel context.CancelFunc
}

func (c *cancelClock) After(time.Duration) <-chan time.Time {
	c.cancel()
	return make(chan time.Time)
}

func TestAmbiguousMalformedReply(t *testing.T) {
	t.Parallel()
	for _, on := range []bool{false, true} {
		t.Run(fmt.Sprint("ambiguous=", on), func(t *testing.T) {
			t.Parallel()
			s := jevtest.NewServer(t)
			c, _ := newClient(t, s, jev.WithRetryAmbiguous(on))
			s.Enqueue(jevtest.Reply{Body: "<html>oops</html>"})
			_, err := c.Decide(t.Context(), jev.Text("x"), jev.Noul("n", "?"))
			if on && err != nil {
				t.Fatalf("err = %v, want the retry to succeed", err)
			}
			if !on && !errors.Is(err, core.ErrProtocol) {
				t.Fatalf("err = %v, want ErrProtocol without a retry", err)
			}
			if got := len(s.Calls()); on && got != 2 || !on && got != 1 {
				t.Errorf("calls = %d", got)
			}
		})
	}
}

func TestMaxTokensMatching(t *testing.T) {
	t.Parallel()
	s := jevtest.NewServer(t)
	c, _ := newClient(t, s, jev.WithMaxAttempts(1))
	q := jev.Noul("n", "?")
	s.Enqueue(jevtest.Invalid([]any{"body", "state"}, "bad", "value_error"))
	s.Enqueue(jevtest.Reply{Status: 422, Body: map[string]any{"detail": []any{map[string]any{"loc": []any{"body", "state"}, "msg": "bad", "type": "x", "input": "max_tokens_exceeded"}}}})
	for range 2 {
		if _, err := c.Decide(t.Context(), jev.Text("max_tokens_exceeded"), q); !errors.Is(err, core.ErrInvalidRequest) || errors.Is(err, core.ErrContextLength) {
			t.Errorf("err = %v, want ErrInvalidRequest only", err)
		}
	}
}

func TestRetryAfterMs(t *testing.T) {
	t.Parallel()
	s := jevtest.NewServer(t)
	c, clk := newClient(t, s)
	s.Enqueue(jevtest.Reply{Status: 429, Header: http.Header{"Retry-After-Ms": {"250"}, "Retry-After": {"5"}}, Body: map[string]any{"detail": "slow"}})
	if _, err := c.Decide(t.Context(), jev.Text("x"), jev.Noul("n", "?")); err != nil {
		t.Fatal(err)
	}
	if len(clk.waits) != 1 || clk.waits[0] != 250*time.Millisecond {
		t.Errorf("waits = %v, want [250ms]", clk.waits)
	}
}

func TestScoreLevelKeys(t *testing.T) {
	t.Parallel()
	q := jev.Score("s", "?", "a", "b")
	for _, key := range []string{"01", "1x", "+1", " 1", "1.0"} {
		s := jevtest.NewServer(t)
		c, _ := newClient(t, s, jev.WithMaxAttempts(1))
		s.Enqueue(jevtest.Reply{Body: map[string]any{"model": "m", "answers": map[string]any{"s": map[string]any{"score": 1.0, "confidence": 0.5, "probabilities": map[string]float64{"0": 0.5, key: 0.5}}}}})
		res, err := c.Decide(t.Context(), jev.Text("x"), q)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := q.Answer(res); err == nil {
			t.Errorf("key %q accepted", key)
		}
	}
}

func TestLoggerAndHandle(t *testing.T) {
	t.Parallel()
	s := jevtest.NewServer(t)
	var buf strings.Builder
	lg := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	c, _ := newClient(t, s, jev.WithLogger(lg))
	s.Enqueue(jevtest.Fail(http.StatusServiceUnavailable, "busy"))
	s.Handle(func(call jevtest.Call) jevtest.Reply {
		return jevtest.OK("m", 1, 1, map[string]jevtest.Answer{"n": jevtest.Noul(0.25)})
	})
	n := jev.Noul("n", "?")
	res, err := c.Decide(t.Context(), jev.Text("x"), n)
	if err != nil {
		t.Fatal(err)
	}
	if a, err := n.Answer(res); err != nil || a.Probability != 0.25 {
		t.Errorf("answer = %+v, %v", a, err)
	}
	if !strings.Contains(buf.String(), "jev: retrying") {
		t.Errorf("log = %q", buf.String())
	}
}
