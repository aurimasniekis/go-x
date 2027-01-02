package docker

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// apiVersion is what Engine 28.0 introduced; newer engines still accept it.
const apiVersion = "/v1.48"

// Bounds of what is read from the engine.
const (
	maxResponse = 4 << 20  // one JSON response
	maxError    = 64 << 10 // an error body
	maxStream   = 32 << 20 // the messages of a pull or an import
	maxEvent    = 64 << 10 // one event
)

// api is the small client of the Engine API.
type api struct {
	base    string
	client  *http.Client
	timeout time.Duration // of one call that is not a stream
}

func newAPI(e Engine, timeout time.Duration) (*api, error) {
	u, err := url.Parse(e.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil ||
		u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("%w: the engine URL must be http or https with a host, without user or query", ErrInvalidOption)
	}
	client := http.Client{}
	if e.Client != nil {
		client = *e.Client
	}
	// Streams end with their context; a timeout of the whole client would cut
	// them.
	client.Timeout = 0
	client.Jar = nil
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &api{base: strings.TrimSuffix(e.URL, "/") + apiVersion, client: &client, timeout: timeout}, nil
}

// send does one request. A status of 300 or more is an [*EngineError].
func (a *api) send(ctx context.Context, method, path string, query url.Values, body io.Reader, contentType string) (*http.Response, error) {
	target := a.base + path
	if len(query) > 0 {
		target += "?" + query.Encode()
	}
	req, err := http.NewRequestWithContext(ctx, method, target, body)
	if err != nil {
		return nil, fmt.Errorf("docker: %s %s: %w", method, path, err)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	res, err := a.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("docker: %s %s: %w", method, path, err)
	}
	// 304 says that a container is started or stopped already.
	if res.StatusCode < 300 {
		return res, nil
	}
	defer drain(res)
	content, _ := io.ReadAll(io.LimitReader(res.Body, maxError))
	var message struct {
		Message string `json:"message"`
	}
	if json.Unmarshal(content, &message) != nil || message.Message == "" {
		message.Message = string(content)
	}
	return nil, &EngineError{Op: method + " " + path, Status: res.StatusCode, Message: clean(message.Message)}
}

// drain closes a response so that its connection can be used again.
func drain(res *http.Response) {
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, maxError))
	_ = res.Body.Close()
}

// decode reads one bounded JSON document.
func decode(r io.Reader, out any) error {
	content, err := io.ReadAll(io.LimitReader(r, maxResponse+1))
	if err != nil {
		return fmt.Errorf("docker: read response: %w", err)
	}
	if len(content) > maxResponse {
		return ErrTooLarge
	}
	if err := json.Unmarshal(content, out); err != nil {
		return fmt.Errorf("docker: decode response: %w", err)
	}
	return nil
}

// get reads a JSON document.
func (a *api) get(ctx context.Context, path string, query url.Values, out any) error {
	ctx, cancel := context.WithTimeout(ctx, a.timeout)
	defer cancel()
	res, err := a.send(ctx, http.MethodGet, path, query, nil, "")
	if err != nil {
		return err
	}
	defer drain(res)
	return decode(res.Body, out)
}

// mutate changes something. It does not start with a context that has ended,
// and once started it does not end with it: the platform must know whether
// something was created before it can remove it.
func (a *api) mutate(ctx context.Context, method, path string, query url.Values, in, out any) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("docker: %s %s: %w", method, path, err)
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), a.timeout)
	defer cancel()
	var body io.Reader
	contentType := ""
	if in != nil {
		content, err := json.Marshal(in)
		if err != nil {
			return fmt.Errorf("docker: encode request: %w", err)
		}
		body, contentType = bytes.NewReader(content), "application/json"
	}
	res, err := a.send(ctx, method, path, query, body, contentType)
	if err != nil {
		return err
	}
	defer drain(res)
	if out == nil {
		return nil
	}
	return decode(res.Body, out)
}

