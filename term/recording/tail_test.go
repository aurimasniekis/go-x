package recording_test

import (
	"fmt"
	"slices"
	"testing"
	"testing/fstest"

	"github.com/aurimasniekis/go-x/term/recording"
)

func TestModeTracker(t *testing.T) {
	t.Parallel()
	type m = recording.Mode
	tests := []struct {
		name  string
		in    string
		want  []recording.Mode
		inSeq bool
	}{
		{"none", "plain text\r\n", nil, false},
		{"alternate screen, cursor hidden", "\x1b[?1049h\x1b[?25l", []m{{1049, true}, {25, false}}, false},
		{"set then reset moves to the end", "\x1b[?1049h\x1b[?25l\x1b[?1049l", []m{{25, false}, {1049, false}}, false},
		{"several parameters", "\x1b[?1;2004h", []m{{1, true}, {2004, true}}, false},
		{"untracked mode", "\x1b[?12h", nil, false},
		{"reset to initial state", "\x1b[?25l\x1bc", nil, false},
		{"inside OSC is ignored", "\x1b]0;[?25h\x07\x1b[?2004h", []m{{2004, true}}, false},
		{"OSC ended by ST", "\x1b]0;title\x1b\\\x1b[?7l", []m{{7, false}}, false},
		{"DCS", "\x1bP1$r\x1b[?6h\x1b\\\x1b[?6l", []m{{6, false}}, false},
		{"other CSI", "\x1b[2J\x1b[1;31m\x1b[?1000h", []m{{1000, true}}, false},
		{"huge parameter ignored", "\x1b[?99999999h", nil, false},
		{"too many parameters ignored", "\x1b[?1;1;1;1;1;1;1;1;1;1;1;1;1;1;1;1;1;1;1;1;1;1;1;1;1;1;1;1;1;1;1;1;1;1h", nil, false},
		{"intermediate byte ignored", "\x1b[?25$h\x1b[?25l", []m{{25, false}}, false},
		{"escape restarts a sequence", "\x1b[?25\x1b[?1h", []m{{1, true}}, false},
		{"control cancels", "\x1b[?25\x18\x1b[?2004h", []m{{2004, true}}, false},
		{"other CSI ended by escape", "\x1b[1\x1b[?1h", []m{{1, true}}, false},
		{"ends inside CSI", "\x1b[?104", nil, true},
		{"ends inside OSC", "\x1b]0;tit", nil, true},
		{"ends after ESC", "abc\x1b", nil, true},
		{"double escape", "\x1b\x1b[?1h", []m{{1, true}}, false},
		{"two-byte escape", "\x1b7\x1b[?1h", []m{{1, true}}, false},
		{"escape aborts OSC and starts CSI", "\x1b]0;title\x1b[?1049h", []m{{1049, true}}, false},
		{"escape aborts DCS and starts CSI", "\x1bPq#0\x1b[?25l", []m{{25, false}}, false},
		{"BEL does not end DCS", "\x1bPq\x07[?25l", nil, true},
		{"CAN cancels OSC", "\x1b]0;t\x18\x1b[?1h", []m{{1, true}}, false},
		{"carriage return inside private CSI", "\x1b[?10\r49h", []m{{1049, true}}, false},
		{"newline inside private CSI", "\x1b[?\n25l", []m{{25, false}}, false},
		{"backspace inside other CSI", "\x1b[2\bJ\x1b[?7l", []m{{7, false}}, false},
		{"DEL inside private CSI", "\x1b[?2\x7f004h", []m{{2004, true}}, false},
		{"control inside escape", "\x1b\r[?1h", []m{{1, true}}, false},
		{"SUB cancels CSI", "\x1b[?1\x1ah", nil, false},
		{"charset designation", "\x1b(B\x1b[?1h", []m{{1, true}}, false},
		{"ends after an intermediate", "\x1b(", nil, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			// Every way of splitting the output in two gives the same state.
			for i := range len(tt.in) + 1 {
				var mt recording.ModeTracker
				_, _ = mt.Write([]byte(tt.in[:i]))
				n, err := mt.Write([]byte(tt.in[i:]))
				if n != len(tt.in)-i || err != nil {
					t.Fatalf("Write = %d, %v", n, err)
				}
				if got := mt.Modes(); !slices.Equal(got, tt.want) || mt.InSequence() != tt.inSeq {
					t.Fatalf("split at %d: Modes = %v InSequence %v; want %v %v", i, got, mt.InSequence(), tt.want, tt.inSeq)
				}
			}
		})
	}
}

func TestModeTrackerFinish(t *testing.T) {
	t.Parallel()
	var mt recording.ModeTracker
	if n := mt.Finish([]byte("abc")); n != 0 {
		t.Errorf("Finish outside a sequence = %d", n)
	}
	_, _ = mt.Write([]byte("text\x1b[?10"))
	if !mt.InSequence() {
		t.Fatal("InSequence = false inside CSI")
	}
	if n := mt.Finish([]byte("49hmore")); n != 3 {
		t.Errorf("Finish = %d, want 3", n)
	}
	if mt.InSequence() || !slices.Equal(mt.Modes(), []recording.Mode{{Mode: 1049, On: true}}) {
		t.Errorf("after Finish: InSequence %v Modes %v", mt.InSequence(), mt.Modes())
	}
}

