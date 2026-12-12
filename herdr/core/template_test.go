package core_test

import (
	"errors"
	"strings"
	"testing"
	"unicode"

	"github.com/aurimasniekis/go-x/herdr/core"
)

func TestParseTemplate(t *testing.T) {
	t.Parallel()
	text := "---\nname: other\ndescription: Review code\ncommand: pi --model x\nready: quiet\n" +
		"submit: enter\nstop: ctrl-c\npaste_gap_ms: 10\nfuture: yes\n\n---\nFirst line.\nSecond line.\n\n"
	want := core.Template{
		Name: "reviewer", Description: "Review code", Command: "pi --model x", ReadyWhenQuiet: true,
		Submit: "enter", Stop: "ctrl-c", PasteGapMS: new(uint64(10)), Body: "First line.\nSecond line.",
	}
	for name, in := range map[string]string{"lf": text, "crlf": strings.ReplaceAll(text, "\n", "\r\n")} {
		got, err := core.ParseTemplate("reviewer", []byte(in))
		if err != nil || !sameTemplate(got, want) {
			t.Fatalf("%s: %+v, %v", name, got, err)
		}
	}
	got, err := core.ParseTemplate("x", []byte("---\ncommand: c\n---"))
	if err != nil || got.Body != "" || got.ReadyWhenQuiet || got.PasteGapMS != nil {
		t.Fatalf("minimal: %+v %v", got, err)
	}
	bad := []string{
		"",
		"command: c\n",
		"---\ncommand: c\n",
		"---\ncommand c\n---\n",
		"---\ncommand: c\npaste_gap_ms: soon\n---\n",
		"---\ncommand: c\npaste_gap_ms: -1\n---\n",
		"---\ndescription: d\n---\nbody",
	}
	for _, b := range bad {
		if _, err := core.ParseTemplate("x", []byte(b)); !errors.Is(err, core.ErrInvalid) {
			t.Errorf("%q: %v", b, err)
		}
	}
}

func sameTemplate(a, b core.Template) bool {
	ga, gb := int64(-1), int64(-1)
	if a.PasteGapMS != nil {
		ga = int64(*a.PasteGapMS)
	}
	if b.PasteGapMS != nil {
		gb = int64(*b.PasteGapMS)
	}
	a.PasteGapMS, b.PasteGapMS = nil, nil
	return a == b && ga == gb
}

func TestTemplateMarshalText(t *testing.T) {
	t.Parallel()
	tpl := core.Template{
		Name: "reviewer", Description: "Review: code", Command: "claude --model opus", ReadyWhenQuiet: true,
		Submit: "enter", PasteGapMS: new(uint64(0)), Body: "Be careful.\n\n",
	}
	got, err := tpl.MarshalText()
	want := "---\nname: reviewer\ndescription: Review: code\ncommand: claude --model opus\nsubmit: enter\n" +
		"ready: quiet\npaste_gap_ms: 0\n---\nBe careful.\n"
	if err != nil || string(got) != want {
		t.Fatalf("got %q, %v", got, err)
	}
	back, err := core.ParseTemplate("reviewer", got)
	tpl.Body = "Be careful."
	if err != nil || !sameTemplate(back, tpl) {
		t.Fatalf("round trip %+v %v", back, err)
	}
	for _, bad := range []core.Template{
		{Name: "x"},
		{Name: "x", Command: "a\nb"},
		{Name: "x", Command: " c"},
		{Name: "x", Command: "c", Description: "d\r"}, // trailing blank
	} {
		if _, err := bad.MarshalText(); !errors.Is(err, core.ErrInvalid) {
			t.Errorf("%+v: %v", bad, err)
		}
	}
}

func TestValidTemplateName(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]bool{"reviewer": true, "a.b": true, "": false, ".hidden": false, "a/b": false} {
		if core.ValidTemplateName(name) != want {
			t.Errorf("%q", name)
		}
	}
}

func FuzzParseTemplate(f *testing.F) {
	f.Add([]byte("---\ncommand: c\npaste_gap_ms: 3\n---\nbody\n"))
	f.Add([]byte("---\r\nname: x\r\n---\r\n"))
	f.Fuzz(func(t *testing.T, text []byte) {
		tpl, err := core.ParseTemplate("x", text)
		if err != nil {
			return
		}
		out, err := tpl.MarshalText()
		if err != nil {
			// Values are trimmed on parse, so only line breaks inside
			// the body's front matter could fail; none can remain.
			t.Fatalf("MarshalText of a parsed template: %v", err)
		}
		back, err := core.ParseTemplate("x", out)
		if err != nil {
			t.Fatalf("reparse %q: %v", out, err)
		}
		if strings.ContainsRune(tpl.Body, '\r') {
			return
		}
		if !sameTemplate(back, tpl) {
			t.Fatalf("round trip %q\n got %+v\nwant %+v", out, back, tpl)
		}
		if strings.TrimRightFunc(back.Body, unicode.IsSpace) != back.Body {
			t.Fatal("body keeps trailing blanks")
		}
	})
}
