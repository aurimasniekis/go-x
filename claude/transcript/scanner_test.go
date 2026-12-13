package transcript_test

import (
	"errors"
	"io"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/claude/transcript"
)

func TestScannerDecodes(t *testing.T) {
	t.Parallel()
	s := transcript.NewScanner(fixture(t, "usage.jsonl"), 0)
	recs := scanAll(t, s)
	if len(recs) != 6 {
		t.Fatalf("got %d records, want 6", len(recs))
	}
	a := recs[2]
	if a.Type != "assistant" || a.UUID != "a2" || a.ParentUUID != "u1" || a.SessionID != "s1" {
		t.Fatalf("record = %+v", a)
	}
	m := a.Message
	if m.ID != "msg_1" || m.Model != "model-a" || m.StopReason != "end_turn" || m.Usage.Output != 40 || m.Usage.CacheRead != 10 {
		t.Fatalf("message = %+v usage %+v", m, m.Usage)
	}
	if got := m.Text(); got != "Sure, here is the summary." {
		t.Fatalf("Text = %q", got)
	}
	if got := recs[0].Message.Text(); got != "Summarize the README." {
		t.Fatalf("string content Text = %q", got)
	}
	if tm, ok := a.Time(); !ok || tm.Year() != 2026 {
		t.Fatalf("Time = %v %v", tm, ok)
	}
	if recs[5].Type != "summary" || recs[5].Message != nil {
		t.Fatalf("summary record = %+v", recs[5])
	}
	if recs[1].Offset != recs[0].Size || string(recs[1].Raw) == "" || recs[1].Raw[0] != '{' {
		t.Fatalf("offset/raw wrong: %d %d", recs[1].Offset, recs[0].Size)
	}
	if s.Skipped() != 0 {
		t.Fatalf("Skipped = %d", s.Skipped())
	}
}

func TestScannerResume(t *testing.T) {
	t.Parallel()
	first := lines(`{"type":"user","uuid":"1"}`, `{"type":"user","uuid":"2"}`)
	partial := `{"type":"user","uuid":"3"`
	data := first + partial

	s := transcript.NewScanner(strings.NewReader(data), 0)
	if n := len(scanAll(t, s)); n != 2 {
		t.Fatalf("first scan = %d records, want 2", n)
	}
	if s.Offset() != int64(len(first)) {
		t.Fatalf("Offset = %d, want %d (partial line must stay unread)", s.Offset(), len(first))
	}

	// The writer finishes the line and appends another; resume.
	full := data + "}\n" + `{"type":"user","uuid":"4"}` + "\n"
	s2 := transcript.NewScanner(strings.NewReader(full), s.Offset())
	recs := scanAll(t, s2)
	if len(recs) != 2 || recs[0].UUID != "3" || recs[1].UUID != "4" {
		t.Fatalf("resumed records = %+v", recs)
	}
	if s2.Offset() != int64(len(full)) {
		t.Fatalf("Offset = %d, want %d", s2.Offset(), len(full))
	}
	// Calling All again on the same scanner yields nothing new.
	if n := len(scanAll(t, s2)); n != 0 {
		t.Fatalf("rescan = %d records", n)
	}
}

func TestScannerSkips(t *testing.T) {
	t.Parallel()
	long := `{"type":"user","uuid":"big","pad":"` + strings.Repeat("x", 500) + `"}`
	data := lines(
		`not json`,
		`{"type":"user","uuid":"ok1"}`,
		long,
		`["array"]`,
		`{"type":"user","uuid":"ok2"}`,
	)
	s := transcript.NewScanner(strings.NewReader(data), 0, transcript.WithMaxLine(200))
	recs := scanAll(t, s)
	if len(recs) != 2 || recs[0].UUID != "ok1" || recs[1].UUID != "ok2" {
		t.Fatalf("records = %+v", recs)
	}
	if s.Skipped() != 3 {
		t.Fatalf("Skipped = %d, want 3", s.Skipped())
	}
	if s.Offset() != int64(len(data)) {
		t.Fatalf("Offset = %d, want %d", s.Offset(), len(data))
	}
}

func TestScannerCRLFAndLongLineWithinCap(t *testing.T) {
	t.Parallel()
	pad := strings.Repeat("y", 200<<10) // bigger than the read buffer
	data := `{"type":"user","uuid":"1","pad":"` + pad + `"}` + "\r\n"
	recs := scanAll(t, transcript.NewScanner(strings.NewReader(data), 0))
	if len(recs) != 1 || recs[0].UUID != "1" {
		t.Fatalf("records = %d", len(recs))
	}
}

