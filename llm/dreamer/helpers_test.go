package dreamer_test

import (
	"encoding/json"
	"os"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/claude/headless/headlesstest"
	"github.com/aurimasniekis/go-x/llm/core"
	"github.com/aurimasniekis/go-x/llm/core/coretest"
	"github.com/aurimasniekis/go-x/llm/dreamer"
	"github.com/aurimasniekis/go-x/llm/memory"
)

func TestMain(m *testing.M) {
	headlesstest.Main()
	os.Exit(m.Run())
}

var (
	demo = memory.MustParseScope("project/demo")
	t0   = time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
)

// clock is a deterministic clock advancing one minute per call.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(time.Minute)
	return c.t
}

// ids returns sequential proposal IDs.
func ids() func() string {
	var mu sync.Mutex
	n := 0
	return func() string {
		mu.Lock()
		defer mu.Unlock()
		n++
		return "p" + strconv.Itoa(n)
	}
}

// legacyStores maps a store from newStore to a merging store over the same
// backend, which only tests of legacy conflict siblings use to write them.
var legacyStores sync.Map

func newStore(tb testing.TB) *memory.Store {
	tb.Helper()
	m := memory.NewMemory()
	s, err := memory.New(m, m, memory.WithRejectStale())
	if err != nil {
		tb.Fatal(err)
	}
	l, err := memory.New(m, m)
	if err != nil {
		tb.Fatal(err)
	}
	legacyStores.Store(s, l)
	return s
}

// legacyOf returns the merging store over the backend of s.
func legacyOf(s *memory.Store) *memory.Store {
	l, ok := legacyStores.Load(s)
	if !ok {
		panic("legacyOf: store is not from newStore")
	}
	return l.(*memory.Store) //nolint:errcheck,forcetypeassert // only newStore stores
}

// seed commits files to scope.
func seed(tb testing.TB, s *memory.Store, scope memory.Scope, files map[string]string) {
	tb.Helper()
	head, err := s.Collection(scope).Head(tb.Context())
	if err != nil {
		tb.Fatal(err)
	}
	var ch []memory.Change
	for p, c := range files {
		ch = append(ch, memory.Change{Op: memory.OpPut, Path: p, Data: []byte(c)})
	}
	if _, err := s.Commit(tb.Context(), scope, head, ch, memory.Meta{Author: "test"}); err != nil {
		tb.Fatal(err)
	}
}

func read(tb testing.TB, s *memory.Store, scope memory.Scope, p string) (string, bool) {
	tb.Helper()
	b, err := s.Collection(scope).ReadFile(tb.Context(), "", p)
	if err != nil {
		return "", false
	}
	return string(b), true
}

// reply is a scripted model reply carrying a report.
func reply(tb testing.TB, r dreamer.Report) coretest.Step {
	tb.Helper()
	b, err := json.Marshal(r)
	if err != nil {
		tb.Fatal(err)
	}
	in, out := int64(100), int64(50)
	return coretest.Step{Response: &core.Response{
		Parts: []core.Part{core.Text(string(b))}, Stop: core.StopEndTurn,
		Usage: core.Usage{Input: &in, Output: &out},
	}}
}

// changesOf returns the changes accepting p would commit.
func changesOf(tb testing.TB, d *dreamer.Dreamer, p *dreamer.Proposal) []memory.Change {
	tb.Helper()
	ch, _, err := d.Changes(tb.Context(), p)
	if err != nil {
		tb.Fatal(err)
	}
	return ch
}

func note(name, desc, body string) string {
	return "---\nname: " + name + "\ndescription: " + desc + "\n---\n" + body + "\n"
}

func newDreamer(tb testing.TB, s *memory.Store, b dreamer.Backend, opts ...dreamer.Option) *dreamer.Dreamer {
	tb.Helper()
	c := &clock{t: t0}
	all := append([]dreamer.Option{dreamer.WithClock(c.now), dreamer.WithIDs(ids())}, opts...)
	d, err := dreamer.New(s, b, all...)
	if err != nil {
		tb.Fatal(err)
	}
	return d
}
