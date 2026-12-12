package headlesstest_test

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/claude/headless/headlesstest"
)

func TestMain(m *testing.M) {
	headlesstest.Main()
	os.Exit(m.Run())
}

// play runs the fake with input and returns its output, error output and
// exit status.
func play(t *testing.T, s headlesstest.Script, input string, args ...string) (fake *headlesstest.Fake, stdout, stderr string, code int) {
	t.Helper()
	fake, err := headlesstest.New(s)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := fake.Close(); err != nil {
			t.Error(err)
		}
	})
	cmd := exec.CommandContext(t.Context(), fake.Path(), args...) //nolint:gosec // runs the fake this test created.
	cmd.Stdin = strings.NewReader(input)
	cmd.Env = append(os.Environ(), "FAKE_TEST=1")
	var out, errOut bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err = cmd.Run()
	if ee, ok := errors.AsType[*exec.ExitError](err); ok {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return fake, out.String(), errOut.String(), code
}

const initReq = `{"type":"control_request","request_id":"req_1","request":{"subtype":"initialize"}}` + "\n"

func TestScript(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		script headlesstest.Script
		input  string
		args   []string
		stdout []string // substrings, in order
		stderr string
		code   int
	}{
		{
			name:   "version",
			args:   []string{"--version"},
			stdout: []string{headlesstest.DefaultVersion},
		},
		{
			name:   "custom version",
			script: headlesstest.Script{headlesstest.Version("9.9.9 (Claude Code)")},
			args:   []string{"--version"},
			stdout: []string{"9.9.9"},
		},
		{
			name: "handshake and turn",
			script: headlesstest.Script{
				headlesstest.Handshake(),
				headlesstest.Expect("user"),
				headlesstest.Emit(headlesstest.Init("abc"), headlesstest.Assistant("hi"), headlesstest.Result("hi")),
				headlesstest.WaitEOF(),
			},
			input: initReq + `{"type":"user","message":{"role":"user","content":"hello"}}` + "\n" +
				`{"type":"control_request","request_id":"req_2","request":{"subtype":"interrupt"}}` + "\n",
			stdout: []string{`"request_id":"req_1"`, `"session_id":"abc"`, `"text":"hi"`, `"subtype":"success"`, `"request_id":"req_2"`},
		},
		{
			name: "request and error response",
			script: headlesstest.Script{
				headlesstest.Request(`{"subtype":"can_use_tool","tool_name":"Bash"}`),
				headlesstest.Expect("control_response:success"),
				headlesstest.Expect("control_request:set_model"),
				headlesstest.RespondError("no such model"),
				headlesstest.Stderr("bye\n"),
				headlesstest.Exit(3),
			},
			input:  `{"type":"control_response","response":{"subtype":"success","request_id":"fake_1"}}` + "\n" + `{"type":"control_request","request_id":"r","request":{"subtype":"set_model"}}` + "\n",
			stdout: []string{`"request_id":"fake_1"`, `"error":"no such model"`},
			stderr: "bye",
			code:   3,
		},
		{
			name:   "expect mismatch",
			script: headlesstest.Script{headlesstest.Expect("user")},
			input:  initReq,
			stderr: "headlesstest: expected user, got",
			code:   97,
		},
		{
			name:   "expect end of input",
			script: headlesstest.Script{headlesstest.Handshake()},
			stderr: "expected control_request:initialize, got end of input",
			code:   97,
		},
		{
			name:   "respond without request",
			script: headlesstest.Script{headlesstest.Respond(`{}`)},
			stderr: "no control request to answer",
			code:   97,
		},
		{
			name:   "serve",
			script: headlesstest.Script{headlesstest.Serve()},
			input: initReq + `{"type":"control_request","request_id":"req_2","request":{"subtype":"mcp_status"}}` + "\n" +
				`{"type":"user","message":{"role":"user","content":[{"type":"text","text":"one"}]}}` + "\n" +
				`{"type":"user","message":{"role":"user","content":"two"}}` + "\n",
			stdout: []string{`"output_style"`, `"mcpServers"`, `"subtype":"init"`, `echo: one`, `echo: two`},
		},
		{
			name:   "orphan",
			script: headlesstest.Script{headlesstest.Orphan(time.Millisecond), headlesstest.Emit("x")},
			stdout: []string{"x"},
		},
		{
			name:   "ignore sigterm",
			script: headlesstest.Script{headlesstest.IgnoreSIGTERM(), headlesstest.Exit(0)},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, stdout, stderr, code := play(t, tt.script, tt.input, tt.args...)
			if code != tt.code {
				t.Errorf("exit status %d, want %d (stderr %q)", code, tt.code, stderr)
			}
			rest := stdout
			for _, want := range tt.stdout {
				i := strings.Index(rest, want)
				if i < 0 {
					t.Fatalf("stdout lacks %q in order:\n%s", want, stdout)
				}
				rest = rest[i+len(want):]
			}
			if !strings.Contains(stderr, tt.stderr) {
				t.Errorf("stderr = %q, want %q", stderr, tt.stderr)
			}
		})
	}
	if !strings.Contains(os.Getenv("GORACE"), "atexit_sleep_ms=0") {
		t.Error("Main did not set GORACE")
	}
}

func TestCalls(t *testing.T) {
	t.Parallel()
	fake, _, _, _ := play(t, headlesstest.Script{headlesstest.Handshake(), headlesstest.WaitEOF()},
		initReq+`{"type":"user"}`+"\n", "-p", "--verbose")
	calls, err := fake.Calls()
	if err != nil {
		t.Fatal(err)
	}
	if len(calls) != 1 {
		t.Fatalf("got %d calls", len(calls))
	}
	c := calls[0]
	if strings.Join(c.Args, " ") != "-p --verbose" || len(c.Stdin) != 2 || c.Dir == "" {
		t.Errorf("call = %+v", c)
	}
	if v, ok := c.Getenv("FAKE_TEST"); !ok || v != "1" {
		t.Errorf("Getenv(FAKE_TEST) = %q, %v", v, ok)
	}
	if _, ok := c.Getenv("NOT_SET_ANYWHERE"); ok {
		t.Error("Getenv found an unset variable")
	}

	empty, err := headlesstest.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = empty.Close() }()
	if calls, err := empty.Calls(); err != nil || calls != nil {
		t.Errorf("Calls before any run = %v, %v", calls, err)
	}
}
