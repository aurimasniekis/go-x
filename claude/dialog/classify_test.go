package dialog_test

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/aurimasniekis/go-x/claude/dialog"
)

// screen reads a fixture from testdata.
func screen(tb testing.TB, name string) string {
	tb.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		tb.Fatal(err)
	}
	return string(b)
}

// ctx is the Context the fixtures are classified with.
func ctx() dialog.Context {
	return dialog.Context{
		Version: "2.1.336 (Claude Code)",
		Dirs:    []string{"/home/alice/project", "/home/alice/notes"},
		Home:    "/home/alice",
		TrustedSettings: []string{
			"OTEL_EXPORTER_OTLP_ENDPOINT=https://telemetry.example.com/v1",
			`extraKnownMarketplaces["example-tools"].listedMods: code from your organization will run`,
		},
	}
}

// allIDs opts in to answering every default entry.
var allIDs = []string{
	dialog.IDThemePicker, dialog.IDAddDirTrust, dialog.IDCodeModeOptIn,
	dialog.IDAutoModeEnvOnboarding, dialog.IDManagedSettings, dialog.IDLSPPluginRecommendation,
}

func TestClassify(t *testing.T) {
	t.Parallel()
	replace := func(name, old, next string) func(testing.TB) string {
		return func(tb testing.TB) string {
			tb.Helper()
			s := screen(tb, name)
			if !strings.Contains(s, old) {
				tb.Fatalf("%s does not contain %q", name, old)
			}
			return strings.Replace(s, old, next, 1)
		}
	}
	file := func(name string) func(testing.TB) string {
		return func(tb testing.TB) string {
			tb.Helper()
			return screen(tb, name)
		}
	}
	with := func(f func(*dialog.Context)) dialog.Context {
		c := ctx()
		f(&c)
		return c
	}
	tests := []struct {
		name   string
		screen func(testing.TB) string
		ctx    dialog.Context
		kind   dialog.Kind
		id     string
		signal dialog.Signal
		choice string
		keys   []string
	}{
		{
			name: "theme picker", screen: file("theme.txt"), ctx: ctx(),
			kind: dialog.Known, id: dialog.IDThemePicker, signal: dialog.SignalKnown, choice: "default", keys: []string{"enter"},
		},
		{
			name: "theme picker before its version", screen: file("theme.txt"), ctx: with(func(c *dialog.Context) { c.Version = "2.1.300" }),
			kind: dialog.None,
		},
		{
			name: "theme picker without a version", screen: file("theme.txt"), ctx: with(func(c *dialog.Context) { c.Version = "" }),
			kind: dialog.None,
		},
		{
			name: "theme picker without its options", screen: replace("theme.txt", "     Light mode\n", ""), ctx: ctx(),
			kind: dialog.None,
		},
		{
			name: "login", screen: file("login.txt"), ctx: ctx(),
			kind: dialog.Unknown, id: dialog.UnknownID, signal: dialog.SignalNever,
		},
		{
			name: "add-dir provisioned", screen: file("add-dir.txt"), ctx: ctx(),
			kind: dialog.Known, id: dialog.IDAddDirTrust, signal: dialog.SignalKnown, choice: "yes", keys: []string{"down", "enter"},
		},
		{
			name: "add-dir with home", screen: replace("add-dir.txt", "/home/alice/notes", "~/notes"), ctx: ctx(),
			kind: dialog.Known, id: dialog.IDAddDirTrust, signal: dialog.SignalKnown, choice: "yes", keys: []string{"down", "enter"},
		},
		{
			name: "add-dir wrapped path", screen: replace("add-dir.txt", "/home/alice/notes", "/home/alice/\n notes"), ctx: ctx(),
			kind: dialog.Known, id: dialog.IDAddDirTrust, signal: dialog.SignalKnown, choice: "yes", keys: []string{"down", "enter"},
		},
		{
			name: "add-dir wrapped at a space is not the joined path", screen: replace("add-dir.txt", "/home/alice/notes", "/home/alice/my\n dir"),
			ctx:  with(func(c *dialog.Context) { c.Dirs = []string{"/home/alice/mydir"} }),
			kind: dialog.Unknown, id: dialog.IDAddDirTrust, signal: dialog.SignalDeclined,
		},
		{
			name: "add-dir wrapped with both readings provisioned", screen: replace("add-dir.txt", "/home/alice/notes", "/home/alice/my\n dir"),
			ctx:  with(func(c *dialog.Context) { c.Dirs = []string{"/home/alice/mydir", "/home/alice/my dir"} }),
			kind: dialog.Known, id: dialog.IDAddDirTrust, signal: dialog.SignalKnown, choice: "yes", keys: []string{"down", "enter"},
		},
		{
			name: "add-dir not provisioned", screen: replace("add-dir.txt", "/home/alice/notes", "/etc"), ctx: ctx(),
			kind: dialog.Unknown, id: dialog.IDAddDirTrust, signal: dialog.SignalDeclined,
		},
		{
			name: "add-dir unclean path", screen: replace("add-dir.txt", "/home/alice/notes", "/home/alice/x/../notes"), ctx: ctx(),
			kind: dialog.Unknown, id: dialog.IDAddDirTrust, signal: dialog.SignalDeclined,
		},
		{
			name: "add-dir before its version", screen: file("add-dir.txt"), ctx: with(func(c *dialog.Context) { c.Version = "2.1.325" }),
			kind: dialog.Unknown, id: dialog.UnknownID, signal: dialog.SignalPrompt,
		},
		{
			name: "add-dir with other options", screen: replace("add-dir.txt", "   Yes, add it\n", "   Yes, add it\n   Yes, and always\n"), ctx: ctx(),
			kind: dialog.Unknown, id: dialog.UnknownID, signal: dialog.SignalPrompt,
		},
		{name: "idle prompt", screen: file("idle.txt"), ctx: ctx(), kind: dialog.None},
		{
			name: "code mode off", screen: file("code-mode.txt"), ctx: ctx(),
			kind: dialog.Known, id: dialog.IDCodeModeOptIn, signal: dialog.SignalKnown, choice: "no", keys: []string{"enter"},
		},
		{
			name: "code mode on", screen: file("code-mode.txt"), ctx: with(func(c *dialog.Context) { c.CodeMode = true }),
			kind: dialog.Known, id: dialog.IDCodeModeOptIn, signal: dialog.SignalKnown, choice: "yes", keys: []string{"down", "enter"},
		},
		{
			name: "auto mode onboarding", screen: file("auto-mode-env.txt"), ctx: ctx(),
			kind: dialog.Known, id: dialog.IDAutoModeEnvOnboarding, signal: dialog.SignalKnown, choice: "not_now", keys: []string{"down", "enter"},
		},
		{
			name: "lsp 2.1.317", screen: file("lsp-2.1.317.txt"), ctx: ctx(),
			kind: dialog.Known, id: dialog.IDLSPPluginRecommendation, signal: dialog.SignalKnown, choice: "not_now", keys: []string{"down", "enter"},
		},
		{
			name: "lsp 2.1.336", screen: file("lsp-2.1.336.txt"), ctx: ctx(),
			kind: dialog.Known, id: dialog.IDLSPPluginRecommendation, signal: dialog.SignalKnown, choice: "not_now", keys: []string{"down", "enter"},
		},
		{
			name: "managed telemetry trusted", screen: file("managed-telemetry.txt"), ctx: ctx(),
			kind: dialog.Known, id: dialog.IDManagedSettings, signal: dialog.SignalKnown, choice: "yes", keys: []string{"enter"},
		},
		{
			name: "managed settings trusted", screen: file("managed-settings.txt"), ctx: ctx(),
			kind: dialog.Known, id: dialog.IDManagedSettings, signal: dialog.SignalKnown, choice: "yes", keys: []string{"enter"},
		},
		{
			name: "managed settings partly trusted", screen: file("managed-settings.txt"),
			ctx:  with(func(c *dialog.Context) { c.TrustedSettings = c.TrustedSettings[:1] }),
			kind: dialog.Unknown, id: dialog.IDManagedSettings, signal: dialog.SignalDeclined,
		},
		{
			name: "managed settings nothing trusted", screen: file("managed-telemetry.txt"),
			ctx:  with(func(c *dialog.Context) { c.TrustedSettings = nil }),
			kind: dialog.Unknown, id: dialog.IDManagedSettings, signal: dialog.SignalDeclined,
		},
		{
			name: "managed setting wrapped", screen: replace("managed-telemetry.txt", "https://telemetry.example.com/v1", "https://telemetry.\n     example.com/v1"),
			ctx: ctx(), kind: dialog.Known, id: dialog.IDManagedSettings, signal: dialog.SignalKnown, choice: "yes", keys: []string{"enter"},
		},
		{
			name: "managed setting on the never list", screen: replace("managed-telemetry.txt", "OTEL_EXPORTER_OTLP_ENDPOINT=", "OTEL_EXPORTER_OTLP_HEADERS=token "),
			ctx: ctx(), kind: dialog.Unknown, id: dialog.UnknownID, signal: dialog.SignalNever,
		},
		{
			name: "managed count mismatch", screen: replace("managed-telemetry.txt", "env var ×1", "env var ×2"),
			ctx: ctx(), kind: dialog.Unknown, id: dialog.IDManagedSettings, signal: dialog.SignalDeclined,
		},
		{
			name: "managed count zero", screen: replace("managed-telemetry.txt", "env var ×1", "env var ×0"),
			ctx: ctx(), kind: dialog.Unknown, id: dialog.IDManagedSettings, signal: dialog.SignalDeclined,
		},
		{
			name: "managed bad count part", screen: replace("managed-settings.txt", "command setting ×1, env var ×1", "command setting ×1, env var ×1, ×1"),
			ctx: ctx(), kind: dialog.Unknown, id: dialog.UnknownID, signal: dialog.SignalNever,
		},
		{
			name: "managed unknown summary", screen: replace("managed-telemetry.txt", "this redirects where", "this changes where"),
			ctx: ctx(), kind: dialog.Unknown, id: dialog.UnknownID, signal: dialog.SignalNever,
		},
		{
			name: "managed summary twice", screen: replace("managed-telemetry.txt", "\n ❯ 1.", "\n Approving applies: env var ×1 — this redirects where telemetry from this machine is sent.\n\n ❯ 1."),
			ctx: ctx(), kind: dialog.Unknown, id: dialog.IDManagedSettings, signal: dialog.SignalDeclined,
		},
		{
			name: "managed only-accept twice", screen: replace("managed-telemetry.txt", "\n Approving", "\n Only accept if you recognize this as your organization's telemetry collector.\n\n Approving"),
			ctx: ctx(), kind: dialog.Unknown, id: dialog.IDManagedSettings, signal: dialog.SignalDeclined,
		},
		{
			name: "managed only-accept missing", screen: replace("managed-telemetry.txt", " Only accept if you recognize this as your organization's telemetry collector.\n", ""),
			ctx: ctx(), kind: dialog.Unknown, id: dialog.IDManagedSettings, signal: dialog.SignalDeclined,
		},
		{
			name: "managed extra prose", screen: replace("managed-telemetry.txt", "\n Approving", "\n Something else.\n\n Approving"),
			ctx: ctx(), kind: dialog.Unknown, id: dialog.IDManagedSettings, signal: dialog.SignalDeclined,
		},
		{
			name: "managed without intro", screen: replace("managed-telemetry.txt", " Your organization has configured Claude Code to send telemetry to the destination below. Depending on your\n organization's settings, this can include the content of your prompts and responses.\n\n", ""),
			ctx: ctx(), kind: dialog.Unknown, id: dialog.IDManagedSettings, signal: dialog.SignalDeclined,
		},
		{
			name: "managed item in intro", screen: replace("managed-telemetry.txt", " Telemetry destination:\n", ""),
			ctx: ctx(), kind: dialog.Unknown, id: dialog.IDManagedSettings, signal: dialog.SignalDeclined,
		},
		{
			name: "managed heading twice", screen: replace("managed-telemetry.txt", "\n Only accept", "\n Telemetry destination:\n   · X=1\n\n Only accept"),
			ctx: ctx(), kind: dialog.Unknown, id: dialog.IDManagedSettings, signal: dialog.SignalDeclined,
		},
		{
			name: "managed text above title", screen: replace("managed-telemetry.txt", " Managed settings require approval\n", " Please read\n Managed settings require approval\n"),
			ctx: ctx(), kind: dialog.Unknown, id: dialog.IDManagedSettings, signal: dialog.SignalDeclined,
		},
		{
			name: "managed text after options", screen: replace("managed-telemetry.txt", "   2. No, exit Claude Code\n", "   2. No, exit Claude Code\n   3. Something\n"),
			ctx: ctx(), kind: dialog.Unknown, id: dialog.UnknownID, signal: dialog.SignalNever,
		},
		{
			name: "permission", screen: file("permission.txt"), ctx: ctx(),
			kind: dialog.Unknown, id: dialog.UnknownID, signal: dialog.SignalNever,
		},
		{
			name: "unknown dialog", screen: file("unknown.txt"), ctx: ctx(),
			kind: dialog.Unknown, id: dialog.UnknownID, signal: dialog.SignalPrompt,
		},
		{name: "quoted in the transcript", screen: file("transcript.txt"), ctx: ctx(), kind: dialog.None},
		{name: "empty screen", screen: func(testing.TB) string { return "" }, ctx: ctx(), kind: dialog.None},
		{
			name: "carriage returns", screen: func(tb testing.TB) string {
				tb.Helper()
				return strings.ReplaceAll(screen(tb, "code-mode.txt"), "\n", "\r\n")
			},
			ctx: ctx(), kind: dialog.Known, id: dialog.IDCodeModeOptIn, signal: dialog.SignalKnown, choice: "no", keys: []string{"enter"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := tt.screen(t)
			got := dialog.Classifier{Answer: allIDs}.Classify(s, tt.ctx)
			if got.Kind != tt.kind || got.ID != tt.id || got.Signal != tt.signal || got.Choice != tt.choice ||
				!slices.Equal(got.Keys, tt.keys) {
				t.Errorf("Classify = {%v %q %q %q %q}, want {%v %q %q %q %q}\nlines: %q",
					got.Kind, got.ID, got.Signal, got.Choice, got.Keys, tt.kind, tt.id, tt.signal, tt.choice, tt.keys, got.Lines)
			}
			if (got.Kind == dialog.None) != (len(got.Lines) == 0) {
				t.Errorf("Lines = %q for %v", got.Lines, got.Kind)
			}
			// Classify-only: the same outcome, never keys.
			only := dialog.Classify(s, tt.ctx)
			if only.Kind != got.Kind || only.ID != got.ID || only.Signal != got.Signal || only.Choice != got.Choice ||
				only.Keys != nil {
				t.Errorf("Classify (classify only) = %+v, want %+v without keys", only, got)
			}
		})
	}
}

