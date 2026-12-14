package headless

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/aurimasniekis/go-x/claude/headless/internal/wire"
)

// errEnd reports the end of the message stream; the session's error
// follows it.
var errEnd = errors.New("end of messages")

// Session is a running claude process that reads stream-json input: a
// conversation of any number of turns, with the control protocol. Start
// it with [Client.Start]; Run and Query use one internally.
//
// Send, SendText, the control methods (Interrupt, SetModel, ...), Init,
// SessionID, CloseInput, Close and Wait are safe for concurrent use.
// Messages, Turn and Ask read the same stream of messages, which has one
// consumer at a time.
type Session struct {
	cfg     *config
	log     *slog.Logger
	proc    process
	kill    context.CancelFunc // ends the process's life: SIGKILL to its group
	oneShot bool
	stderr  *lineWriter
	cleanup func() // removes uploads; runs once the process is gone

	wsem        chan struct{} // holds a token while a write to standard input is in flight
	inputClosed atomic.Bool
	inputBroken atomic.Bool // a write failed: the process stopped reading on its own

	reqSeq   atomic.Uint64
	pmu      sync.Mutex
	pending  map[string]chan controlReply
	inflight map[string]context.CancelFunc // requests from the CLI being answered
	handlers sync.WaitGroup
	ended    bool // finish ran; under pmu

	mcp mcpSessions // per-session handlers of SDK MCP servers

	qmu   sync.Mutex
	queue []Message
	qwake chan struct{}
	qdone bool

	smu        sync.Mutex
	init       *SystemInit
	initResp   *InitializeResponse
	lastResult *Result
	prevCost   float64 // TotalCostUSD of the previous result
	turnOpen   bool    // a prompt was sent and its result has not arrived
	resultSeen bool    // a result arrived since the last prompt
	sawState   bool
	state      string
	fatal      error
	exitErr    error
	closing    bool // a shutdown began: the exit it causes is expected
	finalErr   error

	closeOnce sync.Once
	exited    chan struct{} // the process exited
	done      chan struct{} // the session ended; finalErr is set
}

// controlReply is the answer to a control request.
type controlReply struct {
	response json.RawMessage
	err      error
}

// newSession returns a Session for cfg; launch starts it.
func newSession(cfg *config, oneShot bool) *Session {
	log := cfg.logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Session{
		cfg:      cfg,
		log:      log,
		oneShot:  oneShot,
		stderr:   &lineWriter{fn: cfg.stderr},
		cleanup:  func() {},
		wsem:     make(chan struct{}, 1),
		pending:  map[string]chan controlReply{},
		inflight: map[string]context.CancelFunc{},
		qwake:    make(chan struct{}),
		exited:   make(chan struct{}),
		done:     make(chan struct{}),
	}
}

// launch starts the process and the goroutines that serve it. ctx bounds
// only the start.
func (s *Session) launch(ctx context.Context, cmd Command) error {
	start := s.cfg.start
	if start == nil {
		start = startHost
	}
	life, kill := context.WithCancel(context.WithoutCancel(ctx))
	pr, pw := io.Pipe()
	s.log.DebugContext(ctx, "headless: start", "command", redactedCommand(cmd), "env", envNames(cmd.Env), "unset", cmd.Unset)
	proc, err := start(life, s.cfg.host, procSpec{cmd: cmd, stdout: pw, stderr: s.stderr, grace: s.cfg.grace})
	if err != nil {
		kill()
		s.cleanup()
		return err
	}
	s.proc, s.kill = proc, kill
	go s.waitProcess(pw)
	go s.read(pr) //nolint:contextcheck // the reader lives as long as the process, not the start.
	return nil
}