func TestScannerMaxBytes(t *testing.T) {
	t.Parallel()
	l := `{"type":"user","uuid":"x"}`
	data := lines(l, l, l, l, l)
	each := int64(len(l) + 1)
	s := transcript.NewScanner(strings.NewReader(data), 0, transcript.WithMaxBytes(2*each))
	if n := len(scanAll(t, s)); n != 2 {
		t.Fatalf("first step = %d records, want 2", n)
	}
	if s.Offset() != 2*each {
		t.Fatalf("Offset = %d, want %d", s.Offset(), 2*each)
	}
	total := 2
	for range 5 {
		total += len(scanAll(t, s))
	}
	if total != 5 {
		t.Fatalf("total = %d, want 5", total)
	}
}

func TestScannerEarlyBreak(t *testing.T) {
	t.Parallel()
	data := lines(`{"type":"user","uuid":"1"}`, `{"type":"user","uuid":"2"}`)
	s := transcript.NewScanner(strings.NewReader(data), 0)
	for _, err := range s.All() {
		if err != nil {
			t.Fatal(err)
		}
		break
	}
	recs := scanAll(t, s)
	if len(recs) != 1 || recs[0].UUID != "2" {
		t.Fatalf("after break got %+v", recs)
	}
}

type failingReader struct{ err error }

func (f failingReader) ReadAt([]byte, int64) (int, error) { return 0, f.err }

func TestScannerReadError(t *testing.T) {
	t.Parallel()
	boom := errors.New("boom")
	s := transcript.NewScanner(failingReader{boom}, 7)
	var got error
	n := 0
	for _, err := range s.All() {
		n++
		got = err
	}
	if n != 1 || !errors.Is(got, boom) {
		t.Fatalf("iterations %d, err %v", n, got)
	}
	if s.Offset() != 7 {
		t.Fatalf("Offset = %d, want 7", s.Offset())
	}
}

func TestScannerNegativeOffset(t *testing.T) {
	t.Parallel()
	s := transcript.NewScanner(strings.NewReader(lines(`{"type":"user"}`)), -5)
	if n := len(scanAll(t, s)); n != 1 {
		t.Fatalf("got %d records", n)
	}
}

var _ io.ReaderAt = failingReader{}

// countingReader counts the bytes read through it.
type countingReader struct {
	r io.ReaderAt
	n int64
}

func (c *countingReader) ReadAt(p []byte, off int64) (int, error) {
	n, err := c.r.ReadAt(p, off)
	c.n += int64(n)
	return n, err
}

func TestScannerOverlongTailNotRereadEveryScan(t *testing.T) {
	t.Parallel()
	const maxLine = 64
	good := `{"type":"user"}`
	data := good + "\n" + strings.Repeat("x", 100_000) // unterminated, far over the cap
	cr := &countingReader{r: strings.NewReader(data)}
	s := transcript.NewScanner(cr, 0, transcript.WithMaxLine(maxLine))
	if n := len(scanAll(t, s)); n != 1 {
		t.Fatalf("records = %d, want 1", n)
	}
	first := cr.n
	for range 5 {
		scanAll(t, s)
	}
	if extra := cr.n - first; extra > 4096 {
		t.Fatalf("rescans read %d more bytes", extra)
	}
	// The line finally ends: it is skipped, and the next record is read.
	more := strings.Repeat("y", 10) + "\n" + good + "\n"
	full := data + more
	cr2 := &countingReader{r: strings.NewReader(full)}
	s2 := transcript.NewScanner(cr2, 0, transcript.WithMaxLine(maxLine))
	scanAll(t, s2)
	s2 = transcript.NewScanner(strings.NewReader(full), 0, transcript.WithMaxLine(maxLine))
	if n := len(scanAll(t, s2)); n != 2 {
		t.Fatalf("records = %d, want 2", n)
	}
	if s2.Skipped() != 1 {
		t.Fatalf("skipped = %d, want 1", s2.Skipped())
	}
}

func TestScannerOverlongTailCompletesLater(t *testing.T) {
	t.Parallel()
	const maxLine = 64
	good := `{"type":"user"}`
	prefix := good + "\n" + strings.Repeat("x", 500)
	buf := &growing{data: []byte(prefix)}
	s := transcript.NewScanner(buf, 0, transcript.WithMaxLine(maxLine))
	if n := len(scanAll(t, s)); n != 1 {
		t.Fatalf("records = %d, want 1", n)
	}
	scanAll(t, s) // second poll with a remembered tail
	buf.data = append(buf.data, []byte("yyy\n"+good+"\n")...)
	if n := len(scanAll(t, s)); n != 1 {
		t.Fatalf("records after completion = %d, want 1", n)
	}
	if s.Skipped() != 1 || s.Offset() != int64(len(buf.data)) {
		t.Fatalf("skipped %d offset %d of %d", s.Skipped(), s.Offset(), len(buf.data))
	}
}

// growing is an io.ReaderAt over data that can be appended to.
type growing struct{ data []byte }

func (g *growing) ReadAt(p []byte, off int64) (int, error) {
	if off >= int64(len(g.data)) {
		return 0, io.EOF
	}
	n := copy(p, g.data[off:])
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}