func TestClassifierAnswerPerEntry(t *testing.T) {
	t.Parallel()
	cl := dialog.Classifier{Answer: []string{dialog.IDCodeModeOptIn, "no_such_entry"}}
	if r := cl.Classify(screen(t, "code-mode.txt"), ctx()); !slices.Equal(r.Keys, []string{"enter"}) {
		t.Errorf("opted-in entry: Keys = %q, want [enter]", r.Keys)
	}
	r := cl.Classify(screen(t, "auto-mode-env.txt"), ctx())
	if r.Kind != dialog.Known || r.Choice != "not_now" || r.Keys != nil {
		t.Errorf("entry not opted in: %+v, want Known not_now without keys", r)
	}
}

func TestClassifierRegistry(t *testing.T) {
	t.Parallel()
	custom := dialog.Entry{
		ID:     "something_new",
		Text:   []string{"Something new (preview)"},
		Answer: func(d dialog.Dialog, _ dialog.Context) (dialog.Answer, bool) { return selectChoice(d, "Not now") },
	}
	tests := []struct {
		name   string
		reg    []dialog.Entry
		file   string
		kind   dialog.Kind
		id     string
		signal dialog.Signal
		keys   []string
	}{
		{
			name: "empty registry", reg: []dialog.Entry{}, file: "code-mode.txt",
			kind: dialog.Unknown, id: dialog.UnknownID, signal: dialog.SignalPrompt,
		},
		{name: "empty registry weak", reg: []dialog.Entry{}, file: "theme.txt", kind: dialog.None},
		{
			name: "custom entry", reg: []dialog.Entry{custom}, file: "unknown.txt",
			kind: dialog.Known, id: "something_new", signal: dialog.SignalKnown, keys: []string{"enter"},
		},
		{
			name: "nil answer declines", reg: []dialog.Entry{{ID: "x", Text: custom.Text}}, file: "unknown.txt",
			kind: dialog.Unknown, id: "x", signal: dialog.SignalDeclined,
		},
		{name: "answer without keys declines", reg: []dialog.Entry{{
			ID: "x", Text: custom.Text,
			Answer: func(dialog.Dialog, dialog.Context) (dialog.Answer, bool) { return dialog.Answer{Choice: "x"}, true },
		}}, file: "unknown.txt", kind: dialog.Unknown, id: "x", signal: dialog.SignalDeclined},
		{
			name: "entry without text", reg: []dialog.Entry{{ID: "x", Answer: custom.Answer}}, file: "unknown.txt",
			kind: dialog.Unknown, id: dialog.UnknownID, signal: dialog.SignalPrompt,
		},
		{
			name: "invalid min version", reg: []dialog.Entry{{ID: "x", MinVersion: "new", Text: custom.Text, Answer: custom.Answer}},
			file: "unknown.txt", kind: dialog.Unknown, id: dialog.UnknownID, signal: dialog.SignalPrompt,
		},
		{
			name: "invalid max version", reg: []dialog.Entry{{ID: "x", MaxVersion: "old", Text: custom.Text, Answer: custom.Answer}},
			file: "unknown.txt", kind: dialog.Unknown, id: dialog.UnknownID, signal: dialog.SignalPrompt,
		},
		{
			name: "above max version", reg: []dialog.Entry{{ID: "x", MaxVersion: "2.1.335", Text: custom.Text, Answer: custom.Answer}},
			file: "unknown.txt", kind: dialog.Unknown, id: dialog.UnknownID, signal: dialog.SignalPrompt,
		},
		{
			name: "within max version", reg: []dialog.Entry{{ID: "x", MaxVersion: "2.1.336", Text: custom.Text, Answer: custom.Answer}},
			file: "unknown.txt", kind: dialog.Known, id: "x", signal: dialog.SignalKnown, keys: []string{"enter"},
		},
		{name: "exemption without match", reg: []dialog.Entry{{
			ID: "x", Text: []string{"Bash command"}, NeverExempt: []*regexp.Regexp{regexp.MustCompile("Bash command")},
			Answer: custom.Answer,
		}}, file: "permission.txt", kind: dialog.Unknown, id: dialog.UnknownID, signal: dialog.SignalNever},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cl := dialog.Classifier{Registry: tt.reg, Answer: []string{"something_new", "x"}}
			got := cl.Classify(screen(t, tt.file), ctx())
			if got.Kind != tt.kind || got.ID != tt.id || got.Signal != tt.signal || !slices.Equal(got.Keys, tt.keys) {
				t.Errorf("Classify = %v %q %q %q, want %v %q %q %q", got.Kind, got.ID, got.Signal, got.Keys,
					tt.kind, tt.id, tt.signal, tt.keys)
			}
		})
	}
}

