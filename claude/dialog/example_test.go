package dialog_test

import (
	"fmt"
	"regexp"

	"github.com/aurimasniekis/go-x/claude/dialog"
)

// codeModeScreen is a screen as herdr-core's terminal.read returns it,
// with Claude Code waiting at its Code Mode opt-in.
const codeModeScreen = `────────────────────────────────────────
 Code Mode (experimental)

 Claude writes and runs code to call its tools.

 ❯ No, start without it
   Yes, turn on Code Mode

 Enter to confirm · Esc to start without it
`

// Classify only says what is on the screen: the default mode never
// returns keys, so nothing is answered by accident.
func Example() {
	r := dialog.Classify(codeModeScreen, dialog.Context{Version: "2.1.336"})
	fmt.Println(r.Kind, r.ID, r.Choice, r.Keys)
	// Output: known code_mode_optin no []
}

// Opt in to answering per entry with a Classifier. Only the entries
// named in Answer get keys; the caller sends them with herdr-core's
// terminal.keys (core.Client.Keys).
func ExampleClassifier() {
	cl := dialog.Classifier{Answer: []string{dialog.IDCodeModeOptIn}}
	c := dialog.Context{Version: "2.1.336", CodeMode: true} // the settings set CLAUDE_CODE_EXPERIMENTAL_CODE_MODE
	r := cl.Classify(codeModeScreen, c)
	fmt.Println(r.Kind, r.Choice, r.Keys)
	// Output: known yes [down enter]
}

// A trust question for a directory is answered only when the directory
// is one the caller provisioned (Context.Dirs); any other directory is
// declined and reported as unknown.
func ExampleClassifier_directoryTrust() {
	screen := `────────────────────────────────────────
 Adding a new directory:

 ~/notes

 This session hasn't worked here before. Is this a directory you created or one you trust?

 ❯ No, exit
   Yes, add it

 Enter to confirm · Esc to cancel
`
	cl := dialog.Classifier{Answer: []string{dialog.IDAddDirTrust}}

	r := cl.Classify(screen, dialog.Context{Version: "2.1.336", Home: "/home/alice", Dirs: []string{"/home/alice/notes"}})
	fmt.Println(r.Kind, r.Signal, r.Keys)

	r = cl.Classify(screen, dialog.Context{Version: "2.1.336", Home: "/home/alice", Dirs: []string{"/home/alice/project"}})
	fmt.Println(r.Kind, r.Signal, r.ID)
	// Output:
	// known screen_known [down enter]
	// unknown answer_declined add_dir_trust
}

// Permission, login and credential prompts are on the never-answer list:
// they are reported as unknown whatever the registry and the opt-ins say.
func ExampleClassify_never() {
	screen := `────────────────────────────────────────
 Bash command

   rm -rf build/

 Do you want to proceed?
 ❯ 1. Yes
   2. No

 Esc to cancel
`
	r := dialog.Classifier{Answer: []string{dialog.IDCodeModeOptIn}}.Classify(screen, dialog.Context{Version: "2.1.336"})
	fmt.Println(r.Kind, r.Signal)
	fmt.Println(dialog.Never(r.Lines))
	// Output:
	// unknown never_list
	// true
}

// Find reads the dialog at the bottom of a screen: its options, where
// the cursor is, and the lines from the dialog's top rule down.
func ExampleFind() {
	d, ok := dialog.Find(codeModeScreen)
	fmt.Println(ok, d.Options, d.Cursor)
	fmt.Println(d.Lines[0])

	_, ok = dialog.Find("────────────────────────────────────────\n❯ fix the tests\n────────────────────────────────────────")
	fmt.Println(ok) // the input prompt with typed text is not a dialog
	// Output:
	// true [No, start without it Yes, turn on Code Mode] 0
	//  Code Mode (experimental)
	// false
}

// Add your own entries for dialogs the default registry does not know.
// An entry recognizes a dialog by its text and exact options, and its
// Answer picks an option with Dialog.Select.
func ExampleEntry() {
	screen := `────────────────────────────────────────
 Something new (preview)

 ❯ 1. Turn it on
   2. Not now

 Enter to confirm · Esc to cancel
`
	notNow := dialog.Entry{
		ID:      "something_new",
		Text:    []string{"Something new (preview)"},
		Options: []string{"Turn it on", "Not now"},
		Answer: func(d dialog.Dialog, _ dialog.Context) (dialog.Answer, bool) {
			keys, ok := d.Select("Not now")
			return dialog.Answer{Choice: "not_now", Keys: keys}, ok
		},
	}
	cl := dialog.Classifier{
		Registry: append(dialog.DefaultRegistry(), notNow),
		Answer:   []string{"something_new"},
	}
	r := cl.Classify(screen, dialog.Context{})
	fmt.Println(r.Kind, r.ID, r.Keys)
	// Output: known something_new [down enter]
}

// NeverExempt lets an entry answer a dialog whose own fixed lines contain
// a word on the never-answer list. Only lines the patterns match in full
// are set aside; a listed word anywhere else still blocks the answer.
func ExampleEntry_neverExempt() {
	screen := `────────────────────────────────────────
 Example requires approval

 ❯ 1. Continue
   2. Exit

 Enter to confirm · Esc to exit
`
	e := dialog.Entry{
		ID:          "example_approval",
		Text:        []string{"Example requires approval"},
		Options:     []string{"Continue", "Exit"},
		NeverExempt: []*regexp.Regexp{regexp.MustCompile(`Example requires approval`)},
		Answer: func(d dialog.Dialog, _ dialog.Context) (dialog.Answer, bool) {
			keys, ok := d.Select("Continue")
			return dialog.Answer{Choice: "continue", Keys: keys}, ok
		},
	}
	cl := dialog.Classifier{Registry: []dialog.Entry{e}, Answer: []string{"example_approval"}}
	fmt.Println(cl.Classify(screen, dialog.Context{}).Kind)
	// Output: known
}

// Provisioned is the check the directory-trust entry uses; custom trust
// entries can use it too.
func ExampleContext_Provisioned() {
	c := dialog.Context{Home: "/home/alice", Dirs: []string{"/home/alice/notes"}}
	fmt.Println(c.Provisioned("~/notes"), c.Provisioned("/home/alice/notes/../notes"), c.Provisioned("/etc"))
	// Output: true false false
}
