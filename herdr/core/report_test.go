package core_test

import (
	"bytes"
	"errors"
	"testing"
	"unicode/utf8"

	"github.com/aurimasniekis/go-x/herdr/core"
)

func TestReportAppend(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		r    core.Report
		want string
	}{
		{"root idle", core.Report{State: core.StatusIdle}, "\x1b]7501;state=idle\x1b\\"},
		{
			"everything",
			core.Report{
				State: core.StatusBlocked, ID: "a/b", Kind: core.BlockedPermission, Progress: new(40),
				App: "claude-code", Title: "Run tests", Message: "Apply these changes?",
			},
			"\x1b]7501;state=blocked:id=a/b:kind=permission:progress=40:app=claude-code:title=UnVuIHRlc3Rz:msg=QXBwbHkgdGhlc2UgY2hhbmdlcz8=\x1b\\",
		},
		{"progress zero", core.Report{State: core.StatusWorking, Progress: new(0)}, "\x1b]7501;state=working:progress=0\x1b\\"},
		{"clear", core.Report{State: core.StatusClear, ID: "build"}, "\x1b]7501;state=clear:id=build\x1b\\"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := tt.r.Append([]byte("x"))
			if err != nil || string(got) != "x"+tt.want {
				t.Fatalf("Append = %q, %v", got, err)
			}
			if s := tt.r.String(); s != tt.want {
				t.Fatalf("String = %q", s)
			}
			var buf bytes.Buffer
			if err := core.WriteReport(&buf, tt.r); err != nil || buf.String() != tt.want {
				t.Fatalf("WriteReport = %q, %v", buf.String(), err)
			}
		})
	}
}

func TestReportInvalid(t *testing.T) {
	t.Parallel()
	bad := []core.Report{
		{},
		{State: "bogus"},
		{State: core.StatusBlocked, Kind: "coffee"},
		{State: core.StatusWorking, Progress: new(101)},
		{State: core.StatusWorking, Progress: new(-1)},
		{State: core.StatusIdle, ID: "a:b"},
		{State: core.StatusIdle, ID: "a;b"},
		{State: core.StatusIdle, App: "x\x1b"},
		{State: core.StatusIdle, App: "x\u0085"},
	}
	for _, r := range bad {
		if _, err := r.Append(nil); !errors.Is(err, core.ErrInvalid) {
			t.Errorf("%+v: %v", r, err)
		}
		if r.String() != "" {
			t.Errorf("%+v: String not empty", r)
		}
		if err := core.WriteReport(&bytes.Buffer{}, r); !errors.Is(err, core.ErrInvalid) {
			t.Errorf("%+v: WriteReport %v", r, err)
		}
	}
}

type failWriter struct{}

func (failWriter) Write([]byte) (int, error) { return 0, errors.New("broken") }

func TestWriteReportError(t *testing.T) {
	t.Parallel()
	if err := core.WriteReport(failWriter{}, core.Report{State: core.StatusIdle}); err == nil {
		t.Fatal("no error")
	}
}

func TestParseReport(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		seq  string
		want core.Report
	}{
		{"ST", "\x1b]7501;state=working:app=claude-code:progress=40\x1b\\", core.Report{State: core.StatusWorking, App: "claude-code", Progress: new(40)}},
		{"BEL", "\x1b]7501;state=blocked:kind=permission:id=a/b:msg=QXBwbHk/\x07", core.Report{State: core.StatusBlocked, Kind: core.BlockedPermission, ID: "a/b", Message: "Apply?"}},
		{"payload only", "7501;state=done:title=aGk=", core.Report{State: core.StatusDone, Title: "hi"}},
		{"unterminated", "\x1b]7501;state=error", core.Report{State: core.StatusError}},
		{
			"lenient",
			"\x1b]7501;state=idle:future=1:kind=coffee:progress=x:title=!!:msg:progress=101\x1b\\",
			core.Report{State: core.StatusIdle},
		},
		{"invalid utf-8 is replaced", "7501;state=idle:title=/w==", core.Report{State: core.StatusIdle, Title: "�"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := core.ParseReport([]byte(tt.seq))
			if err != nil {
				t.Fatal(err)
			}
			if !sameReport(got, tt.want) {
				t.Fatalf("got %+v, want %+v", got, tt.want)
			}
		})
	}
	for _, bad := range []string{"", "\x1b]7501;?\x1b\\", "7501;?:states=idle", "\x1b]2;title\x07", "7501;state=bogus", "7501;app=x", "7501;"} {
		if _, err := core.ParseReport([]byte(bad)); !errors.Is(err, core.ErrInvalid) {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

func sameReport(a, b core.Report) bool {
	pa, pb := -1, -1
	if a.Progress != nil {
		pa = *a.Progress
	}
	if b.Progress != nil {
		pb = *b.Progress
	}
	a.Progress, b.Progress = nil, nil
	return a == b && pa == pb
}

func FuzzReport(f *testing.F) {
	f.Add("working", "a/b", "permission", 40, "app", "title", "msg")
	f.Add("clear", "", "", -1, "", "", "")
	f.Add("blocked", "x=y", "auth", 100, "a b", "\x00", "ünï")
	f.Fuzz(func(t *testing.T, state, id, kind string, progress int, app, title, msg string) {
		r := core.Report{State: core.StatusState(state), ID: id, Kind: core.BlockedKind(kind), App: app, Title: title, Message: msg}
		if progress >= 0 {
			r.Progress = &progress
		}
		seq, err := r.Append(nil)
		if err != nil {
			return
		}
		got, err := core.ParseReport(seq)
		if err != nil {
			t.Fatalf("ParseReport(%q): %v", seq, err)
		}
		if !utf8.ValidString(title) || !utf8.ValidString(msg) {
			return
		}
		if !sameReport(got, r) {
			t.Fatalf("round trip %q: got %+v, want %+v", seq, got, r)
		}
	})
}

func FuzzParseReport(f *testing.F) {
	f.Add([]byte("\x1b]7501;state=working:app=x:progress=4\x1b\\"))
	f.Add([]byte("7501;state=idle:title=aGk="))
	f.Fuzz(func(t *testing.T, seq []byte) {
		r, err := core.ParseReport(seq)
		if err != nil {
			return
		}
		if r.Progress != nil && (*r.Progress < 0 || *r.Progress > 100) {
			t.Fatalf("progress %d", *r.Progress)
		}
	})
}
