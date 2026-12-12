package dialog_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/claude/dialog"
)

func TestFind(t *testing.T) {
	t.Parallel()
	rule := strings.Repeat("─", 40)
	tests := []struct {
		name    string
		screen  string
		ok      bool
		options []string
		cursor  int
		weak    bool
		first   string // the dialog's first line
	}{
		{name: "empty", screen: "", ok: false},
		{name: "plain prompt", screen: rule + "\n❯ \n" + rule, ok: false},
		{name: "prompt with typed text", screen: rule + "\n❯ hello\n" + rule, ok: false},
		{name: "typed text alone at the bottom", screen: "❯ hello", ok: false},
		{
			name: "footer", screen: rule + "\n Title\n\n ❯ Yes\n   No\n\n Enter to confirm · Esc to cancel\n\n",
			ok: true, options: []string{"Yes", "No"}, first: " Title",
		},
		{name: "numbered", screen: "Title\n ❯ 1. Yes\n   2. No", ok: true, options: []string{"Yes", "No"}, first: "Title"},
		{
			name: "cursor below", screen: rule + "\n Pick\n   1. One\n   2. Two\n ❯ 3. Three",
			ok: true, options: []string{"One", "Two", "Three"}, cursor: 2, first: " Pick",
		},
		{name: "weak block", screen: "Pick one\n ❯ ✔ Alpha\n     Beta", ok: true, options: []string{"Alpha", "Beta"}, weak: true, first: "Pick one"},
		{name: "single weak option", screen: "Pick one\n ❯ Alpha", ok: false},
		{name: "text below the options", screen: " ❯ 1. Yes\n   2. No\nmore output", ok: false},
		{name: "unclosed preview box", screen: " ❯ Alpha\n   Beta\n " + strings.Repeat("╌", 30) + "\n code", ok: false},
		{
			name: "closed preview box", screen: " ❯ Alpha\n   Beta\n " + strings.Repeat("╌", 30) + "\n code\n " + strings.Repeat("╌", 30) + "\n Syntax theme: x",
			ok: true, options: []string{"Alpha", "Beta"}, weak: true, first: " ❯ Alpha",
		},
		{name: "body left of the options", screen: "Body text\n ❯ 1. Yes\n   2. No\n", ok: true, options: []string{"Yes", "No"}, first: "Body text"},
		{name: "y/n footer", screen: "Continue?\n ❯ Yes\n (y/N)", ok: true, options: []string{"Yes"}, first: "Continue?"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			d, ok := dialog.Find(tt.screen)
			if ok != tt.ok {
				t.Fatalf("Find ok = %v, want %v (%+v)", ok, tt.ok, d)
			}
			if !ok {
				return
			}
			if !slices.Equal(d.Options, tt.options) || d.Cursor != tt.cursor || d.Weak != tt.weak || d.Lines[0] != tt.first {
				t.Errorf("Find = %+v, want options %q cursor %d weak %v first line %q", d, tt.options, tt.cursor, tt.weak, tt.first)
			}
		})
	}
}

func TestNever(t *testing.T) {
	t.Parallel()
	tests := []struct {
		line string
		want bool
	}{
		{"Do you want to proceed?", true},
		{"Select login method:", true},
		{"Enter your API key", true},
		{"Trust this MCP server?", true},
		{"Allow once", true},
		{"Code Mode (experimental)", false},
		{"Choose the text style that looks best with your terminal", false},
	}
	for _, tt := range tests {
		if got := dialog.Never([]string{"Title", tt.line}); got != tt.want {
			t.Errorf("Never(%q) = %v, want %v", tt.line, got, tt.want)
		}
	}
}

func TestDialogSelect(t *testing.T) {
	t.Parallel()
	d := dialog.Dialog{Options: []string{"One", "Two", "Three"}, Cursor: 2}
	tests := []struct {
		prefix string
		keys   []string
		ok     bool
	}{
		{"One", []string{"up", "up", "enter"}, true},
		{"Th", []string{"enter"}, true},
		{"Four", nil, false},
	}
	for _, tt := range tests {
		keys, ok := d.Select(tt.prefix)
		if ok != tt.ok || !slices.Equal(keys, tt.keys) {
			t.Errorf("Select(%q) = %q, %v, want %q, %v", tt.prefix, keys, ok, tt.keys, tt.ok)
		}
	}
}

func TestDialogBetweenAndHas(t *testing.T) {
	t.Parallel()
	d := dialog.Dialog{Lines: []string{"Start:", "  /a/very/", "  long/path", "End here", "a sentence that", "wraps"}}
	if got, ok := d.Between("Start:", "End"); !ok || got != "/a/very/long/path" {
		t.Errorf("Between = %q, %v", got, ok)
	}
	if _, ok := d.Between("Start:", "Missing"); ok {
		t.Error("Between found a missing end line")
	}
	if _, ok := d.Between("Missing", "End"); ok {
		t.Error("Between found a missing start line")
	}
	if !d.Has("sentence   that wraps") {
		t.Error("Has did not match text wrapped over two lines")
	}
	if d.Has("not there") {
		t.Error("Has matched missing text")
	}
}

func TestContextProvisioned(t *testing.T) {
	t.Parallel()
	c := dialog.Context{Dirs: []string{"/home/alice/notes/", "", "/srv/data"}, Home: "/home/alice"}
	tests := []struct {
		path string
		want bool
	}{
		{"/home/alice/notes", true},
		{"  /srv/data  ", true},
		{"~/notes", true},
		{"/srv/data/", false},
		{"/srv/./data", false},
		{"/srv/x/../data", false},
		{"srv/data", false},
		{"~/", false},
		{"~/../alice/notes", false},
		{"~/notes/../notes", false},
		{"~//srv/data", false},
		{"/etc", false},
		{"", false},
	}
	for _, tt := range tests {
		if got := c.Provisioned(tt.path); got != tt.want {
			t.Errorf("Provisioned(%q) = %v, want %v", tt.path, got, tt.want)
		}
	}
	if (dialog.Context{Dirs: []string{"/home/alice/notes"}}).Provisioned("~/notes") {
		t.Error("~/ was expanded without a Home")
	}
}

// FuzzFind checks that Find never panics and that what it returns is
// consistent.
func FuzzFind(f *testing.F) {
	for _, name := range []string{"theme.txt", "add-dir.txt", "managed-settings.txt", "permission.txt", "idle.txt", "transcript.txt"} {
		f.Add(screen(f, name))
	}
	f.Add(" ❯ 1. Yes\n   2. No")
	f.Add("❯ a\n ❯ b\n╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌")
	f.Fuzz(func(t *testing.T, s string) {
		d, ok := dialog.Find(s)
		if !ok {
			if d.Lines != nil || d.Options != nil {
				t.Fatalf("no dialog, but %+v", d)
			}
			return
		}
		if len(d.Options) == 0 || d.Cursor < 0 || d.Cursor >= len(d.Options) || len(d.Lines) == 0 {
			t.Fatalf("inconsistent dialog %+v", d)
		}
		if d.Weak && len(d.Options) < 2 {
			t.Fatalf("weak dialog with %d options", len(d.Options))
		}
		_ = dialog.Classifier{Answer: []string{dialog.IDAddDirTrust}}.Classify(s, ctx())
	})
}
