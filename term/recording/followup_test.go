package recording_test

import (
	"bytes"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/term/recording"
)

// A record whose encoded line readers refuse must be rejected, not stored
// along with the rest of its segment.
func TestOversizedRecordRejected(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	w := open(t, dir)
	add(t, w, recording.Record{Kind: recording.KindOpen, Cols: 80, Rows: 24})
	big := recording.Record{Kind: recording.KindOutput, Data: make([]byte, 25<<20)}
	if got, err := w.Add(big); !errors.Is(err, recording.ErrInvalid) || got.Seq != 0 {
		t.Fatalf("Add(25 MiB) = seq %d, %v; want ErrInvalid without a number", got.Seq, err)
	}
	big.Seq = 9
	if ok, err := w.Append(big); ok || !errors.Is(err, recording.ErrInvalid) {
		t.Fatalf("Append(25 MiB) = %v, %v; want ErrInvalid", ok, err)
	}
	if got := add(t, w, out("after")); got.Seq != 2 {
		t.Errorf("seq after the rejected record = %d, want 2", got.Seq)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	res := read(t, dir, 0)
	if !slices.Equal(seqs(res.Records), []uint64{1, 2}) || res.Truncated {
		t.Errorf("records %v truncated %v", seqs(res.Records), res.Truncated)
	}
}

// A close record buffered when the quota is reached survives, after the
// trunc record.
func TestQuotaKeepsBufferedClose(t *testing.T) {
	t.Parallel()
	data := string(bytes.Repeat([]byte("x"), 100))
	exit := 0
	closeRec := recording.Record{Kind: recording.KindClose, ExitCode: &exit, Reason: "exited"}
	tests := []struct {
		name      string
		run       func(t *testing.T, w *recording.Writer)
		wantKinds []recording.Kind
		wantSeqs  []uint64
	}{
		{
			name: "add",
			run: func(t *testing.T, w *recording.Writer) {
				t.Helper()
				add(t, w, out(data))
				if err := w.Flush(); err != nil {
					t.Fatal(err)
				}
				add(t, w, out(data))
				add(t, w, closeRec)
			},
			wantKinds: []recording.Kind{recording.KindOutput, recording.KindTrunc, recording.KindClose},
			wantSeqs:  []uint64{1, 2, 3},
		},
		{
			name: "append",
			run: func(t *testing.T, w *recording.Writer) {
				t.Helper()
				for _, r := range []recording.Record{
					{Seq: 1, Kind: recording.KindOutput, Data: []byte(data)},
				} {
					if _, err := w.Append(r); err != nil {
						t.Fatal(err)
					}
				}
				if err := w.Flush(); err != nil {
					t.Fatal(err)
				}
				for _, r := range []recording.Record{
					{Seq: 2, Kind: recording.KindOutput, Data: []byte(data)},
					{Seq: 3, Kind: recording.KindOutput, Data: []byte(data)},
					{Seq: 4, Kind: recording.KindClose, Reason: "exited"},
				} {
					if _, err := w.Append(r); err != nil {
						t.Fatal(err)
					}
				}
			},
			wantKinds: []recording.Kind{recording.KindOutput, recording.KindTrunc, recording.KindClose},
			wantSeqs:  []uint64{1, 3, 4},
		},
		{
			name: "close only",
			run: func(t *testing.T, w *recording.Writer) {
				t.Helper()
				add(t, w, out(data))
				if err := w.Flush(); err != nil {
					t.Fatal(err)
				}
				add(t, w, closeRec)
			},
			wantKinds: []recording.Kind{recording.KindOutput, recording.KindClose},
			wantSeqs:  []uint64{1, 2},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			w := open(t, dir, recording.WithCodec(recording.None()), recording.WithMaxBytes(200))
			tt.run(t, w)
			if err := w.Close(); err != nil {
				t.Fatal(err)
			}
			res := read(t, dir, 0)
			if !slices.Equal(kinds(res.Records), tt.wantKinds) || !slices.Equal(seqs(res.Records), tt.wantSeqs) || res.Gaps != 0 {
				t.Errorf("records %v %v gaps %d; want %v %v", seqs(res.Records), kinds(res.Records), res.Gaps, tt.wantKinds, tt.wantSeqs)
			}
			if !w.Closed() || w.Stored() != tt.wantSeqs[len(tt.wantSeqs)-1] {
				t.Errorf("Closed %v Stored %d", w.Closed(), w.Stored())
			}
			// Reopening a stopped recording that ends with a close stays stopped.
			w2 := open(t, dir, recording.WithCodec(recording.None()), recording.WithMaxBytes(200))
			if got, _ := w2.Add(out("more")); tt.wantKinds[1] == recording.KindTrunc && got.Seq != 0 {
				t.Errorf("Add after reopening a trunc+close recording numbered a record: %d", got.Seq)
			}
		})
	}
}

// Tail's budget counts markers and other records, not only output.
func TestTailBudgetCountsMarkers(t *testing.T) {
	t.Parallel()
	label := strings.Repeat("l", 64<<10)
	recs := make([]recording.Record, 0, 100)
	for range 100 {
		recs = append(recs, recording.Record{Kind: recording.KindMarker, Label: label})
	}
	got, err := recording.Tail(osDirFS(tailDir(t, recs...)), 1<<10)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Records) != 1 || got.Records[0].Seq != 100 {
		t.Errorf("Tail kept seqs %v, want only the last record", seqs(got.Records))
	}
}

// A second Writer on a directory skips the segment numbers the first one
// created instead of retrying the same name for ever.
func TestTwoWritersRotate(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	w1 := open(t, dir)
	w2 := open(t, dir)
	add(t, w1, out("one"))
	if err := w1.Flush(); err != nil {
		t.Fatal(err)
	}
	add(t, w2, out("two"))
	if err := w2.Flush(); err != nil {
		t.Fatalf("second Writer's Flush: %v", err)
	}
	if w2.Stored() != 1 {
		t.Errorf("Stored = %d, want 1", w2.Stored())
	}
	ents, err := os.ReadDir(dir)
	if err != nil || len(ents) != 2 {
		t.Fatalf("segments = %d, %v; want 2", len(ents), err)
	}
}

// A character split by a gap is not completed by output after the gap.
func TestAsciicastGapEndsSplitCharacter(t *testing.T) {
	t.Parallel()
	t0 := start.UnixMicro()
	recs := []recording.Record{
		{Seq: 1, T: t0, Kind: recording.KindOutput, Data: []byte("a\xc3")},
		{Seq: 2, T: t0 + 1000, Kind: recording.KindGap, Why: "reattach"},
		{Seq: 3, T: t0 + 2000, Kind: recording.KindOutput, Data: []byte("\xa9b")},
		{Seq: 4, T: t0 + 3000, Kind: recording.KindOutput, Data: []byte("\xc3")},
		{Seq: 9, T: t0 + 4000, Kind: recording.KindOutput, Data: []byte("\xa9")},
	}
	for _, v := range []int{2, 3} {
		var b bytes.Buffer
		if err := recording.ExportAsciicast(&b, slices.Values(recs), recording.AsciicastOptions{Version: v}); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(b.String(), "é") {
			t.Errorf("v%d joined a character across a gap:\n%s", v, b.String())
		}
	}
}
