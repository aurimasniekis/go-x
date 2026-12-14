package dreamer

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing/fstest"
	"unicode"

	"github.com/aurimasniekis/go-x/llm/core"
	"github.com/aurimasniekis/go-x/llm/memory"
)

// ModelOption configures [Model].
type ModelOption func(*modelBackend)

// WithPricing sets the model's prices, so that [Spend.Cost] is known and
// [Budget.MaxCost] can be enforced.
func WithPricing(p core.Pricing) ModelOption {
	return func(m *modelBackend) { m.pricing = &p }
}

// WithRequest lets the caller adjust each request before it is sent, for
// example to set reasoning or sampling options. It must not remove the
// response format.
func WithRequest(fn func(*core.Request)) ModelOption {
	return func(m *modelBackend) { m.tweak = fn }
}

// Model returns a [Backend] that asks any llm/core provider for structured
// ops: one request per evidence chunk ([Budget.ChunkBytes]), each carrying
// the method, the current index, the notes most related to the chunk
// (within [Budget.NoteBytes]), open conflicts, expired notes, reviewer
// feedback and the chunk, and asking for a [Report] in JSON
// ([ReportSchema]). Ops accepted for one chunk are visible to the next.
//
// With [Budget.MaxCost] set (which needs [WithPricing]), the dream stops
// between chunks once the cost reaches it, returning [ErrBudget] with the ops
// so far.
func Model(p core.Provider, model string, opts ...ModelOption) Backend {
	m := &modelBackend{p: p, model: model}
	for _, o := range opts {
		o(m)
	}
	return m
}

type modelBackend struct {
	p       core.Provider
	model   string
	pricing *core.Pricing
	tweak   func(*core.Request)
}

// Dream implements [Backend].
func (m *modelBackend) Dream(ctx context.Context, in *Input) (*Output, error) {
	switch {
	case m.p == nil || m.model == "":
		return nil, errf(ErrInvalidOption, "model backend needs a provider and a model")
	case in.Budget.MaxCost.Amount > 0 && m.pricing == nil:
		return nil, errf(ErrInvalidOption, "a cost budget needs WithPricing")
	}
	chunks := chunkEvidence(in.Evidence, in.Budget.ChunkBytes)
	out := &Output{}
	noChange := true
	var summaries, raws []string
	for i, chunk := range chunks {
		req := m.request(in, chunk, i+1, len(chunks))
		resp, err := m.p.Generate(ctx, req)
		if err != nil {
			return nil, fmt.Errorf("dreamer: model request %d: %w", i+1, err)
		}
		out.Spend.Requests++
		out.Spend.Usage = addUsage(out.Spend.Usage, resp.Usage)
		if m.pricing != nil {
			if c, err := m.pricing.Cost(resp.Usage); err == nil {
				if sum, err := out.Spend.Cost.Add(c); err == nil {
					out.Spend.Cost = sum
				}
			}
		}
		raws = append(raws, resp.Text())
		rep, err := core.DecodeJSON[Report](resp)
		if err != nil {
			return nil, fmt.Errorf("%w: request %d: %w", ErrBadReport, i+1, err)
		}
		in.Check(ctx, rep.Ops)
		out.Report.Ops = append(out.Report.Ops, rep.Ops...)
		out.Report.Findings = append(out.Report.Findings, rep.Findings...)
		if s := strings.TrimSpace(rep.Summary); s != "" {
			summaries = append(summaries, s)
		}
		noChange = noChange && rep.NoChange
		if i < len(chunks)-1 && in.Budget.MaxCost.Amount > 0 && out.Spend.Cost.Amount >= in.Budget.MaxCost.Amount {
			out.Report.Summary = strings.Join(summaries, "\n")
			out.Raw = strings.Join(raws, "\n")
			return out, fmt.Errorf("%w: %s spent after %d of %d requests", ErrBudget, out.Spend.Cost, i+1, len(chunks))
		}
	}
	out.Report.Summary = strings.Join(summaries, "\n")
	out.Report.NoChange = noChange && len(out.Report.Ops) == 0
	out.Raw = strings.Join(raws, "\n")
	return out, nil
}

func (m *modelBackend) request(in *Input, chunk []Evidence, n, of int) *core.Request {
	cur := in.Current()
	notes, omitted := selectNotes(cur, chunk, in, in.Budget.NoteBytes)
	parts := promptParts{
		index:     currentIndex(cur, in.Budget.NoteBytes),
		notes:     notes,
		omitted:   omitted,
		conflicts: in.Conflicts,
		expired:   in.Expired,
		feedback:  in.Feedback,
		evidence:  chunk,
		chunk:     n,
		chunks:    of,
		today:     in.Now.Format("2006-01-02"),
	}
	maxOut := in.Budget.MaxOutputTokens
	req := &core.Request{
		Model:    m.model,
		System:   []core.Part{core.Text(systemPrompt(in.Instructions))},
		Messages: []core.Message{core.User(parts.render())},
		ResponseFormat: &core.ResponseFormat{
			Kind: core.FormatJSONSchema, Name: "dream_report", Schema: json.RawMessage(reportSchema), Strict: true,
		},
		MaxOutputTokens: &maxOut,
	}
	if m.tweak != nil {
		m.tweak(req)
	}
	return req
}

