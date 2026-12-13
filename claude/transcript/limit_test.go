package transcript_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/claude/transcript"
)

const (
	okTurn   = `{"type":"assistant","timestamp":"2026-01-02T10:00:00Z","message":{"id":"m1","role":"assistant","usage":{"input_tokens":5,"output_tokens":5}}}`
	limitRec = `{"type":"assistant","timestamp":"2026-01-02T10:05:00Z","isApiErrorMessage":true,"apiError":"usage_limit_reached","rateLimitType":"five_hour","resetsAt":1767394800,"message":{"id":"m2","role":"assistant","usage":{"input_tokens":0,"output_tokens":0}}}`
	wrapUp   = `{"type":"system","timestamp":"2026-01-02T10:04:00Z","usageLimitNote":"wrap_up","resetsAt":"2026-01-02T23:00:00Z"}`
	autoCont = `{"type":"user","timestamp":"2026-01-02T11:00:00Z","origin":{"kind":"auto-continuation"},"message":{"role":"user","content":"continue"}}`
	freshUse = `{"type":"assistant","timestamp":"2026-01-02T12:00:00Z","message":{"id":"m3","role":"assistant","usage":{"input_tokens":9,"output_tokens":9}}}`
	zeroUse  = `{"type":"assistant","timestamp":"2026-01-02T12:00:00Z","message":{"id":"m4","role":"assistant","usage":{"input_tokens":0,"output_tokens":0}}}`
)

func track(t *testing.T, tr *transcript.LimitTracker, data string) {
	t.Helper()
	if err := tr.Scan(transcript.NewScanner(stringReader(data), 0).All()); err != nil {
		t.Fatal(err)
	}
}

func TestLimitTracker(t *testing.T) {
	t.Parallel()
	reset := time.Unix(1767394800, 0).UTC()
	tests := []struct {
		name      string
		data      string
		notBefore time.Time
		wantKind  string // "" means no limit
		wantReset *time.Time
	}{
		{name: "empty"},
		{name: "plain usage", data: lines(okTurn)},
		{name: "limit set", data: lines(okTurn, limitRec), wantKind: "five_hour", wantReset: &reset},
		{name: "limit then fresh usage clears", data: lines(limitRec, freshUse)},
		{name: "limit then zero usage stays", data: lines(limitRec, zeroUse), wantKind: "five_hour", wantReset: &reset},
		{name: "limit then auto-continuation clears", data: lines(limitRec, autoCont)},
		{name: "wrap-up sets", data: lines(okTurn, wrapUp), wantKind: "wrap_up", wantReset: new(time.Date(2026, 1, 2, 23, 0, 0, 0, time.UTC))},
		{name: "usage does not clear wrap-up", data: lines(wrapUp, freshUse), wantKind: "wrap_up", wantReset: new(time.Date(2026, 1, 2, 23, 0, 0, 0, time.UTC))},
		{name: "wrap-up then limit", data: lines(wrapUp, limitRec), wantKind: "five_hour", wantReset: &reset},
		{name: "wrap-up does not downgrade a limit", data: lines(limitRec, wrapUp), wantKind: "five_hour", wantReset: &reset},
		{name: "wrap-up cleared by auto-continuation", data: lines(wrapUp, limitRec, autoCont)},
		{name: "limit again after clear", data: lines(limitRec, freshUse, limitRec), wantKind: "five_hour", wantReset: &reset},
		{name: "stale limit ignored", data: lines(limitRec), notBefore: time.Date(2026, 1, 2, 10, 6, 0, 0, time.UTC)},
		{name: "fresh limit kept", data: lines(limitRec), notBefore: time.Date(2026, 1, 2, 10, 5, 0, 0, time.UTC), wantKind: "five_hour", wantReset: &reset},
		{name: "stale usage does not clear", data: lines(limitRec, freshUse), notBefore: time.Date(2026, 1, 2, 10, 5, 0, 0, time.UTC).Add(-time.Minute), wantKind: ""},
		{name: "limit without window name", data: lines(`{"timestamp":"2026-01-02T10:05:00Z","apiError":"usage_limit_reached"}`), wantKind: "usage_limit"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tr := transcript.LimitTracker{NotBefore: tc.notBefore}
			track(t, &tr, tc.data)
			l, ok := tr.Limit()
			if (tc.wantKind != "") != ok {
				t.Fatalf("Limit ok = %v (%+v), want kind %q", ok, l, tc.wantKind)
			}
			if !ok {
				return
			}
			if l.Kind != tc.wantKind {
				t.Fatalf("Kind = %q, want %q", l.Kind, tc.wantKind)
			}
			if tc.wantReset != nil && (l.ResetsAt == nil || !l.ResetsAt.Equal(*tc.wantReset)) {
				t.Fatalf("ResetsAt = %v, want %v", l.ResetsAt, tc.wantReset)
			}
			if l.Since.IsZero() {
				t.Fatal("Since not set")
			}
		})
	}
}

