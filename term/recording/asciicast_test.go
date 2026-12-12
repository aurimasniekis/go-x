package recording_test

import (
	"bytes"
	"errors"
	"flag"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/term/recording"
)

var update = flag.Bool("update", false, "rewrite the golden files in testdata")

// golden compares got with the file testdata/<name>, or rewrites the file
// with -update.
func golden(t *testing.T, name string, got []byte) {
	t.Helper()
	path := filepath.Join("testdata", name)
	if *update {
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, got, 0o600); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run go test -update to create it)", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("%s differs from the golden file (run go test -update after checking):\n--- got\n%s\n--- want\n%s", name, got, want)
	}
}

// castRecords is a short session: a prompt, a UTF-8 character split across
// records, a resize, a marker, lost records, a quota stop and an exit.
func castRecords() []recording.Record {
	t0 := start.UnixMicro()
	return []recording.Record{
		{Seq: 1, T: t0, Kind: recording.KindOpen, Cols: 80, Rows: 24},
		{Seq: 2, T: t0 + 500_000, Kind: recording.KindOutput, Data: []byte("$ echo caf\xc3\xa9 <ok>\r\n")},
		{Seq: 3, T: t0 + 1_000_100, Kind: recording.KindOutput, Data: []byte("caf\xc3")},
		{Seq: 4, T: t0 + 1_200_400, Kind: recording.KindOutput, Data: []byte("\xa9\r\n\x1b[32m$\x1b[0m ")},
		{Seq: 5, T: t0 + 2_000_000, Kind: recording.KindSize, Cols: 100, Rows: 30},
		{Seq: 6, T: t0 + 2_100_000, Kind: recording.KindSize, Cols: 100, Rows: 30},
		{Seq: 7, T: t0 + 2_500_000, Kind: recording.KindMarker, Label: "chapter 1"},
		{Seq: 9, T: t0 + 3_000_000, Kind: recording.KindGap, Why: "reattach"},
		{Seq: 10, T: t0 + 3_000_700, Kind: recording.KindSnap},
		{Seq: 11, T: t0 + 3_500_000, Kind: recording.KindTrunc, Why: "quota"},
		{Seq: 12, T: t0 + 4_000_000, Kind: recording.KindClose, ExitCode: new(0), Reason: "exited"},
	}
}

func TestExportAsciicastGolden(t *testing.T) {
	t.Parallel()
	tests := []struct {
		file string
		opts recording.AsciicastOptions
	}{
		{"session.v3.cast", recording.AsciicastOptions{}},
		{"session.v2.cast", recording.AsciicastOptions{Version: 2}},
		{"session-header.v3.cast", recording.AsciicastOptions{
			Title: "demo", Command: "bash", TermType: "xterm-256color", IdleTimeLimit: 2,
			Env: map[string]string{"SHELL": "/bin/sh"},
		}},
		{"session-header.v2.cast", recording.AsciicastOptions{
			Version: 2, Title: "demo", Command: "bash", TermType: "xterm-256color", IdleTimeLimit: 2,
			Env: map[string]string{"SHELL": "/bin/sh"},
		}},
	}
	for _, tt := range tests {
		t.Run(tt.file, func(t *testing.T) {
			t.Parallel()
			var b bytes.Buffer
			if err := recording.ExportAsciicast(&b, slices.Values(castRecords()), tt.opts); err != nil {
				t.Fatal(err)
			}
			golden(t, tt.file, b.Bytes())
		})
	}
}

func TestExportAsciicastTruncJump(t *testing.T) {
	t.Parallel()
	t0 := start.UnixMicro()
	recs := func(seqs ...uint64) []recording.Record {
		var out []recording.Record
		for i, s := range seqs {
			r := recording.Record{Seq: s, T: t0 + int64(i)*1000, Kind: recording.KindOutput, Data: []byte("x")}
			if s == 10 {
				r = recording.Record{Seq: s, T: r.T, Kind: recording.KindTrunc, Why: "quota"}
			}
			out = append(out, r)
		}
		return out
	}
	tests := []struct {
		name    string
		recs    []recording.Record
		markers int
	}{
		{"jump before a trunc", recs(1, 2, 3, 10, 11), 0},
		{"trunc without a jump", recs(1, 2, 3, 4, 10, 11)[:0:0], 0},
		{"jump after a trunc", recs(1, 2, 10, 15), 0},
		{"plain jump", recs(1, 2, 5), 1},
		{"jump then trunc then jump", recs(1, 5, 10, 11, 20), 2},
	}
	tests[1].recs = []recording.Record{
		{Seq: 1, T: t0, Kind: recording.KindOutput, Data: []byte("x")},
		{Seq: 2, T: t0 + 1000, Kind: recording.KindTrunc, Why: "quota"},
		{Seq: 3, T: t0 + 2000, Kind: recording.KindOutput, Data: []byte("x")},
	}
	for _, tt := range tests {
		for _, v := range []int{2, 3} {
			t.Run(tt.name, func(t *testing.T) {
				t.Parallel()
				var b bytes.Buffer
				if err := recording.ExportAsciicast(&b, slices.Values(tt.recs), recording.AsciicastOptions{Version: v}); err != nil {
					t.Fatal(err)
				}
				// Only the trunc marker itself, plus one gap marker per
				// unexplained jump.
				gaps := strings.Count(b.String(), `"m","gap"`)
				want := tt.markers
				if gaps != want {
					t.Errorf("v%d gap markers = %d, want %d:\n%s", v, gaps, want, b.String())
				}
			})
		}
	}
}