// redactedCommand returns the command line for the debug log, with the
// values of --mcp-config and --settings replaced: they can hold tokens.
func redactedCommand(cmd Command) string {
	args := make([]string, len(cmd.Args))
	copy(args, cmd.Args)
	for i, a := range args {
		switch {
		case (a == "--mcp-config" || a == "--settings") && i+1 < len(args):
			args[i+1] = "<redacted>"
		case strings.HasPrefix(a, "--mcp-config="):
			args[i] = "--mcp-config=<redacted>"
		case strings.HasPrefix(a, "--settings="):
			args[i] = "--settings=<redacted>"
		}
	}
	return Command{Path: cmd.Path, Args: args}.String()
}

// envNames returns the names of NAME=value entries.
func envNames(env []string) []string {
	names := make([]string, len(env))
	for i, kv := range env {
		names[i], _, _ = strings.Cut(kv, "=")
	}
	return names
}

// waitProcess waits for the process, records how it ended and closes the
// output pipe so that read sees the end.
func (s *Session) waitProcess(pw *io.PipeWriter) {
	err := s.proc.wait()
	s.stderr.flush()
	s.smu.Lock()
	if !s.closing {
		s.exitErr = exitError(err, s.stderr.String())
	}
	s.smu.Unlock()
	s.kill()
	close(s.exited)
	_ = pw.Close()
}

// read routes the process's output until it ends, then finishes the
// session.
func (s *Session) read(r io.Reader) {
	lines := wire.NewReader(r, s.cfg.maxLine)
	for {
		line, err := lines.Next()
		if err != nil {
			if errors.Is(err, wire.ErrTooLong) {
				s.fail(fmt.Errorf("%w: more than %d bytes", ErrLineTooLong, s.cfg.maxLine))
			}
			break
		}
		s.handleLine(line)
	}
	// Keep draining so the process and Wait are never blocked on output.
	_, _ = io.Copy(io.Discard, r)
	<-s.exited
	s.finish()
}

// handleLine routes one line of output.
func (s *Session) handleLine(line []byte) {
	line = bytes.TrimSpace(line)
	if len(line) == 0 || line[0] != '{' {
		if len(line) > 0 {
			s.log.Debug("headless: skipped non-JSON output", "line", truncate(line, 200))
		}
		return
	}
	m, err := Decode(line)
	if err != nil {
		s.fail(err)
		return
	}
	switch m := m.(type) {
	case *Unknown:
		switch m.Kind {
		case "control_response":
			s.onControlResponse(line)
			return
		case "control_request":
			s.onControlRequest(line)
			return
		case "control_cancel_request":
			s.onControlCancel(line)
			return
		}
	case *SystemInit:
		s.onInit(m)
	case *SessionStateChanged:
		if !s.onState(m) {
			return
		}
	case *Result:
		s.onResult(m)
	}
	s.push(m)
}

func truncate(b []byte, n int) string {
	if len(b) > n {
		b = b[:n]
	}
	return string(b)
}

// onInit keeps the init message and detects a failed resume.
func (s *Session) onInit(m *SystemInit) {
	s.smu.Lock()
	first := s.init == nil
	s.init = m
	s.smu.Unlock()
	resume := s.cfg.resume
	if first && isUUID(resume) && !s.cfg.forkSession && m.SessionID != "" && m.SessionID != resume {
		s.fail(fmt.Errorf("%w: asked for session %s, claude started %s", ErrResumeFailed, resume, m.SessionID))
	}
}

// onState tracks the session state and reports whether to deliver m.
func (s *Session) onState(m *SessionStateChanged) bool {
	s.smu.Lock()
	s.sawState = true
	s.state = m.State
	endRun := s.oneShot && s.resultSeen && m.State == StateIdle
	s.smu.Unlock()
	if endRun {
		s.closeInputAsync()
	}
	return !m.HostOnly
}

