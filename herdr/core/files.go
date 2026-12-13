package core

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/herdr/core/internal/wire"
)

// Size limits of the core's file and exec methods.
const (
	// MaxPutBytes is the largest file Put sends (8 MiB).
	MaxPutBytes = 8 << 20
	// MaxFileBytes is the largest content WriteFile sends and ReadFile
	// returns (8 MiB).
	MaxFileBytes = 8 << 20
	// MaxExecInput is the largest stdin Exec sends (8 MiB).
	MaxExecInput = 8 << 20

	putPiece = 1 << 20
)

// PutRequest is a file for a live terminal's program to read.
type PutRequest struct {
	// Terminal is an address ("t7", "machine/t7") or a name.
	Terminal string
	// Name is the file's name, kept so ".png" stays ".png"; the core adds
	// a suffix when it is taken.
	Name string
	// Data is the file's content, at most MaxPutBytes.
	Data []byte
}

// Put writes a file beside a live terminal, on its machine, in a folder
// removed with the terminal, and returns where it landed; it types
// nothing (paste the path yourself). Data over 1 MiB for a terminal on
// this core goes in pieces (terminal.put_begin, put_chunk, put_finish)
// when the core offers "put_chunks", and a failed or canceled transfer is
// aborted; otherwise one terminal.put carries it. Canceling ctx aborts the
// put.
//
// Errors: a *Error with KindFinished, KindNotFound, KindMachineUnknown,
// KindInvalidParams, KindUnavailable or KindDenied; ErrUnsupported;
// ErrInvalid when Data is over MaxPutBytes.
func (c *Client) Put(ctx context.Context, req PutRequest) (*PutResult, error) {
	if len(req.Data) > MaxPutBytes {
		return nil, fmt.Errorf("core: terminal.put: %w: %d bytes, at most %d", ErrInvalid, len(req.Data), MaxPutBytes)
	}
	if len(req.Data) > putPiece && !strings.Contains(req.Terminal, "/") && c.Supports("put_chunks") &&
		c.HasMethod("terminal.put_begin") && c.HasMethod("terminal.put_chunk") &&
		c.HasMethod("terminal.put_finish") && c.HasMethod("terminal.put_abort") {
		return c.putChunked(ctx, req)
	}
	var r PutResult
	p := putParams{Terminal: req.Terminal, Name: req.Name, Data: base64.StdEncoding.EncodeToString(req.Data)}
	if err := c.do(ctx, "terminal.put", p, &r); err != nil {
		return nil, err
	}
	return &r, nil
}

func (c *Client) putChunked(ctx context.Context, req PutRequest) (*PutResult, error) {
	var id [16]byte
	_, _ = rand.Read(id[:]) // never fails
	transfer := hex.EncodeToString(id[:])
	begin := putBeginParams{Terminal: req.Terminal, Name: req.Name, Bytes: len(req.Data), Transfer: transfer}
	if err := c.Call(ctx, "terminal.put_begin", begin, &putBeginResult{}); err != nil {
		// A begin canceled in flight may still have been kept.
		c.notify("terminal.put_abort", putTransferParams{Transfer: transfer})
		return nil, err
	}
	for off := 0; off < len(req.Data); off += putPiece {
		piece := req.Data[off:min(off+putPiece, len(req.Data))]
		p := putPieceParams{Transfer: transfer, Offset: off, Data: base64.StdEncoding.EncodeToString(piece)}
		if err := c.Call(ctx, "terminal.put_chunk", p, &putPieceResult{}); err != nil {
			c.notify("terminal.put_abort", putTransferParams{Transfer: transfer})
			return nil, err
		}
	}
	var r PutResult
	if err := c.Call(ctx, "terminal.put_finish", putTransferParams{Transfer: transfer}, &r); err != nil {
		c.notify("terminal.put_abort", putTransferParams{Transfer: transfer})
		return nil, err
	}
	return &r, nil
}

// notify sends a request whose reply nobody waits for. It is for
// best-effort cleanup after a failure; errors are logged at debug level.
func (c *Client) notify(method string, params any) {
	body, err := json.Marshal(rpcRequest{JSONRPC: "2.0", ID: c.nextID.Add(1), Method: method, Params: params})
	if err == nil {
		// Queued, not awaited: a core that stopped reading must not hold
		// up the caller that is already giving up.
		c.goWrite(0, wire.Data, body)
	}
	if err != nil {
		c.log.Debug("core: best-effort call failed", "method", method, "error", err)
	}
}

// ExecRequest runs one program without a terminal.
type ExecRequest struct {
	// Argv is the program and its arguments, run as given (no shell).
	Argv []string
	// Line is a shell line run by the machine's shell instead of Argv.
	Line string
	// On runs it on another machine the core added.
	On string
	// Cwd is the working directory; default the core's, or the home
	// directory with On.
	Cwd string
	// Env is set on top of the core's environment.
	Env map[string]string
	// Input is its stdin, at most MaxExecInput; nil closes stdin.
	Input []byte
	// Timeout ends it and everything it started; zero means the core's
	// default (60s), at most 600s.
	Timeout time.Duration
}

