package hooks

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
)

// maxLine bounds one protocol line, in bytes; maxHeader bounds the
// unauthenticated request header.
const (
	maxLine   = 16 << 20
	maxHeader = 4 << 10
)

// Request kinds.
const (
	kindHook   = "hook"
	kindStatus = "status"
	kindMCP    = "mcp"
)

// request is the first line a client sends. Hook and status requests follow
// it with one more line, the payload, which the server reads only after the
// token checked out.
type request struct {
	Token string `json:"token"`
	Kind  string `json:"kind"`
	Name  string `json:"name,omitempty"` // MCP server name
}

// response is the server's reply line.
type response struct {
	OK     bool            `json:"ok"`
	Code   string          `json:"code,omitempty"`
	Error  string          `json:"error,omitempty"`
	Output json.RawMessage `json:"output,omitempty"` // hook output
	Text   string          `json:"text,omitempty"`   // status line text
}

const codeUnauthorized = "unauthorized"

// readLine reads one newline-terminated line of at most maxLine bytes,
// without the newline. A final unterminated line is returned too.
func readLine(r *bufio.Reader) ([]byte, error) { return readLineMax(r, maxLine) }

// readLineMax is readLine with a custom limit.
func readLineMax(r *bufio.Reader, limit int) ([]byte, error) {
	var buf []byte
	for {
		chunk, err := r.ReadSlice('\n')
		buf = append(buf, chunk...)
		if len(buf) > limit {
			return nil, ErrTooLarge
		}
		switch {
		case err == nil:
			return bytes.TrimRight(buf, "\r\n"), nil
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		case errors.Is(err, io.EOF) && len(buf) > 0:
			return bytes.TrimRight(buf, "\r\n"), nil
		case errors.Is(err, io.EOF):
			return nil, io.EOF
		default:
			return nil, fmt.Errorf("hooks: read: %w", err)
		}
	}
}

// writeLine marshals v and writes it with a trailing newline in one Write.
func writeLine(w io.Writer, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Errorf("hooks: encode: %w", err)
	}
	return writeRaw(w, b)
}

// writeRaw writes b and a newline in one Write.
func writeRaw(w io.Writer, b []byte) error {
	if _, err := w.Write(append(slices.Clip(b), '\n')); err != nil {
		return fmt.Errorf("hooks: write: %w", err)
	}
	return nil
}
