package interactive_test

import (
	"bytes"
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/claude/interactive"
	"github.com/aurimasniekis/go-x/herdr/core"
	"github.com/aurimasniekis/go-x/herdr/core/coretest"
	"github.com/aurimasniekis/go-x/term/recording"
)

func openWriter(t *testing.T) (*recording.Writer, string) {
	t.Helper()
	dir := t.TempDir()
	w, err := recording.Open(dir)
	if err != nil {
		t.Fatalf("recording.Open: %v", err)
	}
	t.Cleanup(func() { _ = w.Close() })
	return w, dir
}

func kindsOf(recs []recording.Record) []recording.Kind {
	out := make([]recording.Kind, len(recs))
	for i := range recs {
		out[i] = recs[i].Kind
	}
	return out
}

func TestRecord(t *testing.T) {
	t.Parallel()
	r := newRig(t, nil)
	r.status(core.StatusIdle)
	r.fake.SetScreen("agent", "hello")
	w, dir := openWriter(t)

	var hub recording.Hub
	view := hub.Subscribe("run-1", 64)
	defer view.Close()
	done := make(chan error, 1)
	go func() {
		done <- r.sess.Record(t.Context(), w, interactive.RecordTo(&hub, "run-1"), interactive.RecordFlushEvery(time1ms))
	}()

	next := func() recording.Record {
		t.Helper()
		select {
		case rec := <-view.C:
			return rec
		case <-t.Context().Done():
			t.Fatal("timed out")
			return recording.Record{}
		}
	}
	// Each step waits for the record of the one before, so the observer is
	// attached and nothing is missed.
	if rec := next(); rec.Kind != recording.KindOpen || rec.Cols != 100 || rec.Rows != 30 || rec.Meta["terminal"] != r.addr {
		t.Fatalf("first record = %+v, want open 100x30", rec)
	}
	if rec := next(); rec.Kind != recording.KindOutput || !bytes.Equal(rec.Data, coretest.Paint("hello")) {
		t.Fatalf("second record = %+v, want the first paint", rec)
	}
	r.fake.Output("agent", []byte("more"))
	if rec := next(); rec.Kind != recording.KindOutput || string(rec.Data) != "more" {
		t.Fatalf("third record = %+v, want output", rec)
	}
	r.fake.Repaint("agent")
	if rec := next(); rec.Kind != recording.KindSize && rec.Kind != recording.KindGap {
		t.Fatalf("after Repaint: %+v, want a size or gap record", rec)
	}
	code := 3
	r.fake.Finish("agent", core.TerminalEnd{Reason: core.ReasonExited, ExitCode: &code})
	if err := <-done; err != nil {
		t.Fatalf("Record: %v", err)
	}

	res, err := recording.Read(os.DirFS(dir), 0)
	if err != nil {
		t.Fatalf("recording.Read: %v", err)
	}
	kinds := kindsOf(res.Records)
	if kinds[0] != recording.KindOpen || kinds[len(kinds)-1] != recording.KindClose {
		t.Fatalf("kinds = %v, want open … close", kinds)
	}
	closeRec := res.Records[len(res.Records)-1]
	if closeRec.ExitCode == nil || *closeRec.ExitCode != 3 || closeRec.Reason != "exited" {
		t.Errorf("close = %+v, want exited with 3", closeRec)
	}
	if res.Gaps != 1 {
		t.Errorf("gaps = %d (kinds %v), want the repaint's gap", res.Gaps, kinds)
	}
	var out strings.Builder
	for _, rec := range res.Records {
		if rec.Kind == recording.KindOutput {
			out.Write(rec.Data)
		}
	}
	if !strings.Contains(out.String(), "hello") || !strings.Contains(out.String(), "more") {
		t.Errorf("output = %q", out.String())
	}

	var cast strings.Builder
	if err := recording.ExportAsciicast(&cast, func(yield func(recording.Record) bool) {
		for _, rec := range res.Records {
			if !yield(rec) {
				return
			}
		}
	}, recording.AsciicastOptions{}); err != nil {
		t.Errorf("ExportAsciicast: %v", err)
	}
	if !strings.Contains(cast.String(), "more") {
		t.Errorf("asciicast lacks the output: %q", cast.String())
	}
}

func TestRecordReattachesAfterFailedAttach(t *testing.T) {
	t.Parallel()
	r := newRig(t, nil)
	r.fake.SetScreen("agent", "hi")
	w, dir := openWriter(t)
	r.fake.FailNext("terminal.attach", core.Error{Kind: core.KindUnavailable, Message: "busy"})
	r.fake.OnInput(func(coretest.Input) {})
	done := make(chan error, 1)
	var hub recording.Hub
	view := hub.Subscribe("r", 64)
	defer view.Close()
	go func() {
		done <- r.sess.Record(t.Context(), w, interactive.RecordReattach(3, 0), interactive.RecordTo(&hub, "r"))
	}()
	for rec := range view.C {
		if rec.Kind == recording.KindOutput { // attached on the second try
			break
		}
	}
	r.fake.Finish("agent", core.TerminalEnd{Reason: core.ReasonKilled})
	if err := <-done; err != nil {
		t.Fatalf("Record: %v", err)
	}
	res, _ := recording.Read(os.DirFS(dir), 0)
	if k := kindsOf(res.Records); k[0] != recording.KindOpen || k[len(k)-1] != recording.KindClose {
		t.Errorf("kinds = %v", k)
	}
}