// currentIndex renders the index of files, cut to maxBytes.
func currentIndex(files []File, maxBytes int64) string {
	fsys := fstest.MapFS{}
	for _, f := range files {
		if strings.HasSuffix(strings.ToLower(f.Path), ".md") {
			fsys[f.Path] = &fstest.MapFile{Data: []byte(f.Content)}
		}
	}
	ix, err := memory.BuildIndex(fsys)
	if err != nil {
		return ""
	}
	return memory.Render(ix, memory.RenderOptions{MaxBytes: int(min(maxBytes, 1<<30)), OmitPinned: true})
}

// chunkEvidence splits items into chunks of at most size bytes of text; an
// item larger than size is a chunk of its own. No evidence is one empty
// chunk, so a dream still reviews conflicts and expired notes.
func chunkEvidence(items []Evidence, size int64) [][]Evidence {
	var out [][]Evidence
	var cur []Evidence
	var n int64
	for _, it := range items {
		l := int64(len(it.Text))
		if len(cur) > 0 && n+l > size {
			out = append(out, cur)
			cur, n = nil, 0
		}
		cur = append(cur, it)
		n += l
	}
	if len(cur) > 0 || len(out) == 0 {
		out = append(out, cur)
	}
	return out
}

// words returns the distinct lower-case words of at least four letters or
// digits in s.
func words(s string) map[string]bool {
	out := map[string]bool{}
	for w := range strings.FieldsFuncSeq(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	}) {
		if len([]rune(w)) >= 4 {
			out[w] = true
		}
	}
	return out
}

// selectNotes picks the notes a request shows in full, deterministically:
// first the notes in open conflicts and expired ones, then pinned notes,
// then those sharing the most words with the chunk, within budget bytes.
func selectNotes(files []File, chunk []Evidence, in *Input, budget int64) ([]File, int) {
	ev := map[string]bool{}
	for _, e := range chunk {
		for w := range words(e.Text) {
			ev[w] = true
		}
	}
	urgent := map[string]bool{}
	for _, c := range in.Conflicts {
		urgent[c.Sibling], urgent[c.Of] = true, true
	}
	for _, e := range in.Expired {
		urgent[e] = true
	}
	type cand struct {
		f     File
		rank  int
		score int
	}
	var cands []cand
	for _, f := range files {
		c := cand{f: f, rank: 3}
		switch {
		case urgent[f.Path]:
			c.rank = 0
		case pinned(f):
			c.rank = 1
		default:
			for w := range words(f.Path + " " + f.Content) {
				if ev[w] {
					c.score++
				}
			}
			if c.score > 0 {
				c.rank = 2
			}
		}
		if c.rank < 3 {
			cands = append(cands, c)
		}
	}
	slices.SortFunc(cands, func(a, b cand) int {
		return cmp.Or(cmp.Compare(a.rank, b.rank), cmp.Compare(b.score, a.score), cmp.Compare(a.f.Path, b.f.Path))
	})
	var out []File
	var used int64
	for _, c := range cands {
		if used+int64(len(c.f.Content)) > budget {
			continue
		}
		used += int64(len(c.f.Content))
		out = append(out, c.f)
	}
	slices.SortFunc(out, func(a, b File) int { return cmp.Compare(a.Path, b.Path) })
	return out, len(files) - len(out)
}

func pinned(f File) bool {
	if !strings.HasSuffix(strings.ToLower(f.Path), ".md") {
		return false
	}
	n, err := memory.ParseNote(f.Path, []byte(f.Content))
	return err == nil && n.Pinned
}

// addUsage sums two usages category by category.
func addUsage(a, b core.Usage) core.Usage {
	add := func(x, y *int64) *int64 {
		switch {
		case x == nil:
			return y
		case y == nil:
			return x
		}
		return core.Int64(*x + *y)
	}
	return core.Usage{
		Input: add(a.Input, b.Input), Output: add(a.Output, b.Output),
		CacheRead: add(a.CacheRead, b.CacheRead), CacheWrite: add(a.CacheWrite, b.CacheWrite),
		Reasoning:          add(a.Reasoning, b.Reasoning),
		InputIncludesCache: b.InputIncludesCache || a.InputIncludesCache, OutputIncludesReasoning: b.OutputIncludesReasoning || a.OutputIncludesReasoning,
	}
}