func TestExportAsciicast(t *testing.T) {
	t.Parallel()
	t0 := start.UnixMicro()
	tests := []struct {
		name string
		recs []recording.Record
		opts recording.AsciicastOptions
		want string
	}{
		{
			name: "empty",
			want: `{"version":3,"term":{"cols":80,"rows":24}}` + "\n",
		},
		{
			name: "no size before output uses the options",
			recs: []recording.Record{{Seq: 1, T: t0, Kind: recording.KindOutput, Data: []byte("hi")}},
			opts: recording.AsciicastOptions{Cols: 132, Rows: 43},
			want: `{"version":3,"term":{"cols":132,"rows":43},"timestamp":1767225600}` + "\n" + `[0.000,"o","hi"]` + "\n",
		},
		{
			name: "marker before the size; a later open resizes",
			recs: []recording.Record{
				{Seq: 1, T: t0, Kind: recording.KindMarker, Label: "start"},
				{Seq: 2, T: t0 + 1000, Kind: recording.KindOpen, Cols: 90, Rows: 20},
				{Seq: 3, T: t0 + 2000, Kind: recording.KindOpen, Cols: 91, Rows: 20},
			},
			opts: recording.AsciicastOptions{Version: 2},
			want: `{"version":2,"width":90,"height":20,"timestamp":1767225600}` + "\n" +
				`[0.000000,"m","start"]` + "\n" + `[0.002000,"r","91x20"]` + "\n",
		},
		{
			name: "close without an exit code, and an unfinished character",
			recs: []recording.Record{
				{Seq: 1, T: t0, Kind: recording.KindOutput, Data: []byte("a\xe2\x82")},
				{Seq: 2, T: t0 - 5000, Kind: recording.KindClose, Reason: "killed"},
			},
			want: `{"version":3,"term":{"cols":80,"rows":24},"timestamp":1767225600}` + "\n" +
				`[0.000,"o","a"]` + "\n" + `[0.000,"o","` + "\xef\xbf\xbd\xef\xbf\xbd" + `"]` + "\n" + `[0.000,"m","closed: killed"]` + "\n",
		},
		{
			name: "version 2 close with an exit code",
			recs: []recording.Record{{Seq: 1, T: t0, Kind: recording.KindClose, ExitCode: new(2)}},
			opts: recording.AsciicastOptions{Version: 2, TermType: "xterm", Env: map[string]string{"TERM": "vt100"}},
			want: `{"version":2,"width":80,"height":24,"timestamp":1767225600,"env":{"TERM":"vt100"}}` + "\n" +
				`[0.000000,"m","exit 2"]` + "\n",
		},
		{
			name: "a jump without a gap record is one marker",
			recs: []recording.Record{
				{Seq: 1, T: t0, Kind: recording.KindOutput, Data: []byte("a")},
				{Seq: 5, T: t0 + 1000, Kind: recording.KindOutput, Data: []byte("b")},
			},
			want: `{"version":3,"term":{"cols":80,"rows":24},"timestamp":1767225600}` + "\n" +
				`[0.000,"o","a"]` + "\n" + `[0.001,"m","gap"]` + "\n" + `[0.000,"o","b"]` + "\n",
		},
		{
			name: "intervals carry the rounding",
			recs: []recording.Record{
				{Seq: 1, T: t0, Kind: recording.KindOutput, Data: []byte("a")},
				{Seq: 2, T: t0 + 400, Kind: recording.KindOutput, Data: []byte("b")},
				{Seq: 3, T: t0 + 800, Kind: recording.KindOutput, Data: []byte("c")},
				{Seq: 4, T: t0 + 1200, Kind: recording.KindOutput, Data: []byte("d")},
			},
			want: `{"version":3,"term":{"cols":80,"rows":24},"timestamp":1767225600}` + "\n" +
				`[0.000,"o","a"]` + "\n" + `[0.000,"o","b"]` + "\n" + `[0.001,"o","c"]` + "\n" + `[0.000,"o","d"]` + "\n",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var b strings.Builder
			if err := recording.ExportAsciicast(&b, slices.Values(tt.recs), tt.opts); err != nil {
				t.Fatal(err)
			}
			if b.String() != tt.want {
				t.Errorf("got\n%s\nwant\n%s", b.String(), tt.want)
			}
		})
	}
}

type failWriter struct{}

func (failWriter) Write([]byte) (int, error) { return 0, errDiskFull }

func TestExportAsciicastErrors(t *testing.T) {
	t.Parallel()
	if err := recording.ExportAsciicast(&bytes.Buffer{}, slices.Values(castRecords()), recording.AsciicastOptions{Version: 1}); !errors.Is(err, recording.ErrInvalid) {
		t.Errorf("version 1 = %v", err)
	}
	if err := recording.ExportAsciicast(failWriter{}, slices.Values(castRecords()), recording.AsciicastOptions{}); !errors.Is(err, errDiskFull) {
		t.Errorf("failing writer = %v", err)
	}
}
