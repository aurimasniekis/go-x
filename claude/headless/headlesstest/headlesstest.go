package headlesstest

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	// scriptFile holds the script, next to the "claude" link.
	scriptFile = "headlesstest-script.json"
	// callsFile records every run.
	callsFile = "headlesstest-calls.jsonl"
	// orphanEnv makes the process a child that holds output open.
	orphanEnv = "HEADLESSTEST_ORPHAN_MS"
	// failCode is the exit status of a failed step.
	failCode = 97
	// DefaultVersion is what the fake prints for "claude --version"
	// unless the script has a [Version] step.
	DefaultVersion = "2.1.346 (Claude Code)"
)

// Script is what the fake does, step by step, each time it runs.
type Script []Step

// Step is one action of a [Script]. Create steps with the functions of
// this package.
type Step struct {
	kind  string
	lines []string
	text  string
	code  int
	d     time.Duration
}

// stepJSON is the stored form of a Step.
type stepJSON struct {
	Kind   string   `json:"kind"`
	Lines  []string `json:"lines,omitempty"`
	Text   string   `json:"text,omitempty"`
	Code   int      `json:"code,omitempty"`
	Millis int64    `json:"millis,omitempty"`
}

// Handshake reads the initialize control request and answers it with
// success. Every Run, Query and Start begins with one.
func Handshake() Step { return Step{kind: "handshake"} }

// Expect reads the next line of input and checks its type: "user",
// "control_request", or a type and subtype such as
// "control_request:interrupt" (the request's subtype) or
// "control_response:success". A control request read here is the one
// [Respond] answers.
func Expect(what string) Step { return Step{kind: "expect", text: what} }

// Respond answers the last control request that Expect read with success
// and response, a JSON object.
func Respond(response string) Step { return Step{kind: "respond", text: response} }

// RespondError answers the last control request that Expect read with an
// error.
func RespondError(message string) Step { return Step{kind: "respond_error", text: message} }

// Request sends a control request to the host, with request ("{...}",
// including "subtype") as its body and request IDs "fake_1", "fake_2" and
// so on. Read the answer with Expect("control_response").
func Request(request string) Step { return Step{kind: "request", text: request} }

// Emit writes lines to standard output, each followed by a newline.
func Emit(lines ...string) Step { return Step{kind: "emit", lines: lines} }

// Stderr writes text to standard error.
func Stderr(text string) Step { return Step{kind: "stderr", text: text} }

// Exit ends the run with status code.
func Exit(code int) Step { return Step{kind: "exit", code: code} }

// WaitEOF reads input until it ends, answering any control requests with
// success.
func WaitEOF() Step { return Step{kind: "wait_eof"} }

// Hang blocks until a signal ends the process.
func Hang() Step { return Step{kind: "hang"} }

// IgnoreSIGTERM makes the process ignore SIGTERM from here on, so only
// SIGKILL stops it.
func IgnoreSIGTERM() Step { return Step{kind: "ignore_term"} }

// Orphan starts a child process that keeps standard output open for d
// after the fake exits, like a background job that inherited it.
func Orphan(d time.Duration) Step { return Step{kind: "orphan", d: d} }

// Serve answers until input ends: control requests with success (and a
// default initialize response), and each user message with an init
// message (the first time), an assistant message and a result whose text
// is "echo: " plus the prompt's text.
func Serve() Step { return Step{kind: "serve"} }

// Version sets what "claude --version" prints, instead of
// [DefaultVersion]. It is not a step of the session: it applies wherever
// it appears in the script.
func Version(output string) Step { return Step{kind: "version", text: output} }

// Fake is a fake claude program on this machine.
type Fake struct {
	dir string
}

// New creates a fake claude that plays s: a link to the test binary in a
// new temporary directory, which Close removes. The test binary's
// TestMain must call [Main].
func New(s Script) (*Fake, error) {
	exe, err := os.Executable()
	if err != nil {
		return nil, fmt.Errorf("headlesstest: %w", err)
	}
	dir, err := os.MkdirTemp("", "headlesstest-")
	if err != nil {
		return nil, fmt.Errorf("headlesstest: %w", err)
	}
	f := &Fake{dir: dir}
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		f.dir = resolved
	}
	steps := make([]stepJSON, len(s))
	for i, st := range s {
		steps[i] = stepJSON{Kind: st.kind, Lines: st.lines, Text: st.text, Code: st.code, Millis: st.d.Milliseconds()}
	}
	data, err := json.Marshal(steps)
	if err == nil {
		err = os.WriteFile(filepath.Join(f.dir, scriptFile), data, 0o600)
	}
	if err == nil {
		err = os.Symlink(exe, f.Path())
	}
	if err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("headlesstest: %w", err)
	}
	return f, nil
}

// Path returns the absolute path of the fake program, for
// headless.WithBinary.
func (f *Fake) Path() string { return filepath.Join(f.dir, "claude") }

// Close removes the fake. Runs still in progress keep going.
func (f *Fake) Close() error {
	if err := os.RemoveAll(f.dir); err != nil {
		return fmt.Errorf("headlesstest: %w", err)
	}
	return nil
}

// Call is one run of the fake.
type Call struct {
	// Args are the arguments after the program name.
	Args []string
	// Env is the environment, as NAME=value entries.
	Env []string
	// Dir is the working directory.
	Dir string
	// Stdin holds the lines read from standard input, in order. Lines the
	// script never read are missing.
	Stdin []string
}

// Getenv returns the value of the environment variable name in the run,
// and whether it was set.
func (c Call) Getenv(name string) (string, bool) {
	for _, kv := range slices.Backward(c.Env) {
		if k, v, ok := strings.Cut(kv, "="); ok && k == name {
			return v, true
		}
	}
	return "", false
}

// record is one line of the calls file.
type record struct {
	PID   int      `json:"pid"`
	Args  []string `json:"args,omitempty"`
	Env   []string `json:"env,omitempty"`
	Dir   string   `json:"dir,omitempty"`
	Start bool     `json:"start,omitempty"`
	Stdin *string  `json:"stdin,omitempty"`
}

// Calls returns the runs of the fake so far, in the order they started.
func (f *Fake) Calls() ([]Call, error) {
	data, err := os.ReadFile(filepath.Join(f.dir, callsFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("headlesstest: %w", err)
	}
	var calls []Call
	index := map[int]int{}
	sc := bufio.NewScanner(strings.NewReader(string(data)))
	sc.Buffer(nil, 64<<20)
	for sc.Scan() {
		var r record
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			continue // a run killed mid-write
		}
		if r.Start {
			index[r.PID] = len(calls)
			calls = append(calls, Call{Args: r.Args, Env: r.Env, Dir: r.Dir})
			continue
		}
		if i, ok := index[r.PID]; ok && r.Stdin != nil {
			calls[i].Stdin = append(calls[i].Stdin, *r.Stdin)
		}
	}
	return calls, nil
}
