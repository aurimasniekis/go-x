package interactive

import (
	"context"
	"errors"
	"io"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/herdr/core"
	"github.com/aurimasniekis/go-x/herdr/core/coretest"
	"github.com/aurimasniekis/go-x/term/recording"
)

// scriptedStream plays chunks, runs onEnd when they are used up and then
// ends like a stream the core dropped.
type scriptedStream struct {
	chunks []core.Chunk
	onEnd  func()
}

func (s *scriptedStream) Next(ctx context.Context) (core.Chunk, error) {
	if len(s.chunks) > 0 {
		c := s.chunks[0]
		s.chunks = s.chunks[1:]
		return c, nil
	}
	if s.onEnd != nil {
		s.onEnd()
		s.onEnd = nil
	}
	if err := ctx.Err(); err != nil {
		return core.Chunk{}, err
	}
	return core.Chunk{}, io.EOF
}

func (s *scriptedStream) Close() error { return nil }

func newRecordRig(t *testing.T) (*Session, *coretest.Core, *recording.Writer, string) {
	t.Helper()
	fake := coretest.New(t)
	fake.Add(core.Terminal{Name: "agent", Cols: 100, Rows: 30})
	cl := New(fake.Client(t.Context()))
	sess, err := cl.Adopt(t.Context(), "agent")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	w, err := recording.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = w.Close() })
	return sess, fake, w, dir
}

func readKinds(t *testing.T, w *recording.Writer, dir string) []recording.Record {
	t.Helper()
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	res, err := recording.Read(os.DirFS(dir), 0)
	if err != nil {
		t.Fatal(err)
	}
	return res.Records
}

// TestRecordSizeAfterReattach resizes the terminal between the end of the
// first stream and the second attach: the recording must say so.
func TestRecordSizeAfterReattach(t *testing.T) {
	t.Parallel()
	sess, fake, w, dir := newRecordRig(t)
	var attaches []core.Size
	r := &recorder{s: sess, w: w, cfg: recordConfig{flush: time.Second, retries: 3}}
	r.attach = func(ctx context.Context, cols, rows int) (chunkSource, error) {
		attaches = append(attaches, core.Size{Cols: cols, Rows: rows})
		switch len(attaches) {
		case 1:
			return &scriptedStream{
				chunks: []core.Chunk{{Kind: core.ChunkOutput, Data: []byte("a"), Repaint: true}},
				onEnd: func() {
					// Another viewer leads the grid while nobody records.
					st, err := sess.attach(ctx, 80, 24, false)
					if err != nil {
						t.Error(err)
						return
					}
					defer func() { _ = st.Close() }()
					if err := st.Resize(80, 24); err != nil {
						t.Error(err)
						return
					}
					for {
						cur, err := sess.fetch(ctx)
						if err != nil || (cur.Cols == 80 && cur.Rows == 24) {
							return
						}
					}
				},
			}, nil
		default:
			return &scriptedStream{
				chunks: []core.Chunk{{Kind: core.ChunkOutput, Data: []byte("b"), Repaint: true}},
				onEnd:  func() { fake.Finish("agent", core.TerminalEnd{Reason: core.ReasonExited}) },
			}, nil
		}
	}
	t0, err := sess.fetch(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if err := r.run(t.Context(), *t0); err != nil {
		t.Fatalf("run: %v", err)
	}
	if want := (core.Size{Cols: 80, Rows: 24}); len(attaches) != 2 || attaches[1] != want {
		t.Fatalf("attaches = %v, want the second at %v", attaches, want)
	}
	var kinds []recording.Kind
	var size *recording.Record
	for _, rec := range readKinds(t, w, dir) {
		kinds = append(kinds, rec.Kind)
		if rec.Kind == recording.KindSize {
			size = &rec
		}
	}
	want := []recording.Kind{recording.KindOpen, recording.KindOutput, recording.KindGap, recording.KindSize, recording.KindOutput, recording.KindClose}
	if len(kinds) != len(want) {
		t.Fatalf("kinds = %v, want %v", kinds, want)
	}
	for i := range want {
		if kinds[i] != want[i] {
			t.Fatalf("kinds = %v, want %v", kinds, want)
		}
	}
	if size == nil || size.Cols != 80 || size.Rows != 24 {
		t.Errorf("size record = %+v, want 80x24", size)
	}
}

// TestRecordBoundsReattachRate ends every stream right after its first paint,
// as a core that drops observers does: the attaches stay paced by the retry
// delay instead of spinning.
func TestRecordBoundsReattachRate(t *testing.T) {
	t.Parallel()
	sess, _, w, _ := newRecordRig(t)
	var mu sync.Mutex
	attaches := 0
	r := &recorder{s: sess, w: w, cfg: recordConfig{flush: time.Second, retries: 3, retryDelay: 25 * time.Millisecond}}
	r.attach = func(context.Context, int, int) (chunkSource, error) {
		mu.Lock()
		attaches++
		mu.Unlock()
		return &scriptedStream{chunks: []core.Chunk{{Kind: core.ChunkOutput, Data: []byte("x"), Repaint: true}}}, nil
	}
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	t0, err := sess.fetch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.run(ctx, *t0); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("run = %v, want the deadline", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if attaches < 2 || attaches > 14 {
		t.Errorf("attaches = %d in 300ms with a 25ms delay, want 2..14", attaches)
	}
}