// onResult ends the turn; a one-shot run closes its input once no more
// callbacks can come.
func (s *Session) onResult(m *Result) {
	s.smu.Lock()
	s.lastResult = m
	m.TurnCostUSD = m.TotalCostUSD - s.prevCost
	if m.TurnCostUSD < 0 {
		m.TurnCostUSD = m.TotalCostUSD // the CLI reports a cost per turn
	}
	s.prevCost = m.TotalCostUSD
	s.turnOpen = false
	s.resultSeen = true
	endRun := s.oneShot && (!s.cfg.hasCallbacks() || !s.sawState || s.state == StateIdle)
	s.smu.Unlock()
	if endRun {
		s.closeInputAsync()
	}
}

// closeInputAsync closes standard input without blocking the reader.
func (s *Session) closeInputAsync() {
	s.handlers.Go(func() { _ = s.CloseInput() })
}

// push queues a message for the consumer.
func (s *Session) push(m Message) {
	s.qmu.Lock()
	if s.cfg.msgBuffer > 0 && len(s.queue) >= s.cfg.msgBuffer {
		s.qmu.Unlock()
		s.fail(fmt.Errorf("%w: %d messages unread", ErrSlowConsumer, s.cfg.msgBuffer))
		return
	}
	s.queue = append(s.queue, m)
	s.wakeLocked()
	s.qmu.Unlock()
}

func (s *Session) wakeLocked() {
	close(s.qwake)
	s.qwake = make(chan struct{})
}

// fail ends the session with err, killing the process.
func (s *Session) fail(err error) {
	s.smu.Lock()
	if s.fatal == nil {
		s.fatal = err
	}
	s.closing = true
	s.smu.Unlock()
	s.log.Debug("headless: session failed", "error", err)
	s.kill()
}

// finish runs once the process has exited and its output was read.
func (s *Session) finish() {
	s.smu.Lock()
	switch {
	case s.fatal != nil:
		s.finalErr = s.fatal
	case s.lastResult != nil && s.lastResult.IsError:
		s.finalErr = s.lastResult.Err()
	case s.exitErr != nil:
		s.finalErr = s.exitErr
	case s.oneShot && s.lastResult == nil:
		s.finalErr = ErrNoResult
	}
	final := s.finalErr
	s.smu.Unlock()

	s.pmu.Lock()
	s.ended = true
	reason := final
	if reason == nil {
		reason = ErrClosed
	}
	for id, ch := range s.pending {
		ch <- controlReply{err: reason}
		delete(s.pending, id)
	}
	for _, cancel := range s.inflight {
		cancel()
	}
	s.pmu.Unlock()
	s.handlers.Wait()
	s.closeMCP()
	s.cleanup()

	s.qmu.Lock()
	s.qdone = true
	s.wakeLocked()
	s.qmu.Unlock()
	close(s.done)
}

// next returns the next message, or errEnd after the last one.
func (s *Session) next(ctx context.Context) (Message, error) {
	for {
		s.qmu.Lock()
		if len(s.queue) > 0 {
			m := s.queue[0]
			s.queue[0] = nil
			s.queue = s.queue[1:]
			s.qmu.Unlock()
			return m, nil
		}
		if s.qdone {
			s.qmu.Unlock()
			return nil, errEnd
		}
		wake := s.qwake
		s.qmu.Unlock()
		select {
		case <-wake:
		case <-ctx.Done():
			return nil, fmt.Errorf("headless: %w", ctx.Err())
		}
	}
}

// Messages returns the messages of every turn as they arrive, until the
// process exits; then, if the session failed, the last pair is
// (nil, err) with the error Wait returns. Breaking out of the loop leaves
// the session running; later calls continue where it stopped.
//
// Control messages and session-state messages that the CLI sent only for
// this package (HostOnly) are not delivered.
func (s *Session) Messages() iter.Seq2[Message, error] {
	return func(yield func(Message, error) bool) {
		for {
			m, err := s.next(context.Background())
			if err != nil {
				if err := s.Wait(); err != nil {
					yield(nil, err)
				}
				return
			}
			if !yield(m, nil) {
				return
			}
		}
	}
}