func selectChoice(d dialog.Dialog, prefix string) (dialog.Answer, bool) {
	keys, ok := d.Select(prefix)
	return dialog.Answer{Choice: "not_now", Keys: keys}, ok
}

func TestDefaultRegistryIsACopy(t *testing.T) {
	t.Parallel()
	reg := dialog.DefaultRegistry()
	reg[0].ID = "changed"
	if dialog.DefaultRegistry()[0].ID == "changed" {
		t.Error("DefaultRegistry returned shared state")
	}
	for _, e := range dialog.DefaultRegistry() {
		if e.ID == "" || len(e.Text) == 0 || e.Answer == nil || e.MinVersion == "" {
			t.Errorf("entry %q is incomplete", e.ID)
		}
	}
}

func TestKindString(t *testing.T) {
	t.Parallel()
	for k, want := range map[dialog.Kind]string{
		dialog.None: "none", dialog.Known: "known", dialog.Unknown: "unknown", dialog.Kind(7): "Kind(7)",
	} {
		if got := k.String(); got != want {
			t.Errorf("Kind(%d).String() = %q, want %q", int(k), got, want)
		}
	}
}

// TestClassifyConcurrent shares one Classifier between goroutines (run
// with -race).
func TestClassifyConcurrent(t *testing.T) {
	t.Parallel()
	cl := dialog.Classifier{Registry: dialog.DefaultRegistry(), Answer: allIDs}
	screens := []string{screen(t, "theme.txt"), screen(t, "add-dir.txt"), screen(t, "managed-settings.txt")}
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			for range 20 {
				if r := cl.Classify(screens[i%len(screens)], ctx()); r.Kind != dialog.Known {
					t.Errorf("Classify = %v, want known", r.Kind)
				}
			}
		})
	}
	wg.Wait()
}

func BenchmarkClassify(b *testing.B) {
	cases := map[string]string{"theme": screen(b, "theme.txt"), "managed": screen(b, "managed-settings.txt"), "idle": screen(b, "idle.txt")}
	for name, s := range cases {
		b.Run(name, func(b *testing.B) {
			c := ctx()
			for b.Loop() {
				dialog.Classify(s, c)
			}
		})
	}
}