func TestLimitTrackerFixture(t *testing.T) {
	t.Parallel()
	var tr transcript.LimitTracker
	s := transcript.NewScanner(fixture(t, "limit.jsonl"), 0)
	if err := tr.Scan(s.All()); err != nil {
		t.Fatal(err)
	}
	l, ok := tr.Limit()
	if !ok || l.Kind != "five_hour" || l.ResetsAt == nil || l.ResetsAt.Unix() != 1767394800 {
		t.Fatalf("limit = %+v %v", l, ok)
	}
}

// A tracker can be persisted with one scanner offset, even when the scan
// is cut into small steps by WithMaxBytes.
func TestLimitTrackerRestore(t *testing.T) {
	t.Parallel()
	pad := make([]string, 10)
	for i := range pad {
		pad[i] = zeroUse // does not clear a hard limit
	}
	data := lines(append(append([]string{limitRec}, pad...), autoCont)...)
	var tr transcript.LimitTracker
	var offset int64
	cleared := false
	for range 50 {
		// A fresh process per step: only state and offset survive.
		saved := tr.State()
		tr = transcript.LimitTracker{}
		tr.Restore(saved)
		s := transcript.NewScanner(stringReader(data), offset, transcript.WithMaxBytes(200))
		if err := tr.Scan(s.All()); err != nil {
			t.Fatal(err)
		}
		if s.Offset() == offset {
			break
		}
		offset = s.Offset()
		if _, ok := tr.Limit(); !ok {
			cleared = true
			break
		}
	}
	if !cleared || offset != int64(len(data)) {
		t.Fatalf("cleared = %v, offset %d of %d", cleared, offset, len(data))
	}
}

func TestLimitTrackerState(t *testing.T) {
	t.Parallel()
	var tr transcript.LimitTracker
	track(t, &tr, lines(limitRec))
	st := tr.State()
	raw, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	var back transcript.LimitState
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	var other transcript.LimitTracker
	other.Restore(back)
	l, ok := other.Limit()
	if !ok || l.Kind != "five_hour" || l.ResetsAt == nil || l.ResetsAt.Unix() != 1767394800 {
		t.Fatalf("restored limit = %+v %v", l, ok)
	}
	other.Restore(transcript.LimitState{})
	if _, ok := other.Limit(); ok {
		t.Fatal("inactive state left a limit")
	}
}

func TestLimitTrackerClassify(t *testing.T) {
	t.Parallel()
	gateway := `{"type":"assistant","timestamp":"2026-01-02T10:05:00Z","message":{"role":"assistant","content":[{"type":"text","text":"429 gateway quota exhausted"}]}}`
	tr := transcript.LimitTracker{Classify: func(r transcript.Record) (string, bool) {
		if r.Message != nil && r.Message.Text() == "429 gateway quota exhausted" {
			return "gateway", true
		}
		return "", false
	}}
	track(t, &tr, lines(okTurn, gateway))
	l, ok := tr.Limit()
	if !ok || l.Kind != "gateway" {
		t.Fatalf("limit = %+v %v", l, ok)
	}
	track(t, &tr, lines(freshUse))
	if _, ok := tr.Limit(); ok {
		t.Fatal("fresh usage should clear the gateway limit")
	}
}