// Send writes a user message. While a turn is running, the CLI queues it
// (see Prompt.Priority). It returns the message's UUID, generated when
// p.UUID is empty, or an error: [ErrClosed] after CloseInput or the end
// of the session, or ctx's error. ctx is checked before writing and also
// releases a write that the process does not read. If ctx ends while the
// write is blocked, delivery is unknown: the line may still arrive once
// the process reads again, so do not retry blindly (a retry can send the
// prompt twice; give the prompts a UUID and deduplicate if needed).
func (s *Session) Send(ctx context.Context, p Prompt) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", fmt.Errorf("headless: send: %w", err)
	}
	if p.UUID == "" {
		p.UUID = NewSessionID()
	}
	line, err := p.line()
	if err != nil {
		return "", fmt.Errorf("headless: send: %w", err)
	}
	s.smu.Lock()
	s.turnOpen = true
	s.resultSeen = false
	s.smu.Unlock()
	if err := s.write(ctx, line); err != nil {
		return "", err
	}
	return p.UUID, nil
}

// SendText sends a text prompt; see Send, including the unknown delivery
// when ctx ends during a blocked write.
func (s *Session) SendText(ctx context.Context, text string) (string, error) {
	return s.Send(ctx, Prompt{Text: text})
}

// write writes one line to standard input. Writes are serialized, and a
// write that the process does not read blocks only its caller: ctx, the
// end of the process and the shutdown (which closes standard input) all
// release it.
func (s *Session) write(ctx context.Context, line []byte) error {
	select {
	case s.wsem <- struct{}{}:
	case <-ctx.Done():
		return fmt.Errorf("headless: write: %w", ctx.Err())
	case <-s.exited:
		return ErrClosed
	}
	if s.inputClosed.Load() {
		<-s.wsem
		return ErrClosed
	}
	res := make(chan error, 1)
	go func() {
		_, err := s.proc.stdin().Write(append(line, '\n'))
		<-s.wsem
		res <- err
	}()
	select {
	case err := <-res:
		if err != nil {
			s.inputBroken.Store(true)
			return fmt.Errorf("%w: write: %w", ErrClosed, err)
		}
		return nil
	case <-ctx.Done():
		return fmt.Errorf("headless: write: %w", ctx.Err())
	}
}

// writeJSON marshals v and writes it as a line.
func (s *Session) writeJSON(ctx context.Context, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("headless: %w", err)
	}
	return s.write(ctx, data)
}

// CloseInput closes claude's standard input. The CLI finishes the work in
// progress and then exits; messages keep arriving until it does. After
// CloseInput, Send and the control methods return [ErrClosed], and
// callbacks can no longer be answered. It is idempotent.
func (s *Session) CloseInput() error {
	if !s.inputClosed.CompareAndSwap(false, true) {
		return nil
	}
	// Let a write in flight finish so the CLI never sees half a line, but
	// not for longer than the grace period: a CLI that has stopped reading
	// would block it forever, and closing the pipe is what releases it.
	t := time.NewTimer(s.cfg.grace)
	defer t.Stop()
	select {
	case s.wsem <- struct{}{}:
		defer func() { <-s.wsem }()
	case <-t.C:
	case <-s.exited:
	}
	if err := s.proc.stdin().Close(); err != nil {
		return fmt.Errorf("headless: close input: %w", err)
	}
	return nil
}

// Close ends the session: it closes standard input (which itself waits up
// to one shutdown grace period, WithShutdownGrace, for a write that claude
// does not read), waits the grace period for claude to exit, then sends
// SIGTERM to its process group, waits again, and sends SIGKILL. A stuck
// claude can therefore take up to about three grace periods. It waits for every
// goroutine of the session, closes the session's own MCP handlers (see
// [MCPSessionFactory]) and removes uploads, then returns what Wait
// returns, except that an exit caused by Close's own signals is not an
// error. Later calls return the same.
func (s *Session) Close() error {
	s.closeOnce.Do(func() { s.shutdown(context.Background(), false) })
	return s.Wait()
}

