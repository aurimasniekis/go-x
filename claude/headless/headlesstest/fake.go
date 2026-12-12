package headlesstest

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Main makes this process the fake claude when it was started as one by
// a [Fake], and returns otherwise. Call it first in TestMain. A fake runs
// its script and exits without returning.
//
// When it returns, it has set GORACE's atexit_sleep_ms to 0 unless GORACE
// already sets it, so that fakes built with -race exit without the race
// detector's one-second pause.
func Main() {
	if ms := os.Getenv(orphanEnv); ms != "" {
		n, _ := strconv.Atoi(ms)
		time.Sleep(time.Duration(n) * time.Millisecond)
		os.Exit(0) //nolint:revive // Main is the fake program's entry point.
	}
	if filepath.Base(os.Args[0]) == "claude" {
		if root, err := os.OpenRoot(filepath.Dir(os.Args[0])); err == nil {
			if data, err := root.ReadFile(scriptFile); err == nil {
				os.Exit(run(root, data)) //nolint:revive // Main is the fake program's entry point.
			}
		}
	}
	if gorace := os.Getenv("GORACE"); !strings.Contains(gorace, "atexit_sleep_ms") {
		_ = os.Setenv("GORACE", strings.TrimSpace(gorace+" atexit_sleep_ms=0"))
	}
}

// engine plays a script.
type engine struct {
	in      *bufio.Reader
	calls   *os.File
	lastReq string
	nreq    int
	inited  bool
}

// failure ends a run with a message.
type failure struct {
	msg  string
	code int
}