func TestRecordGivesUp(t *testing.T) {
	t.Parallel()
	r := newRig(t, nil)
	w, _ := openWriter(t)
	for range 2 {
		r.fake.FailNext("terminal.attach", core.Error{Kind: core.KindUnavailable, Message: "busy"})
	}
	err := r.sess.Record(t.Context(), w, interactive.RecordReattach(2, 0))
	if core.KindOf(err) != core.KindUnavailable {
		t.Errorf("Record = %v, want the attach error", err)
	}
}

func TestRecordFinishedAndLost(t *testing.T) {
	t.Parallel()
	r := newRig(t, nil)
	w, _ := openWriter(t)
	r.fake.Finish("agent", core.TerminalEnd{Reason: core.ReasonExited})
	if err := r.sess.Record(t.Context(), w); !errors.Is(err, interactive.ErrFinished) {
		t.Errorf("Record of a finished terminal = %v, want ErrFinished", err)
	}

	r2 := newRig(t, nil)
	w2, _ := openWriter(t)
	var hub recording.Hub
	view := hub.Subscribe("r", 64)
	defer view.Close()
	done := make(chan error, 1)
	go func() { done <- r2.sess.Record(t.Context(), w2, interactive.RecordTo(&hub, "r")) }()
	for rec := range view.C {
		if rec.Kind == recording.KindOpen {
			break
		}
	}
	_ = r2.fake.Close()
	if err := <-done; err == nil {
		t.Error("Record survived the core going away")
	}
}

func TestRecordClosedWriter(t *testing.T) {
	t.Parallel()
	r := newRig(t, nil)
	w, _ := openWriter(t)
	_ = w.Close()
	if err := r.sess.Record(t.Context(), w); !errors.Is(err, recording.ErrClosed) {
		t.Errorf("Record = %v, want recording.ErrClosed", err)
	}
}

func TestObserveTakeoverHoldSize(t *testing.T) {
	t.Parallel()
	r := newRig(t, nil)
	r.fake.SetScreen("agent", "prompt")
	typed := make(chan []byte, 4)
	r.fake.OnInput(func(in coretest.Input) {
		if in.Data != nil {
			typed <- in.Data
		}
	})

	obs, err := r.sess.Observe(t.Context(), 0, 0)
	if err != nil {
		t.Fatalf("Observe: %v", err)
	}
	buf := make([]byte, 64)
	n, _ := obs.Read(buf)
	if !bytes.Equal(buf[:n], coretest.Paint("prompt")) {
		t.Errorf("observer first paint = %q", buf[:n])
	}
	_ = obs.Close()

	tk, err := r.sess.Takeover(t.Context())
	if err != nil {
		t.Fatalf("Takeover: %v", err)
	}
	if _, err := tk.Write([]byte("hi\r")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if got := <-typed; string(got) != "hi\r" {
		t.Errorf("typed = %q", got)
	}
	_ = tk.Close()

	release, err := r.sess.HoldSize(t.Context(), core.Size{Cols: 90, Rows: 25})
	if err != nil {
		t.Fatalf("HoldSize: %v", err)
	}
	eventually(t, "the resize", func() bool {
		rs := r.fake.Resizes("agent")
		return len(rs) > 0 && rs[len(rs)-1] == core.Size{Cols: 90, Rows: 25}
	})
	if err := release(); err != nil {
		t.Errorf("release: %v", err)
	}
	if err := release(); err != nil {
		t.Errorf("second release: %v", err)
	}
	if _, err := io.ReadAll(obs); err == nil {
		t.Log("closed observer reads at EOF")
	}

	if _, err := r.sess.HoldSize(t.Context(), core.Size{}); !errors.Is(err, core.ErrInvalid) {
		t.Errorf("HoldSize with no size = %v, want ErrInvalid", err)
	}
}

func TestAttachUnsupported(t *testing.T) {
	t.Parallel()
	r := newRig(t, []coretest.Option{coretest.WithoutMethods("terminal.attach")})
	if _, err := r.sess.Observe(t.Context(), 0, 0); !errors.Is(err, core.ErrUnsupported) {
		t.Errorf("Observe = %v, want ErrUnsupported", err)
	}
	w, _ := openWriter(t)
	if err := r.sess.Record(t.Context(), w, interactive.RecordReattach(1, 0)); !errors.Is(err, core.ErrUnsupported) {
		t.Errorf("Record = %v, want ErrUnsupported", err)
	}
}