// Wait waits for the process to exit and returns why the session ended:
// nil after a clean exit, a [*ResultError] when the last result was an
// error, an [*ExitError] when claude failed otherwise, or the error that
// ended the session ([ErrLineTooLong], [ErrSlowConsumer],
// [ErrResumeFailed], a [*DecodeError], ...).
func (s *Session) Wait() error {
	<-s.done
	s.smu.Lock()
	defer s.smu.Unlock()
	return s.finalErr
}

// shutdown stops the process gracefully: an interrupt when asked and a
// turn is running, end of input, SIGTERM, SIGKILL, each step bounded by
// the grace period. It ignores ctx's cancellation, which is often why it
// runs.
func (s *Session) shutdown(ctx context.Context, interrupt bool) {
	ctx = context.WithoutCancel(ctx)
	if s.inputBroken.Load() {
		// The process stopped reading its input before the shutdown: it is
		// exiting on its own, so let its exit status count (it says why,
		// for example an unknown flag) before marking the exit expected.
		s.waitExit(s.cfg.grace)
	}
	s.smu.Lock()
	s.closing = true
	open := s.turnOpen
	s.smu.Unlock()
	grace := s.cfg.grace
	if interrupt && open && !s.cfg.noInterrupt {
		ictx, cancel := context.WithTimeout(ctx, grace)
		_, _ = s.control(ictx, "interrupt", nil)
		cancel()
	}
	_ = s.CloseInput()
	if s.waitExit(grace) {
		return
	}
	sctx, cancel := context.WithTimeout(ctx, grace)
	err := s.proc.signal(sctx, syscall.SIGTERM)
	cancel()
	s.log.DebugContext(ctx, "headless: sent SIGTERM", "error", err)
	if s.waitExit(grace) {
		return
	}
	s.kill()
	<-s.exited
}

// waitExit waits at most d for the process to exit.
func (s *Session) waitExit(d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-s.exited:
		return true
	case <-t.C:
		return false
	}
}

// Init returns the latest system init message, or nil before the first.
// The CLI sends one at the start of every turn.
func (s *Session) Init() *SystemInit {
	s.smu.Lock()
	defer s.smu.Unlock()
	return s.init
}

// SessionID returns the session ID from the latest init message, or ""
// before the first turn starts.
func (s *Session) SessionID() string {
	if m := s.Init(); m != nil {
		return m.SessionID
	}
	return ""
}

// Initialize returns the CLI's answer to the initialize request that
// started the session.
func (s *Session) Initialize() *InitializeResponse {
	s.smu.Lock()
	defer s.smu.Unlock()
	return s.initResp
}

// InitializeResponse is the CLI's answer to the initialize request: what
// the session offers. Fields whose shape varies between CLI versions are
// kept as JSON.
type InitializeResponse struct {
	// Commands lists the slash commands and skills.
	Commands json.RawMessage `json:"commands,omitempty"`
	// Agents lists the available subagents.
	Agents json.RawMessage `json:"agents,omitempty"`
	// Models lists the models the account can use.
	Models json.RawMessage `json:"models,omitempty"`
	// Account describes the signed-in account.
	Account json.RawMessage `json:"account,omitempty"`
	// OutputStyle is the active output style.
	OutputStyle string `json:"output_style,omitempty"`
	// Raw is the whole response.
	Raw json.RawMessage `json:"-"`
}