// tailDir writes records to a new recording and returns its directory.
func tailDir(t *testing.T, recs ...recording.Record) string {
	t.Helper()
	dir := t.TempDir()
	w := open(t, dir)
	for i := range recs {
		add(t, w, recs[i])
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestTail(t *testing.T) {
	t.Parallel()
	recs := []recording.Record{
		{Kind: recording.KindOpen, Cols: 80, Rows: 24},
		out("\x1b[?1049h\x1b[?25l"),
		out(string(make([]byte, 100))),
		{Kind: recording.KindSize, Cols: 100, Rows: 30},
		{Kind: recording.KindGap, Why: "reattach"},
		out("\x1b[?2004h"),
		{Kind: recording.KindMarker, Label: "m"},
		out("hello"),
		out("world"),
	}
	tests := []struct {
		name       string
		budget     int64
		wantSeqs   []uint64
		skipped    int64
		cols, rows int
		gaps       int
		prelude    string
	}{
		{"window", 11, []uint64{7, 8, 9}, 122, 100, 30, 1, "\x1b[?1049h\x1b[?25l\x1b[?2004h"},
		{"whole recording", 0, []uint64{1, 2, 3, 4, 5, 6, 7, 8, 9}, 0, 0, 0, 0, ""},
		{"budget below the last record", 1, []uint64{9}, 127, 100, 30, 1, "\x1b[?1049h\x1b[?25l\x1b[?2004h"},
		{"above the maximum", recording.MaxTailBytes + 1, []uint64{1, 2, 3, 4, 5, 6, 7, 8, 9}, 0, 0, 0, 0, ""},
	}
	dir := tailDir(t, recs...)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := recording.Tail(osDirFS(dir), tt.budget)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(seqs(got.Records), tt.wantSeqs) || got.Skipped != tt.skipped || got.Cols != tt.cols ||
				got.Rows != tt.rows || got.SkippedGaps != tt.gaps || string(got.Prelude()) != tt.prelude {
				t.Errorf("Tail = seqs %v skipped %d size %dx%d gaps %d prelude %q", seqs(got.Records), got.Skipped,
					got.Cols, got.Rows, got.SkippedGaps, got.Prelude())
			}
			if got.LastSeq != 9 || got.Gaps != 1 || got.Truncated {
				t.Errorf("LastSeq %d Gaps %d Truncated %v", got.LastSeq, got.Gaps, got.Truncated)
			}
		})
	}
}

func TestTailStartsAtACharacter(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		recs    []recording.Record
		budget  int64
		data    []string
		skipped int64
		modes   []recording.Mode
		trunc   bool
	}{
		{
			name:    "escape sequence split across records",
			recs:    []recording.Record{out("abc\x1b[?10"), out("49hxyz")},
			budget:  6,
			data:    []string{"xyz"},
			skipped: 11,
			modes:   []recording.Mode{{Mode: 1049, On: true}},
		},
		{
			name:    "UTF-8 character split across records",
			recs:    []recording.Record{out("ab\xc3"), out("\xa9cd")},
			budget:  3,
			data:    []string{"cd"},
			skipped: 4,
		},
		{
			name:    "sequence ends in a later record",
			recs:    []recording.Record{out("\x1b]0;long title"), out(" goes on"), out("\x07ok"), {Kind: recording.KindTrunc, Why: "quota"}},
			budget:  16,
			data:    []string{"", "ok"},
			skipped: 23,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := recording.Tail(osDirFS(tailDir(t, tt.recs...)), tt.budget)
			if err != nil {
				t.Fatal(err)
			}
			var data []string
			for _, r := range got.Records {
				if r.Kind == recording.KindOutput {
					data = append(data, string(r.Data))
				}
			}
			if !slices.Equal(data, tt.data) || got.Skipped != tt.skipped || !slices.Equal(got.Modes, tt.modes) {
				t.Errorf("Tail = data %q skipped %d modes %v", data, got.Skipped, got.Modes)
			}
		})
	}
}

func TestTailSkippedTrunc(t *testing.T) {
	t.Parallel()
	// A copy that kept output after a sender's trunc record (written by
	// another tool): the trunc is skipped with the output before it.
	fsys := fstest.MapFS{"seg-000001.jsonl": {Data: []byte(
		`{"seq":1,"t":1,"k":"o","d":"eA=="}` + "\n" +
			`{"seq":2,"t":2,"k":"trunc","why":"quota"}` + "\n" +
			`{"seq":3,"t":3,"k":"o","d":"eHk="}` + "\n")}}
	got, err := recording.Tail(fsys, 1)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(seqs(got.Records), []uint64{3}) || !got.SkippedTrunc || got.Skipped != 1 {
		t.Errorf("Tail = %v SkippedTrunc %v", seqs(got.Records), got.SkippedTrunc)
	}
}

func TestTailBoundsRecords(t *testing.T) {
	t.Parallel()
	// Many records without output: the window stays bounded, keeping the
	// last ones.
	const n = 70000
	var b []byte
	for i := 1; i <= n; i++ {
		b = fmt.Appendf(b, "{\"seq\":%d,\"t\":%d,\"k\":\"marker\"}\n", i, i)
	}
	got, err := recording.Tail(fstest.MapFS{"seg-000001.jsonl": {Data: b}}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Records) != 1<<16 || got.Records[len(got.Records)-1].Seq != n || got.LastSeq != n {
		t.Errorf("Tail kept %d records, last %d", len(got.Records), got.LastSeq)
	}
}
