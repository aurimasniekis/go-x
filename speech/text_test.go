package speech_test

import (
	"slices"
	"strings"
	"testing"
	"unicode"

	"github.com/aurimasniekis/go-x/speech"
)

func TestSplitter(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		opts   []speech.SplitterOption
		deltas []string
		want   []string
	}{
		{
			"two sentences",
			[]speech.SplitterOption{speech.WithMinLength(1)},
			[]string{"Hello there. How are you? Fine"},
			[]string{"Hello there.", "How are you?", "Fine"},
		},
		{
			"streamed in tokens",
			[]speech.SplitterOption{speech.WithMinLength(1)},
			[]string{"Hel", "lo the", "re.", " How", " are you?"},
			[]string{"Hello there.", "How are you?"},
		},
		{
			"short sentences merge", nil,
			[]string{"Hi. Yes. This is a longer sentence that follows. And"},
			[]string{"Hi. Yes. This is a longer sentence that follows.", "And"},
		},
		{
			"decimals and abbreviations",
			[]speech.SplitterOption{speech.WithMinLength(1)},
			[]string{"Dr. Smith paid 3.5 dollars, e.g. for tea. Next one."},
			[]string{"Dr. Smith paid 3.5 dollars, e.g. for tea.", "Next one."},
		},
		{
			"initials",
			[]speech.SplitterOption{speech.WithMinLength(1)},
			[]string{"J. Smith left. Bye."},
			[]string{"J. Smith left.", "Bye."},
		},
		{
			"quotes and ellipsis",
			[]speech.SplitterOption{speech.WithMinLength(1)},
			[]string{"He said \"stop.\" Then left… Later on."},
			[]string{"He said \"stop.\"", "Then left…", "Later on."},
		},
		{
			"line breaks always split",
			[]speech.SplitterOption{speech.WithMinLength(100)},
			[]string{"- one\n- two\nthree"},
			[]string{"- one", "- two", "three"},
		},
		{
			"first clause",
			[]speech.SplitterOption{speech.WithMinLength(1), speech.WithFirstClause(10)},
			[]string{"Well, that is a fine, fine idea. Yes, it is."},
			[]string{"Well, that is a fine,", "fine idea.", "Yes, it is."},
		},
		{
			"waits for whitespace after the mark",
			[]speech.SplitterOption{speech.WithMinLength(1)},
			[]string{"Done."},
			nil,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var got []string
			s := speech.NewSplitter(tt.opts...)
			for _, d := range tt.deltas {
				got = append(got, s.Push(d)...)
			}
			got = append(got, s.Flush()...)
			if tt.want == nil {
				// Only the flushed remainder: nothing was complete before it.
				if len(got) != 1 || got[0] != "Done." {
					t.Errorf("got %q", got)
				}
				return
			}
			if strings.Join(got, "|") != strings.Join(tt.want, "|") {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestSplitterFlushRestarts(t *testing.T) {
	t.Parallel()
	s := speech.NewSplitter(speech.WithFirstClause(4), speech.WithMinLength(1))
	_ = s.Push("Well, ok. ")
	if got := s.Flush(); got != nil {
		t.Errorf("Flush with nothing pending = %q", got)
	}
	if got := s.Push("Yes, sure. "); len(got) == 0 || got[0] != "Yes," {
		t.Errorf("first clause after Flush = %q", got)
	}
	var zero speech.Splitter // the zero value works
	if got := zero.Push("A fairly long first sentence here. B"); len(got) != 1 {
		t.Errorf("zero Splitter = %q", got)
	}
}

func FuzzSplitter(f *testing.F) {
	for _, s := range []string{"Hello. World!", "Dr. A e.g. b\nc", "…?!", "", "a, b; c: d — e. f"} {
		f.Add(s, 3, 4)
	}
	f.Fuzz(func(t *testing.T, text string, step, first int) {
		step = max(step, 1)
		s := speech.NewSplitter(speech.WithMinLength(first%30), speech.WithFirstClause(first%20))
		var got []string
		rs := []rune(text)
		for i := 0; i < len(rs); i += step {
			got = append(got, s.Push(string(rs[i:min(i+step, len(rs))]))...)
		}
		got = append(got, s.Flush()...)
		for _, piece := range got {
			if piece == "" || piece != strings.TrimSpace(piece) {
				t.Fatalf("bad piece %q", piece)
			}
		}
		strip := func(s string) string {
			return strings.Map(func(r rune) rune {
				if unicode.IsSpace(r) || r == unicode.ReplacementChar {
					return -1
				}
				return r
			}, s)
		}
		if strip(strings.Join(got, "")) != strip(strings.ToValidUTF8(text, "")) {
			t.Fatalf("text lost or changed: %q -> %q", text, got)
		}
	})
}

func TestSpeakable(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		in   string
		opts []speech.TextOption
		want string
	}{
		{"url", "See https://example.com/a?b=1 now.", nil, "See the link now."},
		{"url with closing paren", "(see https://example.com/x)", nil, "(see the link)"},
		{"custom link text", "go to https://example.com", []speech.TextOption{speech.WithLinkText("a web page")}, "go to a web page"},
		{"remove link", "go to https://example.com", []speech.TextOption{speech.WithLinkText("")}, "go to"},
		{"markdown link", "Read [the docs](https://example.com/docs) first", nil, "Read the docs first"},
		{"image", "![a cat](https://example.com/c.png) sits", nil, "a cat sits"},
		{"emphasis", "This is **very** _important_ and *clear*.", nil, "This is very important and clear."},
		{"snake case kept", "call my_func_name now", nil, "call my_func_name now"},
		{"heading and bullets", "# Title\n- one\n- two", nil, "Title one two"},
		{"code", "run `ls -a` then:\n```sh\nrm -rf x\n```\ndone", nil, "run ls -a then: done"},
		{"whitespace", "  a \n\n b\t c ", nil, "a b c"},
		{"empty", "", nil, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := speech.Speakable(tt.in, tt.opts...); got != tt.want {
				t.Errorf("Speakable(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestStripTags(t *testing.T) {
	t.Parallel()
	tests := map[string]string{
		"[laughs] Oh no.":         "Oh no.",
		"Well [sighs] okay [x]":   "Well okay",
		"no tags":                 "no tags",
		"unclosed [tag":           "unclosed [tag",
		"across [a\nb] lines":     "across [a b] lines",
		"nested [a [b] c] done":   "nested done",
		"":                        "",
		"[only]":                  "",
		"keep (parens) and ] too": "keep (parens) and ] too",
	}
	for in, want := range tests {
		if got := speech.StripTags(in); got != want {
			t.Errorf("StripTags(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestBlank(t *testing.T) {
	t.Parallel()
	tests := map[string]bool{
		"":              true,
		"   ":           true,
		"...":           true,
		"(silence)":     true,
		"[music] ...":   true,
		"[music] hi":    false,
		"hello":         false,
		"4":             false,
		"ąž":            false,
		"unclosed (":    false,
		"(a) b":         false,
		"?!":            true,
		"[a\nb] text":   false,
		"(applause)  ,": true,
	}
	for in, want := range tests {
		if got := speech.Blank(in); got != want {
			t.Errorf("Blank(%q) = %v, want %v", in, got, want)
		}
	}
}

func FuzzText(f *testing.F) {
	for _, s := range []string{"**a** [b](http://x) `c`", "[[[", "_ _ __ ** *", "https://", "```"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		_ = speech.Speakable(s)
		_ = speech.StripTags(s)
		_ = speech.Blank(s)
	})
}

func TestSplitterIncrementalMatchesWhole(t *testing.T) {
	t.Parallel()
	text := "Hello there, Dr. Smith! This is 3.5 times... better than before. Really?\"Yes.\" And so on. " + strings.Repeat("word ", 50) + "End."
	collect := func(chunk int) []string {
		s := speech.NewSplitter(speech.WithMinLength(10), speech.WithFirstClause(8))
		var out []string
		for i := 0; i < len(text); i += chunk {
			out = append(out, s.Push(text[i:min(i+chunk, len(text))])...)
		}
		return append(out, s.Flush()...)
	}
	want := collect(len(text))
	for _, n := range []int{1, 2, 3, 7} {
		if got := collect(n); !slices.Equal(got, want) {
			t.Errorf("chunk %d: %q, want %q", n, got, want)
		}
	}
}

func TestUnbalancedBracketsAreLinear(t *testing.T) {
	t.Parallel()
	s := strings.Repeat("[", 200000) + " hi"
	if got := speech.StripTags(s); !strings.HasSuffix(got, "hi") {
		t.Errorf("StripTags lost the text: %q", got[len(got)-5:])
	}
	if speech.Blank(s) {
		t.Error("Blank = true for text with letters")
	}
}