// signal asks for a change that creates nothing, and ends with ctx.
func (a *api) signal(ctx context.Context, path string) error {
	ctx, cancel := context.WithTimeout(ctx, a.timeout)
	defer cancel()
	res, err := a.send(ctx, http.MethodPost, path, nil, nil, "")
	if err != nil {
		return err
	}
	drain(res)
	return nil
}

// upload sends the tar stream that write produces. An error of write wins over
// the error of the request that it broke. It creates nothing by itself, so it
// ends with ctx. write may run code of the caller, which is not waited for
// beyond ctx and the call timeout.
func (a *api) upload(ctx context.Context, method, path string, query url.Values, write func(*tar.Writer) error) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("docker: %s %s: %w", method, path, err)
	}
	ctx, cancel := context.WithTimeout(ctx, a.timeout)
	defer cancel()
	reader, writer := io.Pipe()
	written := make(chan error, 1)
	go func() {
		err := errCallback
		defer func() {
			_ = recover() // err says so
			// A nil error ends the body.
			_ = writer.CloseWithError(err)
			written <- err
		}()
		w := tar.NewWriter(writer)
		if err = write(w); err == nil {
			err = w.Close()
		}
	}()
	// The client waits for the read of the body that it is in, also when ctx
	// has ended: closing the pipe ends that read.
	stop := context.AfterFunc(ctx, func() { _ = reader.CloseWithError(ctx.Err()) })
	defer stop()
	res, err := a.send(ctx, method, path, query, reader, "application/x-tar")
	_ = reader.CloseWithError(io.ErrClosedPipe)
	var werr error
	select {
	case werr = <-written:
	case <-ctx.Done():
		if res != nil {
			drain(res)
		}
		return fmt.Errorf("docker: %s %s: %w", method, path, ctx.Err())
	}
	if werr != nil && !errors.Is(werr, io.ErrClosedPipe) {
		if res != nil {
			drain(res)
		}
		return werr
	}
	if err != nil {
		return err
	}
	defer drain(res)
	return messages(res.Body, path)
}

// messages reads the progress messages of a pull or an import and returns the
// error that one of them carries.
func messages(r io.Reader, op string) error {
	limited := &io.LimitedReader{R: r, N: maxStream}
	d := json.NewDecoder(limited)
	for {
		var m struct {
			Error       string `json:"error"`
			ErrorDetail struct {
				Message string `json:"message"`
			} `json:"errorDetail"`
		}
		switch err := d.Decode(&m); {
		case limited.N <= 0:
			return ErrTooLarge
		case errors.Is(err, io.EOF):
			return nil
		case err != nil:
			return fmt.Errorf("docker: %s: read progress: %w", op, err)
		}
		if text := m.Error + m.ErrorDetail.Message; text != "" {
			if m.ErrorDetail.Message != "" {
				text = m.ErrorDetail.Message
			}
			return &EngineError{Op: op, Message: clean(text)}
		}
	}
}

// demux splits the log stream of a container without a terminal: frames of a
// byte for the stream, three zero bytes, the length and the content. It copies
// at most limit bytes of content and reports [ErrTooLarge] beyond that.
func demux(r io.Reader, stdout, stderr io.Writer, limit int64) error {
	var header [8]byte
	for {
		if _, err := io.ReadFull(r, header[:]); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return fmt.Errorf("docker: read logs: %w", err)
		}
		var w io.Writer
		switch header[0] {
		case 1:
			w = stdout
		case 2:
			w = stderr
		default:
			return fmt.Errorf("%w: unknown stream %d", errStream, header[0])
		}
		n := int64(binary.BigEndian.Uint32(header[4:]))
		over := n > limit
		if over {
			n = limit
		}
		if _, err := io.CopyN(w, r, n); err != nil {
			return fmt.Errorf("docker: read logs: %w", err)
		}
		if over {
			return ErrTooLarge
		}
		limit -= n
	}
}

// isStatus reports whether err is an answer of the engine with this status.
func isStatus(err error, status int) bool {
	var e *EngineError
	return errors.As(err, &e) && e.Status == status
}

// says reports whether err is an answer of the engine whose message has text.
func says(err error, text string) bool {
	var e *EngineError
	return errors.As(err, &e) && strings.Contains(e.Message, text)
}