// ExecResult is how a program run by Exec ended and what it wrote.
type ExecResult struct {
	// Code is its exit code; nil when a signal ended it.
	Code *int
	// Signal is the signal that ended it (Unix).
	Signal *int
	// Stdout is what it wrote to stdout: the first 8 MiB.
	Stdout []byte
	// Stderr is what it wrote to stderr: the first 1 MiB.
	Stderr []byte
	// Truncated reports that it wrote more than was kept.
	Truncated bool
	// TimedOut reports that it ran out of time and was ended.
	TimedOut bool
	// Elapsed is how long it ran.
	Elapsed time.Duration
}

// Exec runs one program here or on a machine without a terminal and
// returns its exit and exactly what it wrote (machine.exec). A nonzero
// exit or a timeout is a result, not an error. Canceling ctx ends the
// program and everything it started.
//
// Errors: a *Error with KindInvalidParams, KindSpawnFailed,
// KindMachineUnknown, KindUnavailable, KindNeedsUpdate or KindDenied;
// ErrUnsupported; ErrInvalid when Input is over MaxExecInput;
// ErrProtocol when the output is not base64.
func (c *Client) Exec(ctx context.Context, req ExecRequest) (*ExecResult, error) {
	const method = "machine.exec"
	if len(req.Input) > MaxExecInput {
		return nil, fmt.Errorf("core: %s: %w: input of %d bytes, at most %d", method, ErrInvalid, len(req.Input), MaxExecInput)
	}
	p := execParams{
		Argv: req.Argv, Line: req.Line, On: req.On, Cwd: req.Cwd,
		Env: maps.Clone(req.Env), Timeout: seconds(req.Timeout),
	}
	if req.Input != nil {
		in := base64.StdEncoding.EncodeToString(req.Input)
		p.Input = &in
	}
	var r execResult
	if err := c.do(ctx, method, p, &r); err != nil {
		return nil, err
	}
	stdout, err := base64.StdEncoding.DecodeString(r.Stdout)
	if err != nil {
		return nil, fmt.Errorf("core: %s: %w: stdout: %w", method, ErrProtocol, err)
	}
	stderr, err := base64.StdEncoding.DecodeString(r.Stderr)
	if err != nil {
		return nil, fmt.Errorf("core: %s: %w: stderr: %w", method, ErrProtocol, err)
	}
	return &ExecResult{
		Code: r.Code, Signal: r.Signal, Stdout: stdout, Stderr: stderr,
		Truncated: r.Truncated, TimedOut: r.TimedOut, Elapsed: time.Duration(r.MS) * time.Millisecond,
	}, nil
}

// FileRequest names a file here or on a machine the core added.
type FileRequest struct {
	// Path is absolute, or relative to Cwd.
	Path string
	// On selects another machine.
	On string
	// Cwd is where a relative path starts; default the core's directory,
	// or the home directory with On.
	Cwd string
}

// ReadFile reads lines of a text file (file.read). offset is the first
// line to return, counted from 1; zero (or 1) starts at the first line.
// limit is the most lines to return; zero means all of them. Either way
// at most MaxFileBytes are read.
//
// Errors: a *Error with KindInvalidParams, KindNotFound, KindNotText,
// KindIO, KindMachineUnknown, KindUnavailable, KindNeedsUpdate or
// KindDenied; ErrUnsupported.
func (c *Client) ReadFile(ctx context.Context, f FileRequest, offset, limit int) (*FileReadResult, error) {
	var r FileReadResult
	p := fileReadParams{Path: f.Path, On: f.On, Cwd: f.Cwd, Offset: offset, Limit: limit}
	if err := c.do(ctx, "file.read", p, &r); err != nil {
		return nil, err
	}
	return &r, nil
}

// WriteFile writes a file, making missing folders (file.write). It is
// swapped in whole; an existing file keeps its mode and a symlink is
// followed. New files get the core's default mode: use Exec or a
// hostexec.Host to set one.
//
// Errors: a *Error with KindInvalidParams, KindIO, KindMachineUnknown,
// KindUnavailable, KindNeedsUpdate or KindDenied; ErrUnsupported;
// ErrInvalid when data is over MaxFileBytes.
func (c *Client) WriteFile(ctx context.Context, f FileRequest, data []byte) (*FileResult, error) {
	if len(data) > MaxFileBytes {
		return nil, fmt.Errorf("core: file.write: %w: %d bytes, at most %d", ErrInvalid, len(data), MaxFileBytes)
	}
	var r FileResult
	p := fileWriteParams{Path: f.Path, On: f.On, Cwd: f.Cwd, Data: base64.StdEncoding.EncodeToString(data)}
	if err := c.do(ctx, "file.write", p, &r); err != nil {
		return nil, err
	}
	return &r, nil
}

// EditFile edits a text file (file.edit): each Old must be found exactly
// once in the file as it was, and edits must not overlap; all are made or
// none. It is written like WriteFile.
//
// Errors: a *Error with KindEditFailed, KindInvalidParams, KindNotFound,
// KindNotText, KindIO, KindMachineUnknown, KindUnavailable,
// KindNeedsUpdate or KindDenied; ErrUnsupported.
func (c *Client) EditFile(ctx context.Context, f FileRequest, edits ...Edit) (*FileResult, error) {
	if edits == nil {
		edits = []Edit{}
	}
	var r FileResult
	p := fileEditParams{Path: f.Path, On: f.On, Cwd: f.Cwd, Edits: edits}
	if err := c.do(ctx, "file.edit", p, &r); err != nil {
		return nil, err
	}
	return &r, nil
}