// run plays the stored script and returns the exit status.
func run(root *os.Root, data []byte) (code int) {
	var steps []stepJSON
	if err := json.Unmarshal(data, &steps); err != nil {
		return fail("bad script: " + err.Error())
	}
	e := &engine{in: bufio.NewReaderSize(os.Stdin, 1<<20)}
	e.calls, _ = root.OpenFile(callsFile, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
	cwd, _ := os.Getwd()
	e.record(record{Start: true, Args: os.Args[1:], Env: os.Environ(), Dir: cwd})

	if slices.Equal(os.Args[1:], []string{"--version"}) {
		version := DefaultVersion
		for _, s := range steps {
			if s.Kind == "version" {
				version = s.Text
			}
		}
		e.out(version)
		return 0
	}
	defer func() {
		if r := recover(); r != nil {
			f, ok := r.(failure)
			if !ok {
				panic(r)
			}
			if f.msg != "" {
				_, _ = fmt.Fprintln(os.Stderr, "headlesstest: "+f.msg)
			}
			code = f.code
		}
	}()
	for _, s := range steps {
		e.step(s)
	}
	return 0
}

func fail(msg string) int {
	_, _ = fmt.Fprintln(os.Stderr, "headlesstest: "+msg)
	return failCode
}

// abort ends the run with a failed step.
func abort(format string, args ...any) {
	panic(failure{msg: fmt.Sprintf(format, args...), code: failCode})
}

func (e *engine) record(r record) {
	if e.calls == nil {
		return
	}
	r.PID = os.Getpid()
	data, _ := json.Marshal(r)
	_, _ = e.calls.Write(append(data, '\n'))
}

// out writes one line to standard output.
func (e *engine) out(line string) {
	_, _ = os.Stdout.WriteString(line + "\n")
}

// read returns the next input line, or false at the end of input.
func (e *engine) read() (string, bool) {
	line, err := e.in.ReadString('\n')
	if line == "" && err != nil {
		return "", false
	}
	line = strings.TrimSuffix(line, "\n")
	e.record(record{Stdin: &line})
	return line, true
}

// inbound is the part of an input line the engine looks at.
type inbound struct {
	Type      string `json:"type"`
	Subtype   string `json:"subtype"`
	RequestID string `json:"request_id"`
	Request   struct {
		Subtype string `json:"subtype"`
	} `json:"request"`
	Response struct {
		Subtype string `json:"subtype"`
	} `json:"response"`
	Message struct {
		Content json.RawMessage `json:"content"`
	} `json:"message"`
}

func parse(line string) inbound {
	var in inbound
	_ = json.Unmarshal([]byte(line), &in)
	switch in.Type {
	case "control_request":
		in.Subtype = in.Request.Subtype
	case "control_response":
		in.Subtype = in.Response.Subtype
	}
	return in
}

func (e *engine) step(s stepJSON) {
	switch s.Kind {
	case "handshake":
		e.expect("control_request:initialize")
		e.respond(`{"commands":[],"agents":[],"models":[],"output_style":"default"}`)
	case "expect":
		e.expect(s.Text)
	case "respond":
		e.respond(s.Text)
	case "respond_error":
		e.reply(e.lastReq, map[string]any{"subtype": "error", "request_id": e.lastReq, "error": s.Text})
	case "request":
		e.nreq++
		e.outJSON(map[string]any{"type": "control_request", "request_id": "fake_" + strconv.Itoa(e.nreq), "request": raw(s.Text)})
	case "emit":
		for _, l := range s.Lines {
			e.out(l)
		}
	case "stderr":
		_, _ = os.Stderr.WriteString(s.Text)
	case "exit":
		panic(failure{code: s.Code})
	case "wait_eof":
		for {
			line, ok := e.read()
			if !ok {
				return
			}
			if in := parse(line); in.Type == "control_request" {
				e.success(in.RequestID, `{}`)
			}
		}
	case "hang":
		for {
			time.Sleep(time.Hour)
		}
	case "ignore_term":
		signal.Ignore(syscall.SIGTERM)
	case "orphan":
		exe, err := os.Executable()
		if err != nil {
			abort("orphan: %v", err)
		}
		cmd := exec.CommandContext(context.Background(), exe)
		cmd.Env = append(os.Environ(), orphanEnv+"="+strconv.FormatInt(s.Millis, 10))
		cmd.Stdout = os.Stdout
		if err := cmd.Start(); err != nil {
			abort("orphan: %v", err)
		}
	case "serve":
		e.serve()
	case "version":
	default:
		abort("unknown step %q", s.Kind)
	}
}

// expect reads a line and checks its type.
func (e *engine) expect(what string) inbound {
	line, ok := e.read()
	if !ok {
		abort("expected %s, got end of input", what)
	}
	in := parse(line)
	if what != in.Type && what != in.Type+":"+in.Subtype {
		abort("expected %s, got %s", what, line)
	}
	if in.Type == "control_request" {
		e.lastReq = in.RequestID
	}
	return in
}

// respond answers the last control request with success.
func (e *engine) respond(response string) {
	e.success(e.lastReq, response)
}

func (e *engine) success(id, response string) {
	e.reply(id, map[string]any{"subtype": "success", "request_id": id, "response": raw(response)})
}

func (e *engine) reply(id string, response map[string]any) {
	if id == "" {
		abort("no control request to answer")
	}
	e.outJSON(map[string]any{"type": "control_response", "response": response})
}

// outJSON writes v as one JSON line. Script-supplied JSON fragments go in as
// raw values, which json.Marshal validates, so they cannot break the line.
func (e *engine) outJSON(v any) {
	data, err := json.Marshal(v)
	if err != nil {
		abort("encode output: %v", err)
	}
	e.out(string(data))
}

// raw wraps a script-supplied JSON fragment.
func raw(s string) json.RawMessage { return json.RawMessage(s) }

// serve is the echo server of Serve.
func (e *engine) serve() {
	for {
		line, ok := e.read()
		if !ok {
			return
		}
		in := parse(line)
		switch in.Type {
		case "control_request":
			resp := `{}`
			switch in.Subtype {
			case "initialize":
				resp = `{"commands":[],"agents":[],"models":[],"output_style":"default"}`
			case "mcp_status":
				resp = `{"mcpServers":[{"name":"docs","status":"connected"}]}`
			}
			e.success(in.RequestID, resp)
		case "user":
			if !e.inited {
				e.inited = true
				e.out(Init(SessionID))
			}
			text := "echo: " + promptText(in.Message.Content)
			e.out(Assistant(text))
			e.out(Result(text))
		}
	}
}

// promptText returns the text of user message content.
func promptText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	_ = json.Unmarshal(raw, &blocks)
	var b strings.Builder
	for _, bl := range blocks {
		if bl.Type == "text" {
			b.WriteString(bl.Text)
		}
	}
	return b.String()
}