// control sends a control request and waits for its answer. payload, if
// not nil, must marshal to a JSON object; its fields join "subtype".
func (s *Session) control(ctx context.Context, subtype string, payload any) (json.RawMessage, error) {
	// A ctx that is already done sends nothing. If ctx ends while the write
	// is blocked, the caller gets the error but the request may still be
	// delivered later: delivery is unknown, like for Send.
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("headless: control request %s: %w", subtype, err)
	}
	body, err := requestBody(subtype, payload)
	if err != nil {
		return nil, err
	}
	id := "req_" + strconv.FormatUint(s.reqSeq.Add(1), 10) + "_" + randomHex()
	ch := make(chan controlReply, 1)
	s.pmu.Lock()
	if s.ended {
		s.pmu.Unlock()
		return nil, ErrClosed
	}
	s.pending[id] = ch
	s.pmu.Unlock()
	drop := func() {
		s.pmu.Lock()
		delete(s.pending, id)
		s.pmu.Unlock()
	}
	s.log.DebugContext(ctx, "headless: control request", "subtype", subtype, "request_id", id)
	err = s.writeJSON(ctx, struct {
		Type      string          `json:"type"`
		RequestID string          `json:"request_id"`
		Request   json.RawMessage `json:"request"`
	}{"control_request", id, body})
	if err != nil {
		drop()
		return nil, err
	}
	select {
	case r := <-ch:
		if r.err != nil {
			if ce, ok := errors.AsType[*ControlError](r.err); ok {
				ce.Subtype = subtype
			}
			return nil, r.err
		}
		return r.response, nil
	case <-ctx.Done():
		drop()
		return nil, fmt.Errorf("headless: control request %s: %w", subtype, ctx.Err())
	}
}

// requestBody returns payload as a JSON object with subtype added.
func requestBody(subtype string, payload any) (json.RawMessage, error) {
	head, _ := json.Marshal(subtype)
	body := []byte(`{}`)
	if payload != nil {
		var err error
		body, err = json.Marshal(payload)
		if err != nil {
			return nil, fmt.Errorf("headless: control request %s: %w", subtype, err)
		}
		body = bytes.TrimSpace(body)
		if len(body) < 2 || body[0] != '{' {
			return nil, fmt.Errorf("%w: control request %s: payload is not a JSON object", ErrInvalidOption, subtype)
		}
	}
	out := append([]byte(`{"subtype":`), head...)
	if inner := bytes.TrimSpace(body[1 : len(body)-1]); len(inner) > 0 {
		out = append(out, ',')
		out = append(out, inner...)
	}
	return append(out, '}'), nil
}

func randomHex() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

// onControlResponse delivers the CLI's answer to a control request.
func (s *Session) onControlResponse(line []byte) {
	var w struct {
		Response struct {
			Subtype   string          `json:"subtype"`
			RequestID string          `json:"request_id"`
			Response  json.RawMessage `json:"response"`
			Error     string          `json:"error"`
		} `json:"response"`
	}
	if err := json.Unmarshal(line, &w); err != nil {
		s.log.Debug("headless: bad control response", "error", err)
		return
	}
	r := w.Response
	s.pmu.Lock()
	ch, ok := s.pending[r.RequestID]
	delete(s.pending, r.RequestID)
	s.pmu.Unlock()
	if !ok {
		return
	}
	if r.Subtype == "error" {
		ch <- controlReply{err: &ControlError{Message: r.Error}}
		return
	}
	if len(r.Response) == 0 {
		r.Response = json.RawMessage(`{}`)
	}
	ch <- controlReply{response: r.Response}
}

// initialize sends the initialize request and keeps the answer.
func (s *Session) initialize(ctx context.Context) error {
	resp, err := s.control(ctx, "initialize", s.initializePayload())
	if err != nil {
		return err
	}
	ir := &InitializeResponse{Raw: resp}
	_ = json.Unmarshal(resp, ir)
	s.smu.Lock()
	s.initResp = ir
	s.smu.Unlock()
	return nil
}

// initializePayload returns the fields of the initialize request.
func (s *Session) initializePayload() map[string]any {
	p := map[string]any{}
	if hooks := s.cfg.hooksPayload(); hooks != nil {
		p["hooks"] = hooks
	}
	if len(s.cfg.agents) > 0 {
		p["agents"] = s.cfg.agents
	}
	return p
}
